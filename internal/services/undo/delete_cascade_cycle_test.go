package undo

import (
	"context"
	"fmt"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

// These tests pin go#119: repository Delete methods must cascade child rows so
// that undo/redo cycles which delete and then recreate a parent from a
// snapshot never hit "UNIQUE constraint failed" on the children's IDs.
//
// After every Undo/Redo, the tests first fail fatally on a non-nil err (which
// carries the wrapped apply error, e.g. the UNIQUE text), then on
// !result.Success. Intermediate "no orphans" child-count checks use t.Errorf
// so a pre-fix run still reaches the UNIQUE failure that is go#119's symptom.

// countRows returns the number of rows of model matching where/arg, failing
// the test on a query error.
func countRows(t *testing.T, db *gorm.DB, model any, where string, arg any) int64 {
	t.Helper()
	var n int64
	if err := db.Model(model).Where(where, arg).Count(&n).Error; err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return n
}

// mustUndo runs Undo and fails the test on an apply error or unsuccessful result.
func mustUndo(t *testing.T, ctx context.Context, service *Service, projectID, step string) {
	t.Helper()
	result, err := service.Undo(ctx, projectID)
	if err != nil {
		t.Fatalf("%s: Undo returned error: %v", step, err)
	}
	if !result.Success {
		t.Fatalf("%s: Undo not successful: %s", step, result.Message)
	}
}

// mustRedo runs Redo and fails the test on an apply error or unsuccessful result.
func mustRedo(t *testing.T, ctx context.Context, service *Service, projectID, step string) {
	t.Helper()
	result, err := service.Redo(ctx, projectID)
	if err != nil {
		t.Fatalf("%s: Redo returned error: %v", step, err)
	}
	if !result.Success {
		t.Fatalf("%s: Redo not successful: %s", step, result.Message)
	}
}

// createTestInstanceChannel inserts one channel for the fixture.
func createTestInstanceChannel(t *testing.T, db *gorm.DB, fixtureID string) models.InstanceChannel {
	t.Helper()
	channel := models.InstanceChannel{
		ID:           cuid.New(),
		FixtureID:    fixtureID,
		Offset:       0,
		Name:         "Dimmer",
		Type:         "INTENSITY",
		DefaultValue: 128,
	}
	if err := db.Create(&channel).Error; err != nil {
		t.Fatalf("Failed to create instance channel: %v", err)
	}
	return channel
}

// assertFixtureRestored checks that the fixture exists and has exactly the
// one original channel with its original ID and fields.
func assertFixtureRestored(t *testing.T, ctx context.Context, service *Service, fixtureID string, want models.InstanceChannel, step string) {
	t.Helper()
	got, err := service.fixtureRepo.FindByID(ctx, fixtureID)
	if err != nil {
		t.Fatalf("%s: FindByID: %v", step, err)
	}
	if got == nil {
		t.Fatalf("%s: fixture %s should exist", step, fixtureID)
	}
	channels, err := service.fixtureRepo.GetInstanceChannels(ctx, fixtureID)
	if err != nil {
		t.Fatalf("%s: GetInstanceChannels: %v", step, err)
	}
	if len(channels) != 1 {
		t.Fatalf("%s: channels = %d, want 1: %+v", step, len(channels), channels)
	}
	c := channels[0]
	if c.ID != want.ID || c.Offset != want.Offset || c.Name != want.Name || c.Type != want.Type || c.DefaultValue != want.DefaultValue {
		t.Fatalf("%s: channel = %+v, want ID=%s Offset=%d Name=%s Type=%s DefaultValue=%d",
			step, c, want.ID, want.Offset, want.Name, want.Type, want.DefaultValue)
	}
}

// assertFixtureGone checks that the fixture no longer exists. The orphan
// channel count check is non-fatal (see file comment).
func assertFixtureGone(t *testing.T, ctx context.Context, service *Service, db *gorm.DB, fixtureID, step string) {
	t.Helper()
	got, err := service.fixtureRepo.FindByID(ctx, fixtureID)
	if err != nil {
		t.Fatalf("%s: FindByID: %v", step, err)
	}
	if got != nil {
		t.Fatalf("%s: fixture %s should be gone", step, fixtureID)
	}
	if n := countRows(t, db, &models.InstanceChannel{}, "fixture_id = ?", fixtureID); n != 0 {
		t.Errorf("%s: orphan instance_channels for fixture = %d, want 0", step, n)
	}
}

func TestService_UndoRedo_FixtureInstanceCreate_WithChannels_Cycle(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	fixture := createTestFixtureInstance(t, db, project.ID)
	channel := createTestInstanceChannel(t, db, fixture.ID)

	snap, err := service.CaptureFixtureState(ctx, fixture.ID)
	if err != nil {
		t.Fatalf("CaptureFixtureState: %v", err)
	}
	if snap == nil || len(snap.Channels) != 1 {
		t.Fatalf("snapshot should include the fixture and 1 channel, got %+v", snap)
	}

	if err := service.RecordOperation(ctx, project.ID, OperationTypeCreate, EntityTypeFixtureInstance,
		fixture.ID, "Created fixture with channels", nil, snap, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}

	for cycle := 1; cycle <= 2; cycle++ {
		undoStep := fmt.Sprintf("cycle %d undo create", cycle)
		mustUndo(t, ctx, service, project.ID, undoStep)
		assertFixtureGone(t, ctx, service, db, fixture.ID, undoStep)

		redoStep := fmt.Sprintf("cycle %d redo create", cycle)
		mustRedo(t, ctx, service, project.ID, redoStep)
		assertFixtureRestored(t, ctx, service, fixture.ID, channel, redoStep)
	}
}

func TestService_UndoRedo_FixtureInstanceDelete_UndoRedoUndo(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	fixture := createTestFixtureInstance(t, db, project.ID)
	channel := createTestInstanceChannel(t, db, fixture.ID)

	prev, err := service.CaptureFixtureState(ctx, fixture.ID)
	if err != nil {
		t.Fatalf("CaptureFixtureState: %v", err)
	}
	if prev == nil || len(prev.Channels) != 1 {
		t.Fatalf("snapshot should include the fixture and 1 channel, got %+v", prev)
	}

	// Delete with raw db.Delete calls (channels, then the fixture), so this
	// first delete leaves no orphans whatever the repository does. The
	// repository Delete cascade under test runs on the redo step below.
	if err := db.Delete(&models.InstanceChannel{}, "fixture_id = ?", fixture.ID).Error; err != nil {
		t.Fatalf("Failed to delete channels: %v", err)
	}
	if err := db.Delete(fixture).Error; err != nil {
		t.Fatalf("Failed to delete fixture: %v", err)
	}

	if err := service.RecordOperation(ctx, project.ID, OperationTypeDelete, EntityTypeFixtureInstance,
		fixture.ID, "Deleted fixture with channels", prev, nil, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}

	mustUndo(t, ctx, service, project.ID, "undo delete")
	assertFixtureRestored(t, ctx, service, fixture.ID, channel, "undo delete")

	mustRedo(t, ctx, service, project.ID, "redo delete")
	assertFixtureGone(t, ctx, service, db, fixture.ID, "redo delete")

	mustUndo(t, ctx, service, project.ID, "undo delete again")
	assertFixtureRestored(t, ctx, service, fixture.ID, channel, "undo delete again")
}

// assertCueListRestored checks that the cue list exists and has exactly the
// one original cue with its original ID, CueNumber, Name and LookID.
func assertCueListRestored(t *testing.T, ctx context.Context, service *Service, cueListID string, want *models.Cue, step string) {
	t.Helper()
	got, err := service.cueListRepo.FindByID(ctx, cueListID)
	if err != nil {
		t.Fatalf("%s: FindByID: %v", step, err)
	}
	if got == nil {
		t.Fatalf("%s: cue list %s should exist", step, cueListID)
	}
	cues, err := service.cueRepo.FindByCueListID(ctx, cueListID)
	if err != nil {
		t.Fatalf("%s: FindByCueListID: %v", step, err)
	}
	if len(cues) != 1 {
		t.Fatalf("%s: cues = %d, want 1: %+v", step, len(cues), cues)
	}
	c := cues[0]
	if c.ID != want.ID || c.CueNumber != want.CueNumber || c.Name != want.Name || c.LookID != want.LookID {
		t.Fatalf("%s: cue = %+v, want ID=%s CueNumber=%v Name=%s LookID=%s",
			step, c, want.ID, want.CueNumber, want.Name, want.LookID)
	}
}

func TestService_UndoRedo_CueListDelete_UndoRedoUndo(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	look := createTestLook(t, db, project.ID)
	cueList := createTestCueList(t, db, project.ID)
	cue := createTestCue(t, db, cueList.ID, look.ID)

	prev, err := service.CaptureCueListState(ctx, cueList.ID)
	if err != nil {
		t.Fatalf("CaptureCueListState: %v", err)
	}
	if prev == nil || len(prev.Cues) != 1 {
		t.Fatalf("snapshot should include the cue list and 1 cue, got %+v", prev)
	}

	// Delete with raw db.Delete calls (cues, then the cue list), so this
	// first delete leaves no orphans whatever the repository does. The
	// repository Delete cascade under test runs on the redo step below.
	if err := db.Delete(&models.Cue{}, "cue_list_id = ?", cueList.ID).Error; err != nil {
		t.Fatalf("Failed to delete cues: %v", err)
	}
	if err := db.Delete(cueList).Error; err != nil {
		t.Fatalf("Failed to delete cue list: %v", err)
	}

	if err := service.RecordOperation(ctx, project.ID, OperationTypeDelete, EntityTypeCueList,
		cueList.ID, "Deleted cue list with cues", prev, nil, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}

	mustUndo(t, ctx, service, project.ID, "undo delete")
	assertCueListRestored(t, ctx, service, cueList.ID, cue, "undo delete")

	mustRedo(t, ctx, service, project.ID, "redo delete")
	got, err := service.cueListRepo.FindByID(ctx, cueList.ID)
	if err != nil {
		t.Fatalf("redo delete: FindByID: %v", err)
	}
	if got != nil {
		t.Fatalf("redo delete: cue list %s should be gone", cueList.ID)
	}
	if n := countRows(t, db, &models.Cue{}, "cue_list_id = ?", cueList.ID); n != 0 {
		t.Errorf("redo delete: orphan cues for cue list = %d, want 0", n)
	}

	mustUndo(t, ctx, service, project.ID, "undo delete again")
	assertCueListRestored(t, ctx, service, cueList.ID, cue, "undo delete again")
}
