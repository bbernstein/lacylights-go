package repositories

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/migrations"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/testsupport"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// newCascadeTestDB opens an in-memory database with every project-content
// model migrated plus the production ref_id indexes, so delete-cascade tests
// can check that no table is left holding orphan rows.
func newCascadeTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := testsupport.OpenMemoryDBWithFK(t, sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	migrateCascadeSchema(t, db)
	return db
}

// migrateCascadeSchema migrates every project-content model plus the
// production ref_id indexes into db.
func migrateCascadeSchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(
		&models.Project{},
		&models.ProjectUser{},
		&models.PreviewSession{},
		&models.FixtureDefinition{},
		&models.ChannelDefinition{},
		&models.FixtureMode{},
		&models.ModeChannel{},
		&models.FixtureInstance{},
		&models.InstanceChannel{},
		&models.Look{},
		&models.FixtureValue{},
		&models.CueList{},
		&models.Cue{},
		&models.LookBoard{},
		&models.LookBoardButton{},
		&models.Effect{},
		&models.EffectFixture{},
		&models.EffectChannel{},
		&models.CueEffect{},
		&models.Operation{},
		&models.OperationPointer{},
		&models.FixtureGroup{},
		&models.FixtureGroupMember{},
		&models.Setting{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := migrations.CreateRefIDIndexes(db); err != nil {
		t.Fatalf("ref_id indexes: %v", err)
	}
}

// assertNoOrphans fails the test for every reference relation that has rows
// pointing at a parent that no longer exists.
func assertNoOrphans(t *testing.T, db *gorm.DB) {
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

// mustCreate inserts each row, failing the test on error.
func mustCreate(t *testing.T, db *gorm.DB, rows ...any) {
	t.Helper()
	for _, row := range rows {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("create %T: %v", row, err)
		}
	}
}

// countWhere returns the number of rows in table matching the condition.
func countWhere(t *testing.T, db *gorm.DB, table, cond string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.Table(table).Where(cond, args...).Count(&n).Error; err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// seedCascadeProject creates project p1 and a fixture definition d1.
func seedCascadeProject(t *testing.T, db *gorm.DB) {
	t.Helper()
	mustCreate(t, db,
		&models.Project{ID: "p1", Name: "P1"},
		&models.FixtureDefinition{ID: "d1", Manufacturer: "Generic", Model: "Dimmer", Type: "DIMMER", RefID: "d1"},
	)
}

func TestFixtureRepository_Delete_RemovesAllChildRows(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedCascadeProject(t, db)

	mustCreate(t, db,
		&models.FixtureInstance{ID: "fa", Name: "A", DefinitionID: "d1", ProjectID: "p1", RefID: "fa"},
		&models.FixtureInstance{ID: "fb", Name: "B", DefinitionID: "d1", ProjectID: "p1", RefID: "fb"},
		&models.InstanceChannel{ID: "ica1", FixtureID: "fa", Offset: 0, Name: "Dimmer", Type: "INTENSITY"},
		&models.InstanceChannel{ID: "ica2", FixtureID: "fa", Offset: 1, Name: "Red", Type: "RED"},
		&models.InstanceChannel{ID: "icb1", FixtureID: "fb", Offset: 0, Name: "Dimmer", Type: "INTENSITY"},
		&models.FixtureGroup{ID: "g", ProjectID: "p1", Name: "G", RefID: "g"},
		&models.FixtureGroupMember{GroupID: "g", FixtureID: "fa", OrderIndex: 0},
		&models.FixtureGroupMember{GroupID: "g", FixtureID: "fb", OrderIndex: 1},
		&models.Look{ID: "l1", Name: "L1", ProjectID: "p1", RefID: "l1"},
		&models.Look{ID: "l2", Name: "L2", ProjectID: "p1", RefID: "l2"},
		&models.FixtureValue{ID: "fv1a", LookID: "l1", FixtureID: "fa"},
		&models.FixtureValue{ID: "fv1b", LookID: "l1", FixtureID: "fb"},
		&models.FixtureValue{ID: "fv2a", LookID: "l2", FixtureID: "fa"},
		&models.FixtureValue{ID: "fv2b", LookID: "l2", FixtureID: "fb"},
		&models.Effect{ID: "e", Name: "E", ProjectID: "p1"},
		&models.EffectFixture{ID: "efa", EffectID: "e", FixtureID: "fa"},
		&models.EffectFixture{ID: "efb", EffectID: "e", FixtureID: "fb"},
		&models.EffectChannel{ID: "eca1", EffectFixtureID: "efa"},
		&models.EffectChannel{ID: "eca2", EffectFixtureID: "efa"},
		&models.EffectChannel{ID: "ecb1", EffectFixtureID: "efb"},
	)

	if err := NewFixtureRepository(db).Delete(ctx, "fa"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	// Fixture A and every row that referenced it are gone.
	for _, c := range []struct {
		table, cond string
		arg         any
	}{
		{"fixture_instances", "id = ?", "fa"},
		{"instance_channels", "fixture_id = ?", "fa"},
		{"fixture_group_members", "fixture_id = ?", "fa"},
		{"fixture_values", "fixture_id = ?", "fa"},
		{"effect_fixtures", "fixture_id = ?", "fa"},
		{"effect_channels", "id IN ?", []string{"eca1", "eca2"}},
	} {
		if n := countWhere(t, db, c.table, c.cond, c.arg); n != 0 {
			t.Errorf("%s where %s %v: got %d rows, want 0", c.table, c.cond, c.arg, n)
		}
	}

	// Fixture B and its rows, the effect and the group are untouched.
	for _, c := range []struct {
		table, cond string
		arg         any
		want        int64
	}{
		{"fixture_instances", "id = ?", "fb", 1},
		{"instance_channels", "fixture_id = ?", "fb", 1},
		{"fixture_group_members", "fixture_id = ?", "fb", 1},
		{"fixture_values", "fixture_id = ?", "fb", 2},
		{"effect_fixtures", "fixture_id = ?", "fb", 1},
		{"effect_channels", "id = ?", "ecb1", 1},
		{"effects", "id = ?", "e", 1},
		{"fixture_groups", "id = ?", "g", 1},
		{"looks", "id IN ?", []string{"l1", "l2"}, 2},
	} {
		if n := countWhere(t, db, c.table, c.cond, c.arg); n != c.want {
			t.Errorf("%s where %s %v: got %d rows, want %d", c.table, c.cond, c.arg, n, c.want)
		}
	}

	assertNoOrphans(t, db)
}

// seedCueGraph creates look lk, effect e and two cue lists: L1 with cues
// c1 (2 cue_effects) and c2 (1 cue_effect), L2 with cue c3 (1 cue_effect).
func seedCueGraph(t *testing.T, db *gorm.DB) {
	t.Helper()
	seedCascadeProject(t, db)
	mustCreate(t, db,
		&models.Look{ID: "lk", Name: "Look", ProjectID: "p1", RefID: "lk"},
		&models.Effect{ID: "e", Name: "E", ProjectID: "p1"},
		&models.Effect{ID: "e2", Name: "E2", ProjectID: "p1"},
		&models.CueList{ID: "L1", Name: "L1", ProjectID: "p1"},
		&models.CueList{ID: "L2", Name: "L2", ProjectID: "p1"},
		&models.Cue{ID: "c1", Name: "1", CueNumber: 1, CueListID: "L1", LookID: "lk"},
		&models.Cue{ID: "c2", Name: "2", CueNumber: 2, CueListID: "L1", LookID: "lk"},
		&models.Cue{ID: "c3", Name: "1", CueNumber: 1, CueListID: "L2", LookID: "lk"},
		&models.CueEffect{ID: "ce1a", CueID: "c1", EffectID: "e"},
		&models.CueEffect{ID: "ce1b", CueID: "c1", EffectID: "e2"},
		&models.CueEffect{ID: "ce2", CueID: "c2", EffectID: "e"},
		&models.CueEffect{ID: "ce3", CueID: "c3", EffectID: "e"},
	)
}

func TestCueRepository_Delete_RemovesCueEffects(t *testing.T) {
	db := newCascadeTestDB(t)
	seedCueGraph(t, db)

	if err := NewCueRepository(db).Delete(context.Background(), "c1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if n := countWhere(t, db, "cues", "id = ?", "c1"); n != 0 {
		t.Errorf("cue c1 still exists")
	}
	if n := countWhere(t, db, "cue_effects", "cue_id = ?", "c1"); n != 0 {
		t.Errorf("cue_effects for c1: got %d, want 0", n)
	}
	if n := countWhere(t, db, "cue_effects", "cue_id = ?", "c2"); n != 1 {
		t.Errorf("cue_effects for c2: got %d, want 1", n)
	}
	if n := countWhere(t, db, "effects", "id IN ?", []string{"e", "e2"}); n != 2 {
		t.Errorf("effects: got %d, want 2", n)
	}
	assertNoOrphans(t, db)
}

func TestCueRepository_DeleteByCueListID_RemovesCueEffects(t *testing.T) {
	db := newCascadeTestDB(t)
	seedCueGraph(t, db)

	if err := NewCueRepository(db).DeleteByCueListID(context.Background(), "L1"); err != nil {
		t.Fatalf("DeleteByCueListID: %v", err)
	}

	if n := countWhere(t, db, "cues", "cue_list_id = ?", "L1"); n != 0 {
		t.Errorf("cues in L1: got %d, want 0", n)
	}
	if n := countWhere(t, db, "cue_effects", "cue_id IN ?", []string{"c1", "c2"}); n != 0 {
		t.Errorf("cue_effects of L1 cues: got %d, want 0", n)
	}
	if n := countWhere(t, db, "cue_lists", "id = ?", "L1"); n != 1 {
		t.Errorf("cue list L1 should still exist")
	}
	if n := countWhere(t, db, "cues", "cue_list_id = ?", "L2"); n != 1 {
		t.Errorf("cues in L2: got %d, want 1", n)
	}
	if n := countWhere(t, db, "cue_effects", "cue_id = ?", "c3"); n != 1 {
		t.Errorf("cue_effects of c3: got %d, want 1", n)
	}
	assertNoOrphans(t, db)
}

func TestCueListRepository_Delete_RemovesCuesAndCueEffects(t *testing.T) {
	db := newCascadeTestDB(t)
	seedCueGraph(t, db)

	if err := NewCueListRepository(db).Delete(context.Background(), "L1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if n := countWhere(t, db, "cue_lists", "id = ?", "L1"); n != 0 {
		t.Errorf("cue list L1 still exists")
	}
	if n := countWhere(t, db, "cues", "cue_list_id = ?", "L1"); n != 0 {
		t.Errorf("cues in L1: got %d, want 0", n)
	}
	if n := countWhere(t, db, "cue_effects", "cue_id IN ?", []string{"c1", "c2"}); n != 0 {
		t.Errorf("cue_effects of L1 cues: got %d, want 0", n)
	}
	if n := countWhere(t, db, "cue_lists", "id = ?", "L2"); n != 1 {
		t.Errorf("cue list L2 should still exist")
	}
	if n := countWhere(t, db, "cue_effects", "cue_id = ?", "c3"); n != 1 {
		t.Errorf("cue_effects of c3: got %d, want 1", n)
	}
	assertNoOrphans(t, db)
}

func TestFixtureGroupRepository_Delete_RemovesMembers(t *testing.T) {
	db := newCascadeTestDB(t)
	seedCascadeProject(t, db)
	mustCreate(t, db,
		&models.FixtureInstance{ID: "fa", Name: "A", DefinitionID: "d1", ProjectID: "p1", RefID: "fa"},
		&models.FixtureInstance{ID: "fb", Name: "B", DefinitionID: "d1", ProjectID: "p1", RefID: "fb"},
		&models.FixtureGroup{ID: "g", ProjectID: "p1", Name: "G", RefID: "g"},
		&models.FixtureGroupMember{GroupID: "g", FixtureID: "fa", OrderIndex: 0},
		&models.FixtureGroupMember{GroupID: "g", FixtureID: "fb", OrderIndex: 1},
	)

	if err := NewFixtureGroupRepository(db).Delete(context.Background(), "g"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if n := countWhere(t, db, "fixture_groups", "id = ?", "g"); n != 0 {
		t.Errorf("group still exists")
	}
	if n := countWhere(t, db, "fixture_group_members", "group_id = ?", "g"); n != 0 {
		t.Errorf("fixture_group_members for g: got %d, want 0", n)
	}
	if n := countWhere(t, db, "fixture_instances", "id IN ?", []string{"fa", "fb"}); n != 2 {
		t.Errorf("fixtures: got %d, want 2", n)
	}
	assertNoOrphans(t, db)
}

// seedPurgeProjectGraph creates a full content graph for project pid: two
// fixtures with channels, a fixture group with both fixtures, two looks with
// values, a look board with two buttons, a cue list with two cues and two
// cue_effects, an effect with one effect_fixture and two effect_channels,
// one operation plus its pointer, a preview session and a project user.
// Every ID is prefixed with pid so two projects can be seeded side by side.
func seedPurgeProjectGraph(t *testing.T, db *gorm.DB, pid string) {
	t.Helper()
	id := func(s string) string { return pid + "-" + s }
	mustCreate(t, db,
		&models.Project{ID: pid, Name: pid},
		&models.FixtureInstance{ID: id("fa"), Name: "A", DefinitionID: "d1", ProjectID: pid, RefID: id("fa")},
		&models.FixtureInstance{ID: id("fb"), Name: "B", DefinitionID: "d1", ProjectID: pid, RefID: id("fb")},
		&models.InstanceChannel{ID: id("ica"), FixtureID: id("fa"), Offset: 0, Name: "Dimmer", Type: "INTENSITY"},
		&models.InstanceChannel{ID: id("icb"), FixtureID: id("fb"), Offset: 0, Name: "Dimmer", Type: "INTENSITY"},
		&models.FixtureGroup{ID: id("g"), ProjectID: pid, Name: "G", RefID: id("g")},
		&models.FixtureGroupMember{GroupID: id("g"), FixtureID: id("fa"), OrderIndex: 0},
		&models.FixtureGroupMember{GroupID: id("g"), FixtureID: id("fb"), OrderIndex: 1},
		&models.Look{ID: id("l1"), Name: "L1", ProjectID: pid, RefID: id("l1")},
		&models.Look{ID: id("l2"), Name: "L2", ProjectID: pid, RefID: id("l2")},
		&models.FixtureValue{ID: id("fv1"), LookID: id("l1"), FixtureID: id("fa")},
		&models.FixtureValue{ID: id("fv2"), LookID: id("l2"), FixtureID: id("fb")},
		&models.LookBoard{ID: id("bd"), Name: "Board", ProjectID: pid, RefID: id("bd")},
		&models.LookBoardButton{ID: id("bt1"), LookBoardID: id("bd"), LookID: id("l1")},
		&models.LookBoardButton{ID: id("bt2"), LookBoardID: id("bd"), LookID: id("l2")},
		&models.CueList{ID: id("cl"), Name: "CL", ProjectID: pid},
		&models.Cue{ID: id("c1"), Name: "1", CueNumber: 1, CueListID: id("cl"), LookID: id("l1")},
		&models.Cue{ID: id("c2"), Name: "2", CueNumber: 2, CueListID: id("cl"), LookID: id("l2")},
		&models.Effect{ID: id("e"), Name: "E", ProjectID: pid},
		&models.CueEffect{ID: id("ce1"), CueID: id("c1"), EffectID: id("e")},
		&models.CueEffect{ID: id("ce2"), CueID: id("c2"), EffectID: id("e")},
		&models.EffectFixture{ID: id("ef"), EffectID: id("e"), FixtureID: id("fa")},
		&models.EffectChannel{ID: id("ec1"), EffectFixtureID: id("ef")},
		&models.EffectChannel{ID: id("ec2"), EffectFixtureID: id("ef")},
		&models.Operation{ID: id("op"), ProjectID: pid, OperationType: "CREATE", EntityType: "Look", EntityID: id("l1"), Sequence: 1},
		&models.OperationPointer{ID: id("ptr"), ProjectID: pid, CurrentSequence: 1, MaxSequence: 1},
		&models.PreviewSession{ID: id("ps"), ProjectID: pid, UserID: "u1"},
		&models.ProjectUser{ID: id("pu"), ProjectID: pid, UserID: "u1"},
	)
}

// purgeTables lists every table a project purge reads or writes, plus
// fixture_definitions (global, never purged), in a fixed order.
var purgeTables = []string{
	"projects", "fixture_instances", "instance_channels", "fixture_groups",
	"fixture_group_members", "looks", "fixture_values", "look_boards",
	"look_board_buttons", "cue_lists", "cues", "cue_effects", "effects",
	"effect_fixtures", "effect_channels", "operations", "operation_pointers",
	"preview_sessions", "project_users", "fixture_definitions",
}

// purgeTableCounts returns the row count of each table, so a test can
// compare a database before and after a purge.
func purgeTableCounts(t *testing.T, db *gorm.DB, tables []string) map[string]int64 {
	t.Helper()
	out := make(map[string]int64, len(tables))
	for _, table := range tables {
		out[table] = countWhere(t, db, table, "1 = 1")
	}
	return out
}

func TestProjectRepository_PermanentDelete_CascadesWholeGraph(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedCascadeProject(t, db) // project p1 + definition d1 (p1 is the survivor Q here)

	// Project P ("pp") is purged; project Q ("p1") must survive intact.
	seedPurgeProjectGraph(t, db, "pp")
	mustCreate(t, db,
		&models.FixtureInstance{ID: "qa", Name: "QA", DefinitionID: "d1", ProjectID: "p1", RefID: "qa"},
		&models.InstanceChannel{ID: "qica", FixtureID: "qa", Offset: 0, Name: "Dimmer", Type: "INTENSITY"},
		&models.FixtureGroup{ID: "qg", ProjectID: "p1", Name: "QG", RefID: "qg"},
		&models.FixtureGroupMember{GroupID: "qg", FixtureID: "qa", OrderIndex: 0},
		&models.Look{ID: "ql", Name: "QL", ProjectID: "p1", RefID: "ql"},
		&models.FixtureValue{ID: "qfv", LookID: "ql", FixtureID: "qa"},
		&models.LookBoard{ID: "qbd", Name: "QB", ProjectID: "p1", RefID: "qbd"},
		&models.LookBoardButton{ID: "qbt", LookBoardID: "qbd", LookID: "ql"},
		&models.CueList{ID: "qcl", Name: "QCL", ProjectID: "p1"},
		&models.Cue{ID: "qc", Name: "1", CueNumber: 1, CueListID: "qcl", LookID: "ql"},
		&models.Effect{ID: "qe", Name: "QE", ProjectID: "p1"},
		&models.CueEffect{ID: "qce", CueID: "qc", EffectID: "qe"},
		&models.EffectFixture{ID: "qef", EffectID: "qe", FixtureID: "qa"},
		&models.EffectChannel{ID: "qec", EffectFixtureID: "qef"},
		&models.Operation{ID: "qop", ProjectID: "p1", OperationType: "CREATE", EntityType: "Look", EntityID: "ql", Sequence: 1},
		&models.OperationPointer{ID: "qptr", ProjectID: "p1", CurrentSequence: 1, MaxSequence: 1},
		&models.PreviewSession{ID: "qps", ProjectID: "p1", UserID: "u1"},
		&models.ProjectUser{ID: "qpu", ProjectID: "p1", UserID: "u1"},

		// Cross-project references from Q into P.
		&models.Cue{ID: "qx-cue", Name: "2", CueNumber: 2, CueListID: "qcl", LookID: "pp-l1"},
		&models.CueEffect{ID: "qx-ce-cue", CueID: "qx-cue", EffectID: "qe"},
		&models.CueEffect{ID: "qx-ce-eff", CueID: "qc", EffectID: "pp-e"},
		&models.LookBoardButton{ID: "qx-bt", LookBoardID: "qbd", LookID: "pp-l1"},
		&models.EffectFixture{ID: "qx-ef", EffectID: "qe", FixtureID: "pp-fa"},
		&models.EffectChannel{ID: "qx-ec", EffectFixtureID: "qx-ef"},
		&models.FixtureValue{ID: "qx-fv", LookID: "ql", FixtureID: "pp-fa"},
		&models.FixtureGroupMember{GroupID: "qg", FixtureID: "pp-fa", OrderIndex: 1},
	)

	if err := NewProjectRepository(db).PermanentDelete(ctx, "pp"); err != nil {
		t.Fatalf("PermanentDelete: %v", err)
	}

	// Nothing owned by P remains.
	for _, table := range []string{
		"fixture_instances", "looks", "cue_lists", "look_boards", "effects",
		"fixture_groups", "operations", "operation_pointers", "preview_sessions",
		"project_users",
	} {
		if n := countWhere(t, db, table, "project_id = ?", "pp"); n != 0 {
			t.Errorf("%s with project_id pp: got %d, want 0", table, n)
		}
	}
	if n := countWhere(t, db, "projects", "id = ?", "pp"); n != 0 {
		t.Errorf("project pp still exists")
	}
	for _, c := range []struct{ table, prefix string }{
		{"instance_channels", "pp-%"},
		{"fixture_values", "pp-%"},
		{"look_board_buttons", "pp-%"},
		{"cues", "pp-%"},
		{"cue_effects", "pp-%"},
		{"effect_fixtures", "pp-%"},
		{"effect_channels", "pp-%"},
	} {
		if n := countWhere(t, db, c.table, "id LIKE ?", c.prefix); n != 0 {
			t.Errorf("%s with P ids: got %d, want 0", c.table, n)
		}
	}
	if n := countWhere(t, db, "fixture_group_members", "group_id = ?", "pp-g"); n != 0 {
		t.Errorf("fixture_group_members of P group: got %d, want 0", n)
	}

	// Every Q row that pointed into P is gone.
	for _, c := range []struct{ table, cond, arg string }{
		{"cues", "id = ?", "qx-cue"},
		{"cue_effects", "id = ?", "qx-ce-cue"},
		{"cue_effects", "id = ?", "qx-ce-eff"},
		{"look_board_buttons", "id = ?", "qx-bt"},
		{"effect_fixtures", "id = ?", "qx-ef"},
		{"effect_channels", "id = ?", "qx-ec"},
		{"fixture_values", "id = ?", "qx-fv"},
		{"fixture_group_members", "fixture_id = ?", "pp-fa"},
	} {
		if n := countWhere(t, db, c.table, c.cond, c.arg); n != 0 {
			t.Errorf("cross-project %s where %s %s: got %d, want 0", c.table, c.cond, c.arg, n)
		}
	}

	// Every other Q row is still present, with exact counts.
	want := map[string]int64{
		"projects": 1, "fixture_instances": 1, "instance_channels": 1,
		"fixture_groups": 1, "fixture_group_members": 1, "looks": 1,
		"fixture_values": 1, "look_boards": 1, "look_board_buttons": 1,
		"cue_lists": 1, "cues": 1, "cue_effects": 1, "effects": 1,
		"effect_fixtures": 1, "effect_channels": 1, "operations": 1,
		"operation_pointers": 1, "preview_sessions": 1, "project_users": 1,
		"fixture_definitions": 1,
	}
	got := purgeTableCounts(t, db, purgeTables)
	for _, table := range purgeTables {
		if got[table] != want[table] {
			t.Errorf("%s after purge: got %d rows, want %d", table, got[table], want[table])
		}
	}
	for _, c := range []struct{ table, id string }{
		{"fixture_instances", "qa"}, {"instance_channels", "qica"},
		{"fixture_groups", "qg"}, {"looks", "ql"}, {"fixture_values", "qfv"},
		{"look_boards", "qbd"}, {"look_board_buttons", "qbt"},
		{"cue_lists", "qcl"}, {"cues", "qc"}, {"cue_effects", "qce"},
		{"effects", "qe"}, {"effect_fixtures", "qef"}, {"effect_channels", "qec"},
		{"operations", "qop"}, {"operation_pointers", "qptr"},
		{"preview_sessions", "qps"}, {"project_users", "qpu"},
		{"fixture_definitions", "d1"},
	} {
		if n := countWhere(t, db, c.table, "id = ?", c.id); n != 1 {
			t.Errorf("%s %s: got %d rows, want 1", c.table, c.id, n)
		}
	}
	if n := countWhere(t, db, "fixture_group_members", "group_id = ? AND fixture_id = ?", "qg", "qa"); n != 1 {
		t.Errorf("Q group member qa: got %d, want 1", n)
	}

	assertNoOrphans(t, db)
}

// newCascadeFileDB opens a file-backed database with the cascade schema and
// no connection limit, so a statement that bypasses the purge transaction
// commits on its own connection instead of blocking.
func newCascadeFileDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "purge.db")), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open file db: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sql.DB: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	migrateCascadeSchema(t, db)
	return db
}

func TestProjectRepository_PermanentDelete_RollsBackOnFailure(t *testing.T) {
	db := newCascadeFileDB(t)
	ctx := context.Background()
	seedCascadeProject(t, db)
	seedPurgeProjectGraph(t, db, "pp")

	// preview_sessions is purged late (after every content table), so
	// dropping it makes the purge fail after most statements have run.
	if err := db.Exec("DROP TABLE preview_sessions").Error; err != nil {
		t.Fatalf("drop preview_sessions: %v", err)
	}
	tables := make([]string, 0, len(purgeTables))
	for _, table := range purgeTables {
		if table != "preview_sessions" {
			tables = append(tables, table)
		}
	}
	before := purgeTableCounts(t, db, tables)

	if err := NewProjectRepository(db).PermanentDelete(ctx, "pp"); err == nil {
		t.Fatal("PermanentDelete succeeded with preview_sessions missing; want error")
	}

	after := purgeTableCounts(t, db, tables)
	for _, table := range tables {
		if after[table] != before[table] {
			t.Errorf("%s: %d rows before failed purge, %d after (want unchanged)", table, before[table], after[table])
		}
	}
	if n := countWhere(t, db, "projects", "id = ?", "pp"); n != 1 {
		t.Errorf("project pp: got %d rows, want 1", n)
	}
}

// seedLookInUseGraph creates look lk (2 fixture_values) in p1 and an unused
// look other (1 fixture_value), plus a second project p2 for cross-project
// references.
func seedLookInUseGraph(t *testing.T, db *gorm.DB) {
	t.Helper()
	seedCascadeProject(t, db)
	mustCreate(t, db,
		&models.Project{ID: "p2", Name: "P2"},
		&models.FixtureInstance{ID: "fa", Name: "A", DefinitionID: "d1", ProjectID: "p1", RefID: "fa"},
		&models.FixtureInstance{ID: "fb", Name: "B", DefinitionID: "d1", ProjectID: "p1", RefID: "fb"},
		&models.Look{ID: "lk", Name: "Look", ProjectID: "p1", RefID: "lk"},
		&models.Look{ID: "other", Name: "Other", ProjectID: "p1", RefID: "other"},
		&models.FixtureValue{ID: "fvA", LookID: "lk", FixtureID: "fa"},
		&models.FixtureValue{ID: "fvB", LookID: "lk", FixtureID: "fb"},
		&models.FixtureValue{ID: "fvO", LookID: "other", FixtureID: "fa"},
	)
}

func TestLookRepository_Delete_InUse_ReturnsLookInUseErrorAndKeepsValues(t *testing.T) {
	db := newCascadeTestDB(t)
	seedLookInUseGraph(t, db)
	mustCreate(t, db,
		&models.CueList{ID: "L1", Name: "L1", ProjectID: "p1"},
		&models.CueList{ID: "Lx", Name: "Cross", ProjectID: "p2"},
		&models.Cue{ID: "c1", Name: "1", CueNumber: 1, CueListID: "L1", LookID: "lk"},
		&models.Cue{ID: "c2", Name: "2", CueNumber: 2, CueListID: "L1", LookID: "lk"},
		&models.Cue{ID: "cx", Name: "1", CueNumber: 1, CueListID: "Lx", LookID: "lk"},
		&models.LookBoard{ID: "bd", Name: "Board", ProjectID: "p1", RefID: "bd"},
		&models.LookBoardButton{ID: "bt", LookBoardID: "bd", LookID: "lk"},
	)

	err := NewLookRepository(db).Delete(context.Background(), "lk")
	if !errors.Is(err, ErrLookInUse) {
		t.Fatalf("Delete error = %v, want ErrLookInUse", err)
	}
	var inUse *LookInUseError
	if !errors.As(err, &inUse) {
		t.Fatalf("Delete error = %T, want *LookInUseError", err)
	}
	if inUse.CueCount != 3 || inUse.ButtonCount != 1 {
		t.Errorf("counts = %d cue(s), %d button(s); want 3, 1", inUse.CueCount, inUse.ButtonCount)
	}
	if got, want := err.Error(), "Look is used by 3 cue(s) and 1 look board button(s)"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if n := countWhere(t, db, "looks", "id = ?", "lk"); n != 1 {
		t.Errorf("look lk: got %d rows, want 1", n)
	}
	if n := countWhere(t, db, "fixture_values", "look_id = ?", "lk"); n != 2 {
		t.Errorf("fixture_values of lk: got %d, want 2", n)
	}
}

func TestLookRepository_Delete_InUseByButtonOnly(t *testing.T) {
	db := newCascadeTestDB(t)
	seedLookInUseGraph(t, db)
	mustCreate(t, db,
		&models.LookBoard{ID: "bd", Name: "Board", ProjectID: "p2", RefID: "bd"},
		&models.LookBoardButton{ID: "bt", LookBoardID: "bd", LookID: "lk"},
	)

	err := NewLookRepository(db).Delete(context.Background(), "lk")
	if !errors.Is(err, ErrLookInUse) {
		t.Fatalf("Delete error = %v, want ErrLookInUse", err)
	}
	if got, want := err.Error(), "Look is used by 0 cue(s) and 1 look board button(s)"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if n := countWhere(t, db, "looks", "id = ?", "lk"); n != 1 {
		t.Errorf("look lk: got %d rows, want 1", n)
	}
	if n := countWhere(t, db, "fixture_values", "look_id = ?", "lk"); n != 2 {
		t.Errorf("fixture_values of lk: got %d, want 2", n)
	}
}

func TestLookRepository_Delete_Unused_RemovesValues(t *testing.T) {
	db := newCascadeTestDB(t)
	seedLookInUseGraph(t, db)

	if err := NewLookRepository(db).Delete(context.Background(), "lk"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if n := countWhere(t, db, "looks", "id = ?", "lk"); n != 0 {
		t.Errorf("look lk: got %d rows, want 0", n)
	}
	if n := countWhere(t, db, "fixture_values", "look_id = ?", "lk"); n != 0 {
		t.Errorf("fixture_values of lk: got %d, want 0", n)
	}
	if n := countWhere(t, db, "fixture_values", "look_id = ?", "other"); n != 1 {
		t.Errorf("fixture_values of other: got %d, want 1", n)
	}
	assertNoOrphans(t, db)
}
