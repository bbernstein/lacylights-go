package repositories

import (
	"context"
	"slices"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
)

func TestLookRepository_Create_DefaultsRefIDToID(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	repo := NewLookRepository(testDB.DB)

	projRepo := NewProjectRepository(testDB.DB)
	proj := &models.Project{Name: "T"}
	if err := projRepo.Create(ctx, proj); err != nil {
		t.Fatalf("project: %v", err)
	}

	look := &models.Look{ProjectID: proj.ID, Name: "Look 1"}
	if err := repo.Create(ctx, look); err != nil {
		t.Fatalf("create: %v", err)
	}
	if look.ID == "" {
		t.Fatalf("expected ID assigned")
	}
	if look.RefID != look.ID {
		t.Errorf("RefID = %q, want %q", look.RefID, look.ID)
	}
}

func TestLookRepository_Create_PreservesExplicitRefID(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	repo := NewLookRepository(testDB.DB)

	projRepo := NewProjectRepository(testDB.DB)
	proj := &models.Project{Name: "T"}
	if err := projRepo.Create(ctx, proj); err != nil {
		t.Fatalf("project: %v", err)
	}

	look := &models.Look{ProjectID: proj.ID, Name: "Look 1", RefID: "explicit-ref"}
	if err := repo.Create(ctx, look); err != nil {
		t.Fatalf("create: %v", err)
	}
	if look.RefID != "explicit-ref" {
		t.Errorf("RefID = %q, want %q", look.RefID, "explicit-ref")
	}
}

func TestLookRepository_MapByRefID_ReturnsPresentOnly(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	repo := NewLookRepository(testDB.DB)
	projRepo := NewProjectRepository(testDB.DB)

	p1 := &models.Project{Name: "P1"}
	if err := projRepo.Create(ctx, p1); err != nil {
		t.Fatalf("p1: %v", err)
	}
	p2 := &models.Project{Name: "P2"}
	if err := projRepo.Create(ctx, p2); err != nil {
		t.Fatalf("p2: %v", err)
	}

	l1 := &models.Look{ProjectID: p1.ID, Name: "Look 1", RefID: "L1"}
	if err := repo.Create(ctx, l1); err != nil {
		t.Fatalf("l1: %v", err)
	}
	l2 := &models.Look{ProjectID: p1.ID, Name: "Look 2", RefID: "L2"}
	if err := repo.Create(ctx, l2); err != nil {
		t.Fatalf("l2: %v", err)
	}
	leak := &models.Look{ProjectID: p2.ID, Name: "Other", RefID: "L1"}
	if err := repo.Create(ctx, leak); err != nil {
		t.Fatalf("leak: %v", err)
	}

	got, err := repo.MapByRefID(ctx, p1.ID, []string{"L1", "L2", "missing"})
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 entries, got %d: %+v", len(got), got)
	}
	if got["L1"] != l1.ID {
		t.Errorf("L1 = %q, want %q", got["L1"], l1.ID)
	}
	if got["L2"] != l2.ID {
		t.Errorf("L2 = %q, want %q", got["L2"], l2.ID)
	}
	if _, present := got["missing"]; present {
		t.Errorf("expected missing absent, got %q", got["missing"])
	}
}

func TestLookRepository_FindByRefID(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	repo := NewLookRepository(testDB.DB)
	projRepo := NewProjectRepository(testDB.DB)

	proj := &models.Project{Name: "P"}
	if err := projRepo.Create(ctx, proj); err != nil {
		t.Fatalf("proj: %v", err)
	}

	look := &models.Look{ProjectID: proj.ID, Name: "L", RefID: "look-ref"}
	if err := repo.Create(ctx, look); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := repo.FindByRefID(ctx, proj.ID, "look-ref")
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if got == nil || got.ID != look.ID {
		t.Errorf("hit: got %+v, want ID %q", got, look.ID)
	}

	miss, err := repo.FindByRefID(ctx, proj.ID, "missing")
	if err != nil {
		t.Fatalf("miss: %v", err)
	}
	if miss != nil {
		t.Errorf("expected nil miss, got %+v", miss)
	}
}

func TestLookRepository_FindByIDs(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()
	ctx := context.Background()
	repo := NewLookRepository(testDB.DB)
	mustCreate(t, testDB.DB, &models.Project{ID: "p1", Name: "p1"}) // parent row (FKs enforced)

	mk := func(name string) *models.Look {
		l := &models.Look{ProjectID: "p1", Name: name}
		if err := repo.Create(ctx, l); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return l
	}
	a, b, c := mk("A"), mk("B"), mk("C")

	got, err := repo.FindByIDs(ctx, nil)
	if err != nil {
		t.Errorf("empty: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("empty: want non-nil empty slice, got %v", got)
	}

	got, err = repo.FindByIDs(ctx, []string{a.ID, "missing", b.ID, c.ID})
	if err != nil {
		t.Fatalf("hits: %v", err)
	}
	if len(got) != 3 {
		t.Errorf("got %d, want 3", len(got))
	}
}

func TestLookRepository_UpdateAndReplaceFixtureValues(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()
	ctx := context.Background()
	repo := NewLookRepository(testDB.DB)
	// Parent rows: the project and the fixtures the values point at (FKs enforced).
	mustCreate(t, testDB.DB,
		&models.Project{ID: "p1", Name: "p1"},
		&models.FixtureDefinition{ID: "def-1", RefID: "def-1", Manufacturer: "Generic", Model: "Dimmer", Type: "DIMMER"},
	)
	for _, id := range []string{"fix-a", "fix-b", "fix-c"} {
		mustCreate(t, testDB.DB, &models.FixtureInstance{ID: id, RefID: id, ProjectID: "p1", DefinitionID: "def-1", Name: id})
	}

	look := &models.Look{ProjectID: "p1", Name: "Original", RefID: "L1"}
	if err := repo.CreateWithFixtureValues(ctx, look, []models.FixtureValue{
		{FixtureID: "fix-a", Channels: "[]"},
		{FixtureID: "fix-b", Channels: "[]"},
	}); err != nil {
		t.Fatalf("create: %v", err)
	}

	look.Name = "Renamed"
	if err := repo.UpdateAndReplaceFixtureValues(ctx, look, []models.FixtureValue{
		{FixtureID: "fix-c", Channels: "[]"},
	}); err != nil {
		t.Fatalf("update: %v", err)
	}

	values, err := repo.GetFixtureValues(ctx, look.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(values) != 1 || values[0].FixtureID != "fix-c" {
		t.Errorf("values = %+v", values)
	}

	// Replace with empty list — leaves zero values.
	if err := repo.UpdateAndReplaceFixtureValues(ctx, look, nil); err != nil {
		t.Fatalf("empty: %v", err)
	}
	values2, _ := repo.GetFixtureValues(ctx, look.ID)
	if len(values2) != 0 {
		t.Errorf("expected 0 values, got %d", len(values2))
	}
}

func TestLookRepository_FindNamesByProjectID(t *testing.T) {
	testDB, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	repo := NewLookRepository(testDB.DB)
	projRepo := NewProjectRepository(testDB.DB)

	mine := &models.Project{Name: "Mine"}
	other := &models.Project{Name: "Other"}
	for _, p := range []*models.Project{mine, other} {
		if err := projRepo.Create(ctx, p); err != nil {
			t.Fatalf("project: %v", err)
		}
	}
	for _, look := range []*models.Look{
		{ProjectID: mine.ID, Name: "Evening"},
		{ProjectID: mine.ID, Name: "Morning"},
		{ProjectID: other.ID, Name: "Night"},
	} {
		if err := repo.Create(ctx, look); err != nil {
			t.Fatalf("create: %v", err)
		}
	}

	names, err := repo.FindNamesByProjectID(ctx, mine.ID)
	if err != nil {
		t.Fatalf("FindNamesByProjectID: %v", err)
	}
	slices.Sort(names)
	if want := []string{"Evening", "Morning"}; !slices.Equal(names, want) {
		t.Errorf("names = %q, want %q", names, want)
	}
}
