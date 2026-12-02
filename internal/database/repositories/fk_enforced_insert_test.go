package repositories

import (
	"context"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFKEnforced_CueWithDeletedLookRejected pins the go#136 check-then-insert
// race: a cue or look-board button that names a look deleted in the meantime
// is rejected by the foreign key instead of being written as an orphan.
func TestFKEnforced_CueWithDeletedLookRejected(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()
	db := testDB.DB
	ctx := context.Background()

	project := &models.Project{ID: cuid.New(), Name: "FK project " + cuid.Slug()}
	require.NoError(t, db.Create(project).Error)

	cueList := &models.CueList{ID: cuid.New(), Name: "Main", ProjectID: project.ID}
	require.NoError(t, db.Create(cueList).Error)

	board := &models.LookBoard{ID: cuid.New(), Name: "Board", ProjectID: project.ID}
	board.RefID = board.ID
	require.NoError(t, db.Create(board).Error)

	newDeletedLook := func(name string) string {
		t.Helper()
		look := &models.Look{ID: cuid.New(), Name: name, ProjectID: project.ID}
		look.RefID = look.ID
		require.NoError(t, db.Create(look).Error)
		require.NoError(t, NewLookRepository(db).Delete(ctx, look.ID))
		return look.ID
	}

	t.Run("cue", func(t *testing.T) {
		lookID := newDeletedLook("Deleted for cue")
		err := NewCueRepository(db).Create(ctx, &models.Cue{
			Name:      "Cue 1",
			CueNumber: 1,
			CueListID: cueList.ID,
			LookID:    lookID,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "FOREIGN KEY constraint failed")
	})

	t.Run("look board button", func(t *testing.T) {
		lookID := newDeletedLook("Deleted for button")
		err := NewLookBoardRepository(db).CreateButton(ctx, &models.LookBoardButton{
			LookBoardID: board.ID,
			LookID:      lookID,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "FOREIGN KEY constraint failed")
	})
}
