package mqtt

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/coder/websocket"
	"github.com/eclipse/paho.golang/packets"
)

const (
	// AWS IoT Core のデータプレーンを SigV4 で署名するときのサービス名
	iotSigningName = "iotdevicegateway"
	// 空ボディの SHA-256 (WebSocket のハンドシェイクは GET なのでボディは空)
	emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	// AWS IoT Core の MQTT メッセージの最大サイズは 128KB
	wsReadLimit = 128 * 1024
)

// presignURL は AWS IoT Core の MQTT over WebSocket 用の SigV4 署名付き URL を生成する
func presignURL(ctx context.Context, awsCfg aws.Config, endpoint string) (string, error) {
	// AWS認証情報を取得
	creds, err := awsCfg.Credentials.Retrieve(ctx)
	if err != nil {
		return "", fmt.Errorf("retrieve aws credentials: %w", err)
	}

	// スキームは SigV4 の署名対象に含まれないので、最初から wss で組み立てる
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("wss://%s/mqtt", endpoint), nil)
	if err != nil {
		return "", err
	}

	// AWS IoT Core はセッショントークンを署名の対象に含めず、署名後に付け足す必要がある
	signer := v4.NewSigner(func(o *v4.SignerOptions) {
		o.DisableSessionToken = true
	})

	signedURL, _, err := signer.PresignHTTP(ctx, creds, req, emptyPayloadHash, iotSigningName, awsCfg.Region, time.Now())
	if err != nil {
		return "", fmt.Errorf("presign url: %w", err)
	}

	// PresignHTTP が返す URL には必ずクエリが付いているので & で連結できる
	if creds.SessionToken != "" {
		signedURL += "&X-Amz-Security-Token=" + url.QueryEscape(creds.SessionToken)
	}
	return signedURL, nil
}

// dialWebSocket は接続のたびに署名し直した URL で WebSocket 接続を確立する
// (署名には有効期限があるため、再接続時に同じURLは使い回せない)
func dialWebSocket(ctx context.Context, awsCfg aws.Config, endpoint string, timeout time.Duration) (net.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	signedURL, err := presignURL(dialCtx, awsCfg, endpoint)
	if err != nil {
		return nil, err
	}

	ws, _, err := websocket.Dial(dialCtx, signedURL, &websocket.DialOptions{
		Subprotocols: []string{"mqtt"},
	})
	if err != nil {
		return nil, fmt.Errorf("websocket connection failed: %w", err)
	}
	ws.SetReadLimit(wsReadLimit)

	// MQTT のパケットはバイナリフレームで送受信する。ctx がキャンセルされると接続も閉じられる
	return packets.NewThreadSafeConn(websocket.NetConn(ctx, ws, websocket.MessageBinary)), nil
}
