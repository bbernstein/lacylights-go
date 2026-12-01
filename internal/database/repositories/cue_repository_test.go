package repositories

import (
	"context"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
)

// TestCueListRepository_Delete_CascadesCues pins go#119: Delete must remove
// the cue list's cues rows in the same transaction, scoped to the deleted
// cue list only. SQLite FKs are off, so leftover cue rows would keep their
// IDs and collide when undo/redo recreates the cue list from a snapshot.
func TestCueListRepository_Delete_CascadesCues(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()
	ctx := context.Background()
	db := testDB.DB
	repo := NewCueListRepository(db)
	cueRepo := NewCueRepository(db)

	project := &models.Project{ID: cuid.New(), Name: "Test Project"}
	if err := db.Create(project).Error; err != nil {
		t.Fatalf("project: %v", err)
	}
	look := &models.Look{ID: cuid.New(), RefID: cuid.New(), Name: "Test Look", ProjectID: project.ID}
	if err := db.Create(look).Error; err != nil {
		t.Fatalf("look: %v", err)
	}
	a := &models.CueList{ID: cuid.New(), Name: "List A", ProjectID: project.ID}
	b := &models.CueList{ID: cuid.New(), Name: "List B", ProjectID: project.ID}
	for _, cl := range []*models.CueList{a, b} {
		if err := db.Create(cl).Error; err != nil {
			t.Fatalf("cue list %s: %v", cl.Name, err)
		}
	}
	mkCue := func(cueListID string, number float64) *models.Cue {
		t.Helper()
		cue := &models.Cue{ID: cuid.New(), Name: "Cue", CueNumber: number, CueListID: cueListID, LookID: look.ID}
		if err := db.Create(cue).Error; err != nil {
			t.Fatalf("cue %v in %s: %v", number, cueListID, err)
		}
		return cue
	}
	mkCue(a.ID, 1)
	mkCue(a.ID, 2)
	bCue := mkCue(b.ID, 1)

	countCues := func(cueListID string) int64 {
		t.Helper()
		var n int64
		if err := db.Model(&models.Cue{}).Where("cue_list_id = ?", cueListID).Count(&n).Error; err != nil {
			t.Fatalf("count cues: %v", err)
		}
		return n
	}

	if err := repo.Delete(ctx, a.ID); err != nil {
		t.Fatalf("Delete(a): %v", err)
	}
	if n := countCues(a.ID); n != 0 {
		t.Errorf("cues for deleted list A = %d, want 0", n)
	}
	got, err := repo.FindByID(ctx, a.ID)
	if err != nil || got != nil {
		t.Errorf("FindByID(a) after delete = %+v, %v; want nil, nil", got, err)
	}

	// Scoping: deleting list A leaves list B and its cue untouched.
	if gotB, err := repo.FindByID(ctx, b.ID); err != nil || gotB == nil {
		t.Errorf("FindByID(b) after deleting a = %+v, %v; want list B, nil", gotB, err)
	}
	bCues, err := cueRepo.FindByCueListID(ctx, b.ID)
	if err != nil {
		t.Fatalf("FindByCueListID(b): %v", err)
	}
	if len(bCues) != 1 || bCues[0].ID != bCue.ID {
		t.Errorf("list B cues = %+v, want exactly cue %s", bCues, bCue.ID)
	}

	// A nonexistent ID is a no-op that returns nil and touches nothing.
	if err := repo.Delete(ctx, "nonexistent-id"); err != nil {
		t.Errorf("Delete(nonexistent) = %v, want nil", err)
	}
	if n := countCues(b.ID); n != 1 {
		t.Errorf("list B cues after nonexistent delete = %d, want 1", n)
	}
}
