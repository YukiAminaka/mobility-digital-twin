// device-sim は自転車の車載デバイス (Wio LTE) のふりをして、走行データを SORACOM のエンドポイントへ送る。
// SORACOM Arc (virtual_device/ の soratun コンテナ) のネットワーク内で動かし、
// 実機と同じく SORACOM から AWS IoT Core までの経路を試すために使う。
//
// 送り方は TRANSPORT で選ぶ。
//   - udp (既定): SORACOM Funnel の UDP エンドポイントへ送る
//   - mqtt: SORACOM Beam の MQTT エントリポイントへ MQTT 3.1.1 で publish する
//
// ペイロードは telemetry.v1.Telemetry を protobuf でシリアライズしたバイト列そのもの。
// デバイスの識別子は送らない。転送先のトピックの末尾に付く IMSI は、Arc のバーチャル SIM で決まる
// (Funnel は転送先 URL の #{imsi}、Beam は「IMSI をトピックの末尾に追加」で付ける)。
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

	telemetryv1 "github.com/YukiAminaka/mobility-digital-twin/gen/telemetry/v1"
	"github.com/YukiAminaka/mobility-digital-twin/internal/dummy"
	"github.com/caarlos0/env/v11"
	"google.golang.org/protobuf/proto"
)

// maxResponseBytes は Funnel の UDP 応答を読むバッファの大きさ。
const maxResponseBytes = 4096

type Config struct {
	Transport string        `env:"TRANSPORT" envDefault:"udp"`
	Interval  time.Duration `env:"SEND_INTERVAL" envDefault:"500ms"`
	SpeedMPS  float64       `env:"SPEED_METERS_PER_SECOND" envDefault:"4.2"`

	// TRANSPORT=udp (Funnel) のときに使う
	FunnelAddr      string        `env:"FUNNEL_ADDR" envDefault:"funnel.soracom.io:23080"`
	ResponseTimeout time.Duration `env:"RESPONSE_TIMEOUT" envDefault:"3s"`

	// TRANSPORT=mqtt (Beam) のときに使う
	BeamURL string `env:"BEAM_MQTT_URL" envDefault:"mqtt://beam.soracom.io:1883"`
	// Beam の「IMSI をトピックの末尾に追加」を ON にして、bicycle/telemetry/<IMSI> として転送させる
	Topic    string `env:"MQTT_TOPIC" envDefault:"bicycle/telemetry"`
	ClientID string `env:"MQTT_CLIENT_ID" envDefault:"device-sim"`

	GPXFile string `env:"GPX_FILE" envDefault:"dendai.gpx"`
}

// sendFunc は 1 レコードを送り、結果をログに出す。
type sendFunc func(ctx context.Context, msg *telemetryv1.Telemetry, body []byte)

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

	route, err := dummy.LoadGPX(conf.GPXFile)
	if err != nil {
		return err
	}

	var send sendFunc
	switch conf.Transport {
	case "udp":
		if conf.ResponseTimeout <= 0 {
			return fmt.Errorf("RESPONSE_TIMEOUT must be positive, got %s", conf.ResponseTimeout)
		}
		client := &funnelClient{addr: conf.FunnelAddr, timeout: conf.ResponseTimeout}
		defer client.close()
		send = sendUDP(client, conf.ResponseTimeout)
		log.Printf("sending to %s (udp) every %s", conf.FunnelAddr, conf.Interval)
	case "mqtt":
		if conf.Topic == "" {
			return errors.New("MQTT_TOPIC must not be empty")
		}
		client, err := newBeamClient(ctx, conf.BeamURL, conf.ClientID, conf.Topic)
		if err != nil {
			// 接続前に Ctrl+C されたときはエラーにしない
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		defer client.close()
		send = sendMQTT(client)
		log.Printf("publishing to %s topic=%s client_id=%s every %s", conf.BeamURL, conf.Topic, conf.ClientID, conf.Interval)
	default:
		return fmt.Errorf("TRANSPORT must be udp or mqtt, got %q", conf.Transport)
	}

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
			send(ctx, msg, body)
		}
	}
}

// sendUDP は Funnel へ UDP で送り、Funnel の応答をログに出す。
func sendUDP(client *funnelClient, timeout time.Duration) sendFunc {
	return func(_ context.Context, msg *telemetryv1.Telemetry, body []byte) {
		resp, err := client.send(body)
		switch {
		case errors.Is(err, errNoResponse):
			// UDP なので、応答がなくても届いていないとは限らない
			log.Printf("no response within %s: seq=%d (%d bytes) %v", timeout, msg.Sequence, len(body), msg)
		case err != nil:
			log.Printf("send failed: seq=%d: %v", msg.Sequence, err)
		case isSuccess(resp):
			log.Printf("sent seq=%d response=%q (%d bytes) %v", msg.Sequence, resp, len(body), msg)
		default:
			log.Printf("funnel rejected seq=%d response=%q (%d bytes) %v", msg.Sequence, resp, len(body), msg)
		}
	}
}

// sendMQTT は Beam へ QoS 0 で publish する。QoS 0 なので、Beam から先へ届いたかは分からない。
func sendMQTT(client *beamClient) sendFunc {
	return func(ctx context.Context, msg *telemetryv1.Telemetry, body []byte) {
		if err := client.publish(ctx, body); err != nil {
			log.Printf("publish failed: seq=%d: %v", msg.Sequence, err)
			return
		}
		log.Printf("published seq=%d (%d bytes) %v", msg.Sequence, len(body), msg)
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
