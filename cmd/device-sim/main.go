// device-sim は自転車の車載デバイス (Wio LTE) のふりをして、走行データを SORACOM のエンドポイントへ UDP で送る。
// SORACOM Arc (virtual_device/ の soratun コンテナ) のネットワーク内で動かし、
// 実機と同じく SORACOM Funnel から AWS IoT Core までの経路を試すために使う。
//
// ペイロードは telemetry.v1.Telemetry を protobuf でシリアライズしたバイト列そのもの。
// デバイスの識別子は送らない。Funnel が転送先のトピックの末尾に付ける IMSI は、Arc のバーチャル SIM で決まる。
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/YukiAminaka/mobility-digital-twin/internal/dummy"
	"github.com/caarlos0/env/v11"
	"google.golang.org/protobuf/proto"
)

// maxResponseBytes は Funnel の UDP 応答を読むバッファの大きさ。
const maxResponseBytes = 4096

type Config struct {
	FunnelAddr      string        `env:"FUNNEL_ADDR" envDefault:"funnel.soracom.io:23080"`
	Interval        time.Duration `env:"SEND_INTERVAL" envDefault:"5s"`
	ResponseTimeout time.Duration `env:"RESPONSE_TIMEOUT" envDefault:"3s"`
	SpeedMPS        float64       `env:"SPEED_METERS_PER_SECOND" envDefault:"4.2"`
}

func main() {
	// Ctrl+C でキャンセルされるコンテキスト
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	var conf Config
	if err := env.Parse(&conf); err != nil {
		return err
	}
	if conf.Interval <= 0 {
		return fmt.Errorf("SEND_INTERVAL must be positive, got %s", conf.Interval)
	}
	if conf.ResponseTimeout <= 0 {
		return fmt.Errorf("RESPONSE_TIMEOUT must be positive, got %s", conf.ResponseTimeout)
	}

	route, err := dummy.SampleRoute()
	if err != nil {
		return err
	}

	client := &funnelClient{addr: conf.FunnelAddr, timeout: conf.ResponseTimeout}
	defer client.close()

	log.Printf("sending to %s every %s", conf.FunnelAddr, conf.Interval)

	dev := dummy.NewDevice(route, 0, conf.SpeedMPS, time.Now())
	ticker := time.NewTicker(conf.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			msg := dev.Next(now)
			body, err := proto.Marshal(msg)
			if err != nil {
				return err
			}
			resp, err := client.send(body)
			switch {
			case errors.Is(err, errNoResponse):
				// UDP なので、応答がなくても届いていないとは限らない
				log.Printf("no response within %s: seq=%d (%d bytes) %v", conf.ResponseTimeout, msg.Sequence, len(body), msg)
			case err != nil:
				log.Printf("send failed: seq=%d: %v", msg.Sequence, err)
			case isSuccess(resp):
				log.Printf("sent seq=%d response=%q (%d bytes) %v", msg.Sequence, resp, len(body), msg)
			default:
				log.Printf("funnel rejected seq=%d response=%q (%d bytes) %v", msg.Sequence, resp, len(body), msg)
			}
		}
	}
}

var errNoResponse = errors.New("no response")

// funnelClient は実機と同じく UDP ソケットを開いたまま使い回し、失敗したら次の送信で開き直す。
type funnelClient struct {
	addr    string
	timeout time.Duration
	conn    net.Conn
}

// send は payload を送り、Funnel の応答を返す。timeout 以内に応答がなければ errNoResponse を返す。
func (c *funnelClient) send(payload []byte) (string, error) {
	if c.conn == nil {
		conn, err := net.Dial("udp", c.addr)
		if err != nil {
			return "", err
		}
		log.Printf("udp destination resolved to %s", conn.RemoteAddr())
		c.conn = conn
	}

	if _, err := c.conn.Write(payload); err != nil {
		c.close()
		return "", err
	}

	if err := c.conn.SetReadDeadline(time.Now().Add(c.timeout)); err != nil {
		c.close()
		return "", err
	}
	buf := make([]byte, maxResponseBytes)
	n, err := c.conn.Read(buf)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return "", errNoResponse
		}
		c.close()
		return "", err
	}
	return strings.TrimSpace(string(buf[:n])), nil
}

func (c *funnelClient) close() {
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
}

// isSuccess は SORACOM の UDP 応答が 2xx のステータスで始まるかを返す。
func isSuccess(resp string) bool {
	status, _, _ := strings.Cut(resp, " ")
	code, err := strconv.Atoi(status)
	return err == nil && 200 <= code && code < 300
}
