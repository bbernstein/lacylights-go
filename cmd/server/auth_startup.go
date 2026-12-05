package main

import (
	"time"

	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/config"
)

// newAuthConfig maps the AUTH_* settings onto the auth service config.
// AUTH_ALLOW_REGISTRATION=false turns off self sign-up (RegistrationDisabled).
func newAuthConfig(cfg *config.Config, db *gorm.DB) auth.Config {
	return auth.Config{
		DB:                   db,
		JWTSecret:            cfg.JWTSecret,
		JWTIssuer:            cfg.JWTIssuer,
		JWTAccessTokenTTL:    cfg.JWTAccessTokenTTL,
		JWTRefreshTokenTTL:   cfg.JWTRefreshTokenTTL,
		SessionDurationHours: cfg.SessionDurationHours,
		CacheMaxSize:         1000, // Default session cache size
		CacheTTL:             5 * time.Minute,
		PasswordMinLength:    cfg.PasswordMinLength,
		Enabled:              cfg.AuthEnabled,
		DeviceAuthEnabled:    cfg.DeviceAuthEnabled,
		RegistrationDisabled: !cfg.AuthAllowRegistration,
	}
}
