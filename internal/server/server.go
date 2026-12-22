package server

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/YukiAminaka/mobility-digital-twin/internal/config"
	"github.com/YukiAminaka/mobility-digital-twin/internal/mqtt"
	"github.com/YukiAminaka/mobility-digital-twin/internal/ws"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

func handleWebSocket(h *ws.Hub) gin.HandlerFunc {
	return func(c *gin.Context) {
		// シャットダウンフラグが立っていれば、WebSocket接続を拒否
		// WebSocket接続をシャットダウンしている間にも、HTTPリクエストが来る可能性があるため、ここでチェックする。
		if h.IsShuttingDown() {
			c.Status(http.StatusServiceUnavailable) // ステータスコード503を返す
			return
		}

		conn, err := websocket.Accept(c.Writer, c.Request, nil)
		if err != nil {
			log.Printf("accept failed: %v", err)
			return
		}

		peer := ws.NewClient(conn)
		if !h.Register(peer) {
			// 冒頭のIsShuttingDown()の判定後にWebSocketの停止が始まった場合でも、ここで接続を拒否する。
			peer.CloseNow()
			return
		}
		defer h.Unregister(peer)
		defer peer.CloseNow()
		log.Println("Client connected")

		// Hijack 後の寿命は HTTP リクエストではなく Client/Hub が管理する。
		if err := peer.WriteLoop(context.Background()); err != nil {
			code := websocket.CloseStatus(err)
			if code != websocket.StatusNormalClosure && code != websocket.StatusGoingAway {
				log.Printf("WebSocket error: %v", err)
			}
		}
		log.Println("Client disconnected")
	}
}

// requestLogger はリクエストごとに 1 行を slog の既定のロガーへ出す。
// 4xx は WARN、5xx は ERROR、それ以外は INFO にする。
// /ws は WebSocket の接続が切れるまでリクエストが終わらないので、切断時に出し、latency は接続していた時間になる。
func requestLogger(skipPaths ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if slices.Contains(skipPaths, path) {
			c.Next()
			return
		}

		start := time.Now()
		c.Next()

		status := c.Writer.Status()
		level := slog.LevelInfo
		switch {
		case status >= http.StatusInternalServerError:
			level = slog.LevelError
		case status >= http.StatusBadRequest:
			level = slog.LevelWarn
		}
		slog.LogAttrs(c.Request.Context(), level, "request",
			slog.String("method", c.Request.Method),
			slog.String("path", path),
			slog.Int("status", status),
			slog.Duration("latency", time.Since(start)),
			slog.String("client_ip", c.ClientIP()),
		)
	}
}

func Run(ctx context.Context, conf *config.Config) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	h := ws.NewHub()

	router := gin.New()

	router.Use(requestLogger("/healthz")) // /healthz へのアクセスはログに出力しない
	router.Use(gin.Recovery())

	router.GET("/ws", handleWebSocket(h))
	router.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	srv := &http.Server{
		Addr:              ":8080",
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
	}

	return serve(ctx, srv, h, func(ctx context.Context) error {
		return mqtt.Subscribe(ctx, conf, h)
	})
}

// serve は produce を別ゴルーチンで動かしながら HTTP サーバーを起動する。
// produce は ctx がキャンセルされるまで Hub へ状態を配信し続け、キャンセルされたら戻る。
// produce がエラーで戻ったときは、HTTP サーバーの起動に失敗したときと同じく停止処理をしてからエラーを返す。
func serve(ctx context.Context, srv *http.Server, h *ws.Hub, produce func(ctx context.Context) error) error {
	producerCtx, stopProducer := context.WithCancel(ctx)

	producerDone := make(chan error, 1)
	go func() {
		producerDone <- produce(producerCtx)
	}()

	serverErr := make(chan error, 1)
	go func() {
		serverErr <- srv.ListenAndServe()
	}()
	log.Printf("server starting %s", srv.Addr)

	var listenErr, producerErr error
	producerStopped := false
wait:
	for {
		select {
		case <-ctx.Done():
			break wait
		case listenErr = <-serverErr:
			break wait
		case producerErr = <-producerDone:
			producerStopped = true
			if producerErr != nil {
				break wait
			}
			// エラーなしで先に戻ったときは、配信がないまま HTTP サーバーだけ動かし続ける
		}
	}
	stopProducer()
	if !producerStopped {
		producerErr = <-producerDone
	}
	log.Println("Shutdown Server ...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// まずWebSocketサーバーのシャットダウン
	wsErr := h.Shutdown(shutdownCtx)
	// 次にHTTPサーバーのシャットダウン
	httpErr := srv.Shutdown(shutdownCtx)
	if httpErr != nil {
		_ = srv.Close()
	}
	if listenErr == nil {
		listenErr = <-serverErr
	}
	if errors.Is(listenErr, http.ErrServerClosed) {
		listenErr = nil
	}
	log.Println("Server exiting")
	return errors.Join(producerErr, listenErr, wsErr, httpErr)
}
