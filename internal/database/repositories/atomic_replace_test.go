package repositories

import (
	"context"
	"strings"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/migrations"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"gorm.io/gorm"
)

// setupTestDBCanonicalFK is setupTestDB with the canonical foreign keys
// (migrations.NormalizeForeignKeys) enforced, so fixture_values.fixture_id,
// which has no GORM association, rejects a missing fixture as in production.
func setupTestDBCanonicalFK(t *testing.T) (*testDB, func()) {
	t.Helper()
	tdb, cleanup := setupTestDBNoFK(t)
	if err := tdb.DB.Transaction(func(tx *gorm.DB) error {
		_, err := migrations.NormalizeForeignKeys(tx)
		return err
	}); err != nil {
		t.Fatalf("NormalizeForeignKeys: %v", err)
	}
	if err := tdb.DB.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
		t.Fatalf("PRAGMA foreign_keys = ON: %v", err)
	}
	var on int
	if err := tdb.DB.Raw("PRAGMA foreign_keys").Scan(&on).Error; err != nil || on != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d (err %v), want 1", on, err)
	}
	return tdb, cleanup
}

func requireFKError(t *testing.T, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Fatalf("expected a foreign-key error, got: %v", err)
	}
}

// seedReplaceProject creates project p, definition d and fixtures f1, f2.
func seedReplaceProject(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, v := range []any{
		&models.Project{ID: "p", Name: "P"},
		&models.FixtureDefinition{ID: "d", RefID: "d", Manufacturer: "M", Model: "X", Type: "LED_PAR"},
		&models.FixtureInstance{ID: "f1", RefID: "f1", Name: "f1", ProjectID: "p", DefinitionID: "d", Universe: 1, StartChannel: 1},
		&models.FixtureInstance{ID: "f2", RefID: "f2", Name: "f2", ProjectID: "p", DefinitionID: "d", Universe: 1, StartChannel: 10},
	} {
		if err := db.Create(v).Error; err != nil {
			t.Fatalf("seed %T: %v", v, err)
		}
	}
}

func TestLookRepository_ReplaceFixtureValues(t *testing.T) {
	tdb, cleanup := setupTestDBCanonicalFK(t)
	defer cleanup()
	ctx := context.Background()
	db := tdb.DB
	repo := NewLookRepository(db)
	seedReplaceProject(t, db)
	if err := db.Create(&models.Look{ID: "l", RefID: "l", Name: "Original", ProjectID: "p"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.FixtureValue{ID: "fv", LookID: "l", FixtureID: "f1", Channels: "[]"}).Error; err != nil {
		t.Fatal(err)
	}
	values := func() []models.FixtureValue {
		var out []models.FixtureValue
		if err := db.Where("look_id = ?", "l").Find(&out).Error; err != nil {
			t.Fatal(err)
		}
		return out
	}
	name := func() string {
		var l models.Look
		if err := db.First(&l, "id = ?", "l").Error; err != nil {
			t.Fatal(err)
		}
		return l.Name
	}

	// A missing fixture rolls back the save and the delete.
	err := repo.ReplaceFixtureValues(ctx, "l", &models.Look{ID: "l", RefID: "l", Name: "Renamed", ProjectID: "p"},
		[]models.FixtureValue{{FixtureID: "f2", Channels: "[]"}, {FixtureID: "missing", Channels: "[]"}})
	requireFKError(t, err)
	if got := values(); len(got) != 1 || got[0].ID != "fv" {
		t.Errorf("after failed replace: values = %+v, want only fv", got)
	}
	if got := name(); got != "Original" {
		t.Errorf("after failed replace: name = %q, want Original", got)
	}

	// Without a look, only the values are replaced.
	if err := repo.ReplaceFixtureValues(ctx, "l", nil, []models.FixtureValue{{FixtureID: "f2", Channels: "[]"}}); err != nil {
		t.Fatalf("ReplaceFixtureValues: %v", err)
	}
	if got := values(); len(got) != 1 || got[0].FixtureID != "f2" || got[0].ID == "" || got[0].LookID != "l" {
		t.Errorf("after replace: values = %+v, want one value on f2", got)
	}
	if got := name(); got != "Original" {
		t.Errorf("after replace without a look: name = %q, want Original", got)
	}

	// With a look, the row is saved too.
	if err := repo.ReplaceFixtureValues(ctx, "l", &models.Look{ID: "l", RefID: "l", Name: "Renamed", ProjectID: "p"}, nil); err != nil {
		t.Fatalf("ReplaceFixtureValues: %v", err)
	}
	if got := values(); len(got) != 0 {
		t.Errorf("after empty replace: values = %+v, want none", got)
	}
	if got := name(); got != "Renamed" {
		t.Errorf("after replace with a look: name = %q, want Renamed", got)
	}
}

func TestLookRepository_MergeFixtureValues(t *testing.T) {
	tdb, cleanup := setupTestDBCanonicalFK(t)
	defer cleanup()
	ctx := context.Background()
	db := tdb.DB
	repo := NewLookRepository(db)
	seedReplaceProject(t, db)
	if err := db.Create(&models.Look{ID: "l", RefID: "l", Name: "Original", ProjectID: "p"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.FixtureValue{ID: "fv", LookID: "l", FixtureID: "f1", Channels: "[]"}).Error; err != nil {
		t.Fatal(err)
	}
	values := func() []models.FixtureValue {
		var out []models.FixtureValue
		if err := db.Where("look_id = ?", "l").Order("fixture_id").Find(&out).Error; err != nil {
			t.Fatal(err)
		}
		return out
	}
	name := func() string {
		var l models.Look
		if err := db.First(&l, "id = ?", "l").Error; err != nil {
			t.Fatal(err)
		}
		return l.Name
	}
	update := models.FixtureValue{ID: "fv", LookID: "l", FixtureID: "f1", Channels: `[{"offset":0,"value":1}]`}

	// A missing fixture rolls back the save, the update and the earlier insert.
	err := repo.MergeFixtureValues(ctx, "l", &models.Look{ID: "l", RefID: "l", Name: "Renamed", ProjectID: "p"},
		[]models.FixtureValue{update},
		[]models.FixtureValue{{FixtureID: "f2", Channels: "[]"}, {FixtureID: "missing", Channels: "[]"}})
	requireFKError(t, err)
	if got := values(); len(got) != 1 || got[0].ID != "fv" || got[0].Channels != "[]" {
		t.Errorf("after failed merge: values = %+v, want only fv, unchanged", got)
	}
	if got := name(); got != "Original" {
		t.Errorf("after failed merge: name = %q, want Original", got)
	}

	// Without a look, only the values are merged.
	if err := repo.MergeFixtureValues(ctx, "l", nil, []models.FixtureValue{update},
		[]models.FixtureValue{{FixtureID: "f2", Channels: "[]"}}); err != nil {
		t.Fatalf("MergeFixtureValues: %v", err)
	}
	got := values()
	if len(got) != 2 || got[0].ID != "fv" || got[0].Channels != update.Channels ||
		got[1].FixtureID != "f2" || got[1].ID == "" || got[1].LookID != "l" {
		t.Errorf("after merge: values = %+v, want fv updated and a new value on f2", got)
	}
	if got := name(); got != "Original" {
		t.Errorf("after merge without a look: name = %q, want Original", got)
	}

	// With a look, the row is saved too.
	if err := repo.MergeFixtureValues(ctx, "l", &models.Look{ID: "l", RefID: "l", Name: "Renamed", ProjectID: "p"}, nil, nil); err != nil {
		t.Fatalf("MergeFixtureValues: %v", err)
	}
	if got := name(); got != "Renamed" {
		t.Errorf("after merge with a look: name = %q, want Renamed", got)
	}
	if got := values(); len(got) != 2 {
		t.Errorf("after merge with a look and no values: values = %+v, want the 2 values kept", got)
	}
}

func TestLookBoardRepository_RestoreWithButtons(t *testing.T) {
	tdb, cleanup := setupTestDBCanonicalFK(t)
	defer cleanup()
	ctx := context.Background()
	db := tdb.DB
	repo := NewLookBoardRepository(db)
	seedReplaceProject(t, db)
	for _, v := range []any{
		&models.Look{ID: "l1", RefID: "l1", Name: "L1", ProjectID: "p"},
		&models.Look{ID: "l2", RefID: "l2", Name: "L2", ProjectID: "p"},
		&models.LookBoard{ID: "b", RefID: "b", Name: "Original", ProjectID: "p"},
		&models.LookBoardButton{ID: "btn", LookBoardID: "b", LookID: "l1"},
	} {
		if err := db.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	buttons := func(board string) []models.LookBoardButton {
		var out []models.LookBoardButton
		if err := db.Where("look_board_id = ?", board).Find(&out).Error; err != nil {
			t.Fatal(err)
		}
		return out
	}

	// A missing look rolls back the save and the delete.
	err := repo.RestoreWithButtons(ctx, &models.LookBoard{ID: "b", RefID: "b", Name: "Renamed", ProjectID: "p"}, false,
		[]models.LookBoardButton{{LookBoardID: "b", LookID: "l2"}, {LookBoardID: "b", LookID: "missing"}})
	requireFKError(t, err)
	var board models.LookBoard
	if err := db.First(&board, "id = ?", "b").Error; err != nil {
		t.Fatal(err)
	}
	if board.Name != "Original" {
		t.Errorf("after failed restore: name = %q, want Original", board.Name)
	}
	if got := buttons("b"); len(got) != 1 || got[0].ID != "btn" {
		t.Errorf("after failed restore: buttons = %+v, want only btn", got)
	}

	// Update path.
	if err := repo.RestoreWithButtons(ctx, &models.LookBoard{ID: "b", RefID: "b", Name: "Renamed", ProjectID: "p"}, false,
		[]models.LookBoardButton{{LookBoardID: "b", LookID: "l2"}}); err != nil {
		t.Fatalf("RestoreWithButtons: %v", err)
	}
	if got := buttons("b"); len(got) != 1 || got[0].LookID != "l2" || got[0].ID == "" {
		t.Errorf("after restore: buttons = %+v, want one button on l2", got)
	}

	// Create path: ID and RefID default, buttons inserted.
	created := &models.LookBoard{Name: "New", ProjectID: "p"}
	if err := repo.RestoreWithButtons(ctx, created, true, nil); err != nil {
		t.Fatalf("RestoreWithButtons create: %v", err)
	}
	if created.ID == "" || created.RefID != created.ID {
		t.Errorf("created board ID %q RefID %q, want both set and equal", created.ID, created.RefID)
	}
	gone := &models.LookBoard{ID: "b-gone", RefID: "b-gone", Name: "Gone", ProjectID: "p"}
	err = repo.RestoreWithButtons(ctx, gone, true, []models.LookBoardButton{{LookBoardID: "b-gone", LookID: "missing"}})
	requireFKError(t, err)
	var n int64
	if err := db.Model(&models.LookBoard{}).Where("id = ?", "b-gone").Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("failed create left %d board rows, want 0", n)
	}
}

func TestEffectRepository_RestoreWithFixtures(t *testing.T) {
	tdb, cleanup := setupTestDBCanonicalFK(t)
	defer cleanup()
	ctx := context.Background()
	db := tdb.DB
	repo := NewEffectRepository(db)
	seedReplaceProject(t, db)
	offset := 1
	for _, v := range []any{
		&models.Effect{ID: "e", Name: "Original", ProjectID: "p"},
		&models.EffectFixture{ID: "ef", EffectID: "e", FixtureID: "f1"},
		&models.EffectChannel{ID: "ec", EffectFixtureID: "ef", ChannelOffset: &offset},
	} {
		if err := db.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows := func(effect string) ([]models.EffectFixture, []models.EffectChannel) {
		var fs []models.EffectFixture
		if err := db.Where("effect_id = ?", effect).Find(&fs).Error; err != nil {
			t.Fatal(err)
		}
		var cs []models.EffectChannel
		for _, f := range fs {
			var c []models.EffectChannel
			if err := db.Where("effect_fixture_id = ?", f.ID).Find(&c).Error; err != nil {
				t.Fatal(err)
			}
			cs = append(cs, c...)
		}
		return fs, cs
	}

	// A missing fixture rolls back the save and the deletes.
	err := repo.RestoreWithFixtures(ctx, &models.Effect{ID: "e", Name: "Renamed", ProjectID: "p"}, false,
		[]models.EffectFixture{{ID: "o1", FixtureID: "f2"}, {ID: "o2", FixtureID: "missing"}}, nil)
	requireFKError(t, err)
	var e models.Effect
	if err := db.First(&e, "id = ?", "e").Error; err != nil {
		t.Fatal(err)
	}
	if e.Name != "Original" {
		t.Errorf("after failed restore: name = %q, want Original", e.Name)
	}
	if fs, cs := rows("e"); len(fs) != 1 || fs[0].ID != "ef" || len(cs) != 1 || cs[0].ID != "ec" {
		t.Errorf("after failed restore: fixtures %+v channels %+v, want only ef and ec", fs, cs)
	}

	// Update path: new IDs, channels follow their fixture, strays skipped.
	order, scale := 2, 0.5
	if err := repo.RestoreWithFixtures(ctx, &models.Effect{ID: "e", Name: "Renamed", ProjectID: "p"}, false,
		[]models.EffectFixture{{ID: "o1", FixtureID: "f2", EffectOrder: &order, AmplitudeScale: &scale}},
		[]models.EffectChannel{{ID: "c1", EffectFixtureID: "o1", ChannelOffset: &offset}, {ID: "c2", EffectFixtureID: "stray"}}); err != nil {
		t.Fatalf("RestoreWithFixtures: %v", err)
	}
	fs, cs := rows("e")
	if len(fs) != 1 || fs[0].ID == "o1" || fs[0].FixtureID != "f2" || fs[0].EffectOrder == nil || *fs[0].EffectOrder != 2 ||
		fs[0].AmplitudeScale == nil || *fs[0].AmplitudeScale != 0.5 {
		t.Fatalf("after restore: fixtures = %+v, want one new row on f2", fs)
	}
	if len(cs) != 1 || cs[0].ID == "c1" || cs[0].EffectFixtureID != fs[0].ID {
		t.Errorf("after restore: channels = %+v, want one new channel on %s", cs, fs[0].ID)
	}

	// Create path: ID defaults; a missing fixture creates nothing.
	created := &models.Effect{Name: "New", ProjectID: "p"}
	if err := repo.RestoreWithFixtures(ctx, created, true, nil, nil); err != nil {
		t.Fatalf("RestoreWithFixtures create: %v", err)
	}
	if created.ID == "" {
		t.Error("created effect has no ID")
	}
	err = repo.RestoreWithFixtures(ctx, &models.Effect{ID: "e-gone", Name: "Gone", ProjectID: "p"}, true,
		[]models.EffectFixture{{ID: "o", FixtureID: "missing"}}, nil)
	requireFKError(t, err)
	var n int64
	if err := db.Model(&models.Effect{}).Where("id = ?", "e-gone").Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("failed create left %d effect rows, want 0", n)
	}
}
