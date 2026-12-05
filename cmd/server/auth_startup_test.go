package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/config"
)

// TestNewAuthConfig checks that newAuthConfig carries every AUTH_* setting into
// the auth service config, and that AUTH_ALLOW_REGISTRATION=false becomes
// RegistrationDisabled=true (the double negative is easy to flip by mistake).
func TestNewAuthConfig(t *testing.T) {
	tests := []struct {
		name                     string
		allowRegistration        bool
		wantRegistrationDisabled bool
	}{
		{name: "sign-up allowed", allowRegistration: true, wantRegistrationDisabled: false},
		{name: "sign-up off", allowRegistration: false, wantRegistrationDisabled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				AuthEnabled:           true,
				JWTSecret:             "s",
				JWTIssuer:             "i",
				JWTAccessTokenTTL:     time.Minute,
				JWTRefreshTokenTTL:    time.Hour,
				SessionDurationHours:  12,
				PasswordMinLength:     10,
				DeviceAuthEnabled:     true,
				AuthAllowRegistration: tt.allowRegistration,
			}
			db := &gorm.DB{}

			got := newAuthConfig(cfg, db)

			assert.Equal(t, tt.wantRegistrationDisabled, got.RegistrationDisabled, "RegistrationDisabled")
			assert.Same(t, db, got.DB, "DB")
			assert.Equal(t, "s", got.JWTSecret, "JWTSecret")
			assert.Equal(t, "i", got.JWTIssuer, "JWTIssuer")
			assert.Equal(t, time.Minute, got.JWTAccessTokenTTL, "JWTAccessTokenTTL")
			assert.Equal(t, time.Hour, got.JWTRefreshTokenTTL, "JWTRefreshTokenTTL")
			assert.Equal(t, 12, got.SessionDurationHours, "SessionDurationHours")
			assert.Equal(t, 10, got.PasswordMinLength, "PasswordMinLength")
			assert.True(t, got.Enabled, "Enabled")
			assert.True(t, got.DeviceAuthEnabled, "DeviceAuthEnabled")
			assert.Equal(t, 1000, got.CacheMaxSize, "CacheMaxSize")
			assert.Equal(t, 5*time.Minute, got.CacheTTL, "CacheTTL")
		})
	}
}

// TestNewAuthConfig_EnabledFollowsAuthEnabled checks that Enabled is copied
// from AUTH_ENABLED rather than fixed to true.
func TestNewAuthConfig_EnabledFollowsAuthEnabled(t *testing.T) {
	got := newAuthConfig(&config.Config{AuthEnabled: false, AuthAllowRegistration: true}, &gorm.DB{})
	assert.False(t, got.Enabled)
	assert.False(t, got.RegistrationDisabled)
}
