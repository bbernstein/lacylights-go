package resolvers

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/auth/session"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/testsupport"
)

// setupDeletePolicyResolver is testSetup plus the tables that delete
// cascades and orphan checks read but testSetup does not migrate.
func setupDeletePolicyResolver(t *testing.T) (*client.Client, *Resolver, func()) {
	t.Helper()
	return setupDeletePolicyResolverWith(t, testSetup)
}

// setupDeletePolicyResolverNoFK is setupDeletePolicyResolver without
// foreign-key enforcement, for tests that deliberately model legacy orphans.
func setupDeletePolicyResolverNoFK(t *testing.T) (*client.Client, *Resolver, func()) {
	t.Helper()
	return setupDeletePolicyResolverWith(t, testSetupNoFK)
}

func setupDeletePolicyResolverWith(t *testing.T, setup func(*testing.T) (*client.Client, *Resolver, func())) (*client.Client, *Resolver, func()) {
	t.Helper()
	c, resolver, cleanup := setup(t)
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

func TestBulkDeleteLooks_AllInUseOrMissing_DeletesNothing(t *testing.T) {
	c, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()

	projectID, fixtureID := seedDeletePolicyFixture(t, c)
	lookA := createDeletePolicyLook(t, c, projectID, fixtureID, "A")
	createDeletePolicyCue(t, c, projectID, lookA)

	var del struct {
		BulkDeleteLooks struct {
			DeletedCount int      `json:"deletedCount"`
			DeletedIds   []string `json:"deletedIds"`
		} `json:"bulkDeleteLooks"`
	}
	if err := c.Post(`mutation($ids: [ID!]!) { bulkDeleteLooks(lookIds: $ids) { deletedCount deletedIds } }`,
		&del, client.Var("ids", []string{lookA, "no-such-look"})); err != nil {
		t.Fatalf("bulkDeleteLooks: %v", err)
	}
	if del.BulkDeleteLooks.DeletedCount != 0 {
		t.Errorf("deletedCount = %d, want 0 (one look in use, one ID missing)", del.BulkDeleteLooks.DeletedCount)
	}
	if len(del.BulkDeleteLooks.DeletedIds) != 0 {
		t.Errorf("deletedIds = %v, want none", del.BulkDeleteLooks.DeletedIds)
	}
	if n := countRows(t, resolver.db, "looks", "id = ?", lookA); n != 1 {
		t.Errorf("in-use look A: got %d rows, want 1", n)
	}
	if n := lookFixtureValueCount(t, c, lookA); n != 1 {
		t.Errorf("look A fixture values: got %d, want 1", n)
	}
}

func TestBulkDeleteLooks_DuplicateIDs_CountedOnce(t *testing.T) {
	c, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()

	projectID, fixtureID := seedDeletePolicyFixture(t, c)
	lookA := createDeletePolicyLook(t, c, projectID, fixtureID, "A")

	var del struct {
		BulkDeleteLooks struct {
			DeletedCount int      `json:"deletedCount"`
			DeletedIds   []string `json:"deletedIds"`
		} `json:"bulkDeleteLooks"`
	}
	if err := c.Post(`mutation($ids: [ID!]!) { bulkDeleteLooks(lookIds: $ids) { deletedCount deletedIds } }`,
		&del, client.Var("ids", []string{lookA, lookA})); err != nil {
		t.Fatalf("bulkDeleteLooks: %v", err)
	}
	if del.BulkDeleteLooks.DeletedCount != 1 {
		t.Errorf("deletedCount = %d, want 1 (one look listed twice)", del.BulkDeleteLooks.DeletedCount)
	}
	if len(del.BulkDeleteLooks.DeletedIds) != 1 || del.BulkDeleteLooks.DeletedIds[0] != lookA {
		t.Errorf("deletedIds = %v, want [%s]", del.BulkDeleteLooks.DeletedIds, lookA)
	}
	if n := countRows(t, resolver.db, "looks", "id = ?", lookA); n != 0 {
		t.Errorf("look A: got %d rows, want 0", n)
	}
	if n := countRows(t, resolver.db, "operations", "entity_id = ? AND operation_type = ?", lookA, "DELETE"); n != 1 {
		t.Errorf("DELETE undo operations for look A: got %d, want 1", n)
	}
}

// deleteUserScenario holds the IDs seeded by seedDeleteUserScenario.
type deleteUserScenario struct {
	userID, otherUserID                    string
	personalGroupID, sharedGroupID         string
	projectID, deviceID                    string
	otherSessionID, otherMemberID          string
	otherInvitationID, otherPreviewID      string
	otherProjectUserID, uninvolvedDeviceID string
	personalGroupName, sharedGroupName     string
}

// seedDeleteUserScenario creates user U (u@x.test) with a credential, oauth
// link, session, verification token, personal group G (owner U, U member),
// shared group H (owner U, U member), an invitation into H sent by U, a
// device whose default user and approver are U, project P in G, and U's
// project_users / preview_sessions rows. Another user V gets a session, H
// membership, an invitation into H, a project_users row and a preview
// session; a third device references V only. Rows owned by V must survive.
func seedDeleteUserScenario(t *testing.T, resolver *Resolver) deleteUserScenario {
	t.Helper()
	db := resolver.db
	s := deleteUserScenario{
		personalGroupName: "u@x.test's Group",
		sharedGroupName:   "Shared H",
	}
	u := createTestUser(t, resolver, "u@x.test")
	v := createTestUser(t, resolver, "v@x.test")
	s.userID, s.otherUserID = u.ID, v.ID

	g := &models.UserGroup{ID: cuid.New(), Name: s.personalGroupName, IsPersonal: true, OwnerID: &u.ID}
	h := &models.UserGroup{ID: cuid.New(), Name: s.sharedGroupName, OwnerID: &u.ID}
	mustCreate := func(v any) {
		t.Helper()
		if err := db.Create(v).Error; err != nil {
			t.Fatalf("create %T: %v", v, err)
		}
	}
	mustCreate(g)
	mustCreate(h)
	s.personalGroupID, s.sharedGroupID = g.ID, h.ID

	addTestGroupMember(t, resolver, u.ID, g.ID, models.GroupRoleGroupAdmin)
	addTestGroupMember(t, resolver, u.ID, h.ID, models.GroupRoleGroupAdmin)
	s.otherMemberID = addTestGroupMember(t, resolver, v.ID, h.ID, models.GroupRoleMember).ID

	future := time.Now().Add(time.Hour)
	mustCreate(&models.UserCredential{ID: cuid.New(), UserID: u.ID, PasswordHash: "x", PasswordUpdatedAt: time.Now()})
	mustCreate(&models.UserOAuth{ID: cuid.New(), UserID: u.ID, Provider: "google", ProviderUserID: "g-1"})
	mustCreate(&models.Session{ID: cuid.New(), UserID: u.ID, TokenHash: "u-token", ExpiresAt: future, LastActivityAt: time.Now()})
	mustCreate(&models.VerificationToken{ID: cuid.New(), UserID: &u.ID, TokenHash: "vt", TokenType: "EMAIL_VERIFY", ExpiresAt: future})
	mustCreate(&models.GroupInvitation{ID: cuid.New(), GroupID: h.ID, Email: "new@x.test", InvitedByID: u.ID, ExpiresAt: future})

	otherSession := &models.Session{ID: cuid.New(), UserID: v.ID, TokenHash: "v-token", ExpiresAt: future, LastActivityAt: time.Now()}
	mustCreate(otherSession)
	s.otherSessionID = otherSession.ID
	otherInv := &models.GroupInvitation{ID: cuid.New(), GroupID: h.ID, Email: "other@x.test", InvitedByID: v.ID, ExpiresAt: future}
	mustCreate(otherInv)
	s.otherInvitationID = otherInv.ID

	device := &models.Device{ID: cuid.New(), Name: "iPad", Fingerprint: "fp-u", DefaultUserID: &u.ID, ApprovedByID: &u.ID}
	mustCreate(device)
	s.deviceID = device.ID
	otherDevice := &models.Device{ID: cuid.New(), Name: "Mac", Fingerprint: "fp-v", DefaultUserID: &v.ID, ApprovedByID: &v.ID}
	mustCreate(otherDevice)
	s.uninvolvedDeviceID = otherDevice.ID

	project := &models.Project{ID: cuid.New(), Name: "P", GroupID: &g.ID}
	mustCreate(project)
	s.projectID = project.ID
	mustCreate(&models.ProjectUser{ID: cuid.New(), UserID: u.ID, ProjectID: project.ID})
	mustCreate(&models.PreviewSession{ID: cuid.New(), UserID: u.ID, ProjectID: project.ID})
	otherPU := &models.ProjectUser{ID: cuid.New(), UserID: v.ID, ProjectID: project.ID}
	mustCreate(otherPU)
	s.otherProjectUserID = otherPU.ID
	otherPreview := &models.PreviewSession{ID: cuid.New(), UserID: v.ID, ProjectID: project.ID}
	mustCreate(otherPreview)
	s.otherPreviewID = otherPreview.ID
	return s
}

// userOwnedTables lists every table whose rows are removed with the user
// they reference through user_id.
var userOwnedTables = []string{
	"sessions", "user_credentials", "user_oauth", "verification_tokens",
	"user_group_members", "project_users", "preview_sessions",
}

// assertDeleteUserScenarioUntouched fails unless every seeded row of the
// scenario is still exactly as seeded.
func assertDeleteUserScenarioUntouched(t *testing.T, db *gorm.DB, s deleteUserScenario) {
	t.Helper()
	if n := countRows(t, db, "users", "id = ?", s.userID); n != 1 {
		t.Errorf("user U: got %d rows, want 1", n)
	}
	for _, table := range userOwnedTables {
		if n := countRows(t, db, table, "user_id = ?", s.userID); n == 0 {
			t.Errorf("%s rows for U: got 0, want them kept", table)
		}
	}
	if n := countRows(t, db, "group_invitations", "invited_by_id = ?", s.userID); n != 1 {
		t.Errorf("invitations sent by U: got %d, want 1", n)
	}
	if n := countRows(t, db, "user_groups", "id = ? AND owner_id = ? AND name = ?", s.personalGroupID, s.userID, s.personalGroupName); n != 1 {
		t.Errorf("personal group changed: got %d matching rows, want 1", n)
	}
	if n := countRows(t, db, "user_groups", "id = ? AND owner_id = ?", s.sharedGroupID, s.userID); n != 1 {
		t.Errorf("shared group owner changed: got %d matching rows, want 1", n)
	}
	if n := countRows(t, db, "devices", "id = ? AND default_user_id = ? AND approved_by = ?", s.deviceID, s.userID, s.userID); n != 1 {
		t.Errorf("device references changed: got %d matching rows, want 1", n)
	}
}

func TestDeleteUser_KeepsPersonalGroupAndProjects_NullsReferences(t *testing.T) {
	_, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()
	db := resolver.db
	s := seedDeleteUserScenario(t, resolver)

	ok, err := resolver.deleteUser(context.Background(), s.userID)
	if err != nil {
		t.Fatalf("deleteUser: %v", err)
	}
	if !ok {
		t.Fatalf("deleteUser returned false, want true")
	}

	if n := countRows(t, db, "users", "id = ?", s.userID); n != 0 {
		t.Errorf("user U: got %d rows, want 0", n)
	}
	wantName := s.personalGroupName + " (deleted user " + s.userID + ")"
	if n := countRows(t, db, "user_groups", "id = ? AND owner_id IS NULL AND name = ?", s.personalGroupID, wantName); n != 1 {
		var g models.UserGroup
		_ = db.First(&g, "id = ?", s.personalGroupID).Error
		t.Errorf("personal group: want owner NULL and name %q; got owner %q name %q", wantName, derefString(g.OwnerID), g.Name)
	}
	if n := countRows(t, db, "user_groups", "id = ? AND owner_id IS NULL AND name = ?", s.sharedGroupID, s.sharedGroupName); n != 1 {
		t.Errorf("shared group: want owner NULL and name unchanged; got %d matching rows", n)
	}
	if n := countRows(t, db, "projects", "id = ? AND group_id = ?", s.projectID, s.personalGroupID); n != 1 {
		t.Errorf("project P in personal group: got %d rows, want 1", n)
	}
	for _, table := range userOwnedTables {
		if n := countRows(t, db, table, "user_id = ?", s.userID); n != 0 {
			t.Errorf("%s rows for deleted user: got %d, want 0", table, n)
		}
	}
	if n := countRows(t, db, "group_invitations", "invited_by_id = ?", s.userID); n != 0 {
		t.Errorf("invitations sent by deleted user: got %d, want 0", n)
	}
	if n := countRows(t, db, "devices", "id = ? AND default_user_id IS NULL AND approved_by IS NULL", s.deviceID); n != 1 {
		var d models.Device
		_ = db.First(&d, "id = ?", s.deviceID).Error
		t.Errorf("device: want it kept with both user refs NULL; got default_user_id %q approved_by %q", derefString(d.DefaultUserID), derefString(d.ApprovedByID))
	}

	// V's rows are untouched.
	survivors := []struct{ table, id string }{
		{"users", s.otherUserID},
		{"sessions", s.otherSessionID},
		{"user_group_members", s.otherMemberID},
		{"group_invitations", s.otherInvitationID},
		{"project_users", s.otherProjectUserID},
		{"preview_sessions", s.otherPreviewID},
	}
	for _, sv := range survivors {
		if n := countRows(t, db, sv.table, "id = ?", sv.id); n != 1 {
			t.Errorf("other user's %s row %s: got %d, want 1", sv.table, sv.id, n)
		}
	}
	if n := countRows(t, db, "devices", "id = ? AND default_user_id = ? AND approved_by = ?", s.uninvolvedDeviceID, s.otherUserID, s.otherUserID); n != 1 {
		t.Errorf("other user's device references changed: got %d matching rows, want 1", n)
	}
}

func TestDeleteUser_PersonalGroupNameFreedForReRegistration(t *testing.T) {
	_, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()
	s := seedDeleteUserScenario(t, resolver)

	if _, err := resolver.deleteUser(context.Background(), s.userID); err != nil {
		t.Fatalf("deleteUser: %v", err)
	}
	if err := resolver.db.Create(&models.UserGroup{ID: cuid.New(), Name: s.personalGroupName, IsPersonal: true}).Error; err != nil {
		t.Fatalf("re-creating personal group %q after deleting its user: %v", s.personalGroupName, err)
	}
}

func TestDeleteUser_NotFound_ReturnsFalse(t *testing.T) {
	_, resolver, cleanup := setupDeletePolicyResolverNoFK(t) // models a group whose owner row is gone
	defer cleanup()

	// A personal group whose owner row is already gone: deleting the
	// missing user must report false and change nothing.
	ghost := "no-such-user"
	group := &models.UserGroup{ID: cuid.New(), Name: "ghost's Group", IsPersonal: true, OwnerID: &ghost}
	if err := resolver.db.Create(group).Error; err != nil {
		t.Fatalf("create group: %v", err)
	}

	ok, err := resolver.deleteUser(context.Background(), ghost)
	if err != nil {
		t.Fatalf("deleteUser: %v", err)
	}
	if ok {
		t.Errorf("deleteUser of a missing user returned true, want false")
	}
	if n := countRows(t, resolver.db, "user_groups", "id = ? AND owner_id = ? AND name = ?", group.ID, ghost, "ghost's Group"); n != 1 {
		t.Errorf("group of a missing user changed: got %d matching rows, want 1", n)
	}
}

// enableDeletePolicyAuth attaches an enabled auth service to the resolver.
func enableDeletePolicyAuth(t *testing.T, resolver *Resolver) *auth.Service {
	t.Helper()
	svc, err := auth.NewService(auth.Config{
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
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}
	resolver.SetAuthService(svc)
	return svc
}

func TestDeleteUser_AuthOn_AdminDeletesAndLogsOutAll(t *testing.T) {
	_, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()
	svc := enableDeletePolicyAuth(t, resolver)
	s := seedDeleteUserScenario(t, resolver)

	// A session created through the manager is cached; only LogoutAll
	// evicts it, so a stale cache hit would keep the deleted user signed in.
	info, err := svc.SessionManager().Create(context.Background(), session.CreateSessionInput{
		UserID: s.userID, Email: "u@x.test", Role: "USER", ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	ok, err := resolver.deleteUser(createAdminContext(), s.userID)
	if err != nil {
		t.Fatalf("deleteUser: %v", err)
	}
	if !ok {
		t.Fatalf("deleteUser returned false, want true")
	}
	if n := countRows(t, resolver.db, "sessions", "user_id = ?", s.userID); n != 0 {
		t.Errorf("sessions for deleted user: got %d, want 0", n)
	}
	cached, err := svc.SessionManager().GetByTokenHash(context.Background(), info.TokenHash)
	if err != nil {
		t.Fatalf("GetByTokenHash: %v", err)
	}
	if cached != nil {
		t.Errorf("deleted user's session still resolves from the cache: %+v", cached)
	}
}

func TestDeleteUser_AuthOn_NonAdminRejectedNothingChanged(t *testing.T) {
	_, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()
	enableDeletePolicyAuth(t, resolver)
	s := seedDeleteUserScenario(t, resolver)

	ok, err := resolver.deleteUser(createUserContext(s.otherUserID, "v@x.test"), s.userID)
	if err == nil {
		t.Fatalf("deleteUser by non-admin: want error, got ok=%v", ok)
	}
	assertDeleteUserScenarioUntouched(t, resolver.db, s)
}

func TestDeleteUserGroup_OwnsProjects_Blocked(t *testing.T) {
	_, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()
	db := resolver.db
	group := createTestGroup(t, resolver, "Owner G")
	user := createTestUser(t, resolver, "m@x.test")
	member := addTestGroupMember(t, resolver, user.ID, group.ID, models.GroupRoleMember)
	inv := &models.GroupInvitation{ID: cuid.New(), GroupID: group.ID, Email: "i@x.test", InvitedByID: user.ID, ExpiresAt: time.Now().Add(time.Hour)}
	deletedAt := time.Now()
	for _, v := range []any{
		inv,
		&models.Project{ID: cuid.New(), Name: "live", GroupID: &group.ID},
		&models.Project{ID: cuid.New(), Name: "trashed", GroupID: &group.ID, DeletedAt: &deletedAt},
	} {
		if err := db.Create(v).Error; err != nil {
			t.Fatalf("create %T: %v", v, err)
		}
	}

	ok, err := resolver.deleteUserGroup(context.Background(), group.ID)
	if err == nil {
		t.Fatalf("deleteUserGroup: want error, got ok=%v", ok)
	}
	if err.Error() != "group still owns 2 project(s)" {
		t.Errorf("error = %q, want %q", err.Error(), "group still owns 2 project(s)")
	}
	if ok {
		t.Errorf("deleteUserGroup returned true on a blocked delete")
	}
	if n := countRows(t, db, "user_groups", "id = ?", group.ID); n != 1 {
		t.Errorf("group: got %d rows, want 1", n)
	}
	if n := countRows(t, db, "user_group_members", "id = ?", member.ID); n != 1 {
		t.Errorf("member: got %d rows, want 1", n)
	}
	if n := countRows(t, db, "group_invitations", "id = ?", inv.ID); n != 1 {
		t.Errorf("invitation: got %d rows, want 1", n)
	}
	if n := countRows(t, db, "projects", "group_id = ?", group.ID); n != 2 {
		t.Errorf("projects: got %d rows, want 2", n)
	}
}

func TestDeleteUserGroup_NoProjects_RemovesMembersDeviceMembersInvitations(t *testing.T) {
	_, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()
	db := resolver.db
	group := createTestGroup(t, resolver, "Empty G")
	other := createTestGroup(t, resolver, "Other G")
	user := createTestUser(t, resolver, "m@x.test")
	addTestGroupMember(t, resolver, user.ID, group.ID, models.GroupRoleMember)
	otherMember := addTestGroupMember(t, resolver, user.ID, other.ID, models.GroupRoleMember)
	device := &models.Device{ID: cuid.New(), Name: "iPad", Fingerprint: "fp-g"}
	otherDGM := &models.DeviceGroupMember{ID: cuid.New(), DeviceID: device.ID, GroupID: other.ID}
	otherInv := &models.GroupInvitation{ID: cuid.New(), GroupID: other.ID, Email: "o@x.test", InvitedByID: user.ID, ExpiresAt: time.Now().Add(time.Hour)}
	for _, v := range []any{
		device,
		&models.DeviceGroupMember{ID: cuid.New(), DeviceID: device.ID, GroupID: group.ID},
		otherDGM,
		&models.GroupInvitation{ID: cuid.New(), GroupID: group.ID, Email: "i@x.test", InvitedByID: user.ID, ExpiresAt: time.Now().Add(time.Hour)},
		otherInv,
	} {
		if err := db.Create(v).Error; err != nil {
			t.Fatalf("create %T: %v", v, err)
		}
	}

	ok, err := resolver.deleteUserGroup(context.Background(), group.ID)
	if err != nil {
		t.Fatalf("deleteUserGroup: %v", err)
	}
	if !ok {
		t.Fatalf("deleteUserGroup returned false, want true")
	}
	if n := countRows(t, db, "user_groups", "id = ?", group.ID); n != 0 {
		t.Errorf("group: got %d rows, want 0", n)
	}
	for _, table := range []string{"user_group_members", "device_group_members", "group_invitations"} {
		if n := countRows(t, db, table, "group_id = ?", group.ID); n != 0 {
			t.Errorf("%s rows for deleted group: got %d, want 0", table, n)
		}
	}
	if n := countRows(t, db, "users", "id = ?", user.ID); n != 1 {
		t.Errorf("user: got %d rows, want 1", n)
	}
	if n := countRows(t, db, "devices", "id = ?", device.ID); n != 1 {
		t.Errorf("device: got %d rows, want 1", n)
	}
	for _, sv := range []struct{ table, id string }{
		{"user_group_members", otherMember.ID},
		{"device_group_members", otherDGM.ID},
		{"group_invitations", otherInv.ID},
	} {
		if n := countRows(t, db, sv.table, "id = ?", sv.id); n != 1 {
			t.Errorf("other group's %s row: got %d, want 1", sv.table, n)
		}
	}
}

func TestDeleteUserGroup_NotFound_ReturnsFalse(t *testing.T) {
	_, resolver, cleanup := setupDeletePolicyResolver(t)
	defer cleanup()

	ok, err := resolver.deleteUserGroup(context.Background(), "no-such-group")
	if err != nil {
		t.Fatalf("deleteUserGroup: %v", err)
	}
	if ok {
		t.Errorf("deleteUserGroup of a missing group returned true, want false")
	}
}
