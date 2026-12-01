package resolvers

import (
	"context"
	"errors"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
)

// cancelledContext returns an already-cancelled context derived from ctx. The
// auth guards only read context values, so they behave the same on it, while
// an unguarded OFL import fails at once (the download honors the context)
// instead of reaching GitHub.
func cancelledContext(ctx context.Context) context.Context {
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	return cctx
}

func TestTriggerOFLImport_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)

	// Never call this as admin: that would start a real import.
	cases := []struct {
		name    string
		ctx     context.Context
		wantErr error
	}{
		{"anonymous", context.Background(), ErrNotAuthenticated},
		{"user", createUserContext("user-1", "user@test.com"), ErrNotAuthorized},
		{"operator device", createDeviceContext(models.DevicePermissionsOperator), ErrNotAuthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := m.TriggerOFLImport(cancelledContext(tc.ctx), nil)
			if res != nil {
				t.Errorf("result = %+v, want nil (guard must be a GraphQL error, not the Success:false envelope)", res)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestCancelOFLImport_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)

	ok, err := m.CancelOFLImport(context.Background())
	if ok || !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous: (%v, %v), want (false, ErrNotAuthenticated)", ok, err)
	}

	ok, err = m.CancelOFLImport(createUserContext("user-1", "user@test.com"))
	if ok || !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("user: (%v, %v), want (false, ErrNotAuthorized)", ok, err)
	}

	ok, err = m.CancelOFLImport(createAdminContext())
	if ok || err != nil {
		t.Errorf("admin: (%v, %v), want (false, nil) with no import running", ok, err)
	}
}

func TestUpdateSetting_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)
	ctx := context.Background()
	input := generated.UpdateSettingInput{Key: "auth_test_key", Value: "v1"}

	if _, err := m.UpdateSetting(context.Background(), input); !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous: err = %v, want ErrNotAuthenticated", err)
	}
	if _, err := m.UpdateSetting(createUserContext("user-1", "user@test.com"), input); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("user: err = %v, want ErrNotAuthorized", err)
	}

	setting, err := r.SettingRepo.FindByKey(ctx, "auth_test_key")
	if err != nil {
		t.Fatalf("FindByKey: %v", err)
	}
	if setting != nil {
		t.Errorf("setting written by rejected callers: %+v", setting)
	}

	if _, err := m.UpdateSetting(createAdminContext(), input); err != nil {
		t.Fatalf("admin: err = %v, want nil", err)
	}
	setting, err = r.SettingRepo.FindByKey(ctx, "auth_test_key")
	if err != nil {
		t.Fatalf("FindByKey after admin: %v", err)
	}
	if setting == nil || setting.Value != "v1" {
		t.Errorf("after admin update: setting = %+v, want value v1", setting)
	}
}

func TestUpdateRepository_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)

	// Never call this as admin: it runs the real version service.
	res, err := m.UpdateRepository(context.Background(), "auth-test-nonexistent", nil)
	if res != nil {
		t.Errorf("anonymous: result = %+v, want nil (guard must not use the UpdateResult envelope)", res)
	}
	if !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous: err = %v, want ErrNotAuthenticated", err)
	}

	res, err = m.UpdateRepository(createUserContext("user-1", "user@test.com"), "auth-test-nonexistent", nil)
	if res != nil {
		t.Errorf("user: result = %+v, want nil", res)
	}
	if !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("user: err = %v, want ErrNotAuthorized", err)
	}
}

func TestUpdateAllRepositories_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)

	// Never call this as admin: it runs the real version service.
	if _, err := m.UpdateAllRepositories(context.Background()); !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous: err = %v, want ErrNotAuthenticated", err)
	}
	if _, err := m.UpdateAllRepositories(createUserContext("user-1", "user@test.com")); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("user: err = %v, want ErrNotAuthorized", err)
	}
}

func TestAdminMutations_AuthDisabledAllowsAnonymous(t *testing.T) {
	_, r, cleanup := testSetup(t)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)
	ctx := context.Background()

	ok, err := m.CancelOFLImport(ctx)
	if ok || err != nil {
		t.Errorf("CancelOFLImport: (%v, %v), want (false, nil)", ok, err)
	}

	if _, err := m.UpdateSetting(ctx, generated.UpdateSettingInput{Key: "auth_test_key", Value: "v2"}); err != nil {
		t.Errorf("UpdateSetting: err = %v, want nil", err)
	}

	// The guard is a no-op; the cancelled import comes back as the existing
	// Success:false envelope.
	res, err := m.TriggerOFLImport(cancelledContext(ctx), nil)
	if err != nil || res == nil {
		t.Errorf("TriggerOFLImport: (%+v, %v), want envelope and nil error", res, err)
	}

	// The version service reports unsupported or an invalid repository.
	// UpdateAllRepositories is deliberately not called with auth off: on a
	// machine with the update script it would run the real update.
	upd, err := m.UpdateRepository(ctx, "auth-test-nonexistent", nil)
	if err != nil || upd == nil {
		t.Errorf("UpdateRepository: (%+v, %v), want envelope and nil error", upd, err)
	}
}
