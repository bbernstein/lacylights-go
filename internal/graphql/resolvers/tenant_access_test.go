package resolvers

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// tenantAccessHelper is one per-row access helper from tenant_access.go and
// the row of tenantRows it checks.
type tenantAccessHelper struct {
	name  string
	check func(ctx context.Context, id string) error
	id    func(*tenantRows) string
}

// entityHelpers returns the 9 per-row access helpers bound to r.
func entityHelpers(r *Resolver) []tenantAccessHelper {
	return []tenantAccessHelper{
		{"look", r.ensureLookAccess, func(x *tenantRows) string { return x.look.ID }},
		{"cueList", r.ensureCueListAccess, func(x *tenantRows) string { return x.cueList.ID }},
		{"cue", r.ensureCueAccess, func(x *tenantRows) string { return x.cue.ID }},
		{"fixture", r.ensureFixtureAccess, func(x *tenantRows) string { return x.fixture.ID }},
		{"lookBoard", r.ensureLookBoardAccess, func(x *tenantRows) string { return x.lookBoard.ID }},
		{"lookBoardButton", r.ensureLookBoardButtonAccess, func(x *tenantRows) string { return x.button.ID }},
		{"effect", r.ensureEffectAccess, func(x *tenantRows) string { return x.effect.ID }},
		{"previewSession", r.ensurePreviewSessionAccess, func(x *tenantRows) string { return x.previewSession.ID }},
		{"operation", r.ensureOperationAccess, func(x *tenantRows) string { return x.operation.ID }},
	}
}

func TestTenantAccess_EntityHelpers(t *testing.T) {
	w := newTenantWorld(t, true)
	w2 := newTenantWorld(t, false)
	offHelpers := entityHelpers(w2.r)

	for i, h := range entityHelpers(w.r) {
		off := offHelpers[i]
		t1Row := h.id(w.t1.rows)

		t.Run(h.name, func(t *testing.T) {
			t.Run("member", func(t *testing.T) {
				assert.NoError(t, h.check(w.t1.member, t1Row))
			})
			t.Run("device", func(t *testing.T) {
				assert.NoError(t, h.check(w.t1.device, t1Row))
			})
			t.Run("admin", func(t *testing.T) {
				assert.NoError(t, h.check(w.admin, t1Row))
			})
			t.Run("member_other_tenant", func(t *testing.T) {
				assert.ErrorIs(t, h.check(w.t1.member, h.id(w.t2.rows)), ErrNotAuthorized)
			})
			t.Run("outsider", func(t *testing.T) {
				assert.ErrorIs(t, h.check(w.t2.member, t1Row), ErrNotAuthorized)
			})
			t.Run("device_other_tenant", func(t *testing.T) {
				assert.ErrorIs(t, h.check(w.t2.device, t1Row), ErrNotAuthorized)
			})
			t.Run("nogroups", func(t *testing.T) {
				assert.ErrorIs(t, h.check(w.nogroups, t1Row), ErrNotAuthorized)
			})
			t.Run("anon", func(t *testing.T) {
				assert.ErrorIs(t, h.check(w.anon, t1Row), ErrNotAuthenticated)
			})
			t.Run("missing_same_as_outsider", func(t *testing.T) {
				outsiderErr := h.check(w.t2.member, t1Row)
				require.Error(t, outsiderErr)
				err := h.check(w.t1.member, "missing-id")
				require.ErrorIs(t, err, ErrNotAuthorized)
				assert.Equal(t, outsiderErr.Error(), err.Error())
			})
			t.Run("admin_missing", func(t *testing.T) {
				assert.NoError(t, h.check(w.admin, "missing-id"))
			})
			t.Run("orphan_member", func(t *testing.T) {
				assert.ErrorIs(t, h.check(w.t1.member, h.id(w.orphan)), ErrNotAuthorized)
			})
			t.Run("orphan_admin", func(t *testing.T) {
				assert.NoError(t, h.check(w.admin, h.id(w.orphan)))
			})
			t.Run("deleted_project_member", func(t *testing.T) {
				assert.ErrorIs(t, h.check(w.t1.member, h.id(w.deleted)), ErrNotAuthorized)
			})
			t.Run("auth_off", func(t *testing.T) {
				assert.NoError(t, off.check(w2.anon, h.id(w2.t1.rows)))
				// A real auth-off install has no groups at all.
				assert.NoError(t, off.check(w2.anon, h.id(w2.orphan)))
				assert.NoError(t, off.check(w2.anon, "missing-id"))
			})
		})
	}
}

func TestTenantAccess_NullProjectIDIsNotAuthorized(t *testing.T) {
	w := newTenantWorld(t, true)

	// A row whose project ID is NULL must give ErrNotAuthorized, the same as
	// a missing row, and not a scan error that shows the row exists.
	err := w.r.ensureRowAccess(w.t1.member, "thing", `SELECT NULL AS project_id WHERE ? <> ''`, "x")
	assert.ErrorIs(t, err, ErrNotAuthorized)
}

func TestTenantAccess_RowLookupErrorFailsClosed(t *testing.T) {
	w := newTenantWorld(t, true)

	// Fail every row read (db.Raw(...).Scan runs the Row callback chain).
	require.NoError(t, w.r.db.Callback().Row().Before("gorm:row").Register("test:fail_row_lookup", func(tx *gorm.DB) {
		_ = tx.AddError(errors.New("db down"))
	}))
	t.Cleanup(func() {
		_ = w.r.db.Callback().Row().Remove("test:fail_row_lookup")
	})

	for _, h := range entityHelpers(w.r) {
		t.Run(h.name, func(t *testing.T) {
			err := h.check(w.t1.member, h.id(w.t1.rows))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "db down")
			assert.NotErrorIs(t, err, ErrNotAuthorized)

			assert.NoError(t, h.check(w.admin, h.id(w.t1.rows)))
		})
	}
}

func TestTenantAccess_ProjectLookupErrorFailsClosed(t *testing.T) {
	w := newTenantWorld(t, true)

	// Fail every query against the projects table from here on.
	require.NoError(t, w.r.db.Callback().Query().Before("gorm:query").Register("test:fail_projects", func(tx *gorm.DB) {
		if tx.Statement.Table == "projects" {
			_ = tx.AddError(errors.New("db down"))
		}
	}))
	t.Cleanup(func() {
		_ = w.r.db.Callback().Query().Remove("test:fail_projects")
	})

	helpers := entityHelpers(w.r)
	helpers = append(helpers, tenantAccessHelper{
		"projectIncludingDeleted", w.r.ensureProjectAccessIncludingDeleted,
		func(x *tenantRows) string { return x.project.ID },
	})
	for _, h := range helpers {
		t.Run(h.name, func(t *testing.T) {
			err := h.check(w.t1.member, h.id(w.t1.rows))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "db down")
			assert.NotErrorIs(t, err, ErrNotAuthorized)

			assert.NoError(t, h.check(w.admin, h.id(w.t1.rows)))
		})
	}
}

func TestEnsureProjectAccessIncludingDeleted(t *testing.T) {
	w := newTenantWorld(t, true)
	check := w.r.ensureProjectAccessIncludingDeleted

	t.Run("own_live_project", func(t *testing.T) {
		assert.NoError(t, check(w.t1.member, w.t1.rows.project.ID))
	})
	t.Run("own_deleted_project", func(t *testing.T) {
		require.NotNil(t, w.deleted.project.DeletedAt)
		assert.NoError(t, check(w.t1.member, w.deleted.project.ID))
	})
	t.Run("other_tenant", func(t *testing.T) {
		assert.ErrorIs(t, check(w.t1.member, w.t2.rows.project.ID), ErrNotAuthorized)
	})
	t.Run("other_tenant_deleted", func(t *testing.T) {
		// restoreProject and permanentlyDeleteProject rely on this: a soft-
		// deleted g1 project stays closed to every caller outside g1.
		for name, ctx := range map[string]context.Context{
			"other-member": w.t2.member,
			"other-device": w.t2.device,
			"nogroups":     w.nogroups,
		} {
			assert.ErrorIs(t, check(ctx, w.deleted.project.ID), ErrNotAuthorized, name)
		}
	})
	t.Run("missing", func(t *testing.T) {
		assert.ErrorIs(t, check(w.t1.member, "missing-id"), ErrNotAuthorized)
	})
	t.Run("orphan_member", func(t *testing.T) {
		assert.ErrorIs(t, check(w.t1.member, w.orphan.project.ID), ErrNotAuthorized)
	})
	t.Run("orphan_admin", func(t *testing.T) {
		assert.NoError(t, check(w.admin, w.orphan.project.ID))
	})
	t.Run("anon", func(t *testing.T) {
		assert.ErrorIs(t, check(w.anon, w.t1.rows.project.ID), ErrNotAuthenticated)
	})
	t.Run("auth_off", func(t *testing.T) {
		w2 := newTenantWorld(t, false)
		assert.NoError(t, w2.r.ensureProjectAccessIncludingDeleted(w2.anon, w2.t1.rows.project.ID))
	})
}
