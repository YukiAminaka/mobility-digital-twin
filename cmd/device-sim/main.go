// device-sim は自転車の車載デバイスのふりをして、走行データを MQTT ブローカへ publish する。
// ローカル開発で Mosquitto に送り、websocket-server に IoT Core と同じ経路でデータを受け取らせるために使う。
//
// SORACOM Funnel の AWS IoT アダプタで、コンテンツタイプを「バイナリ」にして
// 「ペイロードのみ転送する」と「Send Payload as Binary」を ON にしたときと同じ形で送る。
// ペイロードは telemetry.v1.Telemetry を protobuf でシリアライズしたバイト列そのもので、
// デバイスの識別子は転送先 URL に #{imsi} を埋め込んだときと同じくトピックの末尾の IMSI で表す。
package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"os/signal"
	"syscall"
	"time"

	telemetryv1 "github.com/YukiAminaka/mobility-digital-twin/gen/telemetry/v1"
	"github.com/YukiAminaka/mobility-digital-twin/internal/dummy"
	"github.com/YukiAminaka/mobility-digital-twin/internal/mqtt"
	"github.com/caarlos0/env/v11"
	"google.golang.org/protobuf/proto"
)

type Config struct {
	MQTTURL     string        `env:"MQTT_URL" envDefault:"mqtt://localhost:1883"`
	ClientID    string        `env:"MQTT_CLIENT_ID" envDefault:"device-sim"`
	TopicPrefix string        `env:"MQTT_TOPIC_PREFIX" envDefault:"bicycle/telemetry"`
	DeviceCount int           `env:"DEVICE_COUNT" envDefault:"1"`
	Interval    time.Duration `env:"SEND_INTERVAL" envDefault:"1s"`
	SpeedMPS    float64       `env:"SPEED_METERS_PER_SECOND" envDefault:"4.2"`
	BaseIMSI    uint64        `env:"BASE_IMSI" envDefault:"440100000000001"`
}

type device struct {
	imsi  string
	start float64 // 経路上の出発位置 (m)
	seq   uint32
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
	if conf.DeviceCount < 1 {
		return fmt.Errorf("DEVICE_COUNT must be at least 1, got %d", conf.DeviceCount)
	}
	if conf.Interval <= 0 {
		return fmt.Errorf("SEND_INTERVAL must be positive, got %s", conf.Interval)
	}

	route, err := dummy.SampleRoute()
	if err != nil {
		return err
	}

	// 複数台のときは経路上に等間隔に並べる
	devices := make([]*device, conf.DeviceCount)
	for i := range devices {
		devices[i] = &device{
			imsi:  fmt.Sprintf("%015d", conf.BaseIMSI+uint64(i)),
			start: route.Length() * float64(i) / float64(conf.DeviceCount),
		}
	}

	pub, err := mqtt.NewPublisher(ctx, conf.MQTTURL, conf.ClientID)
	if err != nil {
		return err
	}
	defer pub.Close()

	log.Printf("publishing %d device(s) to %s every %s", conf.DeviceCount, conf.MQTTURL, conf.Interval)

	ticker := time.NewTicker(conf.Interval)
	defer ticker.Stop()
	begin := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			elapsed := now.Sub(begin).Seconds()
			for _, d := range devices {
				msg := telemetry(&conf, route, d, now, elapsed)
				body, err := proto.Marshal(msg)
				if err != nil {
					return err
				}
				// Funnel の転送先 URL に #{imsi} を埋め込んだときと同じく、トピックの末尾を IMSI にする
				topic := conf.TopicPrefix + "/" + d.imsi
				if err := pub.Publish(ctx, topic, body); err != nil {
					log.Printf("publish failed: imsi=%s seq=%d: %v", d.imsi, d.seq, err)
					continue
				}
				log.Printf("published %s (%d bytes) %v", topic, len(body), msg)
			}
		}
	}
}

// telemetry は d の現在位置からデバイスが送る 1 レコードを作る。
func telemetry(conf *Config, route *dummy.Route, d *device, now time.Time, elapsed float64) *telemetryv1.Telemetry {
	d.seq++
	p, heading := route.At(d.start + conf.SpeedMPS*elapsed)
	return &telemetryv1.Telemetry{
		Sequence:    d.seq,
		TimestampMs: uint64(now.UnixMilli()),
		LatE7:       int32(math.Round(p.Lat * 1e7)),
		LonE7:       int32(math.Round(p.Lon * 1e7)),
		Siv:         12,
		Roll:        -1.456,
		Pitch:       250.001,
		Heading:     float32(heading),
		Speed:       float32(conf.SpeedMPS),
	}
}
