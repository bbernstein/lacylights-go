package integration

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/services/dmx"
	"github.com/bbernstein/lacylights-go/internal/services/modulator"
)

// These integration tests turn Art-Net off over HTTP, through the auth gate, on
// a real SQLite database, with the DMX service and the fade engine running. All
// frames go to a listener on 127.0.0.1.

// startLiveArtNetServer starts the server with channel 1 at full on the wire.
// It returns the server, an admin token and the listener.
func startLiveArtNetServer(t *testing.T) (*authGateServer, string, *net.UDPConn) {
	t.Helper()
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	cfg := dmx.DefaultConfig()
	cfg.BroadcastAddr = "127.0.0.1"
	cfg.Port = listener.LocalAddr().(*net.UDPAddr).Port
	service := dmx.NewService(cfg)
	require.NoError(t, service.Initialize())
	engine := modulator.NewEngine(service, 60)
	require.NoError(t, engine.Start())

	s := startAuthGateServerOn(t, nil, service, engine)
	t.Cleanup(func() { _ = engine.Stop() })
	login, err := s.auth.Login(context.Background(), authGateAdminEmail, authGateAdminPassword, nil, nil)
	require.NoError(t, err)

	service.SetChannelValue(1, 1, 255)
	require.Equal(t, byte(255), lastChannelOne(t, listener, func(v byte) bool { return v == 255 }))
	return s, login.AccessToken, listener
}

// lastChannelOne reads frames for the first universe and returns the last
// channel 1 value. It stops at the first value that done accepts, or, when done
// is nil, once nothing has arrived for 1.5 s (longer than the idle keep-alive,
// so output has really stopped).
func lastChannelOne(t *testing.T, conn *net.UDPConn, done func(byte) bool) byte {
	t.Helper()
	buf := make([]byte, 2048)
	last, got := byte(0), false
	for {
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(1500*time.Millisecond)))
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			require.True(t, got, "no frames arrived")
			return last
		}
		if n > 18 && buf[14] == 0 { // byte 14: 0-based universe, 18: channel 1
			last, got = buf[18], true
			if done != nil && done(last) {
				return last
			}
		}
	}
}

func TestSetArtNetEnabled_OffLeavesTheLightsDark_Integration(t *testing.T) {
	for name, args := range map[string]string{
		"without a fade": `enabled: false`,
		"with a fade":    `enabled: false, fadeTime: 0.3`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, token, listener := startLiveArtNetServer(t)

			off := postSettingsMutation(t, s, token, `mutation { setArtNetEnabled(`+args+`) { enabled } }`)
			assert.JSONEq(t, `{"data":{"setArtNetEnabled":{"enabled":false}}}`, off)

			assert.Equal(t, byte(0), lastChannelOne(t, listener, nil), "last frame before output stopped")
		})
	}
}

func TestSetArtNetEnabled_OnDuringTheOffFadeStaysOn_Integration(t *testing.T) {
	t.Parallel()
	s, token, listener := startLiveArtNetServer(t)

	postSettingsMutation(t, s, token, `mutation { setArtNetEnabled(enabled: false, fadeTime: 0.3) { enabled } }`)
	on := postSettingsMutation(t, s, token, `mutation { setArtNetEnabled(enabled: true) { enabled } }`)
	assert.JSONEq(t, `{"data":{"setArtNetEnabled":{"enabled":true}}}`, on)

	time.Sleep(600 * time.Millisecond) // the cancelled turn-off would have closed output by now
	assert.True(t, s.dmx.IsEnabled())
	s.dmx.SetChannelValue(1, 1, 77)
	assert.Equal(t, byte(77), lastChannelOne(t, listener, func(v byte) bool { return v == 77 }))
}
