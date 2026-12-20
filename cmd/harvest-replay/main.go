// harvest-replay は実機が SORACOM Harvest Data に保存した走行データを、SORACOM Funnel が AWS IoT Core へ
// 転送するメッセージと同じ形で MQTT ブローカへ publish し直す。
// funnel-sim のダミーの経路の代わりに、実際に計測したデータを websocket-server に流すために使う。
//
// 入力は soracom-cli で取得したデータエントリの JSON (配列でも JSON Lines でもよい)。
//
//	soracom data get-entries --resource-type Subscriber --resource-id <IMSI> \
//	  --from <UNIX ミリ秒> --to <UNIX ミリ秒> --sort asc --limit 1000 --fetch-all > harvest.json
//
// Harvest は UDP で届いたバイナリを Base64 にして保存するので、デコードしたバイト列
// (telemetry.v1.Telemetry を protobuf でシリアライズしたもの) をそのまま publish する。
// 送信先のトピックの末尾には、Funnel と同じく IMSI を付ける。IMSI はデータエントリの resourceId
// (resourceType が Subscriber のとき) から取り、環境変数 IMSI を指定したときはそちらを使う。
// 送信間隔は Harvest に記録された受信時刻の差を REPLAY_SPEED で割ったものにする。
package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	telemetryv1 "github.com/YukiAminaka/mobility-digital-twin/gen/telemetry/v1"
	"github.com/YukiAminaka/mobility-digital-twin/internal/mqtt"
	"github.com/caarlos0/env/v11"
	"google.golang.org/protobuf/proto"
)

type Config struct {
	MQTTURL     string  `env:"MQTT_URL" envDefault:"mqtt://localhost:1883"`
	ClientID    string  `env:"MQTT_CLIENT_ID" envDefault:"harvest-replay"`
	TopicPrefix string  `env:"MQTT_TOPIC_PREFIX" envDefault:"bicycle/telemetry"`
	File        string  `env:"HARVEST_FILE,notEmpty"`
	IMSI        string  `env:"IMSI"` // 指定するとデータエントリの resourceId の代わりに使う
	Speed       float64 `env:"REPLAY_SPEED" envDefault:"1"`
	Loop        bool    `env:"REPLAY_LOOP" envDefault:"false"`
}

// entry は Harvest Data のデータエントリ (getDataEntries のレスポンスの 1 要素)。
type entry struct {
	Time         int64  `json:"time"` // Harvest が受信した時刻 (UNIX ミリ秒)
	ContentType  string `json:"contentType"`
	Content      string `json:"content"`
	ResourceType string `json:"resourceType"`
	ResourceID   string `json:"resourceId"` // resourceType が Subscriber なら IMSI
}

type record struct {
	time    int64
	imsi    string
	payload []byte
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
	if conf.Speed <= 0 {
		return fmt.Errorf("REPLAY_SPEED must be positive, got %g", conf.Speed)
	}

	records, err := load(conf.File, conf.IMSI)
	if err != nil {
		return err
	}
	if len(records) == 0 {
		return fmt.Errorf("no telemetry in %s", conf.File)
	}
	// 記録期間が 0 (1 件だけ、または全件が同じ受信時刻) だと、1 周の間に待つ時間がなく、繰り返すと待たずに送り続ける
	if conf.Loop && records[len(records)-1].time == records[0].time {
		return fmt.Errorf("REPLAY_LOOP needs records spanning a positive duration, but all records in %s have the same time", conf.File)
	}

	pub, err := mqtt.NewPublisher(ctx, conf.MQTTURL, conf.ClientID)
	if err != nil {
		return err
	}
	defer pub.Close()

	log.Printf("replaying %d record(s) from %s to %s on %s/<IMSI> (x%g)", len(records), conf.File, conf.MQTTURL, conf.TopicPrefix, conf.Speed)

	for {
		if err := replay(ctx, pub, conf.TopicPrefix, records, conf.Speed); err != nil {
			return err
		}
		if !conf.Loop || ctx.Err() != nil {
			return nil
		}
		log.Println("reached the end; replaying from the beginning")
	}
}

// replay は records を記録時の間隔で publish する。ctx が取り消されたら nil を返す。
func replay(ctx context.Context, pub *mqtt.Publisher, topicPrefix string, records []record, speed float64) error {
	begin := time.Now()
	for _, r := range records {
		// 1 件ずつ待つと publish にかかった時間の分だけ遅れていくので、開始時刻からの経過時間で待つ
		offset := time.Duration(float64(r.time-records[0].time) / speed * float64(time.Millisecond))
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Until(begin.Add(offset))):
		}

		topic := topicPrefix + "/" + r.imsi
		var msg telemetryv1.Telemetry
		if err := proto.Unmarshal(r.payload, &msg); err != nil {
			// websocket-server と同じく、デコードできないものも流してサーバ側の扱いを確かめられるようにする
			log.Printf("payload is not telemetry.v1.Telemetry: time=%d: %v", r.time, err)
		}
		if err := pub.Publish(ctx, topic, r.payload); err != nil {
			log.Printf("publish failed: time=%d seq=%d: %v", r.time, msg.GetSequence(), err)
			continue
		}
		log.Printf("published %s (%d bytes) %v", topic, len(r.payload), &msg)
	}
	return nil
}

// load は soracom-cli が出力したデータエントリを読み、受信時刻の古い順に並べて返す。
// imsi が空でなければ、すべてのレコードをその IMSI のものとして扱う。
func load(path, imsi string) ([]record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	entries, err := decodeEntries(f)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	records := make([]record, 0, len(entries))
	for _, e := range entries {
		payload, err := decodeContent(e.Content)
		if err != nil {
			log.Printf("skip entry: time=%d contentType=%q: %v", e.Time, e.ContentType, err)
			continue
		}
		id := imsi
		if id == "" {
			if e.ResourceType != "Subscriber" || e.ResourceID == "" {
				log.Printf("skip entry: time=%d resourceType=%q: no IMSI; set IMSI to replay it", e.Time, e.ResourceType)
				continue
			}
			id = e.ResourceID
		}
		records = append(records, record{time: e.Time, imsi: id, payload: payload})
	}
	// --sort desc (soracom-cli の既定) で取得したファイルでも古い順に流す
	slices.SortStableFunc(records, func(a, b record) int { return cmp.Compare(a.time, b.time) })
	return records, nil
}

// decodeEntries は JSON の配列と JSON Lines (--jsonl) のどちらも読む。
func decodeEntries(r io.Reader) ([]entry, error) {
	dec := json.NewDecoder(r)
	var entries []entry
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); errors.Is(err, io.EOF) {
			return entries, nil
		} else if err != nil {
			return nil, err
		}
		if strings.HasPrefix(strings.TrimSpace(string(raw)), "[") {
			var page []entry
			if err := json.Unmarshal(raw, &page); err != nil {
				return nil, err
			}
			entries = append(entries, page...)
			continue
		}
		var e entry
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
}

// decodeContent は Base64 にされたペイロードを元のバイト列に戻す。
// content が {"payload":"<Base64>"} の JSON の場合と、Base64 の文字列そのものの場合がある。
func decodeContent(content string) ([]byte, error) {
	s := strings.TrimSpace(content)
	if strings.HasPrefix(s, "{") {
		var wrapped struct {
			Payload *string `json:"payload"`
		}
		if err := json.Unmarshal([]byte(s), &wrapped); err != nil {
			return nil, fmt.Errorf("parse content: %w", err)
		}
		if wrapped.Payload == nil {
			return nil, errors.New(`content has no "payload"`)
		}
		s = *wrapped.Payload
	}
	return base64.StdEncoding.DecodeString(s)
}
