package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/url"
	"os"
	"time"

	pahomqtt "github.com/eclipse/paho.mqtt.golang"
)

const (
	// Beam の keepalive は 0 か 5〜1200 秒でないと NOT_AUTHORIZED になる。
	// セルラーのセッションが切れても Beam は気付けないので、0 (無効) にはしない
	beamKeepAlive = 30 * time.Second
	// 接続と送信 (QoS 0 は書き込みまで) を待つ上限
	beamTimeout = 10 * time.Second
	// 再接続の間隔の上限
	beamMaxReconnectInterval = time.Minute
)

// errNotConnected は Beam と接続していない (再接続中を含む) ため送らなかったことを表す。
var errNotConnected = errors.New("not connected to beam")

// beamClient は SORACOM Beam の MQTT エントリポイントへ publish する。
// Beam は MQTT 5 に対応していないので、MQTT 3.1.1 のクライアント (paho.mqtt.golang) を使う
// (internal/mqtt が使う paho.golang は MQTT 5 専用)。
// デバイスから Beam までは TLS を使わず、Beam から転送先 (AWS IoT Core など) までを Beam が MQTTS で接続する。
type beamClient struct {
	cli   pahomqtt.Client
	topic string
}

// newBeamClient は serverURL (mqtt://beam.soracom.io:1883) へ接続する。
// 初回の接続も繋がるまで再試行し、ctx がキャンセルされたらやめる。
func newBeamClient(ctx context.Context, serverURL, clientID, topic string) (*beamClient, error) {
	opts := pahomqtt.NewClientOptions().
		AddBroker(serverURL).
		SetClientID(clientID).
		SetProtocolVersion(4). // MQTT 3.1.1
		SetCleanSession(true). // Beam はセッションを保存せず、この値をそのまま転送先へ渡す
		SetKeepAlive(beamKeepAlive).
		SetConnectTimeout(beamTimeout).
		SetWriteTimeout(beamTimeout).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetMaxReconnectInterval(beamMaxReconnectInterval).
		SetOnConnectHandler(func(pahomqtt.Client) {
			log.Printf("mqtt connected to %s", serverURL)
		}).
		SetConnectionLostHandler(func(_ pahomqtt.Client, err error) {
			log.Printf("mqtt connection lost: %v", err)
		}).
		// 既定のロガーは出力を捨てる。ConnectRetry では接続の失敗や CONNACK の拒否がトークンのエラーにならず
		// ライブラリのログにしか出ないので、Arc の通信障害と Beam・転送先での拒否を切り分けられるよう WARN 以上を出す
		SetLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))).
		SetConnectionAttemptHandler(func(broker *url.URL, tlsCfg *tls.Config) *tls.Config {
			log.Printf("mqtt connecting to %s", broker)
			return tlsCfg
		})

	cli := pahomqtt.NewClient(opts)
	// SetConnectRetry(true) では、接続できるまでトークンが完了しない
	if err := wait(ctx, cli.Connect()); err != nil {
		cli.Disconnect(0)
		return nil, fmt.Errorf("connect to %s: %w", serverURL, err)
	}
	return &beamClient{cli: cli, topic: topic}, nil
}

// publish は QoS 0 で payload を送る。
// 切断を検知しているときは送らずに errNotConnected を返す (古い位置情報を再送しても意味がないため)。
// nil を返しても送れたとは限らない。下の確認の直後に切れると、paho.mqtt.golang は QoS 0 のメッセージを
// エラーにせず捨てる。トークンからは捨てられたことが分からないので、この競合は検出しない。
func (c *beamClient) publish(ctx context.Context, payload []byte) error {
	// paho.mqtt.golang は再接続中の QoS 0 のメッセージをエラーにせず捨てるので、先に確かめてログに残せるようにする
	if !c.cli.IsConnectionOpen() {
		return errNotConnected
	}
	return wait(ctx, c.cli.Publish(c.topic, 0, false, payload))
}

// close は DISCONNECT を送って接続を閉じる。
func (c *beamClient) close() {
	c.cli.Disconnect(uint(time.Second / time.Millisecond))
	log.Println("mqtt connection closed")
}

// wait は token の完了か ctx のキャンセルまで待ち、token のエラーを返す。
func wait(ctx context.Context, token pahomqtt.Token) error {
	select {
	case <-token.Done():
		return token.Error()
	case <-ctx.Done():
		return ctx.Err()
	}
}
