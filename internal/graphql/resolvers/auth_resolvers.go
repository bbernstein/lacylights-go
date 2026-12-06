package resolvers

// This file contains implementations for auth-related GraphQL resolvers.
// The actual resolver stubs are generated in schema.resolvers.go by gqlgen.
// These helper functions are called from those stubs.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/lucsky/cuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
	"github.com/bbernstein/lacylights-go/internal/middleware"
)

// Auth errors for GraphQL responses.
var (
	ErrAuthNotEnabled    = errors.New("authentication is not enabled")
	ErrNotAuthenticated  = errors.New("not authenticated")
	ErrNotAuthorized     = errors.New("not authorized")
	ErrUserNotFound      = errors.New("user not found")
	ErrGroupNotFound     = errors.New("group not found")
	ErrDeviceNotFound    = errors.New("device not found")
	ErrSessionNotFound   = errors.New("session not found")
	ErrFeatureNotEnabled = errors.New("this feature is not enabled")
)

// registerUser handles user registration.
func (r *Resolver) registerUser(ctx context.Context, input generated.RegisterInput) (*generated.AuthPayload, error) {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return nil, ErrAuthNotEnabled
	}

	// Get client info from headers (would be extracted by middleware in production)
	var ipAddress, userAgent *string
	// These would typically come from the request context

	// Handle optional name field
	var name *string
	if input.Name.IsSet() {
		name = input.Name.Value()
	}

	result, err := r.AuthService.Register(ctx, auth.RegisterInput{
		Email:    input.Email,
		Password: input.Password,
		Name:     name,
	}, ipAddress, userAgent)
	if err != nil {
		return nil, err
	}

	return &generated.AuthPayload{
		User:         *result.User,
		AccessToken:  result.AccessToken,
		RefreshToken: result.RefreshToken,
		ExpiresAt:    result.ExpiresAt.UTC().Format("2006-01-02T15:04:05.000Z"),
	}, nil
}

// loginUser handles user login.
func (r *Resolver) loginUser(ctx context.Context, email, password string) (*generated.AuthPayload, error) {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return nil, ErrAuthNotEnabled
	}

	var ipAddress, userAgent *string

	result, err := r.AuthService.Login(ctx, email, password, ipAddress, userAgent)
	if err != nil {
		return nil, err
	}

	return &generated.AuthPayload{
		User:         *result.User,
		AccessToken:  result.AccessToken,
		RefreshToken: result.RefreshToken,
		ExpiresAt:    result.ExpiresAt.UTC().Format("2006-01-02T15:04:05.000Z"),
	}, nil
}

// logoutUser handles user logout.
func (r *Resolver) logoutUser(ctx context.Context) (bool, error) {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return true, nil // No-op if auth is disabled
	}

	sess := middleware.GetSessionFromContext(ctx)
	if sess == nil {
		return false, ErrNotAuthenticated
	}

	if err := r.AuthService.Logout(ctx, sess.SessionID); err != nil {
		return false, err
	}

	return true, nil
}

// logoutAllSessions handles logging out all sessions for the current user.
func (r *Resolver) logoutAllSessions(ctx context.Context) (bool, error) {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return true, nil
	}

	sess := middleware.GetSessionFromContext(ctx)
	if sess == nil {
		return false, ErrNotAuthenticated
	}

	if err := r.AuthService.LogoutAll(ctx, sess.UserID); err != nil {
		return false, err
	}

	return true, nil
}

// refreshUserToken handles token refresh.
func (r *Resolver) refreshUserToken(ctx context.Context, refreshToken string) (*generated.AuthPayload, error) {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return nil, ErrAuthNotEnabled
	}

	result, err := r.AuthService.RefreshToken(ctx, refreshToken)
	if err != nil {
		return nil, err
	}

	return &generated.AuthPayload{
		User:         *result.User,
		AccessToken:  result.AccessToken,
		RefreshToken: result.RefreshToken,
		ExpiresAt:    result.ExpiresAt.UTC().Format("2006-01-02T15:04:05.000Z"),
	}, nil
}

// changeUserPassword handles password changes.
func (r *Resolver) changeUserPassword(ctx context.Context, oldPassword, newPassword string) (bool, error) {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return false, ErrAuthNotEnabled
	}

	sess := middleware.GetSessionFromContext(ctx)
	if sess == nil {
		return false, ErrNotAuthenticated
	}

	if err := r.AuthService.ChangePassword(ctx, sess.UserID, oldPassword, newPassword); err != nil {
		return false, err
	}

	return true, nil
}

// getCurrentUser returns the authenticated user's info.
func (r *Resolver) getCurrentUser(ctx context.Context) (*generated.AuthUser, error) {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return nil, ErrAuthNotEnabled
	}

	sess := middleware.GetSessionFromContext(ctx)
	if sess == nil {
		return nil, nil // Return nil (not an error) if not authenticated
	}

	user, err := r.AuthService.GetUserByID(ctx, sess.UserID)
	if err != nil {
		return nil, err
	}

	return r.toAuthUser(user), nil
}

// isAuthEnabled returns whether auth is enabled.
func (r *Resolver) isAuthEnabled(_ context.Context) bool {
	return r.AuthService != nil && r.AuthService.IsEnabled()
}

// getAuthSettings returns current auth settings.
func (r *Resolver) getAuthSettings(ctx context.Context) (*generated.AuthSettings, error) {
	// Get settings from database
	var settings []models.AuthSetting
	if err := r.db.WithContext(ctx).Find(&settings).Error; err != nil {
		return nil, err
	}

	// Build settings map
	settingsMap := make(map[string]string)
	for _, s := range settings {
		settingsMap[s.Key] = s.Value
	}

	// Return auth settings with defaults
	authEnabled := r.AuthService != nil && r.AuthService.IsEnabled()
	deviceAuthEnabled := r.AuthService != nil && r.AuthService.IsDeviceAuthEnabled()
	// Checking authEnabled first also keeps a nil AuthService from being called.
	allowRegistration := authEnabled && r.AuthService.IsRegistrationAllowed()

	return &generated.AuthSettings{
		AuthEnabled:              authEnabled,
		AllowRegistration:        allowRegistration,
		AllowedMethods:           []string{"password"},
		DeviceAuthEnabled:        deviceAuthEnabled,
		SessionDurationHours:     24,
		PasswordMinLength:        8,
		RequireEmailVerification: false,
	}, nil
}

// getUserSessions returns the current user's sessions.
func (r *Resolver) getUserSessions(ctx context.Context) ([]*models.Session, error) {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return nil, ErrAuthNotEnabled
	}

	sess := middleware.GetSessionFromContext(ctx)
	if sess == nil {
		return nil, ErrNotAuthenticated
	}

	sessions, err := r.AuthService.GetUserSessions(ctx, sess.UserID)
	if err != nil {
		return nil, err
	}

	// Convert to pointers
	result := make([]*models.Session, len(sessions))
	for i := range sessions {
		result[i] = &sessions[i]
	}
	return result, nil
}

// Admin operations

// getUsers returns all users (admin only).
func (r *Resolver) getUsers(ctx context.Context, page, perPage *int) ([]*models.User, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	// Default pagination with validation
	pageNum := 1
	pageSize := 50
	if page != nil && *page > 0 {
		pageNum = *page
	}
	if perPage != nil {
		if *perPage < 1 {
			pageSize = 1
		} else if *perPage > 100 {
			pageSize = 100
		} else {
			pageSize = *perPage
		}
	}

	var users []models.User
	offset := (pageNum - 1) * pageSize
	if err := r.db.WithContext(ctx).Offset(offset).Limit(pageSize).Find(&users).Error; err != nil {
		return nil, err
	}

	result := make([]*models.User, len(users))
	for i := range users {
		result[i] = &users[i]
	}
	return result, nil
}

// getUser returns a user by ID (admin only).
func (r *Resolver) getUser(ctx context.Context, id string) (*models.User, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	var user models.User
	if err := r.db.WithContext(ctx).First(&user, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrUserNotFound
		}
		return nil, err
	}
	return &user, nil
}

// createUser creates a new user (admin only).
func (r *Resolver) createUser(ctx context.Context, input generated.CreateUserInput) (*models.User, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	var user *models.User

	// Use transaction to ensure atomicity of user and credentials creation
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		user = &models.User{
			ID:       cuid.New(),
			Email:    input.Email,
			Role:     "USER",
			IsActive: true,
		}

		if input.Name.IsSet() && input.Name.Value() != nil {
			user.Name = input.Name.Value()
		}
		if input.Role.IsSet() && input.Role.Value() != nil {
			user.Role = string(*input.Role.Value())
		}

		if err := tx.Create(user).Error; err != nil {
			return err
		}

		// Create credentials with the password
		passwordHash, err := auth.HashPassword(input.Password)
		if err != nil {
			return err
		}
		creds := &models.UserCredential{
			ID:           cuid.New(),
			UserID:       user.ID,
			PasswordHash: passwordHash,
		}
		if err := tx.Create(creds).Error; err != nil {
			return err
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return user, nil
}

// updateUser updates a user (admin only).
func (r *Resolver) updateUser(ctx context.Context, id string, input generated.UpdateUserInput) (*models.User, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	var user models.User
	if err := r.db.WithContext(ctx).First(&user, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrUserNotFound
		}
		return nil, err
	}

	if input.Email.IsSet() && input.Email.Value() != nil {
		user.Email = *input.Email.Value()
	}
	if input.Name.IsSet() {
		user.Name = input.Name.Value()
	}
	if input.Role.IsSet() && input.Role.Value() != nil {
		user.Role = string(*input.Role.Value())
	}
	if input.IsActive.IsSet() && input.IsActive.Value() != nil {
		user.IsActive = *input.IsActive.Value()
	}

	if err := r.db.WithContext(ctx).Save(&user).Error; err != nil {
		return nil, err
	}

	return &user, nil
}

// userOwnedModels are the rows that belong to a single user through their
// user_id column and are removed together with that user.
var userOwnedModels = []any{
	&models.Session{},
	&models.UserCredential{},
	&models.UserOAuth{},
	&models.VerificationToken{},
	&models.UserGroupMember{},
	&models.ProjectUser{},
	&models.PreviewSession{},
}

// deleteUser deletes a user (admin only).
//
// The user's groups and their projects are kept: groups the user owned lose
// their owner (owner_id NULL), and the user's personal group is also renamed
// to "<name> (deleted user <id>)" so the UNIQUE group name is free when the
// same email registers again. Rows that belong to the user (sessions,
// credentials, OAuth links, verification tokens, group memberships, project
// memberships, preview sessions) and invitations the user sent are deleted;
// devices that name the user as default user or approver keep existing with
// those columns set to NULL. Everything happens in one transaction. Cached
// sessions are dropped after commit.
//
// Concurrent logins cannot bring a deleted user's session back (go#136):
// when foreign keys are enforced, a login that races the delete fails on
// sessions.user_id (in the FK-off fallback boot mode it does not). Request
// authentication does not read the session cache: the auth middleware
// checks every request against the database (SessionManager().GetByID), so
// a deleted session is rejected on the next request. The cache guard
// (session.Cache.SetIfNotInvalidatedSince) is hardening for the one cache
// reader, session.Manager.GetByTokenHash, which no request path calls today:
// it refuses to re-cache a session that was read from the database before
// LogoutAll finished. auth.Service.ValidateSession does not read the cache;
// like the middleware, it reads the database through GetByID.
func (r *Resolver) deleteUser(ctx context.Context, id string) (bool, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return false, err
	}

	deleted := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var n int64
		if err := tx.Model(&models.User{}).Where("id = ?", id).Count(&n).Error; err != nil {
			return err
		}
		if n == 0 {
			return nil
		}

		for _, m := range userOwnedModels {
			if err := tx.Where("user_id = ?", id).Delete(m).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("invited_by_id = ?", id).Delete(&models.GroupInvitation{}).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.Device{}).Where("default_user_id = ?", id).
			Update("default_user_id", nil).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.Device{}).Where("approved_by = ?", id).
			Update("approved_by", nil).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.UserGroup{}).Where("owner_id = ? AND is_personal = ?", id, true).
			Updates(map[string]any{
				"name":     gorm.Expr("name || ' (deleted user ' || ? || ')'", id),
				"owner_id": nil,
			}).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.UserGroup{}).Where("owner_id = ?", id).
			Update("owner_id", nil).Error; err != nil {
			return err
		}

		result := tx.Delete(&models.User{}, "id = ?", id)
		if result.Error != nil {
			return result.Error
		}
		deleted = result.RowsAffected > 0
		return nil
	})
	if err != nil {
		return false, err
	}

	if deleted && r.AuthService != nil {
		if err := r.AuthService.LogoutAll(ctx, id); err != nil {
			log.Printf("Warning: deleteUser %s: dropping cached sessions failed: %v", id, err)
		}
	}
	return deleted, nil
}

// Group operations

// getUserGroups returns all groups (admin only).
func (r *Resolver) getUserGroups(ctx context.Context) ([]*models.UserGroup, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	var groups []models.UserGroup
	if err := r.db.WithContext(ctx).Find(&groups).Error; err != nil {
		return nil, err
	}

	result := make([]*models.UserGroup, len(groups))
	for i := range groups {
		result[i] = &groups[i]
	}
	return result, nil
}

// getUserGroup returns a group by ID (admin or group member).
func (r *Resolver) getUserGroup(ctx context.Context, id string) (*models.UserGroup, error) {
	if err := r.requireGroupAccess(ctx, id); err != nil {
		return nil, err
	}

	var group models.UserGroup
	if err := r.db.WithContext(ctx).First(&group, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrGroupNotFound
		}
		return nil, err
	}
	return &group, nil
}

// createUserGroup creates a new group (admin only).
func (r *Resolver) createUserGroup(ctx context.Context, input generated.CreateUserGroupInput) (*models.UserGroup, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	group := &models.UserGroup{
		ID:   cuid.New(),
		Name: input.Name,
	}

	if input.Description.IsSet() && input.Description.Value() != nil {
		group.Description = input.Description.Value()
	}
	if input.Permissions.IsSet() {
		perms := input.Permissions.Value()
		// Store permissions as JSON array for consistent parsing
		if len(perms) > 0 {
			permBytes, err := json.Marshal(perms)
			if err != nil {
				return nil, fmt.Errorf("failed to encode permissions: %w", err)
			}
			permStr := string(permBytes)
			group.Permissions = &permStr
		}
	}

	// Create group and optionally add creator as GROUP_ADMIN member atomically
	userID := middleware.GetUserIDFromContext(ctx)

	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(group).Error; err != nil {
			return err
		}
		// When auth is enabled, add the creator as a member.
		// When auth is disabled (no user in context), skip membership creation.
		if userID != "" {
			member := models.UserGroupMember{
				ID:      cuid.New(),
				UserID:  userID,
				GroupID: group.ID,
				Role:    models.GroupRoleGroupAdmin,
			}
			if err := tx.Create(&member).Error; err != nil {
				return fmt.Errorf("failed to add creator as group member: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return group, nil
}

// updateUserGroup updates a group (group admin or system admin).
func (r *Resolver) updateUserGroup(ctx context.Context, id string, input generated.UpdateUserGroupInput) (*models.UserGroup, error) {
	if err := r.requireGroupAdmin(ctx, id); err != nil {
		return nil, err
	}

	var group models.UserGroup
	if err := r.db.WithContext(ctx).First(&group, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrGroupNotFound
		}
		return nil, err
	}

	if input.Name.IsSet() && input.Name.Value() != nil {
		group.Name = *input.Name.Value()
	}
	if input.Description.IsSet() {
		group.Description = input.Description.Value()
	}
	if input.Permissions.IsSet() {
		perms := input.Permissions.Value()
		// Store permissions as JSON array for consistent parsing
		if len(perms) > 0 {
			permBytes, err := json.Marshal(perms)
			if err != nil {
				return nil, fmt.Errorf("failed to encode permissions: %w", err)
			}
			permStr := string(permBytes)
			group.Permissions = &permStr
		} else {
			group.Permissions = nil
		}
	}

	if err := r.db.WithContext(ctx).Save(&group).Error; err != nil {
		return nil, err
	}

	return &group, nil
}

// deleteUserGroup deletes a group (admin only).
//
// A group that still owns projects (soft-deleted ones included) cannot be
// deleted; the error names the count and nothing changes. Otherwise the
// group's user memberships, device memberships and invitations are deleted
// with it, in one transaction.
func (r *Resolver) deleteUserGroup(ctx context.Context, id string) (bool, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return false, err
	}

	deleted := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var projects int64
		if err := tx.Model(&models.Project{}).Where("group_id = ?", id).Count(&projects).Error; err != nil {
			return err
		}
		if projects > 0 {
			return fmt.Errorf("group still owns %d project(s)", projects)
		}

		for _, m := range []any{&models.UserGroupMember{}, &models.DeviceGroupMember{}, &models.GroupInvitation{}} {
			if err := tx.Where("group_id = ?", id).Delete(m).Error; err != nil {
				return err
			}
		}

		result := tx.Delete(&models.UserGroup{}, "id = ?", id)
		if result.Error != nil {
			return result.Error
		}
		deleted = result.RowsAffected > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted, nil
}

// removeUserFromGroup removes a user from a group (group admin or system admin).
func (r *Resolver) removeUserFromGroup(ctx context.Context, userID, groupID string) (bool, error) {
	if err := r.requireGroupAdmin(ctx, groupID); err != nil {
		return false, err
	}

	result := r.db.WithContext(ctx).Delete(&models.UserGroupMember{}, "user_id = ? AND group_id = ?", userID, groupID)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// Device operations

// getDevicesByStatus returns devices filtered by status (admin only).
func (r *Resolver) getDevicesByStatus(ctx context.Context, status *generated.DeviceStatus) ([]*models.Device, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	var devices []models.Device
	query := r.db.WithContext(ctx)
	if status != nil {
		query = query.Where("status = ?", string(*status))
	}
	if err := query.Find(&devices).Error; err != nil {
		return nil, err
	}

	result := make([]*models.Device, len(devices))
	for i := range devices {
		result[i] = &devices[i]
	}
	return result, nil
}

// getPendingDevices returns all devices with PENDING status (admin only).
func (r *Resolver) getPendingDevices(ctx context.Context) ([]*models.Device, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	var devices []models.Device
	if err := r.db.WithContext(ctx).Where("status = ?", models.DeviceStatusPending).Find(&devices).Error; err != nil {
		return nil, err
	}

	result := make([]*models.Device, len(devices))
	for i := range devices {
		result[i] = &devices[i]
	}
	return result, nil
}

// getDevice returns a device by ID (admin only).
func (r *Resolver) getDevice(ctx context.Context, id string) (*models.Device, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	var device models.Device
	if err := r.db.WithContext(ctx).First(&device, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrDeviceNotFound
		}
		return nil, err
	}
	return &device, nil
}

// checkDeviceAuth checks if a device fingerprint is authorized (legacy).
func (r *Resolver) checkDeviceAuth(ctx context.Context, fingerprint string) (*generated.DeviceAuthStatus, error) {
	if r.AuthService == nil || !r.AuthService.IsDeviceAuthEnabled() {
		return &generated.DeviceAuthStatus{
			IsAuthorized: false,
			IsPending:    false,
			Device:       nil,
			DefaultUser:  nil,
		}, nil
	}

	var device models.Device
	err := r.db.WithContext(ctx).Where("fingerprint = ?", fingerprint).First(&device).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &generated.DeviceAuthStatus{
				IsAuthorized: false,
				IsPending:    false,
				Device:       nil,
				DefaultUser:  nil,
			}, nil
		}
		return nil, err
	}

	isAuthorized := device.Status == models.DeviceStatusApproved
	isPending := device.Status == models.DeviceStatusPending

	if !isAuthorized {
		return &generated.DeviceAuthStatus{
			IsAuthorized: false,
			IsPending:    isPending,
			Device:       &device,
			DefaultUser:  nil,
		}, nil
	}

	// Get default user if set
	var defaultUser *models.User
	if device.DefaultUserID != nil {
		var user models.User
		if err := r.db.WithContext(ctx).First(&user, "id = ?", *device.DefaultUserID).Error; err == nil {
			defaultUser = &user
		}
	}

	return &generated.DeviceAuthStatus{
		IsAuthorized: true,
		IsPending:    false,
		Device:       &device,
		DefaultUser:  defaultUser,
	}, nil
}

// checkDevice checks a device's status by fingerprint (unauthenticated, for registration flow).
// This is used by clients (MCP server, frontend) to determine if device registration is needed.
func (r *Resolver) checkDevice(ctx context.Context, fingerprint string) (*generated.DeviceCheckResult, error) {
	// If auth is not enabled at all, device checks are bypassed.
	// NOTE: We return APPROVED status here to indicate that no device registration
	// or approval is required because authentication is globally disabled. This does NOT
	// mean that a specific device record has been approved; in this case, Device is nil
	// and callers should interpret this as "device checks not applicable".
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return &generated.DeviceCheckResult{
			Status:  generated.DeviceStatusApproved,
			Device:  nil,
			Message: stringPtr("Authentication is disabled - device checks are bypassed and all devices have access"),
		}, nil
	}

	// If device authentication is disabled, we also bypass per-device checks.
	// NOTE: We return APPROVED status to indicate that no device registration
	// flow is required and access should be controlled via standard authentication
	// only. Device will be nil to indicate that no device-specific record was checked.
	if !r.AuthService.IsDeviceAuthEnabled() {
		return &generated.DeviceCheckResult{
			Status:  generated.DeviceStatusApproved,
			Device:  nil,
			Message: stringPtr("Device authentication is disabled - device checks are bypassed; use standard authentication"),
		}, nil
	}

	var device models.Device
	err := r.db.WithContext(ctx).Where("fingerprint = ?", fingerprint).First(&device).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Device not found - client should register
			return &generated.DeviceCheckResult{
				Status:  generated.DeviceStatusPending, // Return PENDING to indicate registration needed
				Device:  nil,
				Message: stringPtr("Device not registered - please register this device"),
			}, nil
		}
		return nil, err
	}

	// Map database status to GraphQL enum
	var status generated.DeviceStatus
	var message string
	switch device.Status {
	case models.DeviceStatusApproved:
		status = generated.DeviceStatusApproved
		message = "Device is approved"
	case models.DeviceStatusPending:
		status = generated.DeviceStatusPending
		message = "Device is pending approval"
	case models.DeviceStatusRevoked:
		status = generated.DeviceStatusRevoked
		message = "Device access has been revoked"
	default:
		status = generated.DeviceStatusPending
		message = "Unknown device status"
	}

	return &generated.DeviceCheckResult{
		Status:  status,
		Device:  &device,
		Message: stringPtr(message),
	}, nil
}

// registerDevice registers a new device for device-based auth (unauthenticated).
func (r *Resolver) registerDevice(ctx context.Context, fingerprint string, name string) (*generated.DeviceRegistrationResult, error) {
	// If auth or device auth is not enabled, return success (no registration needed)
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return &generated.DeviceRegistrationResult{
			Success: true,
			Device:  nil,
			Message: "Authentication is disabled - device registration not required",
		}, nil
	}

	if !r.AuthService.IsDeviceAuthEnabled() {
		return &generated.DeviceRegistrationResult{
			Success: false,
			Device:  nil,
			Message: "Device authentication is not enabled",
		}, nil
	}

	// Validate input
	if fingerprint == "" {
		return &generated.DeviceRegistrationResult{
			Success: false,
			Device:  nil,
			Message: "Fingerprint is required",
		}, nil
	}
	if name == "" {
		return &generated.DeviceRegistrationResult{
			Success: false,
			Device:  nil,
			Message: "Device name is required",
		}, nil
	}

	// Check if device already exists
	var existingDevice models.Device
	err := r.db.WithContext(ctx).Where("fingerprint = ?", fingerprint).First(&existingDevice).Error
	if err == nil {
		// Device already exists
		return existingDeviceResult(&existingDevice), nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	// Create new device with PENDING status
	device := models.Device{
		ID:          cuid.New(),
		Name:        name,
		Fingerprint: fingerprint,
		Status:      models.DeviceStatusPending,
		Permissions: models.DevicePermissionsReadOnly,
		DefaultRole: "PLAYER",
	}

	// The pre-check above and this INSERT are not atomic. When two clients
	// register the same fingerprint at the same moment (for example two MCP
	// processes starting together, lacylights-mcp#206 and #210), both can pass
	// the pre-check and the loser's plain INSERT used to fail with a UNIQUE
	// constraint error. ON CONFLICT(fingerprint) DO NOTHING makes the loser's
	// INSERT a no-op instead; it then re-reads and returns the winning row,
	// exactly as if its pre-check had found it.
	result := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "fingerprint"}}, DoNothing: true}).
		Create(&device)
	if result.Error != nil {
		return nil, fmt.Errorf("failed to register device: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		var winner models.Device
		if err := r.db.WithContext(ctx).Where("fingerprint = ?", fingerprint).First(&winner).Error; err != nil {
			return nil, fmt.Errorf("failed to register device: %w", err)
		}
		return existingDeviceResult(&winner), nil
	}

	return &generated.DeviceRegistrationResult{
		Success: true,
		Device:  &device,
		Message: "Device registered successfully. Please wait for admin approval.",
	}, nil
}

// existingDeviceResult builds the registerDevice result for a fingerprint that
// is already registered, whether found by the pre-check or after losing a
// concurrent INSERT race.
func existingDeviceResult(d *models.Device) *generated.DeviceRegistrationResult {
	return &generated.DeviceRegistrationResult{
		Success: true,
		Device:  d,
		Message: fmt.Sprintf("Device already registered with status: %s", d.Status),
	}
}

// approveDevice approves a pending device (admin only).
// If defaultUserID is provided, it is set as the device's default user for device-only auth.
// Uses column-level updates to avoid GORM nulling foreign keys when relation objects aren't loaded.
func (r *Resolver) approveDevice(ctx context.Context, deviceID string, permissions generated.DevicePermissions, defaultUserID *string) (*models.Device, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	var device models.Device
	if err := r.db.WithContext(ctx).First(&device, "id = ?", deviceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrDeviceNotFound
		}
		return nil, err
	}

	// Only allow approving devices that are in PENDING status
	if device.Status != models.DeviceStatusPending {
		return nil, fmt.Errorf("device must be in PENDING status to be approved (current status: %s)", device.Status)
	}

	// Build column-level updates
	now := time.Now()
	updates := map[string]interface{}{
		"status":        models.DeviceStatusApproved,
		"is_authorized": true,
		"permissions":   string(permissions),
		"approved_at":   now,
	}

	// Get the approving user's ID from context if available
	userID := middleware.GetUserIDFromContext(ctx)
	if userID != "" {
		updates["approved_by"] = userID
	}

	// If a default user ID is provided, validate it exists
	if defaultUserID != nil && *defaultUserID != "" {
		var user models.User
		if err := r.db.WithContext(ctx).First(&user, "id = ?", *defaultUserID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, fmt.Errorf("default user not found: %s", *defaultUserID)
			}
			return nil, fmt.Errorf("failed to verify default user: %w", err)
		}
		updates["default_user_id"] = *defaultUserID
	}

	if err := r.db.WithContext(ctx).Model(&device).Updates(updates).Error; err != nil {
		return nil, err
	}

	// Reload with relations to return complete data
	if err := r.db.WithContext(ctx).
		Preload("DefaultUser").
		Preload("ApprovedBy").
		First(&device, "id = ?", deviceID).Error; err != nil {
		return nil, err
	}

	return &device, nil
}

// updateDevice updates a device's fields (admin only).
// Uses column-level updates to avoid GORM nulling foreign keys when relation objects aren't loaded.
func (r *Resolver) updateDevice(ctx context.Context, id string, input generated.UpdateDeviceInput) (*models.Device, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	var device models.Device
	if err := r.db.WithContext(ctx).First(&device, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrDeviceNotFound
		}
		return nil, err
	}

	updates := map[string]interface{}{}

	if input.Name.IsSet() && input.Name.Value() != nil {
		updates["name"] = *input.Name.Value()
	}

	if input.DefaultUserID.IsSet() {
		if input.DefaultUserID.Value() != nil && *input.DefaultUserID.Value() != "" {
			// Validate that the user exists
			var user models.User
			if err := r.db.WithContext(ctx).First(&user, "id = ?", *input.DefaultUserID.Value()).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil, fmt.Errorf("default user not found: %s", *input.DefaultUserID.Value())
				}
				return nil, fmt.Errorf("failed to verify default user: %w", err)
			}
			updates["default_user_id"] = *input.DefaultUserID.Value()
		} else {
			// Explicitly set to null to clear the default user
			updates["default_user_id"] = nil
		}
	}

	if input.DefaultRole.IsSet() && input.DefaultRole.Value() != nil {
		updates["default_role"] = string(*input.DefaultRole.Value())
	}

	if input.IsAuthorized.IsSet() && input.IsAuthorized.Value() != nil {
		isAuthorized := *input.IsAuthorized.Value()
		updates["is_authorized"] = isAuthorized
		// Keep status in sync with is_authorized to preserve the invariant
		// that is_authorized == (status == APPROVED).
		if isAuthorized {
			updates["status"] = models.DeviceStatusApproved
			// Populate approval metadata when transitioning to authorized,
			// consistent with approveDevice and maintaining an audit trail.
			if !device.IsAuthorized {
				updates["approved_at"] = time.Now()
				userID := middleware.GetUserIDFromContext(ctx)
				if userID != "" {
					updates["approved_by"] = userID
				}
			}
		} else {
			updates["status"] = models.DeviceStatusRevoked
		}
	}

	if input.Permissions.IsSet() && input.Permissions.Value() != nil {
		updates["permissions"] = string(*input.Permissions.Value())
	}

	if len(updates) == 0 {
		// No updates to apply, reload with relations and return current device
		if err := r.db.WithContext(ctx).Preload("DefaultUser").Preload("ApprovedBy").First(&device, "id = ?", id).Error; err != nil {
			return nil, err
		}
		return &device, nil
	}

	if err := r.db.WithContext(ctx).Model(&device).Updates(updates).Error; err != nil {
		return nil, err
	}

	// Reload with relations to return complete data
	if err := r.db.WithContext(ctx).Preload("DefaultUser").Preload("ApprovedBy").First(&device, "id = ?", id).Error; err != nil {
		return nil, err
	}

	return &device, nil
}

// revokeDeviceAuth revokes a device's authorization (admin only).
// Uses column-level updates to avoid GORM nulling foreign keys when relation objects aren't loaded.
func (r *Resolver) revokeDeviceAuth(ctx context.Context, deviceID string) (*models.Device, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	var device models.Device
	if err := r.db.WithContext(ctx).First(&device, "id = ?", deviceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrDeviceNotFound
		}
		return nil, err
	}

	// Use column-level updates to preserve foreign keys (e.g. default_user_id)
	updates := map[string]interface{}{
		"status":        models.DeviceStatusRevoked,
		"is_authorized": false,
	}

	if err := r.db.WithContext(ctx).Model(&device).Updates(updates).Error; err != nil {
		return nil, err
	}

	// Reload with relations to return complete data
	if err := r.db.WithContext(ctx).Preload("DefaultUser").Preload("ApprovedBy").First(&device, "id = ?", deviceID).Error; err != nil {
		return nil, err
	}

	return &device, nil
}

// updateDevicePermissions updates a device's permissions (admin only).
// Uses column-level updates to avoid GORM nulling foreign keys when relation objects aren't loaded.
func (r *Resolver) updateDevicePermissions(ctx context.Context, deviceID string, permissions generated.DevicePermissions) (*models.Device, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return nil, err
	}

	var device models.Device
	if err := r.db.WithContext(ctx).First(&device, "id = ?", deviceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrDeviceNotFound
		}
		return nil, err
	}

	updates := map[string]interface{}{
		"permissions": string(permissions),
	}

	if err := r.db.WithContext(ctx).Model(&device).Updates(updates).Error; err != nil {
		return nil, err
	}

	// Reload with relations to return complete data
	if err := r.db.WithContext(ctx).Preload("DefaultUser").Preload("ApprovedBy").First(&device, "id = ?", deviceID).Error; err != nil {
		return nil, err
	}

	return &device, nil
}

// maskedDeviceFingerprint replaces a device fingerprint the caller may not see.
const maskedDeviceFingerprint = "********"

// visibleDeviceFingerprint returns the fingerprint of device to a system admin and
// to the device itself, and the mask to everyone else. With auth off, every caller
// counts as an admin. The mask is a non-null string because the field is String!.
func (r *Resolver) visibleDeviceFingerprint(ctx context.Context, device *models.Device) string {
	if r.requireAdmin(ctx) == nil {
		return device.Fingerprint
	}
	if caller := middleware.GetDeviceFromContext(ctx); caller != nil && caller.ID == device.ID {
		return device.Fingerprint
	}
	return maskedDeviceFingerprint
}

// Session management

// revokeSession revokes a specific session (admin only).
func (r *Resolver) revokeSession(ctx context.Context, sessionID string) (bool, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return false, err
	}

	if r.AuthService == nil {
		return false, ErrAuthNotEnabled
	}

	if err := r.AuthService.Logout(ctx, sessionID); err != nil {
		return false, err
	}

	return true, nil
}

// revokeAllUserSessions revokes all sessions for a user (admin only).
func (r *Resolver) revokeAllUserSessions(ctx context.Context, userID string) (bool, error) {
	if err := r.requireAdmin(ctx); err != nil {
		return false, err
	}

	if r.AuthService == nil {
		return false, ErrAuthNotEnabled
	}

	if err := r.AuthService.LogoutAll(ctx, userID); err != nil {
		return false, err
	}

	return true, nil
}

// Helper functions

// requireAdmin checks if the current user is an admin.
func (r *Resolver) requireAdmin(ctx context.Context) error {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		// If auth is disabled, allow all operations
		return nil
	}

	if !middleware.IsAuthenticated(ctx) {
		return ErrNotAuthenticated
	}

	if !middleware.IsAdmin(ctx) {
		return ErrNotAuthorized
	}

	return nil
}

// requireGroupAccess checks if the user has access to a group.
// Returns nil if auth is disabled (all access allowed).
func (r *Resolver) requireGroupAccess(ctx context.Context, groupID string) error {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return nil
	}

	if !middleware.IsAuthenticated(ctx) {
		return ErrNotAuthenticated
	}

	// System admins have access to all groups
	if middleware.IsAdmin(ctx) {
		return nil
	}

	if !middleware.IsGroupMember(ctx, groupID) {
		return ErrNotAuthorized
	}

	return nil
}

// requireGroupAdmin checks if the user is a group admin or system admin.
// Returns nil if auth is disabled.
func (r *Resolver) requireGroupAdmin(ctx context.Context, groupID string) error {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return nil
	}

	if !middleware.IsAuthenticated(ctx) {
		return ErrNotAuthenticated
	}

	// System admins have admin access to all groups
	if middleware.IsAdmin(ctx) {
		return nil
	}

	if !middleware.IsGroupAdmin(ctx, groupID) {
		return ErrNotAuthorized
	}

	return nil
}

// ensureProjectAccess checks if the user has access to a project by verifying
// the project's group is in the user's accessible groups.
// Returns nil if auth is disabled.
func (r *Resolver) ensureProjectAccess(ctx context.Context, projectID string) error {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return nil
	}

	if !middleware.IsAuthenticated(ctx) {
		return ErrNotAuthenticated
	}

	// System admins have access to all projects
	if middleware.IsAdmin(ctx) {
		return nil
	}

	// Load the project to check its group
	project, err := r.ProjectRepo.FindByID(ctx, projectID)
	if err != nil {
		return err
	}
	if project == nil {
		return fmt.Errorf("project not found")
	}

	// Projects without a group are only accessible to system admins when auth is enabled.
	// This prevents orphaned projects from leaking across tenants.
	if project.GroupID == nil {
		return ErrNotAuthorized
	}

	if !middleware.IsGroupMember(ctx, *project.GroupID) {
		return ErrNotAuthorized
	}

	return nil
}

// getAccessibleGroupIDs returns the group IDs the current user can access.
// System admins get all groups. Regular users get their membership groups.
// Returns nil (no filtering) if auth is disabled.
func (r *Resolver) getAccessibleGroupIDs(ctx context.Context) ([]string, error) {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return nil, nil // nil means no filtering
	}

	if !middleware.IsAuthenticated(ctx) {
		return nil, ErrNotAuthenticated
	}

	// System admins see all groups
	if middleware.IsAdmin(ctx) {
		return nil, nil // nil means no filtering
	}

	return middleware.GetUserGroupIDs(ctx), nil
}

// projectForBackReference resolves a `project: Project!` back-reference field
// (for example Look.project) with tenant isolation.
//
// With auth disabled, or for a system admin, it behaves exactly like
// ProjectRepo.FindByID (a missing or soft-deleted project yields nil, nil).
// With auth enabled it returns ErrNotAuthenticated for an unauthenticated
// caller and ErrNotAuthorized when the project is not accessible to the
// caller's groups (including missing, soft-deleted and group-less projects).
// An empty, non-nil group list never bypasses the check.
func (r *Resolver) projectForBackReference(ctx context.Context, projectID string) (*models.Project, error) {
	groupIDs, err := r.getAccessibleGroupIDs(ctx)
	if err != nil {
		return nil, err
	}
	if groupIDs == nil {
		return r.ProjectRepo.FindByID(ctx, projectID)
	}

	project, err := r.ProjectRepo.FindByIDWithGroupCheck(ctx, projectID, groupIDs)
	if err != nil {
		return nil, err
	}
	if project == nil {
		return nil, ErrNotAuthorized
	}
	return project, nil
}

// toAuthUser converts a User model to an AuthUser response.
func (r *Resolver) toAuthUser(user *models.User) *generated.AuthUser {
	if user == nil {
		return nil
	}

	var lastLoginAt *string
	if user.LastLoginAt != nil {
		formatted := user.LastLoginAt.UTC().Format("2006-01-02T15:04:05.000Z")
		lastLoginAt = &formatted
	}

	return &generated.AuthUser{
		ID:            user.ID,
		Email:         user.Email,
		Name:          user.Name,
		Phone:         user.Phone,
		Role:          generated.UserRole(user.Role),
		EmailVerified: user.EmailVerified,
		PhoneVerified: user.PhoneVerified,
		IsActive:      user.IsActive,
		CreatedAt:     user.CreatedAt.UTC().Format("2006-01-02T15:04:05.000Z"),
		UpdatedAt:     user.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000Z"),
		LastLoginAt:   lastLoginAt,
		Groups:        nil,        // Groups will be populated by field resolver if queried
		Permissions:   []string{}, // TODO: Compute permissions from groups
	}
}
