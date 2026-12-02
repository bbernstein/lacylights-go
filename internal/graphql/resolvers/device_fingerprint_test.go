package resolvers

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/middleware"
)

// TestDeviceFingerprint_Visibility checks who sees the real Device.fingerprint
// when auth is on: system admins and the device itself. Everyone else gets the
// mask, and nobody gets an error (the field is non-null in the schema).
func TestDeviceFingerprint_Visibility(t *testing.T) {
	resolver, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()

	// createDeviceContext identifies the caller as this same device ID.
	device := &models.Device{ID: "test-device-id", Fingerprint: "real-fp"}
	otherDevice := &models.Device{ID: "other-device", Fingerprint: "other-fp"}

	// A signed-in USER whose request also carries an approved ADMIN device.
	// The role comes from the user, so it stays USER.
	userWithAdminDevice := context.WithValue(
		createUserContext("u", "u@test.com"),
		middleware.ContextKeyDevice,
		&models.Device{
			ID:          "test-device-id",
			Status:      models.DeviceStatusApproved,
			Permissions: models.DevicePermissionsAdmin,
		},
	)

	tests := []struct {
		name   string
		ctx    context.Context
		device *models.Device
		want   string
	}{
		{"anonymous", context.Background(), device, "********"},
		{"user", createUserContext("u", "u@test.com"), device, "********"},
		{"group member", createMemberContext("u", "u@test.com", "g"), device, "********"},
		{"group admin", createGroupAdminContext("u", "u@test.com", "g"), device, "********"},
		{"system admin", createAdminContext(), device, "real-fp"},
		{"operator device, itself", createDeviceContext(models.DevicePermissionsOperator), device, "real-fp"},
		{"read-only device, itself", createDeviceContext(models.DevicePermissionsReadOnly), device, "real-fp"},
		{"operator device, other device", createDeviceContext(models.DevicePermissionsOperator), otherDevice, "********"},
		{"admin device, other device", createDeviceContext(models.DevicePermissionsAdmin), otherDevice, "other-fp"},
		{"user plus admin device, other device", userWithAdminDevice, otherDevice, "********"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolver.Device().Fingerprint(tt.ctx, tt.device)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestDeviceFingerprint_AuthOff checks that the real value is returned when auth
// is off, both with no auth service and with a disabled one (as in production).
func TestDeviceFingerprint_AuthOff(t *testing.T) {
	device := &models.Device{ID: "test-device-id", Fingerprint: "real-fp"}

	t.Run("no auth service", func(t *testing.T) {
		resolver, cleanup := setupGroupAdminTestResolver(t, false)
		defer cleanup()
		require.Nil(t, resolver.AuthService)

		got, err := resolver.Device().Fingerprint(context.Background(), device)
		require.NoError(t, err)
		assert.Equal(t, "real-fp", got)
	})

	t.Run("auth service disabled", func(t *testing.T) {
		resolver, cleanup := setupGroupAdminTestResolver(t, false)
		defer cleanup()

		authService, err := auth.NewService(auth.Config{
			DB:                   resolver.db,
			JWTSecret:            "test-secret-key-at-least-32-bytes",
			JWTIssuer:            "test",
			JWTAccessTokenTTL:    15 * time.Minute,
			JWTRefreshTokenTTL:   7 * 24 * time.Hour,
			SessionDurationHours: 168,
			CacheMaxSize:         1000,
			CacheTTL:             5 * time.Minute,
			PasswordMinLength:    8,
			Enabled:              false,
			DeviceAuthEnabled:    true,
		})
		require.NoError(t, err)
		resolver.SetAuthService(authService)

		got, err := resolver.Device().Fingerprint(context.Background(), device)
		require.NoError(t, err)
		assert.Equal(t, "real-fp", got)
	})
}
