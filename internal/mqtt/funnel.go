package mqtt

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
)

// funnelMessage は SORACOM Funnel が「ペイロードのみ転送する」を OFF にしたときに転送する JSON のうち、使う項目
type funnelMessage struct {
	Timestamp int64           `json:"timestamp"` // Funnel でデータを処理した時刻 (Unix ミリ秒)
	Payloads  json.RawMessage `json:"payloads"`  // デバイスが送ったバイト列の Base64
}

// unwrapFunnel は Funnel が「ペイロードのみ転送する」を OFF で転送したメッセージ (メタデータ付きの JSON) から
// protobuf のバイト列と Funnel の処理時刻を取り出す。JSON でなければ payload をそのまま返し、時刻は 0。
// telemetry.v1.Telemetry の protobuf は先頭が '{' (0x7b: 15番フィールドの group) にならないので、先頭の1バイトで見分ける。
func unwrapFunnel(payload []byte) (body []byte, funnelTimestampMs int64, err error) {
	if len(payload) == 0 || payload[0] != '{' {
		return payload, 0, nil
	}

	var m funnelMessage
	if err := json.Unmarshal(payload, &m); err != nil {
		return nil, 0, fmt.Errorf("decode funnel message: %w", err)
	}
	if m.Payloads == nil {
		return nil, 0, errors.New("funnel message has no payloads")
	}
	var encoded string
	if err := json.Unmarshal(m.Payloads, &encoded); err != nil {
		return nil, 0, fmt.Errorf("funnel payloads is not a base64 string: %w", err)
	}
	body, err = base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, 0, fmt.Errorf("decode funnel payloads: %w", err)
	}
	return body, m.Timestamp, nil
}
