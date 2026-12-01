package resolvers

import (
	"strings"
	"testing"

	"github.com/99designs/gqlgen/client"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/testsupport"
)

// setupDeletePolicyResolver is testSetup plus the tables that delete
// cascades and orphan checks read but testSetup does not migrate.
func setupDeletePolicyResolver(t *testing.T) (*client.Client, *Resolver, func()) {
	t.Helper()
	c, resolver, cleanup := testSetup(t)
	if err := resolver.db.AutoMigrate(
		&models.Effect{},
		&models.EffectFixture{},
		&models.EffectChannel{},
		&models.CueEffect{},
		&models.Operation{},
		&models.OperationPointer{},
		&models.PreviewSession{},
		&models.ProjectUser{},
		&models.UserOAuth{},
		&models.VerificationToken{},
	); err != nil {
		cleanup()
		t.Fatalf("migrate delete-policy tables: %v", err)
	}
	return c, resolver, cleanup
}

// assertNoOrphanRows fails the test for every reference relation that has
// rows pointing at a parent that no longer exists.
func assertNoOrphanRows(t *testing.T, db *gorm.DB) {
	t.Helper()
	counts, err := testsupport.OrphanCounts(db)
	if err != nil {
		t.Fatalf("OrphanCounts: %v", err)
	}
	for key, n := range counts {
		if n != 0 {
			t.Errorf("orphan rows in %s: %d", key, n)
		}
	}
}

// countRows returns the number of rows in table matching the condition.
func countRows(t *testing.T, db *gorm.DB, table, cond string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.Table(table).Where(cond, args...).Count(&n).Error; err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

type idResp struct {
	ID string `json:"id"`
}

// seedDeletePolicyFixture creates a project, a one-channel definition and a
// fixture instance through GraphQL and returns (projectID, fixtureID).
func seedDeletePolicyFixture(t *testing.T, c *client.Client) (string, string) {
	t.Helper()
	var p struct {
		CreateProject idResp `json:"createProject"`
	}
	if err := c.Post(`mutation { createProject(input: { name: "Delete Policy" }) { id } }`, &p); err != nil {
		t.Fatalf("createProject: %v", err)
	}
	var d struct {
		CreateFixtureDefinition idResp `json:"createFixtureDefinition"`
	}
	if err := c.Post(`mutation {
		createFixtureDefinition(input: {
			manufacturer: "Test"
			model: "DeletePolicy"
			type: LED_PAR
			channels: [{ name: "Dimmer", type: INTENSITY, offset: 0, minValue: 0, maxValue: 255, defaultValue: 0 }]
		}) { id }
	}`, &d); err != nil {
		t.Fatalf("createFixtureDefinition: %v", err)
	}
	var f struct {
		CreateFixtureInstance idResp `json:"createFixtureInstance"`
	}
	if err := c.Post(`mutation($projectId: ID!, $defId: ID!) {
		createFixtureInstance(input: { name: "F", projectId: $projectId, definitionId: $defId, universe: 1, startChannel: 1 }) { id }
	}`, &f, client.Var("projectId", p.CreateProject.ID), client.Var("defId", d.CreateFixtureDefinition.ID)); err != nil {
		t.Fatalf("createFixtureInstance: %v", err)
	}
	return p.CreateProject.ID, f.CreateFixtureInstance.ID
}

// createDeletePolicyEffect creates a WAVEFORM effect in the project.
func createDeletePolicyEffect(t *testing.T, c *client.Client, projectID string) string {
	t.Helper()
	var e struct {
		CreateEffect idResp `json:"createEffect"`
	}
	if err := c.Post(`mutation($projectId: ID!) {
		createEffect(input: { name: "FX", projectId: $projectId, effectType: WAVEFORM }) { id }
	}`, &e, client.Var("projectId", projectID)); err != nil {
		t.Fatalf("createEffect: %v", err)
	}
	return e.CreateEffect.ID
}

func TestDeleteFixtureInstance_RemovesEffectMembershipAndValues(t *testing.T) {
	c, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()
	db := resolver.db

	projectID, fixtureID := seedDeletePolicyFixture(t, c)

	var l struct {
		CreateLook idResp `json:"createLook"`
	}
	if err := c.Post(`mutation($projectId: ID!, $fixtureId: ID!) {
		createLook(input: { name: "L", projectId: $projectId, fixtureValues: [{ fixtureId: $fixtureId, channels: [{ offset: 0, value: 255 }] }] }) { id }
	}`, &l, client.Var("projectId", projectID), client.Var("fixtureId", fixtureID)); err != nil {
		t.Fatalf("createLook: %v", err)
	}

	effectID := createDeletePolicyEffect(t, c, projectID)
	var ef struct {
		AddFixtureToEffect idResp `json:"addFixtureToEffect"`
	}
	if err := c.Post(`mutation($effectId: ID!, $fixtureId: ID!) {
		addFixtureToEffect(input: { effectId: $effectId, fixtureId: $fixtureId }) { id }
	}`, &ef, client.Var("effectId", effectID), client.Var("fixtureId", fixtureID)); err != nil {
		t.Fatalf("addFixtureToEffect: %v", err)
	}
	var ch struct {
		AddChannelToEffectFixture idResp `json:"addChannelToEffectFixture"`
	}
	if err := c.Post(`mutation($efId: ID!) {
		addChannelToEffectFixture(effectFixtureId: $efId, input: { channelOffset: 0 }) { id }
	}`, &ch, client.Var("efId", ef.AddFixtureToEffect.ID)); err != nil {
		t.Fatalf("addChannelToEffectFixture: %v", err)
	}

	// Sanity: the rows the delete must remove exist.
	if n := countRows(t, db, "effect_fixtures", "fixture_id = ?", fixtureID); n != 1 {
		t.Fatalf("setup: effect_fixtures = %d, want 1", n)
	}
	if n := countRows(t, db, "effect_channels", "id = ?", ch.AddChannelToEffectFixture.ID); n != 1 {
		t.Fatalf("setup: effect_channels = %d, want 1", n)
	}

	var del struct {
		DeleteFixtureInstance bool `json:"deleteFixtureInstance"`
	}
	if err := c.Post(`mutation($id: ID!) { deleteFixtureInstance(id: $id) }`, &del, client.Var("id", fixtureID)); err != nil {
		t.Fatalf("deleteFixtureInstance: %v", err)
	}
	if !del.DeleteFixtureInstance {
		t.Fatal("deleteFixtureInstance returned false")
	}

	for _, tc := range []struct{ table, col, id string }{
		{"effect_fixtures", "fixture_id", fixtureID},
		{"effect_channels", "id", ch.AddChannelToEffectFixture.ID},
		{"fixture_values", "fixture_id", fixtureID},
		{"instance_channels", "fixture_id", fixtureID},
		{"fixture_instances", "id", fixtureID},
	} {
		if n := countRows(t, db, tc.table, tc.col+" = ?", tc.id); n != 0 {
			t.Errorf("%s with %s=%s: got %d, want 0", tc.table, tc.col, tc.id, n)
		}
	}
	if n := countRows(t, db, "effects", "id = ?", effectID); n != 1 {
		t.Errorf("effect should still exist")
	}
	if n := countRows(t, db, "looks", "id = ?", l.CreateLook.ID); n != 1 {
		t.Errorf("look should still exist")
	}
	assertNoOrphanRows(t, db)
}

func TestDeleteCueList_RemovesCueEffects(t *testing.T) {
	c, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()
	db := resolver.db

	projectID, fixtureID := seedDeletePolicyFixture(t, c)
	var l struct {
		CreateLook idResp `json:"createLook"`
	}
	if err := c.Post(`mutation($projectId: ID!, $fixtureId: ID!) {
		createLook(input: { name: "L", projectId: $projectId, fixtureValues: [{ fixtureId: $fixtureId, channels: [{ offset: 0, value: 255 }] }] }) { id }
	}`, &l, client.Var("projectId", projectID), client.Var("fixtureId", fixtureID)); err != nil {
		t.Fatalf("createLook: %v", err)
	}
	var cl struct {
		CreateCueList idResp `json:"createCueList"`
	}
	if err := c.Post(`mutation($projectId: ID!) {
		createCueList(input: { name: "CL", projectId: $projectId }) { id }
	}`, &cl, client.Var("projectId", projectID)); err != nil {
		t.Fatalf("createCueList: %v", err)
	}
	var cue struct {
		CreateCue idResp `json:"createCue"`
	}
	if err := c.Post(`mutation($cueListId: ID!, $lookId: ID!) {
		createCue(input: { name: "Q1", cueNumber: 1, cueListId: $cueListId, lookId: $lookId, fadeInTime: 1, fadeOutTime: 1 }) { id }
	}`, &cue, client.Var("cueListId", cl.CreateCueList.ID), client.Var("lookId", l.CreateLook.ID)); err != nil {
		t.Fatalf("createCue: %v", err)
	}
	effectID := createDeletePolicyEffect(t, c, projectID)
	var ce struct {
		AddEffectToCue idResp `json:"addEffectToCue"`
	}
	if err := c.Post(`mutation($cueId: ID!, $effectId: ID!) {
		addEffectToCue(input: { cueId: $cueId, effectId: $effectId }) { id }
	}`, &ce, client.Var("cueId", cue.CreateCue.ID), client.Var("effectId", effectID)); err != nil {
		t.Fatalf("addEffectToCue: %v", err)
	}
	if n := countRows(t, db, "cue_effects", "cue_id = ?", cue.CreateCue.ID); n != 1 {
		t.Fatalf("setup: cue_effects = %d, want 1", n)
	}

	var del struct {
		DeleteCueList bool `json:"deleteCueList"`
	}
	if err := c.Post(`mutation($id: ID!) { deleteCueList(id: $id) }`, &del, client.Var("id", cl.CreateCueList.ID)); err != nil {
		t.Fatalf("deleteCueList: %v", err)
	}
	if !del.DeleteCueList {
		t.Fatal("deleteCueList returned false")
	}

	if n := countRows(t, db, "cues", "cue_list_id = ?", cl.CreateCueList.ID); n != 0 {
		t.Errorf("cues: got %d, want 0", n)
	}
	if n := countRows(t, db, "cue_effects", "cue_id = ?", cue.CreateCue.ID); n != 0 {
		t.Errorf("cue_effects: got %d, want 0", n)
	}
	if n := countRows(t, db, "effects", "id = ?", effectID); n != 1 {
		t.Errorf("effect should still exist")
	}
	assertNoOrphanRows(t, db)
}

func TestPermanentlyDeleteProject_RemovesFixtureGroupsAndCueEffects(t *testing.T) {
	c, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()
	db := resolver.db

	projectID, fixtureID := seedDeletePolicyFixture(t, c)

	var g struct {
		CreateFixtureGroup idResp `json:"createFixtureGroup"`
	}
	if err := c.Post(`mutation($projectId: ID!, $fixtureId: ID!) {
		createFixtureGroup(input: { projectId: $projectId, name: "G", fixtureIds: [$fixtureId] }) { id }
	}`, &g, client.Var("projectId", projectID), client.Var("fixtureId", fixtureID)); err != nil {
		t.Fatalf("createFixtureGroup: %v", err)
	}
	var l struct {
		CreateLook idResp `json:"createLook"`
	}
	if err := c.Post(`mutation($projectId: ID!, $fixtureId: ID!) {
		createLook(input: { name: "L", projectId: $projectId, fixtureValues: [{ fixtureId: $fixtureId, channels: [{ offset: 0, value: 255 }] }] }) { id }
	}`, &l, client.Var("projectId", projectID), client.Var("fixtureId", fixtureID)); err != nil {
		t.Fatalf("createLook: %v", err)
	}
	var cl struct {
		CreateCueList idResp `json:"createCueList"`
	}
	if err := c.Post(`mutation($projectId: ID!) {
		createCueList(input: { name: "CL", projectId: $projectId }) { id }
	}`, &cl, client.Var("projectId", projectID)); err != nil {
		t.Fatalf("createCueList: %v", err)
	}
	var cue struct {
		CreateCue idResp `json:"createCue"`
	}
	if err := c.Post(`mutation($cueListId: ID!, $lookId: ID!) {
		createCue(input: { name: "Q1", cueNumber: 1, cueListId: $cueListId, lookId: $lookId, fadeInTime: 1, fadeOutTime: 1 }) { id }
	}`, &cue, client.Var("cueListId", cl.CreateCueList.ID), client.Var("lookId", l.CreateLook.ID)); err != nil {
		t.Fatalf("createCue: %v", err)
	}
	effectID := createDeletePolicyEffect(t, c, projectID)
	var ce struct {
		AddEffectToCue idResp `json:"addEffectToCue"`
	}
	if err := c.Post(`mutation($cueId: ID!, $effectId: ID!) {
		addEffectToCue(input: { cueId: $cueId, effectId: $effectId }) { id }
	}`, &ce, client.Var("cueId", cue.CreateCue.ID), client.Var("effectId", effectID)); err != nil {
		t.Fatalf("addEffectToCue: %v", err)
	}

	// Sanity: the rows the purge must remove exist.
	if n := countRows(t, db, "fixture_group_members", "group_id = ?", g.CreateFixtureGroup.ID); n != 1 {
		t.Fatalf("setup: fixture_group_members = %d, want 1", n)
	}
	if n := countRows(t, db, "cue_effects", "cue_id = ?", cue.CreateCue.ID); n != 1 {
		t.Fatalf("setup: cue_effects = %d, want 1", n)
	}

	var soft struct {
		DeleteProject bool `json:"deleteProject"`
	}
	if err := c.Post(`mutation($id: ID!) { deleteProject(id: $id) }`, &soft, client.Var("id", projectID)); err != nil {
		t.Fatalf("deleteProject: %v", err)
	}
	var purge struct {
		PermanentlyDeleteProject bool `json:"permanentlyDeleteProject"`
	}
	if err := c.Post(`mutation($id: ID!) { permanentlyDeleteProject(id: $id) }`, &purge, client.Var("id", projectID)); err != nil {
		t.Fatalf("permanentlyDeleteProject: %v", err)
	}
	if !purge.PermanentlyDeleteProject {
		t.Fatal("permanentlyDeleteProject returned false")
	}

	for _, tc := range []struct{ table, cond, arg string }{
		{"projects", "id = ?", projectID},
		{"fixture_groups", "project_id = ?", projectID},
		{"fixture_group_members", "group_id = ?", g.CreateFixtureGroup.ID},
		{"cue_effects", "id = ?", ce.AddEffectToCue.ID},
		{"cues", "id = ?", cue.CreateCue.ID},
		{"cue_lists", "project_id = ?", projectID},
		{"looks", "project_id = ?", projectID},
		{"fixture_instances", "project_id = ?", projectID},
		{"effects", "project_id = ?", projectID},
	} {
		if n := countRows(t, db, tc.table, tc.cond, tc.arg); n != 0 {
			t.Errorf("%s where %s %s: got %d, want 0", tc.table, tc.cond, tc.arg, n)
		}
	}
	assertNoOrphanRows(t, db)
}

// createDeletePolicyLook creates a look in the project with one fixture value.
func createDeletePolicyLook(t *testing.T, c *client.Client, projectID, fixtureID, name string) string {
	t.Helper()
	var l struct {
		CreateLook idResp `json:"createLook"`
	}
	if err := c.Post(`mutation($projectId: ID!, $fixtureId: ID!, $name: String!) {
		createLook(input: { name: $name, projectId: $projectId, fixtureValues: [{ fixtureId: $fixtureId, channels: [{ offset: 0, value: 255 }] }] }) { id }
	}`, &l, client.Var("projectId", projectID), client.Var("fixtureId", fixtureID), client.Var("name", name)); err != nil {
		t.Fatalf("createLook: %v", err)
	}
	return l.CreateLook.ID
}

// createDeletePolicyCue creates a cue list in the project with one cue that uses lookID.
func createDeletePolicyCue(t *testing.T, c *client.Client, projectID, lookID string) string {
	t.Helper()
	var cl struct {
		CreateCueList idResp `json:"createCueList"`
	}
	if err := c.Post(`mutation($projectId: ID!) {
		createCueList(input: { name: "CL", projectId: $projectId }) { id }
	}`, &cl, client.Var("projectId", projectID)); err != nil {
		t.Fatalf("createCueList: %v", err)
	}
	var cue struct {
		CreateCue idResp `json:"createCue"`
	}
	if err := c.Post(`mutation($cueListId: ID!, $lookId: ID!) {
		createCue(input: { name: "Q1", cueNumber: 1, cueListId: $cueListId, lookId: $lookId, fadeInTime: 1, fadeOutTime: 1 }) { id }
	}`, &cue, client.Var("cueListId", cl.CreateCueList.ID), client.Var("lookId", lookID)); err != nil {
		t.Fatalf("createCue: %v", err)
	}
	return cue.CreateCue.ID
}

// lookFixtureValueCount returns how many fixture values the look query reports.
func lookFixtureValueCount(t *testing.T, c *client.Client, lookID string) int {
	t.Helper()
	var q struct {
		Look *struct {
			FixtureValues []idResp `json:"fixtureValues"`
		} `json:"look"`
	}
	if err := c.Post(`query($id: ID!) { look(id: $id) { fixtureValues { id } } }`, &q, client.Var("id", lookID)); err != nil {
		t.Fatalf("look query: %v", err)
	}
	if q.Look == nil {
		t.Fatalf("look %s not found", lookID)
	}
	return len(q.Look.FixtureValues)
}

func TestDeleteLook_InUseByCue_ReturnsFriendlyErrorAndKeepsValues(t *testing.T) {
	c, _, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()

	projectID, fixtureID := seedDeletePolicyFixture(t, c)
	lookID := createDeletePolicyLook(t, c, projectID, fixtureID, "L")
	createDeletePolicyCue(t, c, projectID, lookID)

	var del struct {
		DeleteLook bool `json:"deleteLook"`
	}
	err := c.Post(`mutation($id: ID!) { deleteLook(id: $id) }`, &del, client.Var("id", lookID))
	if err == nil {
		t.Fatal("deleteLook succeeded on a look used by a cue; want error")
	}
	if !strings.Contains(err.Error(), "Look is used by 1 cue(s) and 0 look board button(s)") {
		t.Errorf("error = %q, want it to name the cue and button counts", err.Error())
	}
	if strings.Contains(err.Error(), "failed to") {
		t.Errorf("error = %q, want the friendly message unwrapped", err.Error())
	}
	if n := lookFixtureValueCount(t, c, lookID); n != 1 {
		t.Errorf("fixture values after blocked delete: got %d, want 1", n)
	}
}

func TestBulkDeleteLooks_SkipsInUseLooksWithoutEmptyingThem(t *testing.T) {
	c, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()

	projectID, fixtureID := seedDeletePolicyFixture(t, c)
	lookA := createDeletePolicyLook(t, c, projectID, fixtureID, "A")
	lookB := createDeletePolicyLook(t, c, projectID, fixtureID, "B")
	createDeletePolicyCue(t, c, projectID, lookA)

	var del struct {
		BulkDeleteLooks struct {
			DeletedCount int      `json:"deletedCount"`
			DeletedIds   []string `json:"deletedIds"`
		} `json:"bulkDeleteLooks"`
	}
	if err := c.Post(`mutation($ids: [ID!]!) { bulkDeleteLooks(lookIds: $ids) { deletedCount deletedIds } }`,
		&del, client.Var("ids", []string{lookA, lookB})); err != nil {
		t.Fatalf("bulkDeleteLooks: %v", err)
	}
	if del.BulkDeleteLooks.DeletedCount != 1 {
		t.Errorf("deletedCount = %d, want 1", del.BulkDeleteLooks.DeletedCount)
	}
	if len(del.BulkDeleteLooks.DeletedIds) != 1 || del.BulkDeleteLooks.DeletedIds[0] != lookB {
		t.Errorf("deletedIds = %v, want [%s]", del.BulkDeleteLooks.DeletedIds, lookB)
	}
	if n := lookFixtureValueCount(t, c, lookA); n != 1 {
		t.Errorf("look A fixture values after skipped delete: got %d, want 1", n)
	}
	if n := countRows(t, resolver.db, "looks", "id = ?", lookB); n != 0 {
		t.Errorf("look B: got %d rows, want 0", n)
	}
	if n := countRows(t, resolver.db, "fixture_values", "look_id = ?", lookB); n != 0 {
		t.Errorf("look B fixture values: got %d, want 0", n)
	}
	assertNoOrphanRows(t, resolver.db)
}
