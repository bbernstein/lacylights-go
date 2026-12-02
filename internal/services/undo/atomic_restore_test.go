package undo

import (
	"context"
	"strings"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/migrations"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

// setupTestDBCanonicalFK is setupTestDB with the canonical foreign keys
// (migrations.NormalizeForeignKeys) enforced, so fixture_values.fixture_id,
// which has no GORM association, rejects a missing fixture as in production.
func setupTestDBCanonicalFK(t *testing.T) (*gorm.DB, func()) {
	t.Helper()
	db, cleanup := setupTestDBNoFK(t)
	if err := db.Transaction(func(tx *gorm.DB) error {
		_, err := migrations.NormalizeForeignKeys(tx)
		return err
	}); err != nil {
		t.Fatalf("NormalizeForeignKeys: %v", err)
	}
	if err := db.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
		t.Fatalf("PRAGMA foreign_keys = ON: %v", err)
	}
	var on int
	if err := db.Raw("PRAGMA foreign_keys").Scan(&on).Error; err != nil || on != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d (err %v), want 1", on, err)
	}
	return db, cleanup
}

func requireForeignKeyError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a foreign-key error, got nil")
	}
	if !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Fatalf("expected a wrapped foreign-key error, got: %v", err)
	}
}

// seedLookWithValue creates a look with one fixture value on fixture f.
func seedLookWithValue(t *testing.T, db *gorm.DB, projectID, fixtureID string) (*models.Look, *models.FixtureValue) {
	t.Helper()
	look := createTestLook(t, db, projectID)
	order := 0
	fv := &models.FixtureValue{ID: cuid.New(), LookID: look.ID, FixtureID: fixtureID, Channels: `[{"offset":0,"value":200}]`, LookOrder: &order}
	if err := db.Create(fv).Error; err != nil {
		t.Fatalf("create fixture value: %v", err)
	}
	return look, fv
}

func lookValues(t *testing.T, db *gorm.DB, lookID string) []models.FixtureValue {
	t.Helper()
	var values []models.FixtureValue
	if err := db.Where("look_id = ?", lookID).Order("look_order ASC").Find(&values).Error; err != nil {
		t.Fatalf("read fixture values: %v", err)
	}
	return values
}

func TestApplyLookSnapshot_ReplacesValuesAtomically(t *testing.T) {
	db, cleanup := setupTestDBCanonicalFK(t)
	defer cleanup()
	ctx := context.Background()
	s := createTestService(t, db)

	project := createTestProject(t, db)
	f1 := createTestFixtureInstance(t, db, project.ID)
	f2 := createTestFixtureInstance(t, db, project.ID)
	look, _ := seedLookWithValue(t, db, project.ID, f1.ID)

	snap := LookSnapshot{
		Look: &models.Look{ID: look.ID, RefID: look.RefID, ProjectID: project.ID, Name: "Restored"},
		FixtureValues: []models.FixtureValue{
			{ID: cuid.New(), LookID: look.ID, FixtureID: f2.ID, Channels: `[{"offset":1,"value":7}]`},
		},
	}
	if _, err := s.applyLookSnapshot(ctx, mustJSON(t, snap), OperationTypeUpdate, look.ID); err != nil {
		t.Fatalf("applyLookSnapshot: %v", err)
	}

	var got models.Look
	if err := db.First(&got, "id = ?", look.ID).Error; err != nil {
		t.Fatalf("read look: %v", err)
	}
	if got.Name != "Restored" {
		t.Errorf("look name = %q, want Restored", got.Name)
	}
	values := lookValues(t, db, look.ID)
	if len(values) != 1 || values[0].FixtureID != f2.ID || values[0].Channels != `[{"offset":1,"value":7}]` {
		t.Errorf("fixture values = %+v, want one value on %s", values, f2.ID)
	}
}

func TestApplyLookSnapshot_MissingFixtureLeavesLookUnchanged(t *testing.T) {
	db, cleanup := setupTestDBCanonicalFK(t)
	defer cleanup()
	ctx := context.Background()
	s := createTestService(t, db)

	project := createTestProject(t, db)
	f1 := createTestFixtureInstance(t, db, project.ID)
	f2 := createTestFixtureInstance(t, db, project.ID)
	look, fv := seedLookWithValue(t, db, project.ID, f1.ID)

	snap := LookSnapshot{
		Look: &models.Look{ID: look.ID, RefID: look.RefID, ProjectID: project.ID, Name: "Restored"},
		FixtureValues: []models.FixtureValue{
			{ID: cuid.New(), LookID: look.ID, FixtureID: f2.ID, Channels: `[]`},
			{ID: cuid.New(), LookID: look.ID, FixtureID: "fixture-that-is-gone", Channels: `[]`},
		},
	}
	_, err := s.applyLookSnapshot(ctx, mustJSON(t, snap), OperationTypeUpdate, look.ID)
	requireForeignKeyError(t, err)

	var got models.Look
	if err := db.First(&got, "id = ?", look.ID).Error; err != nil {
		t.Fatalf("read look: %v", err)
	}
	if got.Name != look.Name {
		t.Errorf("look name = %q, want the original %q", got.Name, look.Name)
	}
	values := lookValues(t, db, look.ID)
	if len(values) != 1 || values[0].ID != fv.ID || values[0].FixtureID != f1.ID || values[0].Channels != fv.Channels {
		t.Errorf("fixture values = %+v, want only the original value %s", values, fv.ID)
	}
}

// seedBoardWithButton creates a look board with one button on look.
func seedBoardWithButton(t *testing.T, db *gorm.DB, projectID, lookID string) (*models.LookBoard, *models.LookBoardButton) {
	t.Helper()
	board := &models.LookBoard{ID: cuid.New(), RefID: cuid.New(), Name: "Board", ProjectID: projectID}
	if err := db.Create(board).Error; err != nil {
		t.Fatalf("create board: %v", err)
	}
	button := &models.LookBoardButton{ID: cuid.New(), LookBoardID: board.ID, LookID: lookID, LayoutX: 10, LayoutY: 20}
	if err := db.Create(button).Error; err != nil {
		t.Fatalf("create button: %v", err)
	}
	return board, button
}

func boardButtons(t *testing.T, db *gorm.DB, boardID string) []models.LookBoardButton {
	t.Helper()
	var buttons []models.LookBoardButton
	if err := db.Where("look_board_id = ?", boardID).Find(&buttons).Error; err != nil {
		t.Fatalf("read buttons: %v", err)
	}
	return buttons
}

func TestApplyLookBoardSnapshot_ReplacesButtonsAtomically(t *testing.T) {
	db, cleanup := setupTestDBCanonicalFK(t)
	defer cleanup()
	ctx := context.Background()
	s := createTestService(t, db)

	project := createTestProject(t, db)
	l1 := createTestLook(t, db, project.ID)
	l2 := createTestLook(t, db, project.ID)
	board, _ := seedBoardWithButton(t, db, project.ID, l1.ID)

	snap := LookBoardSnapshot{
		LookBoard: &models.LookBoard{ID: board.ID, RefID: board.RefID, ProjectID: project.ID, Name: "Restored"},
		Buttons:   []models.LookBoardButton{{ID: cuid.New(), LookBoardID: board.ID, LookID: l2.ID, LayoutX: 5}},
	}
	if _, err := s.applyLookBoardSnapshot(ctx, mustJSON(t, snap), OperationTypeUpdate, board.ID); err != nil {
		t.Fatalf("applyLookBoardSnapshot: %v", err)
	}

	var got models.LookBoard
	if err := db.First(&got, "id = ?", board.ID).Error; err != nil {
		t.Fatalf("read board: %v", err)
	}
	if got.Name != "Restored" {
		t.Errorf("board name = %q, want Restored", got.Name)
	}
	buttons := boardButtons(t, db, board.ID)
	if len(buttons) != 1 || buttons[0].LookID != l2.ID {
		t.Errorf("buttons = %+v, want one button on %s", buttons, l2.ID)
	}
}

func TestApplyLookBoardSnapshot_MissingLookLeavesBoardUnchanged(t *testing.T) {
	db, cleanup := setupTestDBCanonicalFK(t)
	defer cleanup()
	ctx := context.Background()
	s := createTestService(t, db)

	project := createTestProject(t, db)
	l1 := createTestLook(t, db, project.ID)
	l2 := createTestLook(t, db, project.ID)
	board, button := seedBoardWithButton(t, db, project.ID, l1.ID)

	snap := LookBoardSnapshot{
		LookBoard: &models.LookBoard{ID: board.ID, RefID: board.RefID, ProjectID: project.ID, Name: "Restored"},
		Buttons: []models.LookBoardButton{
			{ID: cuid.New(), LookBoardID: board.ID, LookID: l2.ID},
			{ID: cuid.New(), LookBoardID: board.ID, LookID: "look-that-is-gone"},
		},
	}
	_, err := s.applyLookBoardSnapshot(ctx, mustJSON(t, snap), OperationTypeUpdate, board.ID)
	requireForeignKeyError(t, err)

	var got models.LookBoard
	if err := db.First(&got, "id = ?", board.ID).Error; err != nil {
		t.Fatalf("read board: %v", err)
	}
	if got.Name != board.Name {
		t.Errorf("board name = %q, want the original %q", got.Name, board.Name)
	}
	buttons := boardButtons(t, db, board.ID)
	if len(buttons) != 1 || buttons[0].ID != button.ID || buttons[0].LookID != l1.ID {
		t.Errorf("buttons = %+v, want only the original button %s", buttons, button.ID)
	}
}

func TestApplyLookBoardSnapshot_RecreateWithMissingLookCreatesNothing(t *testing.T) {
	db, cleanup := setupTestDBCanonicalFK(t)
	defer cleanup()
	ctx := context.Background()
	s := createTestService(t, db)

	project := createTestProject(t, db)
	boardID := cuid.New()
	snap := LookBoardSnapshot{
		LookBoard: &models.LookBoard{ID: boardID, RefID: boardID, ProjectID: project.ID, Name: "Deleted board"},
		Buttons:   []models.LookBoardButton{{ID: cuid.New(), LookBoardID: boardID, LookID: "look-that-is-gone"}},
	}
	_, err := s.applyLookBoardSnapshot(ctx, mustJSON(t, snap), OperationTypeDelete, boardID)
	requireForeignKeyError(t, err)

	var n int64
	if err := db.Model(&models.LookBoard{}).Where("id = ?", boardID).Count(&n).Error; err != nil {
		t.Fatalf("count boards: %v", err)
	}
	if n != 0 {
		t.Errorf("board rows = %d, want 0 (the failed restore must not recreate it)", n)
	}
}

// seedEffectWithFixture creates an effect with one effect fixture on fixture
// f and one channel on that effect fixture.
func seedEffectWithFixture(t *testing.T, db *gorm.DB, projectID, fixtureID string) (*models.Effect, *models.EffectFixture, *models.EffectChannel) {
	t.Helper()
	effect := &models.Effect{ID: cuid.New(), Name: "Effect", ProjectID: projectID}
	if err := db.Create(effect).Error; err != nil {
		t.Fatalf("create effect: %v", err)
	}
	ef := &models.EffectFixture{ID: cuid.New(), EffectID: effect.ID, FixtureID: fixtureID}
	if err := db.Create(ef).Error; err != nil {
		t.Fatalf("create effect fixture: %v", err)
	}
	offset := 0
	ec := &models.EffectChannel{ID: cuid.New(), EffectFixtureID: ef.ID, ChannelOffset: &offset}
	if err := db.Create(ec).Error; err != nil {
		t.Fatalf("create effect channel: %v", err)
	}
	return effect, ef, ec
}

func effectRows(t *testing.T, db *gorm.DB, effectID string) ([]models.EffectFixture, []models.EffectChannel) {
	t.Helper()
	var fixtures []models.EffectFixture
	if err := db.Where("effect_id = ?", effectID).Order("effect_order ASC").Find(&fixtures).Error; err != nil {
		t.Fatalf("read effect fixtures: %v", err)
	}
	ids := make([]string, 0, len(fixtures))
	for _, f := range fixtures {
		ids = append(ids, f.ID)
	}
	var channels []models.EffectChannel
	if err := db.Where("effect_fixture_id IN ?", ids).Find(&channels).Error; err != nil {
		t.Fatalf("read effect channels: %v", err)
	}
	return fixtures, channels
}

func TestApplyEffectSnapshot_ReplacesFixturesAtomically(t *testing.T) {
	db, cleanup := setupTestDBCanonicalFK(t)
	defer cleanup()
	ctx := context.Background()
	s := createTestService(t, db)

	project := createTestProject(t, db)
	f1 := createTestFixtureInstance(t, db, project.ID)
	f2 := createTestFixtureInstance(t, db, project.ID)
	effect, _, _ := seedEffectWithFixture(t, db, project.ID, f1.ID)

	order, offset := 3, 2
	snap := EffectSnapshot{
		Effect:         &models.Effect{ID: effect.ID, ProjectID: project.ID, Name: "Restored"},
		EffectFixtures: []models.EffectFixture{{ID: "old-ef", EffectID: effect.ID, FixtureID: f2.ID, EffectOrder: &order}},
		EffectChannels: []models.EffectChannel{
			{ID: "old-ec", EffectFixtureID: "old-ef", ChannelOffset: &offset},
			{ID: "stray-ec", EffectFixtureID: "not-in-snapshot", ChannelOffset: &offset},
		},
	}
	if _, err := s.applyEffectSnapshot(ctx, mustJSON(t, snap), OperationTypeUpdate, effect.ID); err != nil {
		t.Fatalf("applyEffectSnapshot: %v", err)
	}

	var got models.Effect
	if err := db.First(&got, "id = ?", effect.ID).Error; err != nil {
		t.Fatalf("read effect: %v", err)
	}
	if got.Name != "Restored" {
		t.Errorf("effect name = %q, want Restored", got.Name)
	}
	fixtures, channels := effectRows(t, db, effect.ID)
	if len(fixtures) != 1 || fixtures[0].FixtureID != f2.ID || fixtures[0].EffectOrder == nil || *fixtures[0].EffectOrder != 3 || fixtures[0].ID == "old-ef" {
		t.Fatalf("effect fixtures = %+v, want one new row on %s with order 3", fixtures, f2.ID)
	}
	if len(channels) != 1 || channels[0].EffectFixtureID != fixtures[0].ID || channels[0].ChannelOffset == nil || *channels[0].ChannelOffset != 2 {
		t.Errorf("effect channels = %+v, want one channel (offset 2) on %s", channels, fixtures[0].ID)
	}
}

func TestApplyEffectSnapshot_MissingFixtureLeavesEffectUnchanged(t *testing.T) {
	db, cleanup := setupTestDBCanonicalFK(t)
	defer cleanup()
	ctx := context.Background()
	s := createTestService(t, db)

	project := createTestProject(t, db)
	f1 := createTestFixtureInstance(t, db, project.ID)
	f2 := createTestFixtureInstance(t, db, project.ID)
	effect, ef, ec := seedEffectWithFixture(t, db, project.ID, f1.ID)

	snap := EffectSnapshot{
		Effect: &models.Effect{ID: effect.ID, ProjectID: project.ID, Name: "Restored"},
		EffectFixtures: []models.EffectFixture{
			{ID: "old-1", EffectID: effect.ID, FixtureID: f2.ID},
			{ID: "old-2", EffectID: effect.ID, FixtureID: "fixture-that-is-gone"},
		},
	}
	_, err := s.applyEffectSnapshot(ctx, mustJSON(t, snap), OperationTypeUpdate, effect.ID)
	requireForeignKeyError(t, err)

	var got models.Effect
	if err := db.First(&got, "id = ?", effect.ID).Error; err != nil {
		t.Fatalf("read effect: %v", err)
	}
	if got.Name != effect.Name {
		t.Errorf("effect name = %q, want the original %q", got.Name, effect.Name)
	}
	fixtures, channels := effectRows(t, db, effect.ID)
	if len(fixtures) != 1 || fixtures[0].ID != ef.ID || fixtures[0].FixtureID != f1.ID {
		t.Errorf("effect fixtures = %+v, want only the original %s", fixtures, ef.ID)
	}
	if len(channels) != 1 || channels[0].ID != ec.ID {
		t.Errorf("effect channels = %+v, want only the original %s", channels, ec.ID)
	}
}
