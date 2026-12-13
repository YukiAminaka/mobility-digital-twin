package mqtt

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
)

// Publisher は認証なしの MQTT ブローカ (ローカルの Mosquitto など) へ publish するクライアント。
// AWS IoT Core への接続 (SigV4) には対応していない。
type Publisher struct {
	cm *autopaho.ConnectionManager
}

// NewPublisher は serverURL (mqtt://host:1883, ws://host:9001 など) のブローカへ接続する。
func NewPublisher(ctx context.Context, serverURL, clientIDBase string) (*Publisher, error) {
	clientID, err := newClientID(ctx, clientIDBase)
	if err != nil {
		return nil, err
	}
	log.Printf("publish: mqtt client id: %s", clientID)

	u, err := url.Parse(serverURL)
	if err != nil {
		return nil, fmt.Errorf("parse mqtt url: %w", err)
	}

	cliCfg := autopaho.ClientConfig{
		ServerUrls:                    []*url.URL{u},
		KeepAlive:                     30,
		CleanStartOnInitialConnection: false,
		SessionExpiryInterval:         0,
		ReconnectBackoff:              autopaho.DefaultExponentialBackoff(),
		OnConnectionUp: func(cm *autopaho.ConnectionManager, connAck *paho.Connack) {
			log.Println("publish: mqtt connection up")
		},
		OnConnectError: func(err error) {
			log.Printf("publish: error whilst attempting connection: %v", err)
		},
		ClientConfig: paho.ClientConfig{
			ClientID: clientID,
			OnClientError: func(err error) {
				log.Printf("publish: client error: %v", err)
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

	cm, err := autopaho.NewConnection(ctx, cliCfg) // ctx がキャンセルされるまで再接続を続ける
	if err != nil {
		return nil, err
	}
	if err := cm.AwaitConnection(ctx); err != nil {
		return nil, err
	}
	return &Publisher{cm: cm}, nil
}

// Publish は QoS 0 で payload を topic へ送る。
// 切断中は送信せずにエラーを返す (古い位置情報を再送しても意味がないため)。
func (p *Publisher) Publish(ctx context.Context, topic string, payload []byte) error {
	_, err := p.cm.Publish(ctx, &paho.Publish{
		Topic:   topic,
		QoS:     0,
		Payload: payload,
	})
	return err
}

// Close は DISCONNECT を送って接続を閉じる。
func (p *Publisher) Close() {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Disconnectは、（接続が確立されている場合は）接続を閉じ、実行中のプロセスをすべて終了させてから制御を戻します。
	if err := p.cm.Disconnect(shutdownCtx); err != nil {
		log.Printf("publish: mqtt disconnect: %v", err)
		return
	}
	log.Println("publish: mqtt connection closed")
}
