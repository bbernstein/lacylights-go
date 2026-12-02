package repositories

import (
	"context"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/testsupport"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// The tests in this file are FK-off twins of delete-cascade tests that run
// on the FK-enforced DB. A server whose startup cleanup cannot fix every
// foreign-key violation boots with foreign keys OFF. On such a server the
// repositories' own child-row deletes are the only cleanup, so they must be
// tested without SQLite doing the work. On the FK-enforced test DB the
// GORM schema declares ON DELETE CASCADE for effect_channels.effect_fixture_id
// and fixture_group_members.group_id, which hides a missing app-level delete.

// newCascadeTestDBNoFK is newCascadeTestDB without foreign-key enforcement.
func newCascadeTestDBNoFK(t *testing.T) *gorm.DB {
	t.Helper()
	db := testsupport.OpenMemoryDB(t, sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	migrateCascadeSchema(t, db)
	requireForeignKeysOff(t, db)
	return db
}

// requireForeignKeysOff fails the test unless PRAGMA foreign_keys is 0, so
// an FK-off twin can never silently run with enforcement on.
func requireForeignKeysOff(t *testing.T, db *gorm.DB) {
	t.Helper()
	var on int
	if err := db.Raw("PRAGMA foreign_keys").Scan(&on).Error; err != nil {
		t.Fatalf("read PRAGMA foreign_keys: %v", err)
	}
	if on != 0 {
		t.Fatalf("PRAGMA foreign_keys = %d, want 0 for an FK-off test", on)
	}
}

func TestFixtureRepository_Delete_RemovesAllChildRows_FKOff(t *testing.T) {
	db := newCascadeTestDBNoFK(t)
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

func TestFixtureGroupRepository_Delete_RemovesMembers_FKOff(t *testing.T) {
	db := newCascadeTestDBNoFK(t)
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
