package repositories

import (
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

// seedDefinitionWithChildren creates a definition with 2 channels, 1 mode
// ("Mode 1") and 2 mode channels mapping the mode to both channels.
func seedDefinitionWithChildren(t *testing.T, db *gorm.DB, model string) (def models.FixtureDefinition, mode models.FixtureMode, channels []models.ChannelDefinition) {
	t.Helper()
	id := cuid.New()
	def = models.FixtureDefinition{ID: id, RefID: id, Manufacturer: "Test", Model: model, Type: "DIMMER"}
	if err := db.Create(&def).Error; err != nil {
		t.Fatalf("create definition: %v", err)
	}
	channels = []models.ChannelDefinition{
		{ID: cuid.New(), Name: "Dimmer", Type: "INTENSITY", Offset: 0, DefinitionID: id},
		{ID: cuid.New(), Name: "Strobe", Type: "STROBE", Offset: 1, DefinitionID: id},
	}
	if err := db.Create(&channels).Error; err != nil {
		t.Fatalf("create channels: %v", err)
	}
	mode = models.FixtureMode{ID: cuid.New(), Name: "Mode 1", ChannelCount: 2, DefinitionID: id}
	if err := db.Create(&mode).Error; err != nil {
		t.Fatalf("create mode: %v", err)
	}
	mcs := []models.ModeChannel{
		{ID: cuid.New(), ModeID: mode.ID, ChannelID: channels[0].ID, Offset: 0},
		{ID: cuid.New(), ModeID: mode.ID, ChannelID: channels[1].ID, Offset: 1},
	}
	if err := db.Create(&mcs).Error; err != nil {
		t.Fatalf("create mode channels: %v", err)
	}
	return def, mode, channels
}

func countModelWhere(t *testing.T, db *gorm.DB, model any, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.Model(model).Where(query, args...).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestDeleteDefinitionChildren(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()
	db := testDB.DB

	defA, modeA, chansA := seedDefinitionWithChildren(t, db, "A")
	defB, modeB, chansB := seedDefinitionWithChildren(t, db, "B")

	// An extra mode channel of A (A's mode -> A's channel).
	extra := models.ModeChannel{ID: cuid.New(), ModeID: modeA.ID, ChannelID: chansA[0].ID, Offset: 2}
	if err := db.Create(&extra).Error; err != nil {
		t.Fatalf("create extra mode channel: %v", err)
	}

	if err := DeleteDefinitionChildren(db, defA.ID); err != nil {
		t.Fatalf("DeleteDefinitionChildren: %v", err)
	}

	if n := countModelWhere(t, db, &models.ChannelDefinition{}, "definition_id = ?", defA.ID); n != 0 {
		t.Errorf("A channel_definitions = %d, want 0", n)
	}
	if n := countModelWhere(t, db, &models.FixtureMode{}, "definition_id = ?", defA.ID); n != 0 {
		t.Errorf("A fixture_modes = %d, want 0", n)
	}
	if n := countModelWhere(t, db, &models.ModeChannel{}, "mode_id = ? OR channel_id IN ?", modeA.ID, []string{chansA[0].ID, chansA[1].ID}); n != 0 {
		t.Errorf("A mode_channels = %d, want 0", n)
	}

	if n := countModelWhere(t, db, &models.ChannelDefinition{}, "definition_id = ?", defB.ID); n != 2 {
		t.Errorf("B channel_definitions = %d, want 2", n)
	}
	if n := countModelWhere(t, db, &models.FixtureMode{}, "definition_id = ?", defB.ID); n != 1 {
		t.Errorf("B fixture_modes = %d, want 1", n)
	}
	if n := countModelWhere(t, db, &models.ModeChannel{}, "mode_id = ? AND channel_id IN ?", modeB.ID, []string{chansB[0].ID, chansB[1].ID}); n != 2 {
		t.Errorf("B mode_channels = %d, want 2", n)
	}

	if n := countModelWhere(t, db, &models.FixtureDefinition{}, "id IN ?", []string{defA.ID, defB.ID}); n != 2 {
		t.Errorf("definition rows = %d, want 2 (rows must be kept)", n)
	}
}

// A mode channel of another definition that points at one of the deleted
// definition's channels must not survive as a dangling reference.
func TestDeleteDefinitionChildren_CrossDefinitionModeChannel(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()
	db := testDB.DB

	defA, _, chansA := seedDefinitionWithChildren(t, db, "A")
	_, modeB, _ := seedDefinitionWithChildren(t, db, "B")

	cross := models.ModeChannel{ID: cuid.New(), ModeID: modeB.ID, ChannelID: chansA[1].ID, Offset: 5}
	if err := db.Create(&cross).Error; err != nil {
		t.Fatalf("create cross mode channel: %v", err)
	}

	if err := DeleteDefinitionChildren(db, defA.ID); err != nil {
		t.Fatalf("DeleteDefinitionChildren: %v", err)
	}
	if n := countModelWhere(t, db, &models.ModeChannel{}, "id = ?", cross.ID); n != 0 {
		t.Errorf("cross-definition mode channel still present")
	}
	if n := countModelWhere(t, db, &models.ModeChannel{}, "mode_id = ?", modeB.ID); n != 2 {
		t.Errorf("B's own mode channels = %d, want 2", n)
	}
}

// A mode of another definition that loses a cross-definition mode channel
// in the middle is renumbered to 0..n-1 and its channel_count recomputed.
func TestDeleteDefinitionChildren_RenumbersForeignMode(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()
	db := testDB.DB

	defA, _, chansA := seedDefinitionWithChildren(t, db, "A")
	_, modeB, chansB := seedDefinitionWithChildren(t, db, "B")

	// B's mode becomes [B.Dimmer@0, A.Strobe@1, B.Strobe@2], channel_count 3.
	if err := db.Model(&models.ModeChannel{}).Where("mode_id = ? AND channel_id = ?", modeB.ID, chansB[1].ID).
		Update("offset", 2).Error; err != nil {
		t.Fatalf("move B mode channel: %v", err)
	}
	cross := models.ModeChannel{ID: cuid.New(), ModeID: modeB.ID, ChannelID: chansA[1].ID, Offset: 1}
	if err := db.Create(&cross).Error; err != nil {
		t.Fatalf("create cross mode channel: %v", err)
	}
	if err := db.Model(&models.FixtureMode{}).Where("id = ?", modeB.ID).Update("channel_count", 3).Error; err != nil {
		t.Fatalf("set channel_count: %v", err)
	}

	if err := DeleteDefinitionChildren(db, defA.ID); err != nil {
		t.Fatalf("DeleteDefinitionChildren: %v", err)
	}

	var mcs []models.ModeChannel
	if err := db.Where("mode_id = ?", modeB.ID).Order(`"offset" ASC`).Find(&mcs).Error; err != nil {
		t.Fatalf("load B mode channels: %v", err)
	}
	if len(mcs) != 2 || mcs[0].ChannelID != chansB[0].ID || mcs[0].Offset != 0 ||
		mcs[1].ChannelID != chansB[1].ID || mcs[1].Offset != 1 {
		t.Errorf("B mode channels = %+v, want B.Dimmer@0, B.Strobe@1", mcs)
	}
	var mode models.FixtureMode
	if err := db.First(&mode, "id = ?", modeB.ID).Error; err != nil {
		t.Fatalf("load B mode: %v", err)
	}
	if mode.ChannelCount != 2 {
		t.Errorf("B channel_count = %d, want 2", mode.ChannelCount)
	}
}

// A definition with more channels than SQLite's bound-variable limit
// (32766) must still have its children deleted.
func TestDeleteDefinitionChildren_ManyChannels(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()
	db := testDB.DB

	def, _, _ := seedDefinitionWithChildren(t, db, "Huge")
	const n = 33000
	chans := make([]models.ChannelDefinition, n)
	for i := range chans {
		chans[i] = models.ChannelDefinition{ID: cuid.New(), Name: "C", Type: "OTHER", Offset: i + 2, DefinitionID: def.ID}
	}
	if err := db.CreateInBatches(&chans, 500).Error; err != nil {
		t.Fatalf("create channels: %v", err)
	}

	if err := DeleteDefinitionChildren(db, def.ID); err != nil {
		t.Fatalf("DeleteDefinitionChildren: %v", err)
	}
	if got := countModelWhere(t, db, &models.ChannelDefinition{}, "definition_id = ?", def.ID); got != 0 {
		t.Errorf("channel_definitions = %d, want 0", got)
	}
	if got := countModelWhere(t, db, &models.ModeChannel{}, "1 = 1"); got != 0 {
		t.Errorf("mode_channels = %d, want 0", got)
	}
}

func TestDeleteDefinitionChildren_NoChildren(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()
	db := testDB.DB

	def := models.FixtureDefinition{ID: cuid.New(), Manufacturer: "Test", Model: "Empty"}
	def.RefID = def.ID
	if err := db.Create(&def).Error; err != nil {
		t.Fatalf("create definition: %v", err)
	}
	if err := DeleteDefinitionChildren(db, def.ID); err != nil {
		t.Fatalf("DeleteDefinitionChildren: %v", err)
	}
	if n := countModelWhere(t, db, &models.FixtureDefinition{}, "id = ?", def.ID); n != 1 {
		t.Errorf("definition row removed")
	}
}

func TestDeleteDefinitionChildren_ClosedDB(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	cleanup()
	if err := DeleteDefinitionChildren(testDB.DB, "x"); err == nil {
		t.Fatal("expected error on closed database")
	}
}

func TestModeIDsByName(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()
	db := testDB.DB

	defA, modeA, _ := seedDefinitionWithChildren(t, db, "A")
	seedDefinitionWithChildren(t, db, "B")

	got, err := ModeIDsByName(db, defA.ID)
	if err != nil {
		t.Fatalf("ModeIDsByName: %v", err)
	}
	if len(got) != 1 || got["Mode 1"] != modeA.ID {
		t.Errorf("ModeIDsByName(A) = %v, want {\"Mode 1\": %q}", got, modeA.ID)
	}

	empty, err := ModeIDsByName(db, "unknown")
	if err != nil {
		t.Fatalf("ModeIDsByName(unknown): %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Errorf("ModeIDsByName(unknown) = %v, want empty non-nil map", empty)
	}
}

// Legacy data can hold two modes with the same name. Rows are inserted in
// the opposite of id order, so without an explicit ORDER BY the index scan
// returns "mode-b" first and "mode-a" would win.
func TestModeIDsByName_DuplicateNamesAreDeterministic(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()
	db := testDB.DB
	// Parent definition row (foreign keys are enforced).
	mustCreate(t, db, &models.FixtureDefinition{ID: "def-dup", RefID: "def-dup", Manufacturer: "Legacy", Model: "Dup"})

	for _, id := range []string{"mode-b", "mode-a"} {
		if err := db.Create(&models.FixtureMode{ID: id, Name: "Dup", DefinitionID: "def-dup"}).Error; err != nil {
			t.Fatalf("create mode %s: %v", id, err)
		}
	}
	got, err := ModeIDsByName(db, "def-dup")
	if err != nil {
		t.Fatalf("ModeIDsByName: %v", err)
	}
	if got["Dup"] != "mode-b" {
		t.Errorf("ModeIDsByName(def-dup)[\"Dup\"] = %q, want mode-b (highest ID wins)", got["Dup"])
	}
}

func TestModeIDsByName_ClosedDB(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	cleanup()
	if _, err := ModeIDsByName(testDB.DB, "x"); err == nil {
		t.Fatal("expected error on closed database")
	}
}
