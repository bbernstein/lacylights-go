package resolvers

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lucsky/cuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/middleware"
)

// =============================================================================
// Two-tenant test world.
//
// newTenantWorld builds on seedTenantFixtures: two user groups (g1, g2), each
// with a project that holds one row of every project-scoped kind, plus a
// project with no group (p0) and a soft-deleted project of g1, all with the
// same kinds of rows.
// =============================================================================

// tenantRows is one row of each project-scoped kind, all in one project.
type tenantRows struct {
	project        *models.Project
	fixture        *models.FixtureInstance
	look           *models.Look // one FixtureValue for fixture
	cueList        *models.CueList
	cue            *models.Cue // in cueList, uses look
	lookBoard      *models.LookBoard
	button         *models.LookBoardButton // on lookBoard, uses look
	fixtureGroup   *models.FixtureGroup    // one member: fixture
	effect         *models.Effect
	previewSession *models.PreviewSession
	operation      *models.Operation
}

// tenantSide is one tenant: a user group, its identities and its rows.
type tenantSide struct {
	groupID string
	member  context.Context // non-admin member of groupID
	device  context.Context // approved device in groupID
	rows    *tenantRows
}

// tenantWorld is the two-tenant world used by the cross-tenant runner.
type tenantWorld struct {
	*tenantFixtures
	r       *Resolver
	t1, t2  *tenantSide // t1: group g1, project p1; t2: group g2, new project p2
	orphan  *tenantRows // rows in p0 (GroupID nil)
	deleted *tenantRows // rows in a soft-deleted project of g1
}

// newTenantWorld builds a fresh two-tenant world on a new in-memory database.
func newTenantWorld(t *testing.T, authEnabled bool) *tenantWorld {
	t.Helper()
	r, cleanup := setupGroupAdminTestResolver(t, authEnabled)
	t.Cleanup(cleanup)
	require.NoError(t, r.db.AutoMigrate(&models.PreviewSession{}, &models.Operation{}, &models.OperationPointer{}))

	f := seedTenantFixtures(t, r)
	bg := context.Background()

	p2 := &models.Project{Name: "P2", GroupID: &f.g2}
	require.NoError(t, r.ProjectRepo.Create(bg, p2))
	p3 := &models.Project{Name: "P3", GroupID: &f.g1}
	require.NoError(t, r.ProjectRepo.Create(bg, p3))

	defID := cuid.New()
	require.NoError(t, r.db.Create(&models.FixtureDefinition{
		ID: defID, RefID: defID, Manufacturer: "Harness", Model: "Par", Type: "LED_PAR",
	}).Error)
	userID := cuid.New()
	createParentUser(t, r.db, userID) // owner of the preview sessions

	device2 := context.WithValue(bg, middleware.ContextKeyDevice, &models.Device{ID: "dev-2"})
	device2 = context.WithValue(device2, middleware.ContextKeyUserGroups,
		[]middleware.UserGroupMembership{{GroupID: f.g2, Role: "MEMBER"}})

	w := &tenantWorld{
		tenantFixtures: f,
		r:              r,
		t1: &tenantSide{groupID: f.g1, member: f.member, device: f.device,
			rows: seedTenantRows(t, r, f.p1, defID, userID)},
		t2: &tenantSide{groupID: f.g2, member: f.outsider, device: device2,
			rows: seedTenantRows(t, r, p2, defID, userID)},
		orphan:  seedTenantRows(t, r, f.p0, defID, userID),
		deleted: seedTenantRows(t, r, p3, defID, userID),
	}

	// Soft-delete p3, then reload it: Update does not set DeletedAt on the
	// in-memory struct.
	require.NoError(t, r.db.Model(&models.Project{}).Where("id = ?", p3.ID).Update("deleted_at", time.Now()).Error)
	reloaded, err := r.ProjectRepo.FindByIDIncludingDeleted(bg, p3.ID)
	require.NoError(t, err)
	require.NotNil(t, reloaded)
	w.deleted.project = reloaded
	return w
}

// seedTenantRows inserts one row of each project-scoped kind into project.
func seedTenantRows(t *testing.T, r *Resolver, project *models.Project, defID, userID string) *tenantRows {
	t.Helper()
	db := r.db
	create := func(v any) {
		t.Helper()
		require.NoError(t, db.Create(v).Error)
	}
	pid := project.ID
	rows := &tenantRows{project: project}

	id := cuid.New()
	rows.fixture = &models.FixtureInstance{ID: id, RefID: id, Name: "Fixture", DefinitionID: defID,
		ProjectID: pid, Universe: 1, StartChannel: 1}
	create(rows.fixture)

	id = cuid.New()
	rows.look = &models.Look{ID: id, RefID: id, Name: "Look", ProjectID: pid}
	create(rows.look)
	create(&models.FixtureValue{ID: cuid.New(), LookID: rows.look.ID, FixtureID: rows.fixture.ID, Channels: "[]"})

	rows.cueList = &models.CueList{ID: cuid.New(), Name: "Cue list", ProjectID: pid}
	create(rows.cueList)
	rows.cue = &models.Cue{ID: cuid.New(), Name: "Cue", CueNumber: 1, CueListID: rows.cueList.ID, LookID: rows.look.ID}
	create(rows.cue)

	id = cuid.New()
	rows.lookBoard = &models.LookBoard{ID: id, RefID: id, Name: "Board", ProjectID: pid}
	create(rows.lookBoard)
	rows.button = &models.LookBoardButton{ID: cuid.New(), LookBoardID: rows.lookBoard.ID, LookID: rows.look.ID}
	create(rows.button)

	id = cuid.New()
	rows.fixtureGroup = &models.FixtureGroup{ID: id, RefID: id, Name: "Group", ProjectID: pid}
	create(rows.fixtureGroup)
	create(&models.FixtureGroupMember{GroupID: rows.fixtureGroup.ID, FixtureID: rows.fixture.ID})

	rows.effect = &models.Effect{ID: cuid.New(), Name: "Effect", ProjectID: pid}
	create(rows.effect)

	rows.previewSession = &models.PreviewSession{ID: cuid.New(), ProjectID: pid, UserID: userID, IsActive: true}
	create(rows.previewSession)

	rows.operation = &models.Operation{ID: cuid.New(), ProjectID: pid, OperationType: "CREATE",
		EntityType: "Look", EntityID: rows.look.ID, Description: "Create look", Sequence: 1}
	create(rows.operation)

	return rows
}

// =============================================================================
// Cross-tenant runner.
// =============================================================================

// tenantOutcome is what a caller outside the owning group should get.
type tenantOutcome int

const (
	outcomeDenied tenantOutcome = iota // errors.Is(err, ErrNotAuthorized) and empty result
	outcomeHidden                      // err == nil and empty result
)

// Expected results, as named in problem lines.
const (
	expectAllowed         = "allowed"
	expectDenied          = "denied"
	expectHidden          = "hidden"
	expectUnauthenticated = "not authenticated"
)

func (o tenantOutcome) expect() string {
	if o == outcomeHidden {
		return expectHidden
	}
	return expectDenied
}

// crossTenantCase is one root field checked by the cross-tenant runner.
type crossTenantCase struct {
	field    string // golden key, e.g. "Query.lookBoard"
	mutates  bool   // true: every call gets a fresh world
	outsider tenantOutcome
	call     func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error)
	// unchanged runs after each call that is not allowed. It returns "" when
	// the call left the data alone, or else what changed (reported as a
	// problem). Required for Mutation rows.
	unchanged func(w *tenantWorld, rows *tenantRows) string
}

// crossTenantCases lists the root fields checked by TestCrossTenant_Runner.
// Each tenant change adds a row for every field it covers, in the same change.
func crossTenantCases() []crossTenantCase {
	q := func(w *tenantWorld) *queryResolver { return w.r.Query().(*queryResolver) }
	m := func(w *tenantWorld) *mutationResolver { return w.r.Mutation().(*mutationResolver) }
	return []crossTenantCase{
		{
			field: "Query.project", outsider: outcomeHidden,
			call: func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
				return q(w).Project(ctx, rows.project.ID)
			},
		},
		{
			field: "Query.lookBoard", outsider: outcomeHidden,
			call: func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
				return q(w).LookBoard(ctx, rows.lookBoard.ID)
			},
		},
		{
			field: "Query.lookBoardsByIds", outsider: outcomeHidden,
			call: func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
				return q(w).LookBoardsByIds(ctx, []string{rows.lookBoard.ID})
			},
		},
		{
			field: "Query.looks", outsider: outcomeDenied,
			call: func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
				// Return the list, not the page: a non-nil page with no
				// looks would count as data and hide an over-strict check.
				page, err := q(w).Looks(ctx, rows.project.ID, nil, nil, nil, nil)
				if page == nil {
					return nil, err
				}
				return page.Looks, err
			},
		},
		{
			field: "Query.fixtureGroup", outsider: outcomeDenied,
			call: func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
				return q(w).FixtureGroup(ctx, rows.fixtureGroup.ID)
			},
		},
		{
			field: "Mutation.deleteFixtureGroup", outsider: outcomeDenied, mutates: true,
			call: func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
				return m(w).DeleteFixtureGroup(ctx, rows.fixtureGroup.ID)
			},
			unchanged: tenantFixtureGroupUnchanged,
		},
	}
}

// tenantFixtureGroupUnchanged returns "" when the fixture group and its
// member row (the group's fixture) are both still there. A delete that
// clears the members before it refuses must be caught too.
func tenantFixtureGroupUnchanged(w *tenantWorld, rows *tenantRows) string {
	if msg := tenantRowMissing(w, "fixture_groups", rows.fixtureGroup.ID); msg != "" {
		return msg
	}
	var n int64
	if err := w.r.db.Table("fixture_group_members").
		Where("group_id = ? AND fixture_id = ?", rows.fixtureGroup.ID, rows.fixture.ID).
		Count(&n).Error; err != nil {
		return fmt.Sprintf("count fixture_group_members: %v", err)
	}
	if n != 1 {
		return fmt.Sprintf("fixture_group_members row for group %s is gone", rows.fixtureGroup.ID)
	}
	return ""
}

// crossTenantIdentity is one caller the runner tries, relative to the side
// that owns the rows. want is the expected result on the owner's rows;
// onOrphan is the expected result on the rows of the project with no group,
// which only an admin may reach.
type crossTenantIdentity struct {
	label    string
	ctx      func(w *tenantWorld, owner, other *tenantSide) context.Context
	want     func(c crossTenantCase) string
	onOrphan func(c crossTenantCase) string
}

// The device identities carry no permission, so they act like a READ_WRITE
// device: the helpers check group membership only. READ_ONLY devices are not
// enforced yet (go#134, decision 29A); that change adds a read-only device
// identity that must be refused on Mutation rows.
func crossTenantIdentities() []crossTenantIdentity {
	allowed := func(crossTenantCase) string { return expectAllowed }
	outsider := func(c crossTenantCase) string { return c.outsider.expect() }
	unauthenticated := func(crossTenantCase) string { return expectUnauthenticated }
	return []crossTenantIdentity{
		{"member", func(_ *tenantWorld, owner, _ *tenantSide) context.Context { return owner.member }, allowed, outsider},
		{"device", func(_ *tenantWorld, owner, _ *tenantSide) context.Context { return owner.device }, allowed, outsider},
		{"admin", func(w *tenantWorld, _, _ *tenantSide) context.Context { return w.admin }, allowed, allowed},
		{"other-member", func(_ *tenantWorld, _, other *tenantSide) context.Context { return other.member }, outsider, outsider},
		{"other-device", func(_ *tenantWorld, _, other *tenantSide) context.Context { return other.device }, outsider, outsider},
		{"nogroups", func(w *tenantWorld, _, _ *tenantSide) context.Context { return w.nogroups }, outsider, outsider},
		{"anon", func(w *tenantWorld, _, _ *tenantSide) context.Context { return w.anon }, unauthenticated, unauthenticated},
	}
}

// tenantRowMissing returns "" when the row with this id is still in table,
// or else a short message saying it is gone. For unchanged checks.
func tenantRowMissing(w *tenantWorld, table, id string) string {
	var n int64
	if err := w.r.db.Table(table).Where("id = ?", id).Count(&n).Error; err != nil {
		return fmt.Sprintf("count %s: %v", table, err)
	}
	if n != 1 {
		return fmt.Sprintf("%s row %s is gone", table, id)
	}
	return ""
}

// tenantSideNamed returns w.t1 or w.t2.
func tenantSideNamed(w *tenantWorld, name string) *tenantSide {
	if name == "t2" {
		return w.t2
	}
	return w.t1
}

// crossTenantProblems runs c for every identity, in both directions between
// the two tenants with auth on, on the project with no group (side
// "orphan"), and as an anonymous caller with auth off (on t1 and on the
// orphan). It returns one line per call whose result is not the expected
// one; each line starts with "<identity> on <owner side>".
func crossTenantProblems(t *testing.T, c crossTenantCase) []string {
	t.Helper()
	worlds := map[bool]*tenantWorld{}
	world := func(authEnabled bool) *tenantWorld {
		if c.mutates {
			return newTenantWorld(t, authEnabled)
		}
		if worlds[authEnabled] == nil {
			worlds[authEnabled] = newTenantWorld(t, authEnabled)
		}
		return worlds[authEnabled]
	}

	var problems []string
	run := func(w *tenantWorld, label, side string, ctx context.Context, rows *tenantRows, want string) {
		res, err := c.call(ctx, w, rows)
		if !tenantResultMatches(want, res, err) {
			problems = append(problems, fmt.Sprintf("%s on %s: want %s, got %s err=%v",
				label, side, want, describeTenantResult(res), err))
		}
		if want != expectAllowed && c.unchanged != nil {
			if changed := c.unchanged(w, rows); changed != "" {
				problems = append(problems, fmt.Sprintf("%s on %s: data changed: %s", label, side, changed))
			}
		}
	}

	for _, dir := range [][2]string{{"t1", "t2"}, {"t2", "t1"}} {
		for _, id := range crossTenantIdentities() {
			w := world(true)
			owner, other := tenantSideNamed(w, dir[0]), tenantSideNamed(w, dir[1])
			run(w, id.label, dir[0], id.ctx(w, owner, other), owner.rows, id.want(c))
		}
	}

	// The project with no group (p0): only an admin may reach its rows.
	for _, id := range crossTenantIdentities() {
		w := world(true)
		run(w, id.label, "orphan", id.ctx(w, w.t1, w.t2), w.orphan, id.onOrphan(c))
	}

	// Auth off: everything is allowed, including the project with no group.
	// On a real auth-off install no project has a group, so a check that
	// refuses a groupless project before it looks at auth would refuse
	// everything there.
	w := world(false)
	run(w, "auth-off-anon", "t1", w.anon, w.t1.rows, expectAllowed)
	w = world(false)
	run(w, "auth-off-anon", "orphan", w.anon, w.orphan, expectAllowed)
	return problems
}

// tenantResultMatches reports whether (res, err) is the expected result.
func tenantResultMatches(want string, res any, err error) bool {
	switch want {
	case expectAllowed:
		return err == nil && !isEmptyResult(res)
	case expectDenied:
		return errors.Is(err, ErrNotAuthorized) && isEmptyResult(res)
	case expectHidden:
		return err == nil && isEmptyResult(res)
	case expectUnauthenticated:
		return errors.Is(err, ErrNotAuthenticated) && isEmptyResult(res)
	}
	return false
}

func describeTenantResult(res any) string {
	if isEmptyResult(res) {
		return fmt.Sprintf("empty %T", res)
	}
	return fmt.Sprintf("non-empty %T", res)
}

// isEmptyResult reports whether a resolver result carries no data: nil, a nil
// pointer, a nil or empty slice or map, or the zero value of any other type
// (false, "", 0, a zero struct). A non-nil pointer counts as data even when
// it points at a zero value.
func isEmptyResult(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer:
		return rv.IsNil()
	case reflect.Slice, reflect.Map:
		return rv.Len() == 0
	}
	return rv.IsZero()
}

// =============================================================================
// Tests of the two-tenant world and the cross-tenant runner.
// =============================================================================

// hasProblem reports whether a problem line is about the given identity label
// (an exact label, so "member" does not match "other-member").
func hasProblem(problems []string, label string) bool {
	for _, p := range problems {
		if strings.HasPrefix(p, label+" on ") {
			return true
		}
	}
	return false
}

// hasProblemOn is like hasProblem, but the line must also be about the given
// owner side ("t1", "t2" or "orphan").
func hasProblemOn(problems []string, label, side string) bool {
	for _, p := range problems {
		if strings.HasPrefix(p, label+" on "+side+":") {
			return true
		}
	}
	return false
}

func TestTenantWorld_Seeded(t *testing.T) {
	w := newTenantWorld(t, true)

	require.NotNil(t, w.t1.rows.project.GroupID)
	assert.Equal(t, w.p1.ID, w.t1.rows.project.ID)
	assert.Equal(t, w.g1, *w.t1.rows.project.GroupID)
	assert.Equal(t, w.g1, w.t1.groupID)
	require.NotNil(t, w.t2.rows.project.GroupID)
	assert.Equal(t, w.g2, *w.t2.rows.project.GroupID)
	assert.Equal(t, w.g2, w.t2.groupID)
	assert.Equal(t, w.p0.ID, w.orphan.project.ID)
	assert.Nil(t, w.orphan.project.GroupID)
	assert.NotNil(t, w.deleted.project.DeletedAt, "deleted project must be soft-deleted")
	require.NotNil(t, w.deleted.project.GroupID)
	assert.Equal(t, w.g1, *w.deleted.project.GroupID)
	assert.Equal(t, w.outsider, w.t2.member, "t2's member is the outsider of seedTenantFixtures")
	assert.Equal(t, w.member, w.t1.member)
	assert.Equal(t, w.device, w.t1.device)

	sets := map[string]*tenantRows{"t1": w.t1.rows, "t2": w.t2.rows, "orphan": w.orphan, "deleted": w.deleted}
	for name, rows := range sets {
		t.Run(name, func(t *testing.T) {
			for label, id := range tenantRowIDs(t, rows) {
				assert.NotEmpty(t, id, "%s.%s has no ID", name, label)
			}
			pid := rows.project.ID
			assert.Equal(t, pid, rows.fixture.ProjectID)
			assert.Equal(t, pid, rows.look.ProjectID)
			assert.Equal(t, pid, rows.cueList.ProjectID)
			assert.Equal(t, rows.cueList.ID, rows.cue.CueListID)
			assert.Equal(t, rows.look.ID, rows.cue.LookID)
			assert.Equal(t, pid, rows.lookBoard.ProjectID)
			assert.Equal(t, rows.lookBoard.ID, rows.button.LookBoardID)
			assert.Equal(t, rows.look.ID, rows.button.LookID)
			assert.Equal(t, pid, rows.fixtureGroup.ProjectID)
			assert.Equal(t, pid, rows.effect.ProjectID)
			assert.Equal(t, pid, rows.previewSession.ProjectID)
			assert.Equal(t, pid, rows.operation.ProjectID)
			assert.EqualValues(t, 1, countRows(t, w.r.db, "fixture_values",
				"look_id = ? AND fixture_id = ?", rows.look.ID, rows.fixture.ID))
			assert.EqualValues(t, 1, countRows(t, w.r.db, "fixture_group_members",
				"group_id = ? AND fixture_id = ?", rows.fixtureGroup.ID, rows.fixture.ID))
		})
	}

	t1IDs := map[string]string{}
	for label, id := range tenantRowIDs(t, w.t1.rows) {
		t1IDs[id] = label
	}
	for label, id := range tenantRowIDs(t, w.t2.rows) {
		other, shared := t1IDs[id]
		assert.False(t, shared, "t2.%s shares ID %s with t1.%s", label, id, other)
	}
}

// tenantRowIDs returns every row of rows by name; it fails on a nil row.
func tenantRowIDs(t *testing.T, rows *tenantRows) map[string]string {
	t.Helper()
	require.NotNil(t, rows)
	require.NotNil(t, rows.project, "project")
	require.NotNil(t, rows.fixture, "fixture")
	require.NotNil(t, rows.look, "look")
	require.NotNil(t, rows.cueList, "cueList")
	require.NotNil(t, rows.cue, "cue")
	require.NotNil(t, rows.lookBoard, "lookBoard")
	require.NotNil(t, rows.button, "button")
	require.NotNil(t, rows.fixtureGroup, "fixtureGroup")
	require.NotNil(t, rows.effect, "effect")
	require.NotNil(t, rows.previewSession, "previewSession")
	require.NotNil(t, rows.operation, "operation")
	return map[string]string{
		"project":        rows.project.ID,
		"fixture":        rows.fixture.ID,
		"look":           rows.look.ID,
		"cueList":        rows.cueList.ID,
		"cue":            rows.cue.ID,
		"lookBoard":      rows.lookBoard.ID,
		"button":         rows.button.ID,
		"fixtureGroup":   rows.fixtureGroup.ID,
		"effect":         rows.effect.ID,
		"previewSession": rows.previewSession.ID,
		"operation":      rows.operation.ID,
	}
}

func TestCrossTenant_CasesAreClassified(t *testing.T) {
	classes := readTenancyGolden(t)
	seen := map[string]bool{}
	for _, c := range crossTenantCases() {
		assert.False(t, seen[c.field], "%s appears twice in crossTenantCases", c.field)
		seen[c.field] = true
		class, ok := classes[c.field]
		if !assert.True(t, ok, "%s is not a key in %s", c.field, tenancyGoldenFile) {
			continue
		}
		assert.Contains(t, []string{tenancyProject, tenancyGroup}, class.name,
			"%s has class %q; runner rows are for project or group fields", c.field, class.name)
		// A refused mutation must leave the data alone, not just return an
		// error, so every Mutation row needs a fresh world and a check that
		// the row is still there.
		if strings.HasPrefix(c.field, "Mutation.") {
			assert.True(t, c.mutates, "%s is a mutation; set mutates: true", c.field)
			assert.NotNil(t, c.unchanged, "%s is a mutation; add an unchanged check", c.field)
		}
	}
}

func TestCrossTenant_RunnerCatchesLeaks(t *testing.T) {
	checked := func(pick func(w *tenantWorld, rows *tenantRows) string) func(context.Context, *tenantWorld, *tenantRows) (any, error) {
		return func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
			if err := w.r.ensureProjectAccess(ctx, pick(w, rows)); err != nil {
				return nil, err
			}
			return rows.look, nil
		}
	}

	t.Run("correct", func(t *testing.T) {
		problems := crossTenantProblems(t, crossTenantCase{
			field:    "selftest.correct",
			outsider: outcomeDenied,
			call:     checked(func(_ *tenantWorld, rows *tenantRows) string { return rows.project.ID }),
		})
		assert.Empty(t, problems)
	})

	t.Run("leaks_everywhere", func(t *testing.T) {
		problems := crossTenantProblems(t, crossTenantCase{
			field:    "selftest.leaks_everywhere",
			outsider: outcomeDenied,
			call: func(_ context.Context, _ *tenantWorld, rows *tenantRows) (any, error) {
				return rows.look, nil
			},
		})
		for _, label := range []string{"other-member", "other-device", "nogroups", "anon"} {
			assert.True(t, hasProblem(problems, label), "want a problem for %s, got %q", label, problems)
		}
	})

	t.Run("leaks_one_direction", func(t *testing.T) {
		problems := crossTenantProblems(t, crossTenantCase{
			field:    "selftest.leaks_one_direction",
			outsider: outcomeDenied,
			call:     checked(func(w *tenantWorld, _ *tenantRows) string { return w.t1.rows.project.ID }),
		})
		assert.Contains(t, strings.Join(problems, "\n"), "other-member on t2",
			"the t1 member reading t2's row must be reported")
	})

	t.Run("leaks_orphan", func(t *testing.T) {
		// Lets any signed-in caller reach a project with no group.
		problems := crossTenantProblems(t, crossTenantCase{
			field:    "selftest.leaks_orphan",
			outsider: outcomeDenied,
			call: func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
				if rows.project.GroupID == nil && middleware.IsAuthenticated(ctx) {
					return rows.look, nil
				}
				return checked(func(_ *tenantWorld, rows *tenantRows) string { return rows.project.ID })(ctx, w, rows)
			},
		})
		joined := strings.Join(problems, "\n")
		for _, label := range []string{"member", "device", "other-member", "other-device", "nogroups"} {
			assert.True(t, hasProblemOn(problems, label, "orphan"), "want a problem for %s on orphan, got %q", label, problems)
		}
		assert.NotContains(t, joined, " on t1", "only the orphan calls are wrong")
		assert.NotContains(t, joined, " on t2", "only the orphan calls are wrong")
	})

	t.Run("too_strict", func(t *testing.T) {
		problems := crossTenantProblems(t, crossTenantCase{
			field:    "selftest.too_strict",
			outsider: outcomeDenied,
			call: func(context.Context, *tenantWorld, *tenantRows) (any, error) {
				return nil, ErrNotAuthorized
			},
		})
		for _, label := range []string{"member", "device", "admin", "auth-off-anon"} {
			assert.True(t, hasProblem(problems, label), "want a problem for %s, got %q", label, problems)
		}
		assert.Contains(t, strings.Join(problems, "\n"), "admin on orphan",
			"an admin refused on the project with no group must be reported")
	})

	t.Run("refuses_groupless_with_auth_off", func(t *testing.T) {
		// Right with auth on, but refuses a project with no group to a
		// caller with no identity, so with auth off it refuses the orphan.
		problems := crossTenantProblems(t, crossTenantCase{
			field:    "selftest.refuses_groupless_with_auth_off",
			outsider: outcomeDenied,
			call: func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
				if err := w.r.ensureProjectAccess(ctx, rows.project.ID); err != nil {
					return nil, err
				}
				if rows.project.GroupID == nil && !middleware.IsAuthenticated(ctx) {
					return nil, ErrNotAuthorized
				}
				return rows.look, nil
			},
		})
		require.Len(t, problems, 1, "want one problem, got %q", problems)
		assert.True(t, hasProblemOn(problems, "auth-off-anon", "orphan"), "want a problem for auth-off-anon on orphan, got %q", problems)
	})

	t.Run("clears_members_then_refuses", func(t *testing.T) {
		// Deletes only the group's member rows, then returns the refusal.
		// The group row is still there, so only the member check sees it.
		problems := crossTenantProblems(t, crossTenantCase{
			field:    "selftest.clears_members_then_refuses",
			outsider: outcomeDenied,
			mutates:  true,
			call: func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
				err := w.r.ensureProjectAccess(ctx, rows.project.ID)
				if err == nil {
					return rows.look, nil
				}
				if dbErr := w.r.db.Delete(&models.FixtureGroupMember{}, "group_id = ?", rows.fixtureGroup.ID).Error; dbErr != nil {
					return nil, dbErr
				}
				return nil, err
			},
			unchanged: tenantFixtureGroupUnchanged,
		})
		for _, label := range []string{"other-member", "other-device", "nogroups", "anon"} {
			assert.True(t, hasProblem(problems, label), "want a problem for %s, got %q", label, problems)
		}
		for _, p := range problems {
			assert.Contains(t, p, ": data changed: fixture_group_members row ", "only the member check should fail")
		}
	})

	t.Run("changes_then_refuses", func(t *testing.T) {
		// Deletes the fixture group, then returns the refusal: the error is
		// right, but the data changed, so the unchanged check must report it.
		problems := crossTenantProblems(t, crossTenantCase{
			field:    "selftest.changes_then_refuses",
			outsider: outcomeDenied,
			mutates:  true,
			call: func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
				err := w.r.ensureProjectAccess(ctx, rows.project.ID)
				if err == nil {
					return rows.look, nil
				}
				if dbErr := w.r.db.Delete(&models.FixtureGroup{}, "id = ?", rows.fixtureGroup.ID).Error; dbErr != nil {
					return nil, dbErr
				}
				return nil, err
			},
			unchanged: func(w *tenantWorld, rows *tenantRows) string {
				return tenantRowMissing(w, "fixture_groups", rows.fixtureGroup.ID)
			},
		})
		for _, label := range []string{"other-member", "other-device", "nogroups", "anon"} {
			assert.True(t, hasProblem(problems, label), "want a problem for %s, got %q", label, problems)
		}
		for _, p := range problems {
			assert.Contains(t, p, ": data changed: fixture_groups row ", "only the unchanged check should fail")
		}
		// Allowed calls are not checked: the owner's member and device on
		// their own rows, and the admin everywhere.
		for _, side := range []string{"t1", "t2"} {
			assert.False(t, hasProblemOn(problems, "member", side), "member on %s is allowed", side)
			assert.False(t, hasProblemOn(problems, "device", side), "device on %s is allowed", side)
		}
		assert.False(t, hasProblem(problems, "admin"), "admin is allowed")
		assert.True(t, hasProblemOn(problems, "member", "orphan"), "member on orphan is refused, so it is checked")
	})

	t.Run("unauthenticated_with_data", func(t *testing.T) {
		problems := crossTenantProblems(t, crossTenantCase{
			field:    "selftest.unauthenticated_with_data",
			outsider: outcomeDenied,
			call: func(ctx context.Context, w *tenantWorld, rows *tenantRows) (any, error) {
				if err := w.r.ensureProjectAccess(ctx, rows.project.ID); errors.Is(err, ErrNotAuthenticated) {
					return rows.look, err
				}
				return checked(func(_ *tenantWorld, rows *tenantRows) string { return rows.project.ID })(ctx, w, rows)
			},
		})
		assert.True(t, hasProblem(problems, "anon"), "want a problem for anon, got %q", problems)
	})

	t.Run("isEmptyResult", func(t *testing.T) {
		for name, v := range map[string]any{
			"nil":             nil,
			"nil pointer":     (*models.Look)(nil),
			"empty slice":     []*models.LookBoard{},
			"typed nil slice": []*models.LookBoard(nil),
			"false":           false,
			"empty string":    "",
			"zero int":        0,
			"empty map":       map[string]int{},
			"nil map":         map[string]int(nil),
			"zero struct":     models.Look{},
		} {
			assert.True(t, isEmptyResult(v), "%s should be empty", name)
		}
		for name, v := range map[string]any{
			"pointer":         &models.Look{},
			"slice":           []*models.LookBoard{{}},
			"true":            true,
			"string":          "x",
			"int":             1,
			"map":             map[string]int{"a": 1},
			"non-zero struct": models.Look{ID: "l1"},
		} {
			assert.False(t, isEmptyResult(v), "%s should not be empty", name)
		}
	})
}

func TestCrossTenant_Runner(t *testing.T) {
	for _, c := range crossTenantCases() {
		t.Run(c.field, func(t *testing.T) {
			assert.Empty(t, crossTenantProblems(t, c))
		})
	}
}
