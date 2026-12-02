package resolvers

import (
	"testing"

	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// The resolver test DB enforces foreign keys, so a fixture that points a row
// at a placeholder parent ID (a project "p1", a cuid group ID, the
// "admin-user-id" of createAdminContext) must create that parent first.
// These helpers insert the parent row unless one with the same ID exists.

// createParentGroups inserts a user_groups row for each ID.
func createParentGroups(t *testing.T, db *gorm.DB, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := db.FirstOrCreate(&models.UserGroup{}, models.UserGroup{ID: id, Name: "group " + id}).Error; err != nil {
			t.Fatalf("create parent group %s: %v", id, err)
		}
	}
}

// createParentUser inserts a users row with the given ID.
func createParentUser(t *testing.T, db *gorm.DB, id string) {
	t.Helper()
	if err := db.FirstOrCreate(&models.User{}, models.User{ID: id, Email: id + "@test.local", Role: "USER", IsActive: true}).Error; err != nil {
		t.Fatalf("create parent user %s: %v", id, err)
	}
}

// createParentProject inserts a projects row with the given ID.
func createParentProject(t *testing.T, db *gorm.DB, id string) {
	t.Helper()
	if err := db.FirstOrCreate(&models.Project{}, models.Project{ID: id, Name: "project " + id}).Error; err != nil {
		t.Fatalf("create parent project %s: %v", id, err)
	}
}
