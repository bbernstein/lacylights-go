package undo

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

// These tests pin FK1 Task 3: the repository Delete cascades remove a deleted
// fixture's effect memberships and a deleted cue's cue_effects, so the undo
// snapshots now capture those child rows and the recreate branches restore
// them with their original IDs. Snapshots recorded before the upgrade (no
// cueEffects / effectFixtures / effectChannels keys) must still apply.

// createTestEffectFixtureWithPhase inserts an effect membership with the given phase offset.
func createTestEffectFixtureWithPhase(t *testing.T, db *gorm.DB, effectID, fixtureID string, phase float64) *models.EffectFixture {
	t.Helper()
	ef := &models.EffectFixture{ID: cuid.New(), EffectID: effectID, FixtureID: fixtureID, PhaseOffset: &phase}
	if err := db.Create(ef).Error; err != nil {
		t.Fatalf("Failed to create effect fixture: %v", err)
	}
	return ef
}

// createTestCueEffectWith inserts a cue_effect with the given intensity and speed.
func createTestCueEffectWith(t *testing.T, db *gorm.DB, cueID, effectID string, intensity, speed float64) *models.CueEffect {
	t.Helper()
	ce := &models.CueEffect{ID: cuid.New(), CueID: cueID, EffectID: effectID, Intensity: intensity, Speed: speed}
	if err := db.Create(ce).Error; err != nil {
		t.Fatalf("Failed to create cue effect: %v", err)
	}
	return ce
}

// assertEffectMembership checks that ef exists with its original fields and
// that exactly the given channel IDs belong to it.
func assertEffectMembership(t *testing.T, db *gorm.DB, want *models.EffectFixture, channelIDs []string, step string) {
	t.Helper()
	var got models.EffectFixture
	if err := db.First(&got, "id = ?", want.ID).Error; err != nil {
		t.Fatalf("%s: effect fixture %s not restored: %v", step, want.ID, err)
	}
	if got.EffectID != want.EffectID || got.FixtureID != want.FixtureID ||
		got.PhaseOffset == nil || *got.PhaseOffset != *want.PhaseOffset {
		t.Fatalf("%s: effect fixture = %+v, want %+v", step, got, want)
	}
	if n := countRows(t, db, &models.EffectChannel{}, "effect_fixture_id = ?", want.ID); n != int64(len(channelIDs)) {
		t.Fatalf("%s: effect channels = %d, want %d", step, n, len(channelIDs))
	}
	for _, id := range channelIDs {
		if n := countRows(t, db, &models.EffectChannel{}, "id = ?", id); n != 1 {
			t.Fatalf("%s: effect channel %s not restored", step, id)
		}
	}
}

// assertCueEffect checks that a cue_effect with want's ID exists with its original fields.
func assertCueEffect(t *testing.T, db *gorm.DB, want *models.CueEffect, step string) {
	t.Helper()
	var got models.CueEffect
	if err := db.First(&got, "id = ?", want.ID).Error; err != nil {
		t.Fatalf("%s: cue effect %s not restored: %v", step, want.ID, err)
	}
	if got.CueID != want.CueID || got.EffectID != want.EffectID || got.Intensity != want.Intensity || got.Speed != want.Speed {
		t.Fatalf("%s: cue effect = %+v, want %+v", step, got, want)
	}
}

// orphanEffectChannels counts effect_channels whose effect_fixture is gone.
func orphanEffectChannels(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&models.EffectChannel{}).
		Where("effect_fixture_id NOT IN (SELECT id FROM effect_fixtures)").
		Count(&n).Error; err != nil {
		t.Fatalf("count orphan effect channels: %v", err)
	}
	return n
}

func TestUndo_DeleteFixture_RestoresEffectMembership(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	fixture := createTestFixtureInstance(t, db, project.ID)
	createTestInstanceChannel(t, db, fixture.ID)
	effect := createTestEffect(t, db, project.ID)
	ef := createTestEffectFixtureWithPhase(t, db, effect.ID, fixture.ID, 45)
	ec1 := createTestEffectChannel(t, db, ef.ID)
	ec2 := createTestEffectChannel(t, db, ef.ID)
	channelIDs := []string{ec1.ID, ec2.ID}

	prev, err := service.CaptureFixtureState(ctx, fixture.ID)
	if err != nil {
		t.Fatalf("CaptureFixtureState: %v", err)
	}
	if prev == nil || len(prev.EffectFixtures) != 1 || len(prev.EffectChannels) != 2 {
		t.Fatalf("snapshot should hold 1 effect fixture and 2 effect channels, got %+v", prev)
	}

	if err := service.fixtureRepo.Delete(ctx, fixture.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := service.RecordOperation(ctx, project.ID, OperationTypeDelete, EntityTypeFixtureInstance,
		fixture.ID, "Deleted fixture", prev, nil, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}
	if n := countRows(t, db, &models.EffectFixture{}, "fixture_id = ?", fixture.ID); n != 0 {
		t.Fatalf("after delete: effect fixtures = %d, want 0", n)
	}

	mustUndo(t, ctx, service, project.ID, "undo delete")
	assertEffectMembership(t, db, ef, channelIDs, "undo delete")

	mustRedo(t, ctx, service, project.ID, "redo delete")
	if n := countRows(t, db, &models.EffectFixture{}, "fixture_id = ?", fixture.ID); n != 0 {
		t.Fatalf("redo delete: effect fixtures = %d, want 0", n)
	}
	if n := orphanEffectChannels(t, db); n != 0 {
		t.Fatalf("redo delete: orphan effect channels = %d, want 0", n)
	}

	mustUndo(t, ctx, service, project.ID, "undo delete again")
	assertEffectMembership(t, db, ef, channelIDs, "undo delete again")
}

func TestUndo_DeleteFixture_EffectDeletedMeanwhile_SkipsMembership(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	fixture := createTestFixtureInstance(t, db, project.ID)
	effect := createTestEffect(t, db, project.ID)
	ef := createTestEffectFixtureWithPhase(t, db, effect.ID, fixture.ID, 45)
	createTestEffectChannel(t, db, ef.ID)
	createTestEffectChannel(t, db, ef.ID)

	prev, err := service.CaptureFixtureState(ctx, fixture.ID)
	if err != nil {
		t.Fatalf("CaptureFixtureState: %v", err)
	}
	if err := service.fixtureRepo.Delete(ctx, fixture.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := service.RecordOperation(ctx, project.ID, OperationTypeDelete, EntityTypeFixtureInstance,
		fixture.ID, "Deleted fixture", prev, nil, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}
	// Unrecorded: the effect itself goes away before the undo.
	if err := service.effectRepo.Delete(ctx, effect.ID); err != nil {
		t.Fatalf("effect Delete: %v", err)
	}

	mustUndo(t, ctx, service, project.ID, "undo delete")
	if got, err := service.fixtureRepo.FindByID(ctx, fixture.ID); err != nil || got == nil {
		t.Fatalf("fixture not restored: %v, %v", got, err)
	}
	if n := countRows(t, db, &models.EffectFixture{}, "fixture_id = ?", fixture.ID); n != 0 {
		t.Errorf("effect fixtures for a deleted effect restored: %d, want 0", n)
	}
	if n := orphanEffectChannels(t, db); n != 0 {
		t.Errorf("orphan effect channels = %d, want 0", n)
	}
}

func TestUndo_DeleteCue_RestoresCueEffects(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	look := createTestLook(t, db, project.ID)
	cueList := createTestCueList(t, db, project.ID)
	cue := createTestCue(t, db, cueList.ID, look.ID)
	effect := createTestEffect(t, db, project.ID)
	ce := createTestCueEffectWith(t, db, cue.ID, effect.ID, 55, 2)

	prev, err := service.CaptureCueState(ctx, cue.ID)
	if err != nil {
		t.Fatalf("CaptureCueState: %v", err)
	}
	if prev == nil || len(prev.CueEffects) != 1 {
		t.Fatalf("snapshot should hold 1 cue effect, got %+v", prev)
	}
	if err := service.cueRepo.Delete(ctx, cue.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := service.RecordOperation(ctx, project.ID, OperationTypeDelete, EntityTypeCue,
		cue.ID, "Deleted cue", prev, nil, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}

	mustUndo(t, ctx, service, project.ID, "undo delete")
	assertCueEffect(t, db, ce, "undo delete")

	mustRedo(t, ctx, service, project.ID, "redo delete")
	if n := countRows(t, db, &models.CueEffect{}, "cue_id = ?", cue.ID); n != 0 {
		t.Fatalf("redo delete: cue effects = %d, want 0", n)
	}

	mustUndo(t, ctx, service, project.ID, "undo delete again")
	assertCueEffect(t, db, ce, "undo delete again")
}

func TestUndo_DeleteCueList_RestoresCueEffects(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	look := createTestLook(t, db, project.ID)
	cueList := createTestCueList(t, db, project.ID)
	cue1 := createTestCue(t, db, cueList.ID, look.ID)
	cue2 := createTestCue(t, db, cueList.ID, look.ID)
	cue2.CueNumber = 2
	if err := db.Save(cue2).Error; err != nil {
		t.Fatalf("renumber cue2: %v", err)
	}
	effect := createTestEffect(t, db, project.ID)
	ce1 := createTestCueEffectWith(t, db, cue1.ID, effect.ID, 40, 1.5)
	ce2 := createTestCueEffectWith(t, db, cue2.ID, effect.ID, 80, 3)

	prev, err := service.CaptureCueListState(ctx, cueList.ID)
	if err != nil {
		t.Fatalf("CaptureCueListState: %v", err)
	}
	if prev == nil || len(prev.Cues) != 2 || len(prev.CueEffects) != 2 {
		t.Fatalf("snapshot should hold 2 cues and 2 cue effects, got %+v", prev)
	}
	if err := service.cueListRepo.Delete(ctx, cueList.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := service.RecordOperation(ctx, project.ID, OperationTypeDelete, EntityTypeCueList,
		cueList.ID, "Deleted cue list", prev, nil, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}
	cueIDs := []string{cue1.ID, cue2.ID}

	mustUndo(t, ctx, service, project.ID, "undo delete")
	assertCueEffect(t, db, ce1, "undo delete")
	assertCueEffect(t, db, ce2, "undo delete")

	mustRedo(t, ctx, service, project.ID, "redo delete")
	if n := countRows(t, db, &models.CueEffect{}, "cue_id IN ?", cueIDs); n != 0 {
		t.Fatalf("redo delete: cue effects = %d, want 0", n)
	}

	mustUndo(t, ctx, service, project.ID, "undo delete again")
	if n := countRows(t, db, &models.CueEffect{}, "cue_id IN ?", cueIDs); n != 2 {
		t.Fatalf("undo delete again: cue effects = %d, want 2", n)
	}
	assertCueEffect(t, db, ce1, "undo delete again")
	assertCueEffect(t, db, ce2, "undo delete again")
}

func TestUndo_CueListUpdate_RecreatedCueGetsItsCueEffects(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	look := createTestLook(t, db, project.ID)
	cueList := createTestCueList(t, db, project.ID)
	cueGone := createTestCue(t, db, cueList.ID, look.ID)
	cueKept := createTestCue(t, db, cueList.ID, look.ID)
	cueKept.CueNumber = 2
	if err := db.Save(cueKept).Error; err != nil {
		t.Fatalf("renumber cue: %v", err)
	}
	effect := createTestEffect(t, db, project.ID)
	ceGone := createTestCueEffectWith(t, db, cueGone.ID, effect.ID, 55, 2)
	ceKept := createTestCueEffectWith(t, db, cueKept.ID, effect.ID, 70, 1)

	prev, err := service.CaptureCueListState(ctx, cueList.ID)
	if err != nil {
		t.Fatalf("CaptureCueListState: %v", err)
	}
	if err := service.RecordOperation(ctx, project.ID, OperationTypeUpdate, EntityTypeCueList,
		cueList.ID, "Updated cue list", prev, prev, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}

	// Unrecorded: one cue is deleted (cascading its cue_effect) and the kept
	// cue loses its cue_effect.
	if err := service.cueRepo.Delete(ctx, cueGone.ID); err != nil {
		t.Fatalf("cue Delete: %v", err)
	}
	if err := service.effectRepo.RemoveEffectFromCue(ctx, cueKept.ID, effect.ID); err != nil {
		t.Fatalf("RemoveEffectFromCue: %v", err)
	}

	mustUndo(t, ctx, service, project.ID, "undo update")
	if got, err := service.cueRepo.FindByID(ctx, cueGone.ID); err != nil || got == nil {
		t.Fatalf("cue not recreated: %v, %v", got, err)
	}
	assertCueEffect(t, db, ceGone, "undo update")
	// Update branches never touch cue_effects: the existing cue keeps its
	// current (empty) set.
	if n := countRows(t, db, &models.CueEffect{}, "id = ?", ceKept.ID); n != 0 {
		t.Errorf("cue effect of an existing cue restored by an update branch: got %d, want 0", n)
	}
}

func TestUndo_LegacySnapshotsWithoutNewFields_StillApply(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	look := createTestLook(t, db, project.ID)
	effect := createTestEffect(t, db, project.ID)

	fixture := createTestFixtureInstance(t, db, project.ID)
	channel := createTestInstanceChannel(t, db, fixture.ID)
	createTestEffectFixtureWithPhase(t, db, effect.ID, fixture.ID, 10)

	cueList := createTestCueList(t, db, project.ID)
	listCue := createTestCue(t, db, cueList.ID, look.ID)
	createTestCueEffectWith(t, db, listCue.ID, effect.ID, 50, 1)

	otherList := createTestCueList(t, db, project.ID)
	cue := createTestCue(t, db, otherList.ID, look.ID)
	createTestCueEffectWith(t, db, cue.ID, effect.ID, 60, 1)

	// Pre-FK1 snapshot shapes: no effect or cue_effect keys at all.
	legacyFixture := map[string]any{"fixture": fixture, "channels": []models.InstanceChannel{channel}}
	legacyCueList := map[string]any{"cueList": cueList, "cues": []models.Cue{*listCue}}
	legacyCue := map[string]any{"cue": cue}

	if err := service.fixtureRepo.Delete(ctx, fixture.ID); err != nil {
		t.Fatalf("fixture Delete: %v", err)
	}
	if err := service.RecordOperation(ctx, project.ID, OperationTypeDelete, EntityTypeFixtureInstance,
		fixture.ID, "Deleted fixture", legacyFixture, nil, nil); err != nil {
		t.Fatalf("RecordOperation fixture: %v", err)
	}
	if err := service.cueListRepo.Delete(ctx, cueList.ID); err != nil {
		t.Fatalf("cue list Delete: %v", err)
	}
	if err := service.RecordOperation(ctx, project.ID, OperationTypeDelete, EntityTypeCueList,
		cueList.ID, "Deleted cue list", legacyCueList, nil, nil); err != nil {
		t.Fatalf("RecordOperation cue list: %v", err)
	}
	if err := service.cueRepo.Delete(ctx, cue.ID); err != nil {
		t.Fatalf("cue Delete: %v", err)
	}
	if err := service.RecordOperation(ctx, project.ID, OperationTypeDelete, EntityTypeCue,
		cue.ID, "Deleted cue", legacyCue, nil, nil); err != nil {
		t.Fatalf("RecordOperation cue: %v", err)
	}

	mustUndo(t, ctx, service, project.ID, "undo legacy cue delete")
	if got, err := service.cueRepo.FindByID(ctx, cue.ID); err != nil || got == nil {
		t.Fatalf("cue not recreated from a legacy snapshot: %v, %v", got, err)
	}
	mustUndo(t, ctx, service, project.ID, "undo legacy cue list delete")
	if got, err := service.cueListRepo.FindByID(ctx, cueList.ID); err != nil || got == nil {
		t.Fatalf("cue list not recreated from a legacy snapshot: %v, %v", got, err)
	}
	if got, err := service.cueRepo.FindByID(ctx, listCue.ID); err != nil || got == nil {
		t.Fatalf("cue list's cue not recreated from a legacy snapshot: %v, %v", got, err)
	}
	mustUndo(t, ctx, service, project.ID, "undo legacy fixture delete")
	if got, err := service.fixtureRepo.FindByID(ctx, fixture.ID); err != nil || got == nil {
		t.Fatalf("fixture not recreated from a legacy snapshot: %v, %v", got, err)
	}
}

func TestUndo_CreateCueAndFixture_WithUnrecordedChildren_LeaveNoOrphans(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	look := createTestLook(t, db, project.ID)
	cueList := createTestCueList(t, db, project.ID)
	effect := createTestEffect(t, db, project.ID)

	cue := createTestCue(t, db, cueList.ID, look.ID)
	if err := service.RecordOperation(ctx, project.ID, OperationTypeCreate, EntityTypeCue,
		cue.ID, "Created cue", nil, &CueSnapshot{Cue: cue}, nil); err != nil {
		t.Fatalf("RecordOperation cue: %v", err)
	}
	fixture := createTestFixtureInstance(t, db, project.ID)
	if err := service.RecordOperation(ctx, project.ID, OperationTypeCreate, EntityTypeFixtureInstance,
		fixture.ID, "Created fixture", nil, &FixtureInstanceSnapshot{Fixture: fixture}, nil); err != nil {
		t.Fatalf("RecordOperation fixture: %v", err)
	}

	// Unrecorded children added after the creates.
	createTestCueEffectWith(t, db, cue.ID, effect.ID, 50, 1)
	ef := createTestEffectFixtureWithPhase(t, db, effect.ID, fixture.ID, 0)
	createTestEffectChannel(t, db, ef.ID)

	mustUndo(t, ctx, service, project.ID, "undo create fixture")
	mustUndo(t, ctx, service, project.ID, "undo create cue")

	if n := countRows(t, db, &models.CueEffect{}, "cue_id = ?", cue.ID); n != 0 {
		t.Errorf("cue effects of the undone cue = %d, want 0", n)
	}
	if n := countRows(t, db, &models.EffectFixture{}, "fixture_id = ?", fixture.ID); n != 0 {
		t.Errorf("effect fixtures of the undone fixture = %d, want 0", n)
	}
	if n := countRows(t, db, &models.EffectChannel{}, "effect_fixture_id = ?", ef.ID); n != 0 {
		t.Errorf("effect channels of the undone fixture = %d, want 0", n)
	}
}

// TestUndo_DeleteRestore_ErrorsAreReported checks that a failing child
// restore fails the undo with a wrapped "for undo" error instead of
// silently dropping the children.
func TestUndo_DeleteRestore_ErrorsAreReported(t *testing.T) {
	ctx := context.Background()

	t.Run("fixture effect memberships", func(t *testing.T) {
		db, cleanup := setupTestDB(t)
		defer cleanup()
		service := createTestService(t, db)
		project := createTestProject(t, db)
		fixture := createTestFixtureInstance(t, db, project.ID)
		effect := createTestEffect(t, db, project.ID)
		createTestEffectFixtureWithPhase(t, db, effect.ID, fixture.ID, 0)

		snap, err := service.CaptureFixtureState(ctx, fixture.ID)
		if err != nil {
			t.Fatalf("CaptureFixtureState: %v", err)
		}
		if err := service.fixtureRepo.Delete(ctx, fixture.ID); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if err := db.Migrator().DropTable(&models.Effect{}); err != nil {
			t.Fatalf("drop effects: %v", err)
		}
		_, err = service.applyFixtureSnapshot(ctx, mustJSON(t, snap), OperationTypeDelete, fixture.ID)
		if err == nil || !strings.Contains(err.Error(), "failed to restore effect memberships for undo") {
			t.Fatalf("apply error = %v, want a wrapped effect-membership restore error", err)
		}
	})

	t.Run("cue effects", func(t *testing.T) {
		db, cleanup := setupTestDBNoFK(t) // drops the effects table on purpose
		defer cleanup()
		service := createTestService(t, db)
		project := createTestProject(t, db)
		look := createTestLook(t, db, project.ID)
		cueList := createTestCueList(t, db, project.ID)
		cue := createTestCue(t, db, cueList.ID, look.ID)
		effect := createTestEffect(t, db, project.ID)
		createTestCueEffectWith(t, db, cue.ID, effect.ID, 50, 1)

		cueSnap, err := service.CaptureCueState(ctx, cue.ID)
		if err != nil {
			t.Fatalf("CaptureCueState: %v", err)
		}
		listSnap, err := service.CaptureCueListState(ctx, cueList.ID)
		if err != nil {
			t.Fatalf("CaptureCueListState: %v", err)
		}
		if err := db.Migrator().DropTable(&models.Effect{}); err != nil {
			t.Fatalf("drop effects: %v", err)
		}
		wantMsg := "failed to restore cue effects for undo"

		// Cue recreate branch.
		if err := service.cueRepo.Delete(ctx, cue.ID); err != nil {
			t.Fatalf("cue Delete: %v", err)
		}
		if _, err := service.applyCueSnapshot(ctx, mustJSON(t, cueSnap), OperationTypeDelete, cue.ID); err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("cue apply error = %v, want %q", err, wantMsg)
		}

		// Cue list existing-list branch (the cue was recreated without its
		// cue_effect above; delete it again so the branch must recreate it).
		if err := service.cueRepo.Delete(ctx, cue.ID); err != nil {
			t.Fatalf("cue Delete again: %v", err)
		}
		if _, err := service.applyCueListSnapshot(ctx, mustJSON(t, listSnap), OperationTypeUpdate, cueList.ID); err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("existing-list apply error = %v, want %q", err, wantMsg)
		}

		// Cue list recreate branch.
		if err := service.cueListRepo.Delete(ctx, cueList.ID); err != nil {
			t.Fatalf("cue list Delete: %v", err)
		}
		if _, err := service.applyCueListSnapshot(ctx, mustJSON(t, listSnap), OperationTypeDelete, cueList.ID); err == nil || !strings.Contains(err.Error(), wantMsg) {
			t.Fatalf("recreate-list apply error = %v, want %q", err, wantMsg)
		}
	})
}

// TestUndo_CaptureChildRows_ErrorsAreReturned checks that the capture
// helpers return an error when the child rows cannot be read.
func TestUndo_CaptureChildRows_ErrorsAreReturned(t *testing.T) {
	ctx := context.Background()
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	project := createTestProject(t, db)
	fixture := createTestFixtureInstance(t, db, project.ID)
	look := createTestLook(t, db, project.ID)
	cueList := createTestCueList(t, db, project.ID)
	cue := createTestCue(t, db, cueList.ID, look.ID)

	if err := db.Migrator().DropTable(&models.EffectFixture{}, &models.CueEffect{}); err != nil {
		t.Fatalf("drop tables: %v", err)
	}
	if _, err := service.CaptureFixtureState(ctx, fixture.ID); err == nil {
		t.Error("CaptureFixtureState: want error without effect_fixtures, got nil")
	}
	if _, err := service.CaptureCueState(ctx, cue.ID); err == nil {
		t.Error("CaptureCueState: want error without cue_effects, got nil")
	}
	if _, err := service.CaptureCueListState(ctx, cueList.ID); err == nil {
		t.Error("CaptureCueListState: want error without cue_effects, got nil")
	}
}

// mustJSON marshals v, failing the test on error.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(data)
}

// createLookWithTwoValues creates a look in the project with fixture values
// for two new fixtures and returns the look and the value IDs.
func createLookWithTwoValues(t *testing.T, db *gorm.DB, projectID string) (*models.Look, []string) {
	t.Helper()
	look := createTestLook(t, db, projectID)
	var ids []string
	for i := 0; i < 2; i++ {
		fixture := createTestFixtureInstance(t, db, projectID)
		fv := &models.FixtureValue{ID: cuid.New(), LookID: look.ID, FixtureID: fixture.ID, Channels: "[]"}
		if err := db.Create(fv).Error; err != nil {
			t.Fatalf("Failed to create fixture value: %v", err)
		}
		ids = append(ids, fv.ID)
	}
	return look, ids
}

// assertLookValues checks the look exists with exactly the given fixture value IDs.
func assertLookValues(t *testing.T, db *gorm.DB, lookID string, valueIDs []string, step string) {
	t.Helper()
	if n := countRows(t, db, &models.Look{}, "id = ?", lookID); n != 1 {
		t.Fatalf("%s: look rows = %d, want 1", step, n)
	}
	if n := countRows(t, db, &models.FixtureValue{}, "look_id = ?", lookID); n != int64(len(valueIDs)) {
		t.Fatalf("%s: fixture values = %d, want %d", step, n, len(valueIDs))
	}
	for _, id := range valueIDs {
		if n := countRows(t, db, &models.FixtureValue{}, "id = ?", id); n != 1 {
			t.Fatalf("%s: fixture value %s not present", step, id)
		}
	}
}

func TestUndoRedo_DeleteLook_ValuesRoundTrip(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)
	look, valueIDs := createLookWithTwoValues(t, db, project.ID)

	prev, err := service.CaptureLookState(ctx, look.ID)
	if err != nil {
		t.Fatalf("CaptureLookState: %v", err)
	}
	// No resolver-style pre-delete: the repository Delete removes the values.
	if err := service.lookRepo.Delete(ctx, look.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if n := countRows(t, db, &models.FixtureValue{}, "look_id = ?", look.ID); n != 0 {
		t.Fatalf("after delete: fixture values = %d, want 0", n)
	}
	if err := service.RecordOperation(ctx, project.ID, OperationTypeDelete, EntityTypeLook,
		look.ID, "Deleted look", prev, nil, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}

	mustUndo(t, ctx, service, project.ID, "undo delete")
	assertLookValues(t, db, look.ID, valueIDs, "undo delete")

	mustRedo(t, ctx, service, project.ID, "redo delete")
	if n := countRows(t, db, &models.Look{}, "id = ?", look.ID); n != 0 {
		t.Fatalf("redo delete: look rows = %d, want 0", n)
	}
	if n := countRows(t, db, &models.FixtureValue{}, "look_id = ?", look.ID); n != 0 {
		t.Fatalf("redo delete: fixture values = %d, want 0", n)
	}

	mustUndo(t, ctx, service, project.ID, "undo again")
	assertLookValues(t, db, look.ID, valueIDs, "undo again")
}

func TestUndo_CreateLook_WhileInUse_FailsWithoutEmptyingLook(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)
	look, valueIDs := createLookWithTwoValues(t, db, project.ID)

	created, err := service.CaptureLookState(ctx, look.ID)
	if err != nil {
		t.Fatalf("CaptureLookState: %v", err)
	}
	if err := service.RecordOperation(ctx, project.ID, OperationTypeCreate, EntityTypeLook,
		look.ID, "Created look", nil, created, nil); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}
	// A cue starts using the look without an undo record.
	cueList := createTestCueList(t, db, project.ID)
	createTestCue(t, db, cueList.ID, look.ID)

	result, err := service.Undo(ctx, project.ID)
	if err == nil {
		t.Fatal("undo of create succeeded while a cue uses the look; want error")
	}
	if result == nil || result.Success {
		t.Fatalf("undo result = %+v, want unsuccessful", result)
	}
	if !strings.Contains(result.Message, "Look is used by 1 cue(s)") {
		t.Errorf("undo message = %q, want it to name the cue count", result.Message)
	}
	assertLookValues(t, db, look.ID, valueIDs, "failed undo")
}
