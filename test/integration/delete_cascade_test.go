package integration

import (
	"context"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/bbernstein/lacylights-go/internal/services/undo"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

// These integration tests pin go#119 end to end on a real SQLite database:
// FixtureRepository.Delete and CueListRepository.Delete cascade their child
// rows, so undo/redo sequences that delete and then recreate a parent from
// its snapshot never fail with "UNIQUE constraint failed" on the child IDs
// and never leave orphan child rows. Unlike the undo package's unit tests,
// every delete here (including the initial user delete) goes through the
// repository Delete methods, with no manual child pre-delete.

func countChildRows(t *testing.T, db *gorm.DB, model any, where, arg string) int64 {
	t.Helper()
	var n int64
	if err := db.Model(model).Where(where, arg).Count(&n).Error; err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return n
}

func runUndo(t *testing.T, ctx context.Context, svc *undo.Service, projectID, step string) {
	t.Helper()
	result, err := svc.Undo(ctx, projectID)
	if err != nil {
		t.Fatalf("%s: Undo returned error: %v", step, err)
	}
	if !result.Success {
		t.Fatalf("%s: Undo not successful: %s", step, result.Message)
	}
}

func runRedo(t *testing.T, ctx context.Context, svc *undo.Service, projectID, step string) {
	t.Helper()
	result, err := svc.Redo(ctx, projectID)
	if err != nil {
		t.Fatalf("%s: Redo returned error: %v", step, err)
	}
	if !result.Success {
		t.Fatalf("%s: Redo not successful: %s", step, result.Message)
	}
}

// setupCascadeFixture creates a project, a definition and a fixture with
// two channels through the repositories.
func setupCascadeFixture(t *testing.T, ctx context.Context, db *gorm.DB, projectRepo *repositories.ProjectRepository, fixtureRepo *repositories.FixtureRepository) (*models.Project, *models.FixtureInstance, []models.InstanceChannel) {
	t.Helper()
	project := &models.Project{ID: cuid.New(), Name: "Cascade Project"}
	if err := projectRepo.Create(ctx, project); err != nil {
		t.Fatalf("Failed to create project: %v", err)
	}
	def := &models.FixtureDefinition{ID: cuid.New(), Manufacturer: "Test", Model: "Cascade", Type: "LED_PAR"}
	if err := db.Create(def).Error; err != nil {
		t.Fatalf("Failed to create fixture definition: %v", err)
	}
	fixture := &models.FixtureInstance{
		ID: cuid.New(), ProjectID: project.ID, DefinitionID: def.ID,
		Name: "Wash 1", Universe: 1, StartChannel: 1,
	}
	channels := []models.InstanceChannel{
		{ID: cuid.New(), Offset: 0, Name: "Dimmer", Type: "INTENSITY", DefaultValue: 0},
		{ID: cuid.New(), Offset: 1, Name: "Red", Type: "RED", DefaultValue: 255},
	}
	if err := fixtureRepo.CreateWithChannels(ctx, fixture, channels); err != nil {
		t.Fatalf("Failed to create fixture with channels: %v", err)
	}
	return project, fixture, channels
}

// assertFixtureWithChannels checks the fixture exists with exactly the
// original channels (same IDs and fields).
func assertFixtureWithChannels(t *testing.T, ctx context.Context, fixtureRepo *repositories.FixtureRepository, fixtureID string, want []models.InstanceChannel, step string) {
	t.Helper()
	got, err := fixtureRepo.FindByID(ctx, fixtureID)
	if err != nil || got == nil {
		t.Fatalf("%s: FindByID = %+v, %v; want fixture", step, got, err)
	}
	channels, err := fixtureRepo.GetInstanceChannels(ctx, fixtureID)
	if err != nil {
		t.Fatalf("%s: GetInstanceChannels: %v", step, err)
	}
	if len(channels) != len(want) {
		t.Fatalf("%s: channels = %d, want %d: %+v", step, len(channels), len(want), channels)
	}
	byID := make(map[string]models.InstanceChannel, len(channels))
	for _, c := range channels {
		byID[c.ID] = c
	}
	for _, w := range want {
		c, ok := byID[w.ID]
		if !ok {
			t.Fatalf("%s: channel %s missing after restore: %+v", step, w.ID, channels)
		}
		if c.Offset != w.Offset || c.Name != w.Name || c.Type != w.Type || c.DefaultValue != w.DefaultValue {
			t.Fatalf("%s: channel = %+v, want %+v", step, c, w)
		}
	}
}

// assertFixtureDeleted checks the fixture is gone and left no channel rows.
func assertFixtureDeleted(t *testing.T, ctx context.Context, db *gorm.DB, fixtureRepo *repositories.FixtureRepository, fixtureID, step string) {
	t.Helper()
	got, err := fixtureRepo.FindByID(ctx, fixtureID)
	if err != nil {
		t.Fatalf("%s: FindByID: %v", step, err)
	}
	if got != nil {
		t.Fatalf("%s: fixture %s should be gone", step, fixtureID)
	}
	if n := countChildRows(t, db, &models.InstanceChannel{}, "fixture_id = ?", fixtureID); n != 0 {
		t.Errorf("%s: orphan instance_channels = %d, want 0", step, n)
	}
}

// TestDeleteCascade_FixtureCreateUndoRedo_Integration: fixture create → undo → redo (twice).
func TestDeleteCascade_FixtureCreateUndoRedo_Integration(t *testing.T) {
	db, cleanup := setupUndoTestDB(t)
	defer cleanup()
	undoService, projectRepo, _, _, _, fixtureRepo, _, _ := createUndoTestService(db)
	ctx := context.Background()

	project, fixture, channels := setupCascadeFixture(t, ctx, db, projectRepo, fixtureRepo)
	snap, err := undoService.CaptureFixtureState(ctx, fixture.ID)
	if err != nil {
		t.Fatalf("CaptureFixtureState: %v", err)
	}
	if err := undoService.RecordOperation(ctx, project.ID, undo.OperationTypeCreate, undo.EntityTypeFixtureInstance,
		fixture.ID, "Create fixture 'Wash 1'", nil, snap, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}

	for _, round := range []string{"round 1", "round 2"} {
		runUndo(t, ctx, undoService, project.ID, round+" undo create")
		assertFixtureDeleted(t, ctx, db, fixtureRepo, fixture.ID, round+" undo create")
		runRedo(t, ctx, undoService, project.ID, round+" redo create")
		assertFixtureWithChannels(t, ctx, fixtureRepo, fixture.ID, channels, round+" redo create")
	}
}

// TestDeleteCascade_FixtureDeleteUndoRedoUndo_Integration: fixture delete → undo → redo → undo.
func TestDeleteCascade_FixtureDeleteUndoRedoUndo_Integration(t *testing.T) {
	db, cleanup := setupUndoTestDB(t)
	defer cleanup()
	undoService, projectRepo, _, _, _, fixtureRepo, _, _ := createUndoTestService(db)
	ctx := context.Background()

	project, fixture, channels := setupCascadeFixture(t, ctx, db, projectRepo, fixtureRepo)
	prev, err := undoService.CaptureFixtureState(ctx, fixture.ID)
	if err != nil {
		t.Fatalf("CaptureFixtureState: %v", err)
	}
	if err := fixtureRepo.Delete(ctx, fixture.ID); err != nil {
		t.Fatalf("FixtureRepository.Delete: %v", err)
	}
	assertFixtureDeleted(t, ctx, db, fixtureRepo, fixture.ID, "initial delete")
	if err := undoService.RecordOperation(ctx, project.ID, undo.OperationTypeDelete, undo.EntityTypeFixtureInstance,
		fixture.ID, "Delete fixture 'Wash 1'", prev, nil, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}

	runUndo(t, ctx, undoService, project.ID, "undo delete")
	assertFixtureWithChannels(t, ctx, fixtureRepo, fixture.ID, channels, "undo delete")
	runRedo(t, ctx, undoService, project.ID, "redo delete")
	assertFixtureDeleted(t, ctx, db, fixtureRepo, fixture.ID, "redo delete")
	runUndo(t, ctx, undoService, project.ID, "undo delete again")
	assertFixtureWithChannels(t, ctx, fixtureRepo, fixture.ID, channels, "undo delete again")
}

// TestDeleteCascade_CueListDeleteUndoRedoUndo_Integration: cue list delete → undo → redo → undo.
func TestDeleteCascade_CueListDeleteUndoRedoUndo_Integration(t *testing.T) {
	db, cleanup := setupUndoTestDB(t)
	defer cleanup()
	undoService, projectRepo, cueRepo, cueListRepo, lookRepo, _, _, _ := createUndoTestService(db)
	ctx := context.Background()

	project := &models.Project{ID: cuid.New(), Name: "Cascade Project"}
	if err := projectRepo.Create(ctx, project); err != nil {
		t.Fatalf("Failed to create project: %v", err)
	}
	look := &models.Look{ID: cuid.New(), ProjectID: project.ID, Name: "Look"}
	if err := lookRepo.Create(ctx, look); err != nil {
		t.Fatalf("Failed to create look: %v", err)
	}
	cueList := &models.CueList{ID: cuid.New(), ProjectID: project.ID, Name: "Act 1"}
	if err := cueListRepo.Create(ctx, cueList); err != nil {
		t.Fatalf("Failed to create cue list: %v", err)
	}
	cues := []*models.Cue{
		{ID: cuid.New(), CueListID: cueList.ID, LookID: look.ID, Name: "Open", CueNumber: 1},
		{ID: cuid.New(), CueListID: cueList.ID, LookID: look.ID, Name: "Close", CueNumber: 2},
	}
	for _, c := range cues {
		if err := cueRepo.Create(ctx, c); err != nil {
			t.Fatalf("Failed to create cue: %v", err)
		}
	}

	assertRestored := func(step string) {
		t.Helper()
		got, err := cueListRepo.FindByID(ctx, cueList.ID)
		if err != nil || got == nil {
			t.Fatalf("%s: FindByID = %+v, %v; want cue list", step, got, err)
		}
		restored, err := cueRepo.FindByCueListID(ctx, cueList.ID)
		if err != nil {
			t.Fatalf("%s: FindByCueListID: %v", step, err)
		}
		if len(restored) != len(cues) {
			t.Fatalf("%s: cues = %d, want %d: %+v", step, len(restored), len(cues), restored)
		}
		byID := make(map[string]models.Cue, len(restored))
		for _, c := range restored {
			byID[c.ID] = c
		}
		for _, w := range cues {
			c, ok := byID[w.ID]
			if !ok {
				t.Fatalf("%s: cue %s missing after restore: %+v", step, w.ID, restored)
			}
			if c.CueNumber != w.CueNumber || c.Name != w.Name || c.LookID != w.LookID {
				t.Fatalf("%s: cue = %+v, want %+v", step, c, *w)
			}
		}
	}
	assertDeleted := func(step string) {
		t.Helper()
		got, err := cueListRepo.FindByID(ctx, cueList.ID)
		if err != nil {
			t.Fatalf("%s: FindByID: %v", step, err)
		}
		if got != nil {
			t.Fatalf("%s: cue list %s should be gone", step, cueList.ID)
		}
		if n := countChildRows(t, db, &models.Cue{}, "cue_list_id = ?", cueList.ID); n != 0 {
			t.Errorf("%s: orphan cues = %d, want 0", step, n)
		}
	}

	prev, err := undoService.CaptureCueListState(ctx, cueList.ID)
	if err != nil {
		t.Fatalf("CaptureCueListState: %v", err)
	}
	if err := cueListRepo.Delete(ctx, cueList.ID); err != nil {
		t.Fatalf("CueListRepository.Delete: %v", err)
	}
	assertDeleted("initial delete")
	if err := undoService.RecordOperation(ctx, project.ID, undo.OperationTypeDelete, undo.EntityTypeCueList,
		cueList.ID, "Delete cue list 'Act 1'", prev, nil, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}

	runUndo(t, ctx, undoService, project.ID, "undo delete")
	assertRestored("undo delete")
	runRedo(t, ctx, undoService, project.ID, "redo delete")
	assertDeleted("redo delete")
	runUndo(t, ctx, undoService, project.ID, "undo delete again")
	assertRestored("undo delete again")
}
