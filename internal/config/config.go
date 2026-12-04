// Package config provides configuration management for the LacyLights server.
package config

import (
	"log"
	"math"
	"os"
	"strconv"
	"time"
)

// Config holds all configuration values for the server.
type Config struct {
	// Server configuration
	Port string
	Env  string

	// Database configuration
	DatabaseURL string

	// DMX configuration
	DMXUniverseCount    int
	DMXRefreshRate      int           // Hz (active)
	DMXIdleRate         int           // Hz (idle)
	DMXHighRateDuration time.Duration // Duration to stay in high rate after changes

	// Fade engine configuration
	FadeUpdateRateHz int // Hz (default 60, for smooth 60fps fades)

	// Art-Net configuration
	ArtNetEnabled   bool
	ArtNetPort      int
	ArtNetBroadcast string

	// Timing monitoring
	DMXDriftThreshold int // Only warn for drifts > threshold (ms)
	DMXDriftThrottle  int // Throttle warnings (ms)

	// Non-interactive mode (for Docker/CI)
	NonInteractive bool

	// CORS configuration
	CORSOrigin   string
	CORSAllowAll bool // Allow all origins (for E2E testing only, not production)

	// OFL (Open Fixture Library) import configuration
	OFLImportEnabled bool   // Enable automatic OFL import on startup
	OFLCachePath     string // Path to cache downloaded OFL data

	// Authentication configuration
	AuthEnabled           bool          // Enable authentication (default: false for easy onboarding)
	JWTSecret             string        // Secret key for signing JWTs (auto-generated if empty)
	JWTIssuer             string        // JWT issuer claim
	JWTAccessTokenTTL     time.Duration // Access token lifetime (default: 15m)
	JWTRefreshTokenTTL    time.Duration // Refresh token lifetime (default: 7d)
	SessionDurationHours  int           // Session duration in hours (default: 24)
	PasswordMinLength     int           // Minimum password length (default: 8)
	DeviceAuthEnabled     bool          // Enable device-based authentication
	AuthAllowRegistration bool          // AUTH_ALLOW_REGISTRATION: anyone may create an account with Mutation.register (default true; an unrecognized value means false)
	DefaultAdminEmail     string        // Default admin email (for initial setup)
	DefaultAdminPassword  string        // Default admin password (for initial setup)
	AppleClientID         string        // Apple Sign-In client ID (bundle ID)
	AppleTeamID           string        // Apple Sign-In team ID
	AppleKeyID            string        // Apple Sign-In key ID
	ApplePrivateKeyPath   string        // Path to Apple Sign-In private key (.p8)

	// Export limits. These are opt-in: LacyLights is mainly used in-house,
	// where large projects must always export, so 0 (the default, also used
	// for unset, negative or unparseable values) means no limit. A
	// restricted deployment such as a public demo can set them.
	ExportMaxRows  int // EXPORT_MAX_ROWS: data rows in one CSV/XLSX export (a table, or a workbook's total)
	ExportMaxCells int // EXPORT_MAX_CELLS: cells in a dynamic-width LOOK_DETAILS grid
	ExportMaxBytes int // EXPORT_MAX_BYTES: encoded size of any export file (CSV, XLSX, project JSON, Eos ASCII)
	// ExportMaxConcurrentProjectExports (EXPORT_MAX_CONCURRENT_PROJECT_EXPORTS)
	// bounds how many whole-project exports (JSON or Eos) run at once. It is
	// a concurrency guard, not a size limit; 0 keeps the built-in default.
	ExportMaxConcurrentProjectExports int
}

// Load loads configuration from environment variables with sensible defaults.
func Load() *Config {
	env := getEnv("ENV", "development")
	return &Config{
		// Server
		Port: getEnv("PORT", "4000"),
		Env:  env,

		// Database - default filename depends on environment
		DatabaseURL: getEnv("DATABASE_URL", defaultDatabaseURL(env)),

		// DMX
		DMXUniverseCount:    getEnvInt("DMX_UNIVERSE_COUNT", 4),
		DMXRefreshRate:      getEnvInt("DMX_REFRESH_RATE", 60), // Match fade engine default
		DMXIdleRate:         getEnvInt("DMX_IDLE_RATE", 1),
		DMXHighRateDuration: time.Duration(getEnvInt("DMX_HIGH_RATE_DURATION", 2000)) * time.Millisecond,

		// Fade engine
		FadeUpdateRateHz: getEnvInt("FADE_UPDATE_RATE", 60),

		// Art-Net
		ArtNetEnabled:   getEnvBool("ARTNET_ENABLED", true),
		ArtNetPort:      getEnvInt("ARTNET_PORT", 6454),
		ArtNetBroadcast: getEnv("ARTNET_BROADCAST", ""),

		// Timing monitoring
		DMXDriftThreshold: getEnvInt("DMX_DRIFT_THRESHOLD", 50),
		DMXDriftThrottle:  getEnvInt("DMX_DRIFT_THROTTLE", 5000),

		// Non-interactive
		NonInteractive: getEnvBool("NON_INTERACTIVE", false),

		// CORS
		CORSOrigin:   getEnv("CORS_ORIGIN", "http://localhost:3000"),
		CORSAllowAll: getEnvBool("CORS_ALLOW_ALL", false),

		// OFL Import
		OFLImportEnabled: getEnvBool("OFL_IMPORT_ENABLED", true),
		OFLCachePath:     getEnv("OFL_CACHE_PATH", "./.ofl-cache"),

		// Authentication
		AuthEnabled:           getEnvBool("AUTH_ENABLED", false),
		JWTSecret:             getEnv("JWT_SECRET", ""), // Auto-generated on first run if empty
		JWTIssuer:             getEnv("JWT_ISSUER", "lacylights"),
		JWTAccessTokenTTL:     getEnvDuration("JWT_ACCESS_TTL", 15*time.Minute),
		JWTRefreshTokenTTL:    getEnvDuration("JWT_REFRESH_TTL", 168*time.Hour), // 7 days
		SessionDurationHours:  getEnvInt("SESSION_DURATION_HOURS", 24),
		PasswordMinLength:     getEnvInt("PASSWORD_MIN_LENGTH", 8),
		DeviceAuthEnabled:     getEnvBool("DEVICE_AUTH_ENABLED", true),
		AuthAllowRegistration: getEnvBoolFailClosed("AUTH_ALLOW_REGISTRATION", true),
		DefaultAdminEmail:     getEnv("DEFAULT_ADMIN_EMAIL", "admin@lacylights.local"),
		DefaultAdminPassword:  getEnv("DEFAULT_ADMIN_PASSWORD", ""),
		AppleClientID:         getEnv("APPLE_CLIENT_ID", ""),
		AppleTeamID:           getEnv("APPLE_TEAM_ID", ""),
		AppleKeyID:            getEnv("APPLE_KEY_ID", ""),
		ApplePrivateKeyPath:   getEnv("APPLE_PRIVATE_KEY_PATH", ""),

		// Export limits (opt-in; 0 = unlimited / built-in default)
		ExportMaxRows:                     getEnvLimit("EXPORT_MAX_ROWS"),
		ExportMaxCells:                    getEnvLimit("EXPORT_MAX_CELLS"),
		ExportMaxBytes:                    getEnvLimit("EXPORT_MAX_BYTES"),
		ExportMaxConcurrentProjectExports: getEnvLimit("EXPORT_MAX_CONCURRENT_PROJECT_EXPORTS"),
	}
}

// IsDevelopment returns true if running in development mode.
func (c *Config) IsDevelopment() bool {
	return c.Env == "development"
}

// IsProduction returns true if running in production mode.
func (c *Config) IsProduction() bool {
	return c.Env == "production"
}

// getEnv returns the value of an environment variable or a default value.
func getEnv(key, defaultValue string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return defaultValue
}

// getEnvInt returns the integer value of an environment variable or a default value.
func getEnvInt(key string, defaultValue int) int {
	if value, exists := os.LookupEnv(key); exists {
		if intVal, err := strconv.Atoi(value); err == nil {
			return intVal
		}
	}
	return defaultValue
}

// getEnvLimit returns a non-negative limit from an environment variable.
// Unset, empty, negative or unparseable values return 0, which callers
// treat as "no limit" (limits are opt-in). A set but negative or
// unparseable value (e.g. "20MB") logs a warning, so a typo on a
// deployment that meant to restrict exports does not go unnoticed.
func getEnvLimit(key string) int {
	value, ok := os.LookupEnv(key)
	if !ok || value == "" {
		return 0
	}
	// Parse as 64-bit so a large value (e.g. EXPORT_MAX_BYTES over 2 GiB)
	// is not rejected on 32-bit builds (linux/arm); clamp it to the
	// platform int, which no export can exceed there anyway.
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		log.Printf("Warning: ignoring %s=%q: not a non-negative whole number; treating it as unset", key, value)
		return 0
	}
	return int(min(n, int64(math.MaxInt)))
}

// getEnvBool returns the boolean value of an environment variable or a default value.
func getEnvBool(key string, defaultValue bool) bool {
	if value, exists := os.LookupEnv(key); exists {
		if boolVal, err := strconv.ParseBool(value); err == nil {
			return boolVal
		}
	}
	return defaultValue
}

// getEnvBoolFailClosed reads a boolean switch that guards access, such as
// whether anyone may sign up. Unset or empty means defaultValue. A value
// strconv.ParseBool accepts is used as given. Any other value (a typo such
// as "no" or "off") means false and logs a warning: a switch that guards
// access must not turn itself on from a typo, so an operator who meant
// "off" never ends up with it on.
func getEnvBoolFailClosed(key string, defaultValue bool) bool {
	value, ok := os.LookupEnv(key)
	if !ok || value == "" {
		return defaultValue
	}
	if boolVal, err := strconv.ParseBool(value); err == nil {
		return boolVal
	}
	log.Printf("Warning: %s=%q is not true or false; treating it as false", key, value)
	return false
}

// getEnvDuration returns the duration value of an environment variable or a default value.
// Accepts Go duration format (e.g., "15m", "24h", "7d" where d is converted to hours).
func getEnvDuration(key string, defaultValue time.Duration) time.Duration {
	if value, exists := os.LookupEnv(key); exists {
		// Handle "d" suffix for days (not natively supported by time.ParseDuration)
		if len(value) > 1 && value[len(value)-1] == 'd' {
			if days, err := strconv.Atoi(value[:len(value)-1]); err == nil {
				return time.Duration(days) * 24 * time.Hour
			}
		}
		if duration, err := time.ParseDuration(value); err == nil {
			return duration
		}
	}
	return defaultValue
}

// defaultDatabaseURL returns the default database URL based on the environment.
// This allows different database files for different purposes:
//   - development: dev.db (default for local development)
//   - production: lacylights.db (production data)
//   - integration: integration.db (integration tests, auto-cleaned)
//   - e2e: e2e.db (end-to-end tests, auto-cleaned)
//   - test: dev.db (unit tests typically use in-memory via DATABASE_URL override)
func defaultDatabaseURL(env string) string {
	switch env {
	case "production":
		return "file:./lacylights.db"
	case "integration":
		return "file:./integration.db"
	case "e2e":
		return "file:./e2e.db"
	default:
		// development and test use dev.db by default
		return "file:./dev.db"
	}
}
