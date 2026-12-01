package integration

import (
	"context"
	"errors"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/bbernstein/lacylights-go/internal/testsupport"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

// These integration tests pin the FK1 delete policies end to end on a real
// SQLite database, building every row through the repositories:
//   - a look used by cues or look board buttons cannot be deleted, and the
//     blocked delete leaves the look and its fixture values untouched;
//   - a project purge removes the whole project graph, plus other projects'
//     rows that point into it, and leaves zero orphan rows anywhere.

// requireNoOrphans fails the test for every reference relation that has rows
// pointing at a parent that no longer exists.
func requireNoOrphans(t *testing.T, db *gorm.DB, step string) {
	t.Helper()
	counts, err := testsupport.OrphanCounts(db)
	if err != nil {
		t.Fatalf("%s: OrphanCounts: %v", step, err)
	}
	for key, n := range counts {
		if n != 0 {
			t.Errorf("%s: orphan rows in %s: %d", step, key, n)
		}
	}
}

// createLookWithValue creates a look in projectID holding one fixture value
// for fixtureID.
func createLookWithValue(t *testing.T, ctx context.Context, lookRepo *repositories.LookRepository, projectID, fixtureID, name string) *models.Look {
	t.Helper()
	look := &models.Look{ID: cuid.New(), ProjectID: projectID, Name: name}
	values := []models.FixtureValue{{ID: cuid.New(), FixtureID: fixtureID, Channels: `[{"offset":0,"value":200}]`}}
	if err := lookRepo.CreateWithFixtureValues(ctx, look, values); err != nil {
		t.Fatalf("create look %s: %v", name, err)
	}
	return look
}

// createCueUsingLook creates a cue list in projectID with one cue on lookID.
func createCueUsingLook(t *testing.T, ctx context.Context, cueListRepo *repositories.CueListRepository, cueRepo *repositories.CueRepository, projectID, lookID string) *models.Cue {
	t.Helper()
	cueList := &models.CueList{ID: cuid.New(), ProjectID: projectID, Name: "Main"}
	if err := cueListRepo.Create(ctx, cueList); err != nil {
		t.Fatalf("create cue list: %v", err)
	}
	cue := &models.Cue{ID: cuid.New(), CueListID: cueList.ID, LookID: lookID, Name: "1", CueNumber: 1}
	if err := cueRepo.Create(ctx, cue); err != nil {
		t.Fatalf("create cue: %v", err)
	}
	return cue
}

// createButtonUsingLook creates a look board in projectID with one button on
// lookID.
func createButtonUsingLook(t *testing.T, ctx context.Context, boardRepo *repositories.LookBoardRepository, projectID, lookID string) *models.LookBoardButton {
	t.Helper()
	board := &models.LookBoard{ID: cuid.New(), ProjectID: projectID, Name: "Board"}
	if err := boardRepo.Create(ctx, board); err != nil {
		t.Fatalf("create look board: %v", err)
	}
	button := &models.LookBoardButton{ID: cuid.New(), LookBoardID: board.ID, LookID: lookID}
	if err := boardRepo.CreateButton(ctx, button); err != nil {
		t.Fatalf("create look board button: %v", err)
	}
	return button
}

func TestDeletePolicy_LookInUse_BlockedUntilUnreferenced_Integration(t *testing.T) {
	db, cleanup := setupUndoTestDB(t)
	defer cleanup()
	ctx := context.Background()

	_, projectRepo, cueRepo, cueListRepo, lookRepo, fixtureRepo, boardRepo, _ := createUndoTestService(db)
	project, fixture, _ := setupCascadeFixture(t, ctx, db, projectRepo, fixtureRepo)
	look := createLookWithValue(t, ctx, lookRepo, project.ID, fixture.ID, "Warm")
	cue := createCueUsingLook(t, ctx, cueListRepo, cueRepo, project.ID, look.ID)
	button := createButtonUsingLook(t, ctx, boardRepo, project.ID, look.ID)

	assertBlocked := func(step, wantMsg string) {
		t.Helper()
		err := lookRepo.Delete(ctx, look.ID)
		if !errors.Is(err, repositories.ErrLookInUse) {
			t.Fatalf("%s: Delete error = %v, want ErrLookInUse", step, err)
		}
		if err.Error() != wantMsg {
			t.Errorf("%s: Delete error = %q, want %q", step, err.Error(), wantMsg)
		}
		if n := countChildRows(t, db, &models.Look{}, "id = ?", look.ID); n != 1 {
			t.Errorf("%s: look rows = %d, want 1", step, n)
		}
		if n := countChildRows(t, db, &models.FixtureValue{}, "look_id = ?", look.ID); n != 1 {
			t.Errorf("%s: fixture values = %d, want 1 (a blocked delete must not empty the look)", step, n)
		}
	}

	assertBlocked("cue and button", "Look is used by 1 cue(s) and 1 look board button(s)")

	if err := cueRepo.Delete(ctx, cue.ID); err != nil {
		t.Fatalf("delete cue: %v", err)
	}
	assertBlocked("button only", "Look is used by 0 cue(s) and 1 look board button(s)")

	if err := boardRepo.DeleteButton(ctx, button.ID); err != nil {
		t.Fatalf("delete button: %v", err)
	}
	if err := lookRepo.Delete(ctx, look.ID); err != nil {
		t.Fatalf("delete unreferenced look: %v", err)
	}
	if n := countChildRows(t, db, &models.Look{}, "id = ?", look.ID); n != 0 {
		t.Errorf("look rows after delete = %d, want 0", n)
	}
	if n := countChildRows(t, db, &models.FixtureValue{}, "look_id = ?", look.ID); n != 0 {
		t.Errorf("fixture values after delete = %d, want 0", n)
	}
	requireNoOrphans(t, db, "after look delete")
}

func TestDeletePolicy_ProjectPurge_LeavesNoOrphans_Integration(t *testing.T) {
	db, cleanup := setupUndoTestDB(t)
	defer cleanup()
	ctx := context.Background()

	_, projectRepo, cueRepo, cueListRepo, lookRepo, fixtureRepo, boardRepo, effectRepo := createUndoTestService(db)
	groupRepo := repositories.NewFixtureGroupRepository(db)

	// Project P: the full graph that the purge must remove.
	p, pFixture, _ := setupCascadeFixture(t, ctx, db, projectRepo, fixtureRepo)
	pLook := createLookWithValue(t, ctx, lookRepo, p.ID, pFixture.ID, "P look")
	pCue := createCueUsingLook(t, ctx, cueListRepo, cueRepo, p.ID, pLook.ID)
	createButtonUsingLook(t, ctx, boardRepo, p.ID, pLook.ID)
	pEffect := &models.Effect{ID: cuid.New(), ProjectID: p.ID, Name: "P effect"}
	if err := effectRepo.Create(ctx, pEffect); err != nil {
		t.Fatalf("create P effect: %v", err)
	}
	if err := effectRepo.AddFixtureToEffect(ctx, pEffect.ID, pFixture.ID, nil, nil); err != nil {
		t.Fatalf("add P fixture to P effect: %v", err)
	}
	if err := effectRepo.AddEffectToCue(ctx, pCue.ID, pEffect.ID, 100, 1); err != nil {
		t.Fatalf("add P effect to P cue: %v", err)
	}
	if err := groupRepo.CreateWithMembers(ctx, &models.FixtureGroup{ID: cuid.New(), ProjectID: p.ID, Name: "P group"}, []string{pFixture.ID}); err != nil {
		t.Fatalf("create P group: %v", err)
	}

	// Project Q survives. Its own look and cue must stay; its cue on P's look
	// and its effect membership of P's fixture point into P and must go.
	q := &models.Project{ID: cuid.New(), Name: "Q"}
	if err := projectRepo.Create(ctx, q); err != nil {
		t.Fatalf("create Q: %v", err)
	}
	qFixture := &models.FixtureInstance{ID: cuid.New(), ProjectID: q.ID, DefinitionID: pFixture.DefinitionID, Name: "Q wash", Universe: 1, StartChannel: 10}
	if err := fixtureRepo.CreateWithChannels(ctx, qFixture, []models.InstanceChannel{{ID: cuid.New(), Offset: 0, Name: "Dimmer", Type: "INTENSITY"}}); err != nil {
		t.Fatalf("create Q fixture: %v", err)
	}
	qLook := createLookWithValue(t, ctx, lookRepo, q.ID, qFixture.ID, "Q look")
	qCue := createCueUsingLook(t, ctx, cueListRepo, cueRepo, q.ID, qLook.ID)
	qCrossCue := &models.Cue{ID: cuid.New(), CueListID: qCue.CueListID, LookID: pLook.ID, Name: "2", CueNumber: 2}
	if err := cueRepo.Create(ctx, qCrossCue); err != nil {
		t.Fatalf("create Q cue on P look: %v", err)
	}
	qEffect := &models.Effect{ID: cuid.New(), ProjectID: q.ID, Name: "Q effect"}
	if err := effectRepo.Create(ctx, qEffect); err != nil {
		t.Fatalf("create Q effect: %v", err)
	}
	if err := effectRepo.AddFixtureToEffect(ctx, qEffect.ID, pFixture.ID, nil, nil); err != nil {
		t.Fatalf("add P fixture to Q effect: %v", err)
	}
	requireNoOrphans(t, db, "before purge")

	if err := projectRepo.PermanentDelete(ctx, p.ID); err != nil {
		t.Fatalf("PermanentDelete: %v", err)
	}

	requireNoOrphans(t, db, "after purge")
	for _, model := range []any{&models.FixtureInstance{}, &models.Look{}, &models.CueList{}, &models.LookBoard{}, &models.Effect{}, &models.FixtureGroup{}} {
		if n := countChildRows(t, db, model, "project_id = ?", p.ID); n != 0 {
			t.Errorf("%T rows of purged project = %d, want 0", model, n)
		}
	}
	if n := countChildRows(t, db, &models.Cue{}, "id = ?", qCrossCue.ID); n != 0 {
		t.Errorf("Q cue on P look survived the purge")
	}
	if n := countChildRows(t, db, &models.EffectFixture{}, "fixture_id = ?", pFixture.ID); n != 0 {
		t.Errorf("effect memberships of P fixture = %d, want 0", n)
	}
	if n := countChildRows(t, db, &models.Cue{}, "id = ?", qCue.ID); n != 1 {
		t.Errorf("Q's own cue rows = %d, want 1", n)
	}
	if n := countChildRows(t, db, &models.FixtureValue{}, "look_id = ?", qLook.ID); n != 1 {
		t.Errorf("Q's own look values = %d, want 1", n)
	}
	if n := countChildRows(t, db, &models.Effect{}, "id = ?", qEffect.ID); n != 1 {
		t.Errorf("Q effect rows = %d, want 1", n)
	}
}
