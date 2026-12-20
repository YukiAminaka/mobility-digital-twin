package mqtt

import (
	"testing"
	"time"

	telemetryv1 "github.com/YukiAminaka/mobility-digital-twin/gen/telemetry/v1"
)

func TestToRiderState_FixOk(t *testing.T) {
	received := time.UnixMilli(1720000000000)
	tests := []struct {
		name      string
		telemetry *telemetryv1.Telemetry
		wantOK    bool
		wantFixOk bool
	}{
		{
			name:      "測位中",
			telemetry: &telemetryv1.Telemetry{LatE7: 356000000, LonE7: 1397000000, FixOk: true},
			wantOK:    true,
			wantFixOk: true,
		},
		{
			name:      "測位を失った後は最後の位置を fix_ok = false で配信する",
			telemetry: &telemetryv1.Telemetry{LatE7: 356000000, LonE7: 1397000000, FixOk: false},
			wantOK:    true,
			wantFixOk: false,
		},
		{
			name:      "一度も測位できていなければ配信しない",
			telemetry: &telemetryv1.Telemetry{FixOk: false},
			wantOK:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state, ok := toRiderState("bicycle/telemetry/440100000000001", tt.telemetry, received)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if state.FixOk != tt.wantFixOk {
				t.Errorf("FixOk = %v, want %v", state.FixOk, tt.wantFixOk)
			}
			if state.Latitude != 35.6 || state.Longitude != 139.7 {
				t.Errorf("position = (%v, %v), want (35.6, 139.7)", state.Latitude, state.Longitude)
			}
		})
	}
}
