package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// newRegTestService builds an enabled auth service with the same settings as
// TestRegister, plus the given RegistrationDisabled value.
func newRegTestService(t *testing.T, db *gorm.DB, disabled bool) *Service {
	t.Helper()
	service, err := NewService(Config{
		DB:                   db,
		JWTSecret:            "test-secret-key-at-least-32-chars",
		JWTIssuer:            "test",
		JWTAccessTokenTTL:    15 * time.Minute,
		JWTRefreshTokenTTL:   24 * time.Hour,
		Enabled:              true,
		PasswordMinLength:    8,
		RegistrationDisabled: disabled,
	})
	if err != nil {
		t.Fatalf("failed to create auth service: %v", err)
	}
	return service
}

// countRows returns the number of rows in the table for the given model.
func countRows(t *testing.T, db *gorm.DB, model interface{}) int64 {
	t.Helper()
	var n int64
	if err := db.Model(model).Count(&n).Error; err != nil {
		t.Fatalf("failed to count rows: %v", err)
	}
	return n
}

func TestIsRegistrationAllowed(t *testing.T) {
	db := setupTestDB(t)

	// Field omitted: the zero value keeps sign-up open.
	service, err := NewService(Config{
		DB:                 db,
		JWTSecret:          "test-secret-key-at-least-32-chars",
		JWTIssuer:          "test",
		JWTAccessTokenTTL:  15 * time.Minute,
		JWTRefreshTokenTTL: 24 * time.Hour,
		Enabled:            true,
	})
	if err != nil {
		t.Fatalf("failed to create auth service: %v", err)
	}
	if !service.IsRegistrationAllowed() {
		t.Error("expected registration to be allowed when RegistrationDisabled is not set")
	}

	if newRegTestService(t, db, true).IsRegistrationAllowed() {
		t.Error("expected registration to be refused when RegistrationDisabled is true")
	}
	if !newRegTestService(t, db, false).IsRegistrationAllowed() {
		t.Error("expected registration to be allowed when RegistrationDisabled is false")
	}
}

func TestRegister_Disabled_CreatesNothing(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()
	service := newRegTestService(t, db, true)

	result, err := service.Register(ctx, RegisterInput{
		Email:    "new@example.com",
		Password: "password123",
	}, nil, nil)

	if result != nil {
		t.Errorf("expected nil result when sign-up is off, got %+v", result)
	}
	if !errors.Is(err, ErrRegistrationDisabled) {
		t.Fatalf("expected ErrRegistrationDisabled, got %v", err)
	}

	tables := []struct {
		name  string
		model interface{}
	}{
		{"users", &models.User{}},
		{"user_credentials", &models.UserCredential{}},
		{"user_groups", &models.UserGroup{}},
		{"user_group_members", &models.UserGroupMember{}},
		{"sessions", &models.Session{}},
	}
	for _, tc := range tables {
		if n := countRows(t, db, tc.model); n != 0 {
			t.Errorf("expected 0 rows in %s after refused sign-up, got %d", tc.name, n)
		}
	}
}

func TestRegister_Disabled_RefusesBeforeAnyCheck(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()

	// Create an existing account while sign-up is open.
	open := newRegTestService(t, db, false)
	if _, err := open.Register(ctx, RegisterInput{
		Email:    "taken@example.com",
		Password: "password123",
	}, nil, nil); err != nil {
		t.Fatalf("setup Register failed: %v", err)
	}

	closed := newRegTestService(t, db, true)
	cases := []struct {
		name     string
		email    string
		password string
	}{
		{"email already taken", "taken@example.com", "password123"},
		{"invalid email", "not-an-email", "password123"},
		{"password too short", "x@example.com", "short"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := closed.Register(ctx, RegisterInput{
				Email:    tc.email,
				Password: tc.password,
			}, nil, nil)
			if result != nil {
				t.Errorf("expected nil result, got %+v", result)
			}
			if !errors.Is(err, ErrRegistrationDisabled) {
				t.Errorf("expected ErrRegistrationDisabled, got %v", err)
			}
		})
	}

	if n := countRows(t, db, &models.User{}); n != 1 {
		t.Errorf("expected user count to stay 1, got %d", n)
	}
}

func TestRegister_AuthOffStillAuthError(t *testing.T) {
	db := setupTestDB(t)
	service, err := NewService(Config{
		DB:                   db,
		JWTSecret:            "test-secret-key-at-least-32-chars",
		JWTIssuer:            "test",
		JWTAccessTokenTTL:    15 * time.Minute,
		JWTRefreshTokenTTL:   24 * time.Hour,
		Enabled:              false,
		RegistrationDisabled: true,
	})
	if err != nil {
		t.Fatalf("failed to create auth service: %v", err)
	}

	_, err = service.Register(context.Background(), RegisterInput{
		Email:    "new@example.com",
		Password: "password123",
	}, nil, nil)
	if !errors.Is(err, ErrAuthDisabled) {
		t.Fatalf("expected ErrAuthDisabled, got %v", err)
	}
}

func TestRegister_DefaultStillOpen(t *testing.T) {
	db := setupTestDB(t)
	service, err := NewService(Config{
		DB:                 db,
		JWTSecret:          "test-secret-key-at-least-32-chars",
		JWTIssuer:          "test",
		JWTAccessTokenTTL:  15 * time.Minute,
		JWTRefreshTokenTTL: 24 * time.Hour,
		Enabled:            true,
		PasswordMinLength:  8,
	})
	if err != nil {
		t.Fatalf("failed to create auth service: %v", err)
	}

	result, err := service.Register(context.Background(), RegisterInput{
		Email:    "new@example.com",
		Password: "password123",
	}, nil, nil)
	if err != nil {
		t.Fatalf("expected Register to succeed by default, got %v", err)
	}
	if result == nil || result.User == nil {
		t.Fatal("expected a result with a user")
	}
	if n := countRows(t, db, &models.User{}); n != 1 {
		t.Errorf("expected 1 user, got %d", n)
	}
}

func TestErrRegistrationDisabled_Message(t *testing.T) {
	want := "sign-up is turned off on this server; ask an administrator to create an account"
	if ErrRegistrationDisabled.Error() != want {
		t.Errorf("ErrRegistrationDisabled message = %q, want %q", ErrRegistrationDisabled.Error(), want)
	}
}
