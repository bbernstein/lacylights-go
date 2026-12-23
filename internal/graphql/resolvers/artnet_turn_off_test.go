package resolvers

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/bbernstein/lacylights-go/internal/services/dmx"
	"github.com/bbernstein/lacylights-go/internal/services/modulator"
)

// channelOneValues reads packets until nothing arrives for the wait time and
// returns the channel 1 value of every packet for the first universe.
func channelOneValues(conn *net.UDPConn, wait time.Duration) []byte {
	buf := make([]byte, 2048)
	var values []byte
	for {
		_ = conn.SetReadDeadline(time.Now().Add(wait))
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return values
		}
		if n > 18 && buf[14] == 0 { // byte 14: 0-based universe, 18: channel 1
			values = append(values, buf[18])
		}
	}
}

// Turning Art-Net off must send the blackout or the fade before output stops:
// many Art-Net nodes hold the last frame they received (go#166).
func TestSetArtNetEnabled_Off_LeavesTheLightsDark(t *testing.T) {
	tests := []struct {
		name     string
		args     string
		wantFade bool
	}{
		{"no fade time", "enabled: false", false},
		{"zero fade time", "enabled: false, fadeTime: 0", false},
		{"with a fade", "enabled: false, fadeTime: 0.5", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, resolver, cleanup := testSetup(t)
			defer cleanup()

			listener, port := listenLoopback(t)
			service := dmx.NewService(dmx.Config{
				Enabled: true, BroadcastAddr: "127.0.0.1", Port: port,
				RefreshRateHz: 100, IdleRateHz: 1, HighRateDuration: time.Second,
			})
			if err := service.Initialize(); err != nil {
				t.Fatalf("Initialize() error: %v", err)
			}
			t.Cleanup(service.Stop)
			engine := modulator.NewEngine(service, 60)
			if err := engine.Start(); err != nil {
				t.Fatalf("engine Start() error: %v", err)
			}
			t.Cleanup(func() { _ = engine.Stop() })
			resolver.DMXService = service
			resolver.FadeEngine = engine

			service.SetChannelValue(1, 1, 255)
			time.Sleep(50 * time.Millisecond) // the look is on stage

			var resp struct {
				SetArtNetEnabled struct {
					Enabled bool `json:"enabled"`
				} `json:"setArtNetEnabled"`
			}
			if err := c.Post(fmt.Sprintf(`mutation { setArtNetEnabled(%s) { enabled } }`, tt.args), &resp); err != nil {
				t.Fatalf("setArtNetEnabled error: %v", err)
			}
			if resp.SetArtNetEnabled.Enabled {
				t.Error("enabled = true, want false as soon as output is turned off")
			}

			values := channelOneValues(listener, 400*time.Millisecond)
			if len(values) == 0 || values[len(values)-1] != 0 {
				t.Fatalf("channel 1 values = %v, want the last frame to be 0", values)
			}
			between := 0
			for _, v := range values {
				if v > 0 && v < 255 {
					between++
				}
			}
			if tt.wantFade && between < 3 {
				t.Errorf("channel 1 values = %v, want several fade frames between 255 and 0", values)
			}
		})
	}
}
