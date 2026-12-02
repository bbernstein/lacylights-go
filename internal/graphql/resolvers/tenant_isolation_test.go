package resolvers

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"
	"github.com/lucsky/cuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/auth/session"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/middleware"
)

// =============================================================================
// Tenant isolation for lookBoard(id), lookBoardsByIds and the `project: Project!`
// back-references (go#123).
// =============================================================================

// tenantFixtures holds the seeded groups, projects and contexts shared by the
// tenant isolation tests.
type tenantFixtures struct {
	g1, g2 string
	p1     *models.Project // GroupID = g1
	p0     *models.Project // orphan: GroupID = nil

	outsider context.Context // member of g2 only
	member   context.Context // member of g1
	admin    context.Context // system admin
	anon     context.Context // no session, no device
	device   context.Context // device authenticated, member of g1
	nogroups context.Context // non-admin session with no group memberships
}

func seedTenantFixtures(t *testing.T, r *Resolver) *tenantFixtures {
	t.Helper()
	bg := context.Background()

	f := &tenantFixtures{g1: cuid.New(), g2: cuid.New()}
	createParentGroups(t, r.db, f.g1, f.g2) // parent rows (foreign keys are enforced)
	f.p1 = &models.Project{Name: "P1", GroupID: &f.g1}
	require.NoError(t, r.ProjectRepo.Create(bg, f.p1))
	f.p0 = &models.Project{Name: "P0"}
	require.NoError(t, r.ProjectRepo.Create(bg, f.p0))

	f.outsider = createMemberContext("outsider", "o@test.com", f.g2)
	f.member = createMemberContext("member", "m@test.com", f.g1)
	f.admin = createAdminContext()
	f.anon = bg

	f.device = context.WithValue(bg, middleware.ContextKeyDevice, &models.Device{ID: "dev-1"})
	f.device = context.WithValue(f.device, middleware.ContextKeyUserGroups,
		[]middleware.UserGroupMembership{{GroupID: f.g1, Role: "MEMBER"}})

	f.nogroups = context.WithValue(bg, middleware.ContextKeySession,
		&session.CachedSession{UserID: "lonely", Role: "USER", SessionID: "s"})
	f.nogroups = context.WithValue(f.nogroups, middleware.ContextKeyUserRole, "USER")

	return f
}

type backRefFunc func(ctx context.Context, pid string) (*models.Project, error)

// projectBackReferences returns the 7 `project: Project!` back-reference
// resolvers, keyed by the GraphQL type that owns the field.
func projectBackReferences(r *Resolver) []struct {
	name string
	fn   backRefFunc
} {
	return []struct {
		name string
		fn   backRefFunc
	}{
		{"CueList", func(ctx context.Context, pid string) (*models.Project, error) {
			return (&cueListResolver{r}).Project(ctx, &models.CueList{ProjectID: pid})
		}},
		{"FixtureGroup", func(ctx context.Context, pid string) (*models.Project, error) {
			return (&fixtureGroupResolver{r}).Project(ctx, &models.FixtureGroup{ProjectID: pid})
		}},
		{"FixtureInstance", func(ctx context.Context, pid string) (*models.Project, error) {
			return (&fixtureInstanceResolver{r}).Project(ctx, &models.FixtureInstance{ProjectID: pid})
		}},
		{"Look", func(ctx context.Context, pid string) (*models.Project, error) {
			return (&lookResolver{r}).Project(ctx, &models.Look{ProjectID: pid})
		}},
		{"LookBoard", func(ctx context.Context, pid string) (*models.Project, error) {
			return (&lookBoardResolver{r}).Project(ctx, &models.LookBoard{ProjectID: pid})
		}},
		{"PreviewSession", func(ctx context.Context, pid string) (*models.Project, error) {
			return (&previewSessionResolver{r}).Project(ctx, &models.PreviewSession{ProjectID: pid})
		}},
		{"ProjectUser", func(ctx context.Context, pid string) (*models.Project, error) {
			return (&projectUserResolver{r}).Project(ctx, &models.ProjectUser{ProjectID: pid})
		}},
	}
}

func TestProjectBackReferences_TenantIsolation(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	f := seedTenantFixtures(t, r)

	for _, br := range projectBackReferences(r) {
		t.Run(br.name, func(t *testing.T) {
			t.Run("outsider", func(t *testing.T) {
				p, err := br.fn(f.outsider, f.p1.ID)
				assert.ErrorIs(t, err, ErrNotAuthorized)
				assert.Nil(t, p)
			})
			t.Run("anon", func(t *testing.T) {
				p, err := br.fn(f.anon, f.p1.ID)
				assert.ErrorIs(t, err, ErrNotAuthenticated)
				assert.Nil(t, p)
			})
			t.Run("member", func(t *testing.T) {
				p, err := br.fn(f.member, f.p1.ID)
				require.NoError(t, err)
				require.NotNil(t, p)
				assert.Equal(t, f.p1.ID, p.ID)
			})
			t.Run("device", func(t *testing.T) {
				p, err := br.fn(f.device, f.p1.ID)
				require.NoError(t, err)
				require.NotNil(t, p)
				assert.Equal(t, f.p1.ID, p.ID)
			})
			t.Run("admin", func(t *testing.T) {
				p, err := br.fn(f.admin, f.p1.ID)
				require.NoError(t, err)
				require.NotNil(t, p)
				assert.Equal(t, f.p1.ID, p.ID)
			})
			t.Run("member_orphan", func(t *testing.T) {
				p, err := br.fn(f.member, f.p0.ID)
				assert.ErrorIs(t, err, ErrNotAuthorized)
				assert.Nil(t, p)
			})
			t.Run("admin_orphan", func(t *testing.T) {
				p, err := br.fn(f.admin, f.p0.ID)
				require.NoError(t, err)
				require.NotNil(t, p)
				assert.Equal(t, f.p0.ID, p.ID)
			})
			t.Run("nogroups", func(t *testing.T) {
				p, err := br.fn(f.nogroups, f.p1.ID)
				assert.ErrorIs(t, err, ErrNotAuthorized)
				assert.Nil(t, p)
			})
		})
	}
}

func TestProjectBackReferences_AuthDisabledUnchanged(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, false)
	defer cleanup()
	f := seedTenantFixtures(t, r)

	for _, br := range projectBackReferences(r) {
		t.Run(br.name, func(t *testing.T) {
			p, err := br.fn(f.anon, f.p1.ID)
			require.NoError(t, err)
			require.NotNil(t, p)
			assert.Equal(t, f.p1.ID, p.ID)

			p, err = br.fn(f.anon, "missing-id")
			assert.NoError(t, err)
			assert.Nil(t, p)
		})
	}
}

func TestLookBoardQuery_TenantIsolation(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	f := seedTenantFixtures(t, r)
	q := r.Query().(*queryResolver)

	b1 := &models.LookBoard{Name: "B1", ProjectID: f.p1.ID}
	require.NoError(t, r.LookBoardRepo.Create(context.Background(), b1))

	t.Run("outsider", func(t *testing.T) {
		b, err := q.LookBoard(f.outsider, b1.ID)
		assert.NoError(t, err)
		assert.Nil(t, b)
	})
	t.Run("anon", func(t *testing.T) {
		b, err := q.LookBoard(f.anon, b1.ID)
		assert.ErrorIs(t, err, ErrNotAuthenticated)
		assert.Nil(t, b)
	})
	t.Run("anon_missing", func(t *testing.T) {
		b, err := q.LookBoard(f.anon, "missing")
		assert.ErrorIs(t, err, ErrNotAuthenticated)
		assert.Nil(t, b)
	})
	t.Run("member", func(t *testing.T) {
		b, err := q.LookBoard(f.member, b1.ID)
		require.NoError(t, err)
		require.NotNil(t, b)
		assert.Equal(t, b1.ID, b.ID)
	})
	t.Run("member_missing", func(t *testing.T) {
		b, err := q.LookBoard(f.member, "missing")
		assert.NoError(t, err)
		assert.Nil(t, b)
	})
	t.Run("admin", func(t *testing.T) {
		b, err := q.LookBoard(f.admin, b1.ID)
		require.NoError(t, err)
		require.NotNil(t, b)
		assert.Equal(t, b1.ID, b.ID)
	})
	t.Run("nogroups", func(t *testing.T) {
		b, err := q.LookBoard(f.nogroups, b1.ID)
		assert.NoError(t, err)
		assert.Nil(t, b)
	})
	// A board whose project (owned by G1) is soft-deleted.
	g := f.g1
	p3 := &models.Project{Name: "P3", GroupID: &g}
	require.NoError(t, r.ProjectRepo.Create(context.Background(), p3))
	b3 := &models.LookBoard{Name: "B3", ProjectID: p3.ID}
	require.NoError(t, r.LookBoardRepo.Create(context.Background(), b3))
	require.NoError(t, r.db.Model(&models.Project{}).Where("id = ?", p3.ID).
		Update("deleted_at", time.Now()).Error)

	t.Run("admin_soft_deleted_project_still_returned", func(t *testing.T) {
		// Guards the "no project lookup when groupIDs == nil" rule: an admin
		// (like auth-off) still gets a board whose project is soft-deleted.
		b, err := q.LookBoard(f.admin, b3.ID)
		require.NoError(t, err)
		require.NotNil(t, b)
		assert.Equal(t, b3.ID, b.ID)
	})
	t.Run("member_soft_deleted_project_hidden", func(t *testing.T) {
		b, err := q.LookBoard(f.member, b3.ID)
		assert.NoError(t, err)
		assert.Nil(t, b)
	})

	t.Run("auth_off", func(t *testing.T) {
		r2, cleanup2 := setupGroupAdminTestResolver(t, false)
		defer cleanup2()
		f2 := seedTenantFixtures(t, r2)
		q2 := r2.Query().(*queryResolver)
		b := &models.LookBoard{Name: "B1", ProjectID: f2.p1.ID}
		require.NoError(t, r2.LookBoardRepo.Create(context.Background(), b))

		got, err := q2.LookBoard(f2.anon, b.ID)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, b.ID, got.ID)

		got, err = q2.LookBoard(f2.anon, "missing")
		assert.NoError(t, err)
		assert.Nil(t, got)
	})
}

func lookBoardIDs(boards []*models.LookBoard) []string {
	ids := make([]string, 0, len(boards))
	for _, b := range boards {
		ids = append(ids, b.ID)
	}
	return ids
}

func TestLookBoardsByIds_TenantIsolation(t *testing.T) {
	seed := func(t *testing.T, r *Resolver) (*tenantFixtures, *models.LookBoard, *models.LookBoard) {
		t.Helper()
		f := seedTenantFixtures(t, r)
		p2 := &models.Project{Name: "P2", GroupID: &f.g2}
		require.NoError(t, r.ProjectRepo.Create(context.Background(), p2))
		b1 := &models.LookBoard{Name: "B1", ProjectID: f.p1.ID}
		require.NoError(t, r.LookBoardRepo.Create(context.Background(), b1))
		b2 := &models.LookBoard{Name: "B2", ProjectID: p2.ID}
		require.NoError(t, r.LookBoardRepo.Create(context.Background(), b2))
		return f, b1, b2
	}

	t.Run("auth_on", func(t *testing.T) {
		r, cleanup := setupGroupAdminTestResolver(t, true)
		defer cleanup()
		f, b1, b2 := seed(t, r)
		q := r.Query().(*queryResolver)
		ids := []string{b2.ID, "missing", b1.ID}

		t.Run("member", func(t *testing.T) {
			got, err := q.LookBoardsByIds(f.member, ids)
			require.NoError(t, err)
			assert.Equal(t, []string{b1.ID}, lookBoardIDs(got))
		})
		t.Run("outsider", func(t *testing.T) {
			got, err := q.LookBoardsByIds(f.outsider, ids)
			require.NoError(t, err)
			assert.Equal(t, []string{b2.ID}, lookBoardIDs(got))
		})
		t.Run("admin", func(t *testing.T) {
			got, err := q.LookBoardsByIds(f.admin, ids)
			require.NoError(t, err)
			assert.Equal(t, []string{b2.ID, b1.ID}, lookBoardIDs(got))
		})
		t.Run("nogroups", func(t *testing.T) {
			got, err := q.LookBoardsByIds(f.nogroups, ids)
			require.NoError(t, err)
			assert.Empty(t, got)
		})
		t.Run("anon", func(t *testing.T) {
			got, err := q.LookBoardsByIds(f.anon, ids)
			assert.ErrorIs(t, err, ErrNotAuthenticated)
			assert.Nil(t, got)
		})
	})

	t.Run("auth_off", func(t *testing.T) {
		r, cleanup := setupGroupAdminTestResolver(t, false)
		defer cleanup()
		f, b1, b2 := seed(t, r)
		q := r.Query().(*queryResolver)

		got, err := q.LookBoardsByIds(f.anon, []string{b2.ID, "missing", b1.ID})
		require.NoError(t, err)
		assert.Equal(t, []string{b2.ID, b1.ID}, lookBoardIDs(got))
	})
}

func TestTenantIsolation_ProjectLookupErrorFailsClosed(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	f := seedTenantFixtures(t, r)
	q := r.Query().(*queryResolver)

	b1 := &models.LookBoard{Name: "B1", ProjectID: f.p1.ID}
	require.NoError(t, r.LookBoardRepo.Create(context.Background(), b1))

	// Fail every query against the projects table from here on.
	require.NoError(t, r.db.Callback().Query().Before("gorm:query").Register("test:fail_projects", func(tx *gorm.DB) {
		if tx.Statement.Table == "projects" {
			_ = tx.AddError(errors.New("db down"))
		}
	}))
	t.Cleanup(func() {
		_ = r.db.Callback().Query().Remove("test:fail_projects")
	})

	t.Run("lookBoardsByIds_member", func(t *testing.T) {
		got, err := q.LookBoardsByIds(f.member, []string{b1.ID})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "db down")
		assert.Nil(t, got)
	})
	t.Run("lookBoard_member", func(t *testing.T) {
		got, err := q.LookBoard(f.member, b1.ID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "db down")
		assert.Nil(t, got)
	})
	t.Run("backReference_member", func(t *testing.T) {
		got, err := (&lookBoardResolver{r}).Project(f.member, &models.LookBoard{ProjectID: f.p1.ID})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "db down")
		assert.Nil(t, got)
	})
	t.Run("lookBoard_admin_no_project_lookup", func(t *testing.T) {
		got, err := q.LookBoard(f.admin, b1.ID)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, b1.ID, got.ID)
	})
}

func TestTenantIsolation_GraphQL_EndToEnd(t *testing.T) {
	c, r, cleanup := testSetup(t)
	defer cleanup()

	authService, err := auth.NewService(auth.Config{
		DB:                   r.db,
		JWTSecret:            "test-secret-key-at-least-32-bytes",
		JWTIssuer:            "test",
		JWTAccessTokenTTL:    15 * time.Minute,
		JWTRefreshTokenTTL:   7 * 24 * time.Hour,
		SessionDurationHours: 168,
		CacheMaxSize:         1000,
		CacheTTL:             5 * time.Minute,
		PasswordMinLength:    8,
		Enabled:              true,
		DeviceAuthEnabled:    true,
	})
	require.NoError(t, err)
	r.SetAuthService(authService)

	f := seedTenantFixtures(t, r)
	b1 := &models.LookBoard{Name: "B1", ProjectID: f.p1.ID}
	require.NoError(t, r.LookBoardRepo.Create(context.Background(), b1))
	l1 := &models.Look{Name: "L1", ProjectID: f.p1.ID}
	require.NoError(t, r.LookRepo.Create(context.Background(), l1))

	withCtx := func(ctx context.Context) client.Option {
		return func(bd *client.Request) { bd.HTTP = bd.HTTP.WithContext(ctx) }
	}

	t.Run("outsider_lookBoard_is_null", func(t *testing.T) {
		var resp struct {
			LookBoard *struct {
				ID string `json:"id"`
			} `json:"lookBoard"`
		}
		err := c.Post(`query($b: ID!) { lookBoard(id: $b) { id project { id looks { id } } } }`,
			&resp, client.Var("b", b1.ID), withCtx(f.outsider))
		require.NoError(t, err)
		assert.Nil(t, resp.LookBoard)
	})

	t.Run("outsider_look_project_not_authorized", func(t *testing.T) {
		var resp map[string]any
		err := c.Post(`query($l: ID!) { look(id: $l) { id project { id } } }`,
			&resp, client.Var("l", l1.ID), withCtx(f.outsider))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not authorized")
	})

	t.Run("member_lookBoard_project_lookBoards", func(t *testing.T) {
		var resp struct {
			LookBoard *struct {
				ID      string `json:"id"`
				Project struct {
					ID         string `json:"id"`
					LookBoards []struct {
						ID string `json:"id"`
					} `json:"lookBoards"`
				} `json:"project"`
			} `json:"lookBoard"`
		}
		err := c.Post(`query($b: ID!) { lookBoard(id: $b) { id project { id lookBoards { id } } } }`,
			&resp, client.Var("b", b1.ID), withCtx(f.member))
		require.NoError(t, err)
		require.NotNil(t, resp.LookBoard)
		assert.Equal(t, f.p1.ID, resp.LookBoard.Project.ID)
		boardIDs := make([]string, 0, len(resp.LookBoard.Project.LookBoards))
		for _, b := range resp.LookBoard.Project.LookBoards {
			boardIDs = append(boardIDs, b.ID)
		}
		assert.Contains(t, boardIDs, b1.ID)
	})

	t.Run("member_project_looks_project", func(t *testing.T) {
		var resp struct {
			Project *struct {
				Looks []struct {
					Project struct {
						ID string `json:"id"`
					} `json:"project"`
				} `json:"looks"`
			} `json:"project"`
		}
		err := c.Post(`query($p: ID!) { project(id: $p) { looks { project { id } } } }`,
			&resp, client.Var("p", f.p1.ID), withCtx(f.member))
		require.NoError(t, err)
		require.NotNil(t, resp.Project)
		require.Len(t, resp.Project.Looks, 1)
		assert.Equal(t, f.p1.ID, resp.Project.Looks[0].Project.ID)
	})
}
