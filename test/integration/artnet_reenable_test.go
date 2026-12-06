package integration

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// This integration test pins the setArtNetEnabled off/on path over HTTP, through
// the auth gate, on a real SQLite database. The DMX service holds the loopback
// address 127.0.0.1 and has no address saved in Settings. After off and on, the
// service must still hold 127.0.0.1 and nothing may be saved for the address.
// It uses only 127.0.0.1 and the service is never initialized, so nothing is sent.
func TestSetArtNetEnabled_OffOnKeepsHeldAddress_Integration(t *testing.T) {
	s := startAuthGateServer(t)
	// Re-enabling opens a UDP socket; Stop() would not close it on a service that never ran.
	t.Cleanup(s.dmx.DisableArtNet)
	login, err := s.auth.Login(context.Background(), authGateAdminEmail, authGateAdminPassword, nil, nil)
	require.NoError(t, err)

	off := postSettingsMutation(t, s, login.AccessToken, `mutation { setArtNetEnabled(enabled: false) { enabled broadcastAddress } }`)
	assert.JSONEq(t, `{"data":{"setArtNetEnabled":{"enabled":false,"broadcastAddress":"127.0.0.1"}}}`, off)

	on := postSettingsMutation(t, s, login.AccessToken, `mutation { setArtNetEnabled(enabled: true) { enabled broadcastAddress } }`)
	assert.JSONEq(t, `{"data":{"setArtNetEnabled":{"enabled":true,"broadcastAddress":"127.0.0.1"}}}`, on)
	assert.Equal(t, "127.0.0.1", s.dmx.GetBroadcastAddress())

	var addr models.Setting
	err = s.db.First(&addr, "key = ?", "artnet_broadcast_address").Error
	assert.True(t, errors.Is(err, gorm.ErrRecordNotFound),
		"artnet_broadcast_address must not be saved: err = %v, value = %q", err, addr.Value)
}
