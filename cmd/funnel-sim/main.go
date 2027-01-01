// funnel-sim は SORACOM Funnel が AWS IoT Core へ転送するメッセージのふりをして、走行データを MQTT ブローカへ publish する。
// デバイスと SORACOM を通さずにローカルの Mosquitto へ送り、websocket-server に IoT Core と同じ形でデータを受け取らせるために使う。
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
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/YukiAminaka/mobility-digital-twin/internal/dummy"
	"github.com/YukiAminaka/mobility-digital-twin/internal/mqtt"
	"github.com/caarlos0/env/v11"
	"google.golang.org/protobuf/proto"
)

type Config struct {
	MQTTURL     string        `env:"MQTT_URL" envDefault:"mqtt://localhost:1883"`
	ClientID    string        `env:"MQTT_CLIENT_ID" envDefault:"funnel-sim"`
	TopicPrefix string        `env:"MQTT_TOPIC_PREFIX" envDefault:"bicycle/telemetry"`
	DeviceCount int           `env:"DEVICE_COUNT" envDefault:"1"`
	Interval    time.Duration `env:"SEND_INTERVAL" envDefault:"1s"`
	SpeedMPS    float64       `env:"SPEED_METERS_PER_SECOND" envDefault:"4.2"`
	BaseIMSI    uint64        `env:"BASE_IMSI" envDefault:"440100000000001"`
	GPXFile     string        `env:"GPX_FILE" envDefault:"dendai.gpx"`
}

type device struct {
	imsi string
	sim  *dummy.Device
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

	route, err := dummy.LoadGPX(conf.GPXFile)
	if err != nil {
		return err
	}

	pub, err := mqtt.NewPublisher(ctx, conf.MQTTURL, conf.ClientID)
	if err != nil {
		return err
	}
	defer pub.Close()

	log.Printf("publishing %d device(s) to %s every %s", conf.DeviceCount, conf.MQTTURL, conf.Interval)

	// 複数台のときは経路上に等間隔に並べる
	begin := time.Now()
	devices := make([]*device, conf.DeviceCount)
	for i := range devices {
		start := route.Length() * float64(i) / float64(conf.DeviceCount)
		devices[i] = &device{
			imsi: fmt.Sprintf("%015d", conf.BaseIMSI+uint64(i)),
			sim:  dummy.NewDevice(route, start, conf.SpeedMPS, begin),
		}
	}

	ticker := time.NewTicker(conf.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			for _, d := range devices {
				msg := d.sim.Next(now)
				body, err := proto.Marshal(msg)
				if err != nil {
					return err
				}
				// Funnel の転送先 URL に #{imsi} を埋め込んだときと同じく、トピックの末尾を IMSI にする
				topic := conf.TopicPrefix + "/" + d.imsi
				if err := pub.Publish(ctx, topic, body); err != nil {
					log.Printf("publish failed: imsi=%s seq=%d: %v", d.imsi, msg.Sequence, err)
					continue
				}
				log.Printf("published %s (%d bytes) %v", topic, len(body), msg)
			}
		}
	}
}
