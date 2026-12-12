package mqtt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	// AWS IoT Core のクライアントIDの最大長
	maxClientIDLength = 128
	// ECS タスクメタデータエンドポイントへの問い合わせのタイムアウト
	ecsMetadataTimeout = 2 * time.Second
)

// newClientID は base の末尾に一意な文字列を付けたクライアントIDを返す。
// AWS IoT Core は同じクライアントIDで新しく接続されると既存の接続を切断するため、
// ローリングデプロイ中の新旧タスクやスケールアウトしたタスク同士が切断し合わないようにする。
// ECS 上ではタスクIDを、それ以外ではランダムな文字列を付ける。
// プロセスの起動時に一度だけ生成し、再接続のときも同じIDを使う。
func newClientID(ctx context.Context, base string) (string, error) {
	suffix, err := ecsTaskID(ctx)
	if err != nil {
		log.Printf("failed to get ECS task id, falling back to random suffix: %v", err)
	}
	if suffix == "" {
		if suffix, err = randomHex(8); err != nil {
			return "", err
		}
	}

	id := fmt.Sprintf("%s-%s", base, suffix)
	if len(id) > maxClientIDLength {
		return "", fmt.Errorf("mqtt client id is too long (%d > %d): %s", len(id), maxClientIDLength, id)
	}
	return id, nil
}

// ecsTaskID は ECS タスクメタデータエンドポイント v4 からタスクIDを取得する。
// ECS 以外で動いているとき (環境変数が無いとき) は空文字を返す
func ecsTaskID(ctx context.Context) (string, error) {
	metadataURI := os.Getenv("ECS_CONTAINER_METADATA_URI_V4")
	if metadataURI == "" {
		return "", nil
	}

	ctx, cancel := context.WithTimeout(ctx, ecsMetadataTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metadataURI+"/task", nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status from ECS task metadata endpoint: %s", resp.Status)
	}

	var meta struct {
		TaskARN string `json:"TaskARN"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
		return "", fmt.Errorf("decode ECS task metadata: %w", err)
	}

	// TaskARN は arn:aws:ecs:<region>:<account>:task/<cluster>/<task-id> の形式
	i := strings.LastIndex(meta.TaskARN, "/")
	if i < 0 || i == len(meta.TaskARN)-1 {
		return "", fmt.Errorf("unexpected TaskARN format: %q", meta.TaskARN)
	}
	return meta.TaskARN[i+1:], nil
}

// randomHex は n バイトの乱数を16進文字列で返す
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate random client id suffix: %w", err)
	}
	return hex.EncodeToString(b), nil
}
