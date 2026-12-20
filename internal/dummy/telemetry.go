package dummy

import (
	"math"
	"time"

	telemetryv1 "github.com/YukiAminaka/mobility-digital-twin/gen/telemetry/v1"
)

// Device は経路を一定速度で周回し、車載デバイスが送る telemetry.v1.Telemetry を作る。
type Device struct {
	route *Route
	start float64 // 経路上の出発位置 (m)
	speed float64 // m/s
	begin time.Time
	seq   uint32
}

// NewDevice は begin の時点で経路上の start (m) の位置にいるデバイスを作る。
func NewDevice(route *Route, start, speedMPS float64, begin time.Time) *Device {
	return &Device{route: route, start: start, speed: speedMPS, begin: begin}
}

// Next は now の時点の位置から 1 レコードを作り、通し番号を進める。
// 位置は begin からの経過時間で決めるので、送信が遅れても経路上の位置はずれない。
func (d *Device) Next(now time.Time) *telemetryv1.Telemetry {
	d.seq++
	p, heading := d.route.at(d.start + d.speed*now.Sub(d.begin).Seconds())
	return &telemetryv1.Telemetry{
		Sequence:    d.seq,
		TimestampMs: uint64(now.UnixMilli()),
		LatE7:       int32(math.Round(p.lat * 1e7)),
		LonE7:       int32(math.Round(p.lon * 1e7)),
		Siv:         12,
		Roll:        -1.456,
		Pitch:       250.001,
		Heading:     float32(heading),
		Speed:       float32(d.speed),
		FixOk:       true,
	}
}
