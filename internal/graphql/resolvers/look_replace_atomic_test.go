package resolvers

import (
	"strings"
	"testing"

	"github.com/99designs/gqlgen/client"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/database/migrations"
	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// testSetupCanonicalFK is testSetup with the canonical foreign keys
// (migrations.NormalizeForeignKeys) enforced, so fixture_values.fixture_id,
// which has no GORM association, rejects a missing fixture as in production.
func testSetupCanonicalFK(t *testing.T) (*client.Client, *Resolver, func()) {
	t.Helper()
	c, resolver, cleanup := testSetupNoFK(t)
	// The undo tables, so the tests can see whether an operation was recorded.
	if err := resolver.db.AutoMigrate(&models.Operation{}, &models.OperationPointer{}); err != nil {
		t.Fatalf("migrate undo tables: %v", err)
	}
	if err := resolver.db.Transaction(func(tx *gorm.DB) error {
		_, err := migrations.NormalizeForeignKeys(tx)
		return err
	}); err != nil {
		t.Fatalf("NormalizeForeignKeys: %v", err)
	}
	if err := resolver.db.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
		t.Fatalf("PRAGMA foreign_keys = ON: %v", err)
	}
	var on int
	if err := resolver.db.Raw("PRAGMA foreign_keys").Scan(&on).Error; err != nil || on != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d (err %v), want 1", on, err)
	}
	return c, resolver, cleanup
}

type atomicLookSeed struct {
	projectID string
	f1, f2    string
	look      models.Look
	value     models.FixtureValue
}

// seedAtomicLook creates a project with fixtures f1 and f2 and a look named
// "Original" with one value on f1.
func seedAtomicLook(t *testing.T, db *gorm.DB) atomicLookSeed {
	t.Helper()
	s := atomicLookSeed{projectID: "p-atomic", f1: "f1-atomic", f2: "f2-atomic"}
	mustCreate := func(v any) {
		t.Helper()
		if err := db.Create(v).Error; err != nil {
			t.Fatalf("seed %T: %v", v, err)
		}
	}
	mustCreate(&models.Project{ID: s.projectID, Name: "Atomic"})
	mustCreate(&models.FixtureDefinition{ID: "def-atomic", RefID: "def-atomic", Manufacturer: "Test", Model: "Par", Type: "LED_PAR"})
	for i, id := range []string{s.f1, s.f2} {
		mustCreate(&models.FixtureInstance{ID: id, RefID: id, Name: id, ProjectID: s.projectID, DefinitionID: "def-atomic", Universe: 1, StartChannel: 1 + 10*i})
	}
	s.look = models.Look{ID: "look-atomic", RefID: "look-atomic", Name: "Original", ProjectID: s.projectID}
	mustCreate(&s.look)
	order := 0
	s.value = models.FixtureValue{ID: "fv-atomic", LookID: s.look.ID, FixtureID: s.f1, Channels: `[{"offset":0,"value":200}]`, LookOrder: &order}
	mustCreate(&s.value)
	return s
}

func countOperations(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&models.Operation{}).Count(&n).Error; err != nil {
		t.Fatalf("count operations: %v", err)
	}
	return n
}

// requireLookUnchanged checks that the look kept its name and its one
// original fixture value.
func requireLookUnchanged(t *testing.T, db *gorm.DB, s atomicLookSeed) {
	t.Helper()
	var look models.Look
	if err := db.First(&look, "id = ?", s.look.ID).Error; err != nil {
		t.Fatalf("read look: %v", err)
	}
	if look.Name != s.look.Name {
		t.Errorf("look name = %q, want the original %q", look.Name, s.look.Name)
	}
	var values []models.FixtureValue
	if err := db.Where("look_id = ?", s.look.ID).Find(&values).Error; err != nil {
		t.Fatalf("read values: %v", err)
	}
	if len(values) != 1 || values[0].ID != s.value.ID || values[0].FixtureID != s.f1 || values[0].Channels != s.value.Channels {
		t.Errorf("fixture values = %+v, want only the original value %s", values, s.value.ID)
	}
}

// requireLookReplaced checks that the look is named name and has exactly one
// value, on f2.
func requireLookReplaced(t *testing.T, db *gorm.DB, s atomicLookSeed, name string) {
	t.Helper()
	var look models.Look
	if err := db.First(&look, "id = ?", s.look.ID).Error; err != nil {
		t.Fatalf("read look: %v", err)
	}
	if look.Name != name {
		t.Errorf("look name = %q, want %q", look.Name, name)
	}
	var values []models.FixtureValue
	if err := db.Where("look_id = ?", s.look.ID).Find(&values).Error; err != nil {
		t.Fatalf("read values: %v", err)
	}
	if len(values) != 1 || values[0].FixtureID != s.f2 || values[0].LookOrder == nil || *values[0].LookOrder != 0 {
		t.Errorf("fixture values = %+v, want one value on %s with lookOrder 0", values, s.f2)
	}
}

func requireForeignKeyGraphQLError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a foreign-key error, got nil")
	}
	if !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Fatalf("expected the foreign-key error to be returned, got: %v", err)
	}
}

const updateLookReplaceMutation = `mutation($id: ID!, $name: String, $fixtureValues: [FixtureValueInput!]) {
	updateLook(id: $id, input: { name: $name, fixtureValues: $fixtureValues }) { id name }
}`

const updateLookPartialReplaceMutation = `mutation($lookId: ID!, $name: String, $fixtureValues: [FixtureValueInput!]) {
	updateLookPartial(lookId: $lookId, name: $name, fixtureValues: $fixtureValues, mergeFixtures: false) { id name }
}`

func fixtureValueVars(ids ...string) []map[string]any {
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, map[string]any{"fixtureId": id, "channels": []map[string]any{{"offset": 1, "value": 9}}})
	}
	return out
}

func TestUpdateLook_ReplaceFixtureValues_ValidReplaceWorks(t *testing.T) {
	c, resolver, cleanup := testSetupCanonicalFK(t)
	defer cleanup()
	s := seedAtomicLook(t, resolver.db)
	opsBefore := countOperations(t, resolver.db)

	var resp map[string]any
	err := c.Post(updateLookReplaceMutation, &resp,
		client.Var("id", s.look.ID), client.Var("name", "Renamed"),
		client.Var("fixtureValues", fixtureValueVars(s.f2)))
	if err != nil {
		t.Fatalf("updateLook: %v", err)
	}
	requireLookReplaced(t, resolver.db, s, "Renamed")
	if got := countOperations(t, resolver.db); got != opsBefore+1 {
		t.Errorf("operations = %d, want %d (one undo operation recorded)", got, opsBefore+1)
	}
}

func TestUpdateLook_ReplaceWithMissingFixture_LeavesLookUnchanged(t *testing.T) {
	c, resolver, cleanup := testSetupCanonicalFK(t)
	defer cleanup()
	s := seedAtomicLook(t, resolver.db)
	opsBefore := countOperations(t, resolver.db)

	var resp map[string]any
	err := c.Post(updateLookReplaceMutation, &resp,
		client.Var("id", s.look.ID), client.Var("name", "Renamed"),
		client.Var("fixtureValues", fixtureValueVars(s.f2, "fixture-that-does-not-exist")))
	requireForeignKeyGraphQLError(t, err)
	requireLookUnchanged(t, resolver.db, s)
	if got := countOperations(t, resolver.db); got != opsBefore {
		t.Errorf("operations = %d, want %d (no undo operation for a failed update)", got, opsBefore)
	}
}

func TestUpdateLookPartial_ReplaceFixtureValues_ValidReplaceWorks(t *testing.T) {
	c, resolver, cleanup := testSetupCanonicalFK(t)
	defer cleanup()
	s := seedAtomicLook(t, resolver.db)
	opsBefore := countOperations(t, resolver.db)

	var resp map[string]any
	err := c.Post(updateLookPartialReplaceMutation, &resp,
		client.Var("lookId", s.look.ID), client.Var("name", "Renamed"),
		client.Var("fixtureValues", fixtureValueVars(s.f2)))
	if err != nil {
		t.Fatalf("updateLookPartial: %v", err)
	}
	requireLookReplaced(t, resolver.db, s, "Renamed")
	if got := countOperations(t, resolver.db); got != opsBefore+1 {
		t.Errorf("operations = %d, want %d (one undo operation recorded)", got, opsBefore+1)
	}
}

func TestUpdateLookPartial_ReplaceWithMissingFixture_LeavesLookUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		vars []client.Option
	}{
		{"with a name change", []client.Option{client.Var("name", "Renamed")}},
		{"values only", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, resolver, cleanup := testSetupCanonicalFK(t)
			defer cleanup()
			s := seedAtomicLook(t, resolver.db)
			opsBefore := countOperations(t, resolver.db)

			opts := append([]client.Option{
				client.Var("lookId", s.look.ID),
				client.Var("fixtureValues", fixtureValueVars(s.f2, "fixture-that-does-not-exist")),
			}, tc.vars...)
			var resp map[string]any
			err := c.Post(updateLookPartialReplaceMutation, &resp, opts...)
			requireForeignKeyGraphQLError(t, err)
			requireLookUnchanged(t, resolver.db, s)
			if got := countOperations(t, resolver.db); got != opsBefore {
				t.Errorf("operations = %d, want %d (no undo operation for a failed update)", got, opsBefore)
			}
		})
	}
}
