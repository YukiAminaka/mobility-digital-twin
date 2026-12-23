package mqtt

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"time"

	mdtv1 "github.com/YukiAminaka/mobility-digital-twin/gen/mdt/v1"
	telemetryv1 "github.com/YukiAminaka/mobility-digital-twin/gen/telemetry/v1"
	"github.com/YukiAminaka/mobility-digital-twin/internal/config"
	"github.com/YukiAminaka/mobility-digital-twin/internal/ws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
	"google.golang.org/protobuf/proto"
)

// Subscribe は MQTT のテレメトリを購読して Hub へ配信し、ctx がキャンセルされるまで戻らない。
// 起動できない設定のエラーはプロセスを終了させずに返し、終了するかどうかは呼び出し側に任せる。
func Subscribe(ctx context.Context, conf *config.Config, h *ws.Hub) error {
	clientID, err := newClientID(ctx, conf.MQTT.ClientID)
	if err != nil {
		return fmt.Errorf("create mqtt client id: %w", err)
	}
	log.Printf("mqtt client id: %s", clientID)

	u, err := url.Parse(conf.MQTT.ServerURL)
	if err != nil {
		return fmt.Errorf("parse MQTT_SERVER_URL: %w", err)
	}

	cliCfg := autopaho.ClientConfig{
		ServerUrls: []*url.URL{u},
		KeepAlive:  30, // 30秒ごとにPINGREQを送信する

		// true にすると初回接続時だけセッションをクリアする
		CleanStartOnInitialConnection: false,
		SessionExpiryInterval:         0, // 切断したらセッションを破棄する

		// 再接続の間隔（指数バックオフ：最小5秒、最大10分）
		ReconnectBackoff: autopaho.DefaultExponentialBackoff(),

		// 接続のたび（再接続を含む）に呼ばれる。ブロックしてはいけない
		OnConnectionUp: func(cm *autopaho.ConnectionManager, connAck *paho.Connack) {
			log.Println("mqtt connection up")
			suback, err := cm.Subscribe(ctx, &paho.Subscribe{
				Subscriptions: []paho.SubscribeOptions{
					{Topic: conf.MQTT.Topic, QoS: 0},
				},
			})
			// 接続が保たれたまま購読だけ失敗するのは主に権限やトピックの設定ミスで、再試行しても直らない可能性が高く、ログに残すだけにする
			// 配信が止まり /healthz からは分からないので、LOG_LEVEL を上げても残るよう ERROR にする
			if err != nil {
				if suback != nil {
					slog.Error("mqtt subscribe failed", "topic", conf.MQTT.Topic, "error", err, "reason_codes", fmt.Sprintf("%#x", suback.Reasons))
				} else {
					slog.Error("mqtt subscribe failed", "topic", conf.MQTT.Topic, "error", err)
				}
				return
			}
			log.Printf("subscribed to %s", conf.MQTT.Topic)
		},
		OnConnectError: func(err error) {
			slog.Warn("mqtt connection attempt failed", "error", err)
		},

		// 内部の paho クライアントの設定
		ClientConfig: paho.ClientConfig{
			ClientID: clientID,
			// OnPublishReceived is a slice of functions that will be called when a message is received.
			// You can write the function(s) yourself or use the supplied Router
			OnPublishReceived: []func(paho.PublishReceived) (bool, error){
				func(pr paho.PublishReceived) (bool, error) {
					receivedAt := time.Now() // t2
					riderID := pr.Packet.Topic[strings.LastIndex(pr.Packet.Topic, "/")+1:]

					// Funnel の「ペイロードのみ転送する」が OFF なら JSON から protobuf を取り出す (funnelTimestampMs は t_f)
					var t telemetryv1.Telemetry
					body, funnelTimestampMs, err := unwrapFunnel(pr.Packet.Payload)
					if err == nil {
						err = proto.Unmarshal(body, &t)
					}
					if err != nil {
						// 壊れたメッセージは捨てて、後続のメッセージの受信を続ける
						slog.Warn("failed to decode telemetry", "topic", pr.Packet.Topic, "error", err)
						// sequence が読めないので、欠損の原因として件数を数えられるよう別のイベントにする
						slog.Debug("measurement",
							"event", "mqtt_decode_failed",
							"rider_id", riderID,
							"timestamp_ms", receivedAt.UnixMilli(),
							"payload_bytes", len(pr.Packet.Payload),
							"error", err.Error(),
						)
						return true, nil
					}

					attrs := []any{
						"event", "mqtt_received",
						"rider_id", riderID,
						"sequence", t.Sequence,
						"timestamp_ms", receivedAt.UnixMilli(),
						"measured_at_ms", t.TimestampMs, // 元のセンサ計測時刻t0
						// デバイスの時刻が未確定だと timestamp_ms は 0。配信時は受信時刻で代用するが、t0 としては使えない
						"timestamp_valid", t.TimestampMs != 0,
						"fix_ok", t.FixOk,
					}
					if funnelTimestampMs != 0 {
						attrs = append(attrs, "funnel_timestamp_ms", funnelTimestampMs)
					}
					slog.Debug("measurement", attrs...)

					state, ok := toRiderState(pr.Packet.Topic, &t, receivedAt)
					if !ok {
						return true, nil
					}
					h.Broadcast(state)
					return true, nil
				}},
			OnClientError: func(err error) {
				slog.Warn("mqtt client error", "error", err)
			},
			OnServerDisconnect: func(d *paho.Disconnect) {
				if d.Properties != nil {
					slog.Warn("mqtt server requested disconnect", "reason", d.Properties.ReasonString, "reason_code", d.ReasonCode)
				} else {
					slog.Warn("mqtt server requested disconnect", "reason_code", d.ReasonCode)
				}
			},
		},
	}

	// wss は AWS IoT Core とみなし、SigV4 署名付きの MQTT over WebSocket で接続する。
	// それ以外 (ローカルの Mosquitto など) は autopaho 標準の接続処理に任せ、認証しない
	if u.Scheme == "wss" {
		// 認証情報は環境変数・共有設定ファイル・ECS タスクロールなどから取得する
		awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
		if err != nil {
			return fmt.Errorf("load aws config: %w", err)
		}
		cliCfg.AttemptConnection = func(ctx context.Context, cfg autopaho.ClientConfig, u *url.URL) (net.Conn, error) {
			return dialWebSocket(ctx, awsCfg, u, cfg.ConnectTimeout)
		}
	}

	c, err := autopaho.NewConnection(ctx, cliCfg) // starts process; will reconnect until context cancelled
	if err != nil {
		return fmt.Errorf("start mqtt connection: %w", err)
	}

	// Wait for the connection to come up
	// 接続前にシャットダウンが始まった (ctx がキャンセルされた) ときは、そのまま終了処理へ進む
	if err = c.AwaitConnection(ctx); err != nil && ctx.Err() == nil {
		return fmt.Errorf("await mqtt connection: %w", err)
	}

	<-ctx.Done() // シグナルを受けるまで待機

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Disconnect は接続管理処理の終了 (c.Done()) まで待つ
	if err := c.Disconnect(shutdownCtx); err != nil {
		slog.Warn("mqtt disconnect failed", "error", err)
		return nil
	}
	log.Println("mqtt connection closed")
	return nil
}

// toRiderState は Funnel を経由したテレメトリデータを WebSocket で配信する RiderState に変換する。
// Funnel はトピックの末尾に IMSI を付与するので、それを自転車の識別子とする。
// GNSS の時刻が未確定 (0) のときは受信時刻で代用する。
// 測位を失っている (fix_ok = false) 間も、最後に測位できた位置として fix_ok を付けて配信する。
// ただし一度も測位できていない (位置が 0,0) ときは配信する位置がないので、false を返す。
func toRiderState(topic string, t *telemetryv1.Telemetry, received time.Time) (*mdtv1.RiderState, bool) {
	if !t.FixOk && t.LatE7 == 0 && t.LonE7 == 0 {
		return nil, false
	}

	riderID := topic[strings.LastIndex(topic, "/")+1:]

	timestamp := int64(t.TimestampMs)
	if timestamp == 0 {
		timestamp = received.UnixMilli()
	}

	return &mdtv1.RiderState{
		RiderId:   riderID,
		Timestamp: timestamp,
		Latitude:  float64(t.LatE7) / 1e7,
		Longitude: float64(t.LonE7) / 1e7,
		Speed:     float64(t.Speed) * 3.6, // m/s -> km/h
		Heading:   float64(t.Heading),
		FixOk:     t.FixOk,
		Sequence:  &t.Sequence,
	}, true
}
