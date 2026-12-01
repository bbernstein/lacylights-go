package resolvers

import (
	"testing"

	"github.com/99designs/gqlgen/client"
	"gorm.io/gorm"
)

// The tests in this file are FK-off twins of BulkDeleteLooks tests that run
// on the FK-enforced DB. A server whose startup cleanup cannot fix every
// foreign-key violation boots with foreign keys OFF, and then the in-use
// guard in LookRepository.Delete is the only thing that keeps a look used by
// a cue from being deleted. With foreign keys on, the NO ACTION foreign key
// rejects that delete and BulkDeleteLooks skips the look anyway, which hides
// a missing guard.

// requireForeignKeysOff fails the test unless PRAGMA foreign_keys is 0, so
// an FK-off twin can never silently run with enforcement on.
func requireForeignKeysOff(t *testing.T, db *gorm.DB) {
	t.Helper()
	var on int
	if err := db.Raw("PRAGMA foreign_keys").Scan(&on).Error; err != nil {
		t.Fatalf("read PRAGMA foreign_keys: %v", err)
	}
	if on != 0 {
		t.Fatalf("PRAGMA foreign_keys = %d, want 0 for an FK-off test", on)
	}
}

func TestBulkDeleteLooks_SkipsInUseLooksWithoutEmptyingThem_FKOff(t *testing.T) {
	c, resolver, cleanup := setupDeletePolicyResolverNoFK(t)
	defer cleanup()
	requireForeignKeysOff(t, resolver.db)

	projectID, fixtureID := seedDeletePolicyFixture(t, c)
	lookA := createDeletePolicyLook(t, c, projectID, fixtureID, "A")
	lookB := createDeletePolicyLook(t, c, projectID, fixtureID, "B")
	createDeletePolicyCue(t, c, projectID, lookA)

	var del struct {
		BulkDeleteLooks struct {
			DeletedCount int      `json:"deletedCount"`
			DeletedIds   []string `json:"deletedIds"`
		} `json:"bulkDeleteLooks"`
	}
	if err := c.Post(`mutation($ids: [ID!]!) { bulkDeleteLooks(lookIds: $ids) { deletedCount deletedIds } }`,
		&del, client.Var("ids", []string{lookA, lookB})); err != nil {
		t.Fatalf("bulkDeleteLooks: %v", err)
	}
	if del.BulkDeleteLooks.DeletedCount != 1 {
		t.Errorf("deletedCount = %d, want 1", del.BulkDeleteLooks.DeletedCount)
	}
	if len(del.BulkDeleteLooks.DeletedIds) != 1 || del.BulkDeleteLooks.DeletedIds[0] != lookB {
		t.Errorf("deletedIds = %v, want [%s]", del.BulkDeleteLooks.DeletedIds, lookB)
	}
	if n := countRows(t, resolver.db, "looks", "id = ?", lookA); n != 1 {
		t.Errorf("in-use look A: got %d rows, want 1", n)
	}
	if n := countRows(t, resolver.db, "fixture_values", "look_id = ?", lookA); n != 1 {
		t.Errorf("look A fixture values after skipped delete: got %d, want 1", n)
	}
	if n := countRows(t, resolver.db, "looks", "id = ?", lookB); n != 0 {
		t.Errorf("look B: got %d rows, want 0", n)
	}
	if n := countRows(t, resolver.db, "fixture_values", "look_id = ?", lookB); n != 0 {
		t.Errorf("look B fixture values: got %d, want 0", n)
	}
	assertNoOrphanRows(t, resolver.db)
}

func TestBulkDeleteLooks_AllInUseOrMissing_DeletesNothing_FKOff(t *testing.T) {
	c, resolver, cleanup := setupDeletePolicyResolverNoFK(t)
	defer cleanup()
	requireForeignKeysOff(t, resolver.db)

	projectID, fixtureID := seedDeletePolicyFixture(t, c)
	lookA := createDeletePolicyLook(t, c, projectID, fixtureID, "A")
	createDeletePolicyCue(t, c, projectID, lookA)

	var del struct {
		BulkDeleteLooks struct {
			DeletedCount int      `json:"deletedCount"`
			DeletedIds   []string `json:"deletedIds"`
		} `json:"bulkDeleteLooks"`
	}
	if err := c.Post(`mutation($ids: [ID!]!) { bulkDeleteLooks(lookIds: $ids) { deletedCount deletedIds } }`,
		&del, client.Var("ids", []string{lookA, "no-such-look"})); err != nil {
		t.Fatalf("bulkDeleteLooks: %v", err)
	}
	if del.BulkDeleteLooks.DeletedCount != 0 {
		t.Errorf("deletedCount = %d, want 0 (one look in use, one ID missing)", del.BulkDeleteLooks.DeletedCount)
	}
	if len(del.BulkDeleteLooks.DeletedIds) != 0 {
		t.Errorf("deletedIds = %v, want none", del.BulkDeleteLooks.DeletedIds)
	}
	if n := countRows(t, resolver.db, "looks", "id = ?", lookA); n != 1 {
		t.Errorf("in-use look A: got %d rows, want 1", n)
	}
	if n := countRows(t, resolver.db, "fixture_values", "look_id = ?", lookA); n != 1 {
		t.Errorf("look A fixture values: got %d, want 1", n)
	}
	assertNoOrphanRows(t, resolver.db)
}
