package resolvers

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/lucsky/cuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/auth/session"
	"github.com/bbernstein/lacylights-go/internal/database"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
	"github.com/bbernstein/lacylights-go/internal/middleware"
)

func setupDeviceAuthTestResolver(t *testing.T, authEnabled, deviceAuthEnabled bool) (*Resolver, func()) {
	t.Helper()

	client, resolver, cleanup := testSetup(t)
	_ = client // We don't need the GraphQL client for these tests

	if authEnabled {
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
			Enabled:              true,
			DeviceAuthEnabled:    deviceAuthEnabled,
		})
		require.NoError(t, err)
		resolver.SetAuthService(authService)
	}

	return resolver, cleanup
}

// createAdminContext creates a context with admin authentication for testing.
func createAdminContext() context.Context {
	sess := &session.CachedSession{
		UserID:    "admin-user-id",
		Email:     "admin@test.com",
		Role:      "ADMIN",
		SessionID: "admin-session-id",
	}
	ctx := context.Background()
	ctx = context.WithValue(ctx, middleware.ContextKeySession, sess)
	ctx = context.WithValue(ctx, middleware.ContextKeyUserID, "admin-user-id")
	ctx = context.WithValue(ctx, middleware.ContextKeyUserRole, "ADMIN")
	return ctx
}

func TestCheckDevice_AuthDisabled(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, false, false)
	defer cleanup()
	ctx := context.Background()

	result, err := resolver.checkDevice(ctx, "test-fingerprint")
	require.NoError(t, err)
	assert.Equal(t, generated.DeviceStatusApproved, result.Status)
	assert.Contains(t, *result.Message, "Authentication is disabled")
}

func TestCheckDevice_DeviceAuthDisabled(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, false)
	defer cleanup()
	ctx := context.Background()

	result, err := resolver.checkDevice(ctx, "test-fingerprint")
	require.NoError(t, err)
	assert.Equal(t, generated.DeviceStatusApproved, result.Status)
	assert.Contains(t, *result.Message, "Device authentication is disabled")
}

func TestCheckDevice_UnregisteredDevice(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	ctx := context.Background()

	result, err := resolver.checkDevice(ctx, "unknown-fingerprint")
	require.NoError(t, err)
	assert.Equal(t, generated.DeviceStatusPending, result.Status)
	assert.Nil(t, result.Device)
	assert.Contains(t, *result.Message, "not registered")
}

func TestCheckDevice_PendingDevice(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	// Create a pending device
	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "pending-fingerprint",
		Status:      models.DeviceStatusPending,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := context.Background()
	result, err := resolver.checkDevice(ctx, "pending-fingerprint")
	require.NoError(t, err)
	assert.Equal(t, generated.DeviceStatusPending, result.Status)
	assert.NotNil(t, result.Device)
	assert.Equal(t, device.ID, result.Device.ID)
	assert.Contains(t, *result.Message, "pending approval")
}

func TestCheckDevice_ApprovedDevice(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	// Create an approved device
	device := models.Device{
		ID:           cuid.New(),
		Name:         "Approved Device",
		Fingerprint:  "approved-fingerprint",
		Status:       models.DeviceStatusApproved,
		IsAuthorized: true,
		Permissions:  models.DevicePermissionsOperator,
		DefaultRole:  "OPERATOR",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := context.Background()
	result, err := resolver.checkDevice(ctx, "approved-fingerprint")
	require.NoError(t, err)
	assert.Equal(t, generated.DeviceStatusApproved, result.Status)
	assert.NotNil(t, result.Device)
	assert.Equal(t, device.ID, result.Device.ID)
	assert.Contains(t, *result.Message, "approved")
}

func TestCheckDevice_RevokedDevice(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	// Create a revoked device
	device := models.Device{
		ID:          cuid.New(),
		Name:        "Revoked Device",
		Fingerprint: "revoked-fingerprint",
		Status:      models.DeviceStatusRevoked,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := context.Background()
	result, err := resolver.checkDevice(ctx, "revoked-fingerprint")
	require.NoError(t, err)
	assert.Equal(t, generated.DeviceStatusRevoked, result.Status)
	assert.NotNil(t, result.Device)
	assert.Contains(t, *result.Message, "revoked")
}

func TestRegisterDevice_AuthDisabled(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, false, false)
	defer cleanup()
	ctx := context.Background()

	result, err := resolver.registerDevice(ctx, "test-fingerprint", "Test Device")
	require.NoError(t, err)
	assert.True(t, result.Success)
	assert.Contains(t, result.Message, "not required")
}

func TestRegisterDevice_NewDevice(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	ctx := context.Background()

	result, err := resolver.registerDevice(ctx, "new-fingerprint", "New Device")
	require.NoError(t, err)
	assert.True(t, result.Success)
	assert.NotNil(t, result.Device)
	assert.Equal(t, "New Device", result.Device.Name)
	assert.Equal(t, models.DeviceStatusPending, result.Device.Status)
	assert.Contains(t, result.Message, "registered successfully")

	// Verify device was created in database
	var dbDevice models.Device
	err = resolver.db.Where("fingerprint = ?", "new-fingerprint").First(&dbDevice).Error
	require.NoError(t, err)
	assert.Equal(t, "New Device", dbDevice.Name)
	assert.Equal(t, models.DeviceStatusPending, dbDevice.Status)
}

func TestRegisterDevice_ExistingDevice(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	// Create an existing device
	device := models.Device{
		ID:          cuid.New(),
		Name:        "Existing Device",
		Fingerprint: "existing-fingerprint",
		Status:      models.DeviceStatusPending,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := context.Background()
	result, err := resolver.registerDevice(ctx, "existing-fingerprint", "Updated Name")
	require.NoError(t, err)
	assert.True(t, result.Success)
	assert.NotNil(t, result.Device)
	// Should return existing device, not update name
	assert.Equal(t, "Existing Device", result.Device.Name)
	assert.Contains(t, result.Message, "already registered")
}

func TestRegisterDevice_EmptyFingerprint(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	ctx := context.Background()

	result, err := resolver.registerDevice(ctx, "", "Test Device")
	require.NoError(t, err)
	assert.False(t, result.Success)
	assert.Contains(t, result.Message, "Fingerprint is required")
}

func TestRegisterDevice_EmptyName(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	ctx := context.Background()

	result, err := resolver.registerDevice(ctx, "test-fingerprint", "")
	require.NoError(t, err)
	assert.False(t, result.Success)
	assert.Contains(t, result.Message, "name is required")
}

// insertCompetingDevice inserts a device row with the given fingerprint
// through the statement's own connection pool. In the in-memory test DB there
// is a single connection and GORM's default transaction holds it during
// Create, so the competing row must go through tx.Statement.ConnPool (the
// open transaction) rather than a fresh query on resolver.db.
func insertCompetingDevice(tx *gorm.DB, id, name, fingerprint string) {
	now := time.Now()
	_, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
		"INSERT INTO devices (id, name, fingerprint, status, permissions, default_role, is_authorized, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
		id, name, fingerprint, models.DeviceStatusPending, models.DevicePermissionsReadOnly, "PLAYER", false, now, now)
	if err != nil {
		_ = tx.AddError(fmt.Errorf("insert competing device: %w", err))
	}
}

func countDevicesByFingerprint(t *testing.T, db *gorm.DB, fingerprint string) int64 {
	t.Helper()
	var count int64
	require.NoError(t, db.Model(&models.Device{}).Where("fingerprint = ?", fingerprint).Count(&count).Error)
	return count
}

// TestRegisterDevice_InsertConflictReturnsExisting deterministically
// reproduces the check-then-insert race (go#101): another registration with
// the same fingerprint lands between registerDevice's pre-check and its
// INSERT. The call must return the winning row instead of a UNIQUE error.
func TestRegisterDevice_InsertConflictReturnsExisting(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	const fp = "race-fingerprint"
	competingID := cuid.New()
	var once sync.Once
	const cbName = "test:simulate_concurrent_register"
	require.NoError(t, resolver.db.Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement.Table != "devices" {
			return
		}
		once.Do(func() { insertCompetingDevice(tx, competingID, "Winner", fp) })
	}))
	t.Cleanup(func() { _ = resolver.db.Callback().Create().Remove(cbName) })

	res, err := resolver.registerDevice(context.Background(), fp, "Loser")
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.True(t, res.Success)
	require.NotNil(t, res.Device)
	assert.Equal(t, competingID, res.Device.ID)
	assert.Equal(t, "Winner", res.Device.Name)
	assert.Contains(t, res.Message, "already registered")
	assert.Equal(t, int64(1), countDevicesByFingerprint(t, resolver.db, fp))
}

// TestRegisterDevice_ConcurrentSameFingerprint fires many simultaneous
// registrations for one fingerprint (as when two MCP processes start
// together) and expects every caller to get the same single device.
func TestRegisterDevice_ConcurrentSameFingerprint(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	const fp = "conc-fp"
	const n = 16
	start := make(chan struct{})
	results := make([]*generated.DeviceRegistrationResult, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = resolver.registerDevice(context.Background(), fp, fmt.Sprintf("dev-%d", i))
		}(i)
	}
	close(start)
	wg.Wait()

	var firstID string
	for i := 0; i < n; i++ {
		require.NoError(t, errs[i], "call %d", i)
		require.NotNil(t, results[i], "call %d", i)
		assert.True(t, results[i].Success, "call %d", i)
		require.NotNil(t, results[i].Device, "call %d", i)
		if i == 0 {
			firstID = results[i].Device.ID
		}
		assert.Equal(t, firstID, results[i].Device.ID, "call %d", i)
	}
	assert.Equal(t, int64(1), countDevicesByFingerprint(t, resolver.db, fp))
}

// TestRegisterDevice_ConcurrentSameFingerprint_ProductionConfig runs the
// concurrent registration against the production DB configuration
// (database.Connect): a file DB with 10 connections and
// SkipDefaultTransaction, where the single-connection in-memory test DB
// cannot reproduce the race.
func TestRegisterDevice_ConcurrentSameFingerprint_ProductionConfig(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	prev := database.DB
	db, err := database.Connect(database.Config{
		URL:         "file:" + filepath.Join(t.TempDir(), "devices.db"),
		MaxIdleConn: 5,
		MaxOpenConn: 10,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
		database.DB = prev
	})
	require.NoError(t, db.AutoMigrate(&models.User{}, &models.Device{}))
	resolver.db = db

	const rounds = 20
	const n = 32
	for round := 0; round < rounds; round++ {
		fp := fmt.Sprintf("prod-fp-%d", round)
		start := make(chan struct{})
		results := make([]*generated.DeviceRegistrationResult, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				results[i], errs[i] = resolver.registerDevice(context.Background(), fp, fmt.Sprintf("dev-%d-%d", round, i))
			}(i)
		}
		close(start)
		wg.Wait()

		var firstID string
		for i := 0; i < n; i++ {
			require.NoError(t, errs[i], "round %d call %d", round, i)
			require.NotNil(t, results[i], "round %d call %d", round, i)
			require.True(t, results[i].Success, "round %d call %d", round, i)
			require.NotNil(t, results[i].Device, "round %d call %d", round, i)
			if i == 0 {
				firstID = results[i].Device.ID
			}
			require.Equal(t, firstID, results[i].Device.ID, "round %d call %d", round, i)
		}
		require.Equal(t, int64(1), countDevicesByFingerprint(t, db, fp), "round %d", round)
	}
}

func TestRegisterDevice_InsertErrorStillReturned(t *testing.T) {
	// Guard: also passes on main; proves real insert errors are still returned, not a regression test.
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	const cbName = "test:fail_device_insert"
	require.NoError(t, resolver.db.Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement.Table == "devices" {
			_ = tx.AddError(errors.New("disk I/O error"))
		}
	}))
	t.Cleanup(func() { _ = resolver.db.Callback().Create().Remove(cbName) })

	res, err := resolver.registerDevice(context.Background(), "io-error-fp", "Device")
	assert.Nil(t, res)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to register device")
	assert.Contains(t, err.Error(), "disk I/O error")
}

// TestRegisterDevice_ConflictRowVanishedReturnsError covers the edge where
// the INSERT is skipped by the conflict but the winning row is gone by the
// time of the re-read: the error must be returned, not a nil device.
func TestRegisterDevice_ConflictRowVanishedReturnsError(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	const fp = "vanish-fingerprint"
	var insertOnce, deleteOnce sync.Once
	const beforeName = "test:vanish_insert_competing"
	const afterName = "test:vanish_delete_competing"
	require.NoError(t, resolver.db.Callback().Create().Before("gorm:create").Register(beforeName, func(tx *gorm.DB) {
		if tx.Statement.Table != "devices" {
			return
		}
		insertOnce.Do(func() { insertCompetingDevice(tx, cuid.New(), "Winner", fp) })
	}))
	require.NoError(t, resolver.db.Callback().Create().After("gorm:create").Register(afterName, func(tx *gorm.DB) {
		if tx.Statement.Table != "devices" {
			return
		}
		deleteOnce.Do(func() {
			if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context, "DELETE FROM devices WHERE fingerprint = ?", fp); err != nil {
				_ = tx.AddError(fmt.Errorf("delete competing device: %w", err))
			}
		})
	}))
	t.Cleanup(func() {
		_ = resolver.db.Callback().Create().Remove(beforeName)
		_ = resolver.db.Callback().Create().Remove(afterName)
	})

	res, err := resolver.registerDevice(context.Background(), fp, "Loser")
	assert.Nil(t, res)
	require.Error(t, err)
	assert.True(t, errors.Is(err, gorm.ErrRecordNotFound), "got %v", err)
	assert.Contains(t, err.Error(), "failed to register device")
}

// Tests for approveDevice

func TestApproveDevice_Success(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	createParentUser(t, resolver.db, "admin-user-id") // createAdminContext's user (foreign keys are enforced)

	// Create a pending device
	device := models.Device{
		ID:          cuid.New(),
		Name:        "Pending Device",
		Fingerprint: "pending-fp",
		Status:      models.DeviceStatusPending,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	// Use admin context for admin-only operations
	ctx := createAdminContext()
	result, err := resolver.approveDevice(ctx, device.ID, generated.DevicePermissionsOperator, nil)
	require.NoError(t, err)
	assert.Equal(t, models.DeviceStatusApproved, result.Status)
	assert.True(t, result.IsAuthorized)
	assert.Equal(t, string(generated.DevicePermissionsOperator), result.Permissions)
	assert.NotNil(t, result.ApprovedAt)

	// Verify in database
	var dbDevice models.Device
	require.NoError(t, resolver.db.First(&dbDevice, "id = ?", device.ID).Error)
	assert.Equal(t, models.DeviceStatusApproved, dbDevice.Status)
	assert.True(t, dbDevice.IsAuthorized)
}

func TestApproveDevice_NotFound(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	ctx := createAdminContext()

	_, err := resolver.approveDevice(ctx, "non-existent-id", generated.DevicePermissionsReadOnly, nil)
	require.Error(t, err)
	assert.Equal(t, ErrDeviceNotFound, err)
}

func TestApproveDevice_NotAuthenticated(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	ctx := context.Background() // No authentication

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "test-fp",
		Status:      models.DeviceStatusPending,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	_, err := resolver.approveDevice(ctx, device.ID, generated.DevicePermissionsOperator, nil)
	require.Error(t, err)
	assert.Equal(t, ErrNotAuthenticated, err)
}

func TestApproveDevice_AuthDisabled(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, false, false)
	defer cleanup()

	// Create a pending device
	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "test-fp",
		Status:      models.DeviceStatusPending,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := context.Background()
	// When auth is disabled, admin operations are allowed
	result, err := resolver.approveDevice(ctx, device.ID, generated.DevicePermissionsAdmin, nil)
	require.NoError(t, err)
	assert.Equal(t, models.DeviceStatusApproved, result.Status)
}

// Tests for revokeDeviceAuth

func TestRevokeDeviceAuth_Success(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	// Create an approved device
	device := models.Device{
		ID:           cuid.New(),
		Name:         "Approved Device",
		Fingerprint:  "approved-fp",
		Status:       models.DeviceStatusApproved,
		IsAuthorized: true,
		Permissions:  models.DevicePermissionsOperator,
		DefaultRole:  "OPERATOR",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	result, err := resolver.revokeDeviceAuth(ctx, device.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DeviceStatusRevoked, result.Status)
	assert.False(t, result.IsAuthorized)

	// Verify in database
	var dbDevice models.Device
	require.NoError(t, resolver.db.First(&dbDevice, "id = ?", device.ID).Error)
	assert.Equal(t, models.DeviceStatusRevoked, dbDevice.Status)
	assert.False(t, dbDevice.IsAuthorized)
}

func TestRevokeDeviceAuth_PreservesDefaultUser(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	// Create a user to be the default user
	userName := "Default User"
	user := models.User{
		ID:    cuid.New(),
		Email: "revoke-preserve@test.com",
		Name:  &userName,
		Role:  "USER",
	}
	require.NoError(t, resolver.db.Create(&user).Error)

	// Create an approved device with a default user set
	device := models.Device{
		ID:            cuid.New(),
		Name:          "Device With Default User",
		Fingerprint:   "revoke-preserve-fp",
		Status:        models.DeviceStatusApproved,
		IsAuthorized:  true,
		Permissions:   models.DevicePermissionsOperator,
		DefaultRole:   "OPERATOR",
		DefaultUserID: &user.ID,
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	result, err := resolver.revokeDeviceAuth(ctx, device.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DeviceStatusRevoked, result.Status)
	assert.False(t, result.IsAuthorized)

	// Verify default_user_id is preserved in database
	var dbDevice models.Device
	require.NoError(t, resolver.db.First(&dbDevice, "id = ?", device.ID).Error)
	assert.Equal(t, models.DeviceStatusRevoked, dbDevice.Status)
	assert.False(t, dbDevice.IsAuthorized)
	require.NotNil(t, dbDevice.DefaultUserID, "default_user_id should be preserved after revoke")
	assert.Equal(t, user.ID, *dbDevice.DefaultUserID)
}

func TestRevokeDeviceAuth_NotFound(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	ctx := createAdminContext()

	_, err := resolver.revokeDeviceAuth(ctx, "non-existent-id")
	require.Error(t, err)
	assert.Equal(t, ErrDeviceNotFound, err)
}

func TestRevokeDeviceAuth_NotAuthenticated(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	ctx := context.Background() // No authentication

	device := models.Device{
		ID:           cuid.New(),
		Name:         "Test Device",
		Fingerprint:  "test-fp",
		Status:       models.DeviceStatusApproved,
		IsAuthorized: true,
		Permissions:  models.DevicePermissionsOperator,
		DefaultRole:  "OPERATOR",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	_, err := resolver.revokeDeviceAuth(ctx, device.ID)
	require.Error(t, err)
	assert.Equal(t, ErrNotAuthenticated, err)
}

func TestRevokeDeviceAuth_AuthDisabled(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, false, false)
	defer cleanup()

	device := models.Device{
		ID:           cuid.New(),
		Name:         "Test Device",
		Fingerprint:  "test-fp",
		Status:       models.DeviceStatusApproved,
		IsAuthorized: true,
		Permissions:  models.DevicePermissionsReadOnly,
		DefaultRole:  "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := context.Background()
	result, err := resolver.revokeDeviceAuth(ctx, device.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DeviceStatusRevoked, result.Status)
}

// Tests for updateDevicePermissions

func TestUpdateDevicePermissions_Success(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "test-fp",
		Status:      models.DeviceStatusApproved,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	result, err := resolver.updateDevicePermissions(ctx, device.ID, generated.DevicePermissionsAdmin)
	require.NoError(t, err)
	assert.Equal(t, string(generated.DevicePermissionsAdmin), result.Permissions)

	// Verify in database
	var dbDevice models.Device
	require.NoError(t, resolver.db.First(&dbDevice, "id = ?", device.ID).Error)
	assert.Equal(t, string(generated.DevicePermissionsAdmin), dbDevice.Permissions)
}

func TestUpdateDevicePermissions_PreservesDefaultUser(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	// Create a user to be the default user
	userName := "Default User"
	user := models.User{
		ID:    cuid.New(),
		Email: "perms-preserve@test.com",
		Name:  &userName,
		Role:  "USER",
	}
	require.NoError(t, resolver.db.Create(&user).Error)

	// Create an approved device with a default user set
	device := models.Device{
		ID:            cuid.New(),
		Name:          "Device With Default User",
		Fingerprint:   "perms-preserve-fp",
		Status:        models.DeviceStatusApproved,
		IsAuthorized:  true,
		Permissions:   models.DevicePermissionsReadOnly,
		DefaultRole:   "OPERATOR",
		DefaultUserID: &user.ID,
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	result, err := resolver.updateDevicePermissions(ctx, device.ID, generated.DevicePermissionsAdmin)
	require.NoError(t, err)
	assert.Equal(t, string(generated.DevicePermissionsAdmin), result.Permissions)

	// Verify default_user_id is preserved in database
	var dbDevice models.Device
	require.NoError(t, resolver.db.First(&dbDevice, "id = ?", device.ID).Error)
	assert.Equal(t, string(generated.DevicePermissionsAdmin), dbDevice.Permissions)
	require.NotNil(t, dbDevice.DefaultUserID, "default_user_id should be preserved after permissions update")
	assert.Equal(t, user.ID, *dbDevice.DefaultUserID)
}

func TestUpdateDevicePermissions_NotFound(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	ctx := createAdminContext()

	_, err := resolver.updateDevicePermissions(ctx, "non-existent-id", generated.DevicePermissionsOperator)
	require.Error(t, err)
	assert.Equal(t, ErrDeviceNotFound, err)
}

func TestUpdateDevicePermissions_NotAuthenticated(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	ctx := context.Background() // No authentication

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "test-fp",
		Status:      models.DeviceStatusApproved,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	_, err := resolver.updateDevicePermissions(ctx, device.ID, generated.DevicePermissionsOperator)
	require.Error(t, err)
	assert.Equal(t, ErrNotAuthenticated, err)
}

func TestUpdateDevicePermissions_AuthDisabled(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, false, false)
	defer cleanup()

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "test-fp",
		Status:      models.DeviceStatusApproved,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := context.Background()
	result, err := resolver.updateDevicePermissions(ctx, device.ID, generated.DevicePermissionsOperator)
	require.NoError(t, err)
	assert.Equal(t, string(generated.DevicePermissionsOperator), result.Permissions)
}

// Tests for approveDevice with defaultUserId

func TestApproveDevice_WithDefaultUser(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	createParentUser(t, resolver.db, "admin-user-id") // createAdminContext's user (foreign keys are enforced)

	// Create a user to be the default user
	defaultUserName := "Default User"
	user := models.User{
		ID:    cuid.New(),
		Email: "default@test.com",
		Name:  &defaultUserName,
		Role:  "USER",
	}
	require.NoError(t, resolver.db.Create(&user).Error)

	// Create a pending device
	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "test-fp-default-user",
		Status:      models.DeviceStatusPending,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	result, err := resolver.approveDevice(ctx, device.ID, generated.DevicePermissionsOperator, &user.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DeviceStatusApproved, result.Status)
	assert.NotNil(t, result.DefaultUserID)
	assert.Equal(t, user.ID, *result.DefaultUserID)

	// Verify in database
	var dbDevice models.Device
	require.NoError(t, resolver.db.First(&dbDevice, "id = ?", device.ID).Error)
	assert.NotNil(t, dbDevice.DefaultUserID)
	assert.Equal(t, user.ID, *dbDevice.DefaultUserID)
}

func TestApproveDevice_WithInvalidDefaultUser(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "test-fp-bad-user",
		Status:      models.DeviceStatusPending,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	badUserID := "non-existent-user-id"
	_, err := resolver.approveDevice(ctx, device.ID, generated.DevicePermissionsOperator, &badUserID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "default user not found")
}

func TestApproveDevice_AlreadyApproved(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	device := models.Device{
		ID:           cuid.New(),
		Name:         "Already Approved Device",
		Fingerprint:  "test-fp-already-approved",
		Status:       models.DeviceStatusApproved,
		IsAuthorized: true,
		Permissions:  models.DevicePermissionsOperator,
		DefaultRole:  "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	_, err := resolver.approveDevice(ctx, device.ID, generated.DevicePermissionsOperator, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "PENDING status")
}

func TestApproveDevice_Revoked(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Revoked Device",
		Fingerprint: "test-fp-revoked",
		Status:      models.DeviceStatusRevoked,
		Permissions: models.DevicePermissionsOperator,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	_, err := resolver.approveDevice(ctx, device.ID, generated.DevicePermissionsOperator, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "PENDING status")
}

// Tests for updateDevice

func TestUpdateDevice_Name(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Original Name",
		Fingerprint: "test-fp-update-name",
		Status:      models.DeviceStatusApproved,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	newName := "Updated Name"
	input := generated.UpdateDeviceInput{
		Name: graphql.OmittableOf(&newName),
	}
	result, err := resolver.updateDevice(ctx, device.ID, input)
	require.NoError(t, err)
	assert.Equal(t, "Updated Name", result.Name)

	// Verify in database
	var dbDevice models.Device
	require.NoError(t, resolver.db.First(&dbDevice, "id = ?", device.ID).Error)
	assert.Equal(t, "Updated Name", dbDevice.Name)
}

func TestUpdateDevice_DefaultUserID(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	// Create a user
	updateTestName := "Update Test User"
	user := models.User{
		ID:    cuid.New(),
		Email: "update-test@test.com",
		Name:  &updateTestName,
		Role:  "USER",
	}
	require.NoError(t, resolver.db.Create(&user).Error)

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "test-fp-update-user",
		Status:      models.DeviceStatusApproved,
		Permissions: models.DevicePermissionsOperator,
		DefaultRole: "OPERATOR",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	input := generated.UpdateDeviceInput{
		DefaultUserID: graphql.OmittableOf(&user.ID),
	}
	result, err := resolver.updateDevice(ctx, device.ID, input)
	require.NoError(t, err)
	assert.NotNil(t, result.DefaultUserID)
	assert.Equal(t, user.ID, *result.DefaultUserID)

	// Verify in database
	var dbDevice models.Device
	require.NoError(t, resolver.db.First(&dbDevice, "id = ?", device.ID).Error)
	assert.NotNil(t, dbDevice.DefaultUserID)
	assert.Equal(t, user.ID, *dbDevice.DefaultUserID)
}

func TestUpdateDevice_ClearDefaultUserID(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	// Create a user and device with default user
	clearTestName := "Clear Test User"
	user := models.User{
		ID:    cuid.New(),
		Email: "clear-test@test.com",
		Name:  &clearTestName,
		Role:  "USER",
	}
	require.NoError(t, resolver.db.Create(&user).Error)

	device := models.Device{
		ID:            cuid.New(),
		Name:          "Test Device",
		Fingerprint:   "test-fp-clear-user",
		Status:        models.DeviceStatusApproved,
		Permissions:   models.DevicePermissionsOperator,
		DefaultRole:   "OPERATOR",
		DefaultUserID: &user.ID,
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	// Set to empty string to clear
	emptyStr := ""
	input := generated.UpdateDeviceInput{
		DefaultUserID: graphql.OmittableOf(&emptyStr),
	}
	result, err := resolver.updateDevice(ctx, device.ID, input)
	require.NoError(t, err)
	assert.Nil(t, result.DefaultUserID)
}

func TestUpdateDevice_InvalidDefaultUserID(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "test-fp-invalid-user",
		Status:      models.DeviceStatusApproved,
		Permissions: models.DevicePermissionsOperator,
		DefaultRole: "OPERATOR",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	badUserID := "non-existent-user"
	input := generated.UpdateDeviceInput{
		DefaultUserID: graphql.OmittableOf(&badUserID),
	}
	_, err := resolver.updateDevice(ctx, device.ID, input)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "default user not found")
}

func TestUpdateDevice_NotFound(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	ctx := createAdminContext()
	input := generated.UpdateDeviceInput{}
	_, err := resolver.updateDevice(ctx, "non-existent-id", input)
	require.Error(t, err)
	assert.Equal(t, ErrDeviceNotFound, err)
}

func TestUpdateDevice_NotAuthenticated(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "test-fp-no-auth",
		Status:      models.DeviceStatusApproved,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := context.Background()
	input := generated.UpdateDeviceInput{}
	_, err := resolver.updateDevice(ctx, device.ID, input)
	require.Error(t, err)
	assert.Equal(t, ErrNotAuthenticated, err)
}

func TestUpdateDevice_Permissions(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Test Device",
		Fingerprint: "test-fp-update-perms",
		Status:      models.DeviceStatusApproved,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	newPerms := generated.DevicePermissionsAdmin
	input := generated.UpdateDeviceInput{
		Permissions: graphql.OmittableOf(&newPerms),
	}
	result, err := resolver.updateDevice(ctx, device.ID, input)
	require.NoError(t, err)
	assert.Equal(t, string(generated.DevicePermissionsAdmin), result.Permissions)
}

func TestUpdateDevice_IsAuthorized_SyncsStatus(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()
	createParentUser(t, resolver.db, "admin-user-id") // createAdminContext's user (foreign keys are enforced)

	// Create an approved device
	device := models.Device{
		ID:           cuid.New(),
		Name:         "Test Device",
		Fingerprint:  "test-fp-is-authorized",
		Status:       models.DeviceStatusApproved,
		IsAuthorized: true,
		Permissions:  models.DevicePermissionsOperator,
		DefaultRole:  "OPERATOR",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()

	// Test: Setting isAuthorized=false should also set status=REVOKED
	falseVal := false
	input := generated.UpdateDeviceInput{
		IsAuthorized: graphql.OmittableOf(&falseVal),
	}
	result, err := resolver.updateDevice(ctx, device.ID, input)
	require.NoError(t, err)
	assert.False(t, result.IsAuthorized)
	assert.Equal(t, models.DeviceStatusRevoked, result.Status)

	// Verify in database
	var dbDevice models.Device
	require.NoError(t, resolver.db.First(&dbDevice, "id = ?", device.ID).Error)
	assert.False(t, dbDevice.IsAuthorized)
	assert.Equal(t, models.DeviceStatusRevoked, dbDevice.Status)

	// Test: Setting isAuthorized=true should also set status=APPROVED and populate approval metadata
	trueVal := true
	input2 := generated.UpdateDeviceInput{
		IsAuthorized: graphql.OmittableOf(&trueVal),
	}
	result2, err := resolver.updateDevice(ctx, device.ID, input2)
	require.NoError(t, err)
	assert.True(t, result2.IsAuthorized)
	assert.Equal(t, models.DeviceStatusApproved, result2.Status)

	// Verify in database, including approval metadata
	var dbDevice2 models.Device
	require.NoError(t, resolver.db.First(&dbDevice2, "id = ?", device.ID).Error)
	assert.True(t, dbDevice2.IsAuthorized)
	assert.Equal(t, models.DeviceStatusApproved, dbDevice2.Status)
	assert.NotNil(t, dbDevice2.ApprovedAt, "approved_at should be set when transitioning to authorized")
	assert.NotNil(t, dbDevice2.ApprovedByID, "approved_by should be set when admin transitions to authorized")
	assert.Equal(t, "admin-user-id", *dbDevice2.ApprovedByID)
}

func TestUpdateDevice_EmptyInput_NoOp(t *testing.T) {
	resolver, cleanup := setupDeviceAuthTestResolver(t, true, true)
	defer cleanup()

	device := models.Device{
		ID:          cuid.New(),
		Name:        "Original Name",
		Fingerprint: "test-fp-empty-input",
		Status:      models.DeviceStatusApproved,
		Permissions: models.DevicePermissionsOperator,
		DefaultRole: "OPERATOR",
	}
	require.NoError(t, resolver.db.Create(&device).Error)

	ctx := createAdminContext()
	// Empty input should be a no-op: return the device unchanged without error
	input := generated.UpdateDeviceInput{}
	result, err := resolver.updateDevice(ctx, device.ID, input)
	require.NoError(t, err)
	assert.Equal(t, "Original Name", result.Name)
	assert.Equal(t, models.DeviceStatusApproved, result.Status)
	assert.Equal(t, string(generated.DevicePermissionsOperator), result.Permissions)
}
