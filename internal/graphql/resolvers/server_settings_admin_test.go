package resolvers

// When sign-in is on (AUTH_ENABLED), the host-wide settings are admin-only:
// the fade update rate, turning Art-Net on or off, and Wi-Fi and AP mode.
// Only an ADMIN user or an approved ADMIN device may change them. Live output
// on the shared lighting rig (channel values, blackout, grand master) stays
// open to signed-in callers, so operators and MCP can still run the show.
//
// These tests never turn Art-Net on: the Art-Net tests use a hard-off DMX
// service that would only send to a local loopback listener, and they check
// that no packets arrive.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// authCaller is one identity that calls a mutation, with the error it should get.
type authCaller struct {
	name    string
	ctx     context.Context
	wantErr error
}

// nonAdminCallers returns every identity that must be refused an admin-only
// mutation when sign-in is on.
func nonAdminCallers() []authCaller {
	return []authCaller{
		{"anonymous", context.Background(), ErrNotAuthenticated},
		{"member", createMemberContext("user-1", "user@test.com", "group-1"), ErrNotAuthorized},
		{"operator device", createDeviceContext(models.DevicePermissionsOperator), ErrNotAuthorized},
		{"read-only device", createDeviceContext(models.DevicePermissionsReadOnly), ErrNotAuthorized},
	}
}

// adminCallers returns the identities allowed to call an admin-only mutation.
func adminCallers() []authCaller {
	return []authCaller{
		{"admin user", createAdminContext(), nil},
		{"admin device", createDeviceContext(models.DevicePermissionsAdmin), nil},
	}
}

func TestUpdateFadeUpdateRate_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation()
	ctx := context.Background()

	for _, c := range nonAdminCallers() {
		t.Run(c.name, func(t *testing.T) {
			ok, err := m.UpdateFadeUpdateRate(c.ctx, 120)
			assert.False(t, ok)
			assert.True(t, errors.Is(err, c.wantErr), "err = %v, want %v", err, c.wantErr)
		})
	}

	t.Run("invalid input", func(t *testing.T) {
		// The admin check runs before the 1-240 range check.
		ok, err := m.UpdateFadeUpdateRate(createMemberContext("user-1", "user@test.com", "group-1"), 0)
		assert.False(t, ok)
		assert.True(t, errors.Is(err, ErrNotAuthorized), "err = %v, want %v", err, ErrNotAuthorized)
	})

	// Nothing changed after the refusals.
	assert.Equal(t, 60, r.FadeEngine.GetUpdateRateHz())
	setting, err := r.SettingRepo.FindByKey(ctx, "fade_update_rate_hz")
	require.NoError(t, err)
	assert.Nil(t, setting, "fade_update_rate_hz was written by a refused caller")

	t.Run("admin user", func(t *testing.T) {
		ok, err := m.UpdateFadeUpdateRate(createAdminContext(), 120)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, 120, r.FadeEngine.GetUpdateRateHz())
		setting, err := r.SettingRepo.FindByKey(ctx, "fade_update_rate_hz")
		require.NoError(t, err)
		require.NotNil(t, setting)
		assert.Equal(t, "120", setting.Value)
	})

	t.Run("admin device", func(t *testing.T) {
		ok, err := m.UpdateFadeUpdateRate(createDeviceContext(models.DevicePermissionsAdmin), 90)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, 90, r.FadeEngine.GetUpdateRateHz())
	})
}

func TestSetArtNetEnabled_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation()
	ctx := context.Background()

	conn, port := listenLoopback(t)
	useHardOffDMX(t, r, port)
	_, err := r.SettingRepo.Upsert(ctx, "artnet_broadcast_address", "127.0.0.1")
	require.NoError(t, err)

	for _, c := range nonAdminCallers() {
		t.Run(c.name, func(t *testing.T) {
			for _, enabled := range []bool{true, false} {
				res, err := m.SetArtNetEnabled(c.ctx, enabled, nil)
				assert.Nil(t, res, "enabled=%v", enabled)
				assert.True(t, errors.Is(err, c.wantErr), "enabled=%v: err = %v, want %v", enabled, err, c.wantErr)
			}
		})
	}

	t.Run("invalid input", func(t *testing.T) {
		// The admin check runs before the fadeTime range check.
		fadeTime := -1.0
		res, err := m.SetArtNetEnabled(createMemberContext("user-1", "user@test.com", "group-1"), false, &fadeTime)
		assert.Nil(t, res)
		assert.True(t, errors.Is(err, ErrNotAuthorized), "err = %v, want %v", err, ErrNotAuthorized)
	})

	// Nothing changed after the refusals.
	setting, err := r.SettingRepo.FindByKey(ctx, "artnet_enabled")
	require.NoError(t, err)
	assert.Nil(t, setting, "artnet_enabled was written by a refused caller")
	assert.Equal(t, 0, countUDPPackets(conn, 200*time.Millisecond))

	// Admins may turn Art-Net off. (Never turn it on in tests.)
	for _, c := range adminCallers() {
		t.Run(c.name, func(t *testing.T) {
			res, err := m.SetArtNetEnabled(c.ctx, false, nil)
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.False(t, res.Enabled)
			setting, err := r.SettingRepo.FindByKey(ctx, "artnet_enabled")
			require.NoError(t, err)
			require.NotNil(t, setting)
			assert.Equal(t, "false", setting.Value)
		})
	}

	assert.Equal(t, 0, countUDPPackets(conn, 200*time.Millisecond))
}

func TestServerSettingsMutations_AuthDisabledAllowsAnonymous(t *testing.T) {
	_, r, cleanup := testSetup(t)
	defer cleanup()
	m := r.Mutation()
	ctx := context.Background()

	conn, port := listenLoopback(t)
	useHardOffDMX(t, r, port)
	_, err := r.SettingRepo.Upsert(ctx, "artnet_broadcast_address", "127.0.0.1")
	require.NoError(t, err)

	ok, err := m.UpdateFadeUpdateRate(ctx, 30)
	require.NoError(t, err)
	assert.True(t, ok)

	_, err = m.SetArtNetEnabled(ctx, false, nil)
	require.NoError(t, err)

	assert.Equal(t, 0, countUDPPackets(conn, 200*time.Millisecond))
}

// There is one shared lighting rig, and live output stays open to every
// signed-in identity on purpose. READ_ONLY devices are handled by a later
// change, so this test does not include them.
func TestSharedRigMutations_StayOpenToSignedInCallers(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation()

	conn, port := listenLoopback(t)
	useHardOffDMX(t, r, port)

	callers := []authCaller{
		{"member", createMemberContext("user-1", "user@test.com", "group-1"), nil},
		{"operator device", createDeviceContext(models.DevicePermissionsOperator), nil},
	}
	for _, c := range callers {
		t.Run(c.name, func(t *testing.T) {
			ok, err := m.SetChannelValue(c.ctx, 1, 1, 0)
			require.NoError(t, err, "setChannelValue")
			assert.True(t, ok, "setChannelValue")

			ok, err = m.SetGrandMaster(c.ctx, 1.0)
			require.NoError(t, err, "setGrandMaster")
			assert.True(t, ok, "setGrandMaster")

			ok, err = m.FadeToBlack(c.ctx, 0)
			require.NoError(t, err, "fadeToBlack")
			assert.True(t, ok, "fadeToBlack")
		})
	}

	assert.Equal(t, 0, countUDPPackets(conn, 200*time.Millisecond))
}
