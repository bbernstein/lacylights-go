package repositories

import (
	"context"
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
	db := testsupport.OpenMemoryDB(t, sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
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
	return db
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
