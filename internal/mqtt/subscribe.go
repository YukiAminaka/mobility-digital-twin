package mqtt

import (
	"context"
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

func Subscribe(ctx context.Context, conf *config.Config, h *ws.Hub) {
	clientID, err := newClientID(ctx, conf.MQTT.ClientID)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("mqtt client id: %s", clientID)

	u, err := url.Parse(conf.MQTT.ServerURL)
	if err != nil {
		log.Fatal(err)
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
			if err != nil {
				if suback != nil {
					log.Printf("subscribe error: %v (reason codes: %#x)", err, suback.Reasons)
				} else {
					log.Printf("subscribe error: %v", err)
				}
				return
			}
			log.Printf("subscribed to %s", conf.MQTT.Topic)
		},
		OnConnectError: func(err error) {
			log.Printf("error whilst attempting connection: %v", err)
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

					var t telemetryv1.Telemetry
					if err := proto.Unmarshal(pr.Packet.Payload, &t); err != nil {
						// 壊れたメッセージは捨てて、後続のメッセージの受信を続ける
						log.Printf("failed to decode telemetry on topic %s: %v", pr.Packet.Topic, err)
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

					slog.Debug("measurement",
						"event", "mqtt_received",
						"rider_id", riderID,
						"sequence", t.Sequence,
						"timestamp_ms", receivedAt.UnixMilli(),
						"measured_at_ms", t.TimestampMs, // 元のセンサ計測時刻t0
						// デバイスの時刻が未確定だと timestamp_ms は 0。配信時は受信時刻で代用するが、t0 としては使えない
						"timestamp_valid", t.TimestampMs != 0,
						"fix_ok", t.FixOk,
					)

					state, ok := toRiderState(pr.Packet.Topic, &t, receivedAt)
					if !ok {
						return true, nil
					}
					h.Broadcast(state)
					return true, nil
				}},
			OnClientError: func(err error) {
				log.Printf("client error: %v", err)
			},
			OnServerDisconnect: func(d *paho.Disconnect) {
				if d.Properties != nil {
					log.Printf("server requested disconnect: %s\n", d.Properties.ReasonString)
				} else {
					log.Printf("server requested disconnect; reason code: %d\n", d.ReasonCode)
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
			log.Fatal(err)
		}
		cliCfg.AttemptConnection = func(ctx context.Context, cfg autopaho.ClientConfig, u *url.URL) (net.Conn, error) {
			return dialWebSocket(ctx, awsCfg, u, cfg.ConnectTimeout)
		}
	}

	c, err := autopaho.NewConnection(ctx, cliCfg) // starts process; will reconnect until context cancelled
	if err != nil {
		panic(err)
	}

	// Wait for the connection to come up
	// 接続前にシャットダウンが始まった (ctx がキャンセルされた) ときは、そのまま終了処理へ進む
	if err = c.AwaitConnection(ctx); err != nil && ctx.Err() == nil {
		panic(err)
	}

	<-ctx.Done() // シグナルを受けるまで待機

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Disconnect は接続管理処理の終了 (c.Done()) まで待つ
	if err := c.Disconnect(shutdownCtx); err != nil {
		log.Printf("mqtt disconnect: %v", err)
		return
	}
	log.Println("mqtt connection closed")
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
