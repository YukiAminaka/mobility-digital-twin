package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/YukiAminaka/mobility-digital-twin/internal/config"
	"github.com/YukiAminaka/mobility-digital-twin/internal/model/client"
	"github.com/YukiAminaka/mobility-digital-twin/internal/model/hub"
	"github.com/YukiAminaka/mobility-digital-twin/internal/mqtt"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

func handleWebSocket(h *hub.Hub) gin.HandlerFunc {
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

		peer := client.NewClient(conn)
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

func Run(ctx context.Context, conf *config.Config) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	h := hub.NewHub()

	router := gin.New()

	// ログ出力の設定。/healthz へのアクセスはログに出力しないようにする。
	loggerConfig := gin.LoggerConfig{SkipPaths: []string{"/healthz"}}

	router.Use(gin.LoggerWithConfig(loggerConfig))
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

	return serve(ctx, srv, h, func(ctx context.Context) {
		mqtt.Subscribe(ctx, conf, h)
	})
}

// serve は produce を別ゴルーチンで動かしながら HTTP サーバーを起動する。
// produce は ctx がキャンセルされるまで Hub へ状態を配信し続け、キャンセルされたら戻る。
func serve(ctx context.Context, srv *http.Server, h *hub.Hub, produce func(ctx context.Context)) error {
	producerCtx, stopProducer := context.WithCancel(ctx)

	producerDone := make(chan struct{})
	go func() {
		defer close(producerDone)
		produce(producerCtx)
	}()

	serverErr := make(chan error, 1)
	go func() {
		serverErr <- srv.ListenAndServe()
	}()
	log.Printf("server starting %s", srv.Addr)

	var listenErr error
	select {
	case <-ctx.Done():
	case listenErr = <-serverErr:
	}
	stopProducer()
	<-producerDone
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
	return errors.Join(listenErr, wsErr, httpErr)
}
