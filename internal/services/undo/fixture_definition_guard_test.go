package undo

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/lucsky/cuid"

	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// guardSnapshotJSON builds a FixtureInstanceSnapshot for a fixture row that
// does not exist yet, pointing at definitionID, with one channel.
func guardSnapshotJSON(t *testing.T, projectID, definitionID string) (string, string) {
	t.Helper()
	fixtureID := cuid.New()
	snapshot := FixtureInstanceSnapshot{
		Fixture: &models.FixtureInstance{
			ID:           fixtureID,
			RefID:        cuid.New(),
			Name:         "Snapshot Fixture",
			ProjectID:    projectID,
			DefinitionID: definitionID,
			Universe:     1,
			StartChannel: 1,
			ChannelCount: intPtr(1),
		},
		Channels: []models.InstanceChannel{
			{ID: cuid.New(), FixtureID: fixtureID, Offset: 0, Name: "Dimmer", Type: "INTENSITY"},
		},
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	return string(raw), fixtureID
}

func TestApplyFixtureSnapshot_MissingDefinitionReturnsError(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	snapshotJSON, fixtureID := guardSnapshotJSON(t, project.ID, "gone")

	_, err := service.applyFixtureSnapshot(ctx, snapshotJSON, OperationTypeDelete, fixtureID)
	if err == nil {
		t.Fatal("expected an error restoring a fixture whose definition no longer exists, got nil")
	}
	if !strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("error = %q, want it to contain %q", err.Error(), "no longer exists")
	}
	want := `cannot restore fixture "Snapshot Fixture": its fixture definition gone no longer exists`
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}

	var count int64
	if err := db.Model(&models.FixtureInstance{}).Where("id = ?", fixtureID).Count(&count).Error; err != nil {
		t.Fatalf("count fixtures: %v", err)
	}
	if count != 0 {
		t.Fatalf("got %d fixture_instances with ID %s, want 0", count, fixtureID)
	}
	if err := db.Model(&models.InstanceChannel{}).Where("fixture_id = ?", fixtureID).Count(&count).Error; err != nil {
		t.Fatalf("count instance channels: %v", err)
	}
	if count != 0 {
		t.Fatalf("got %d instance_channels for %s, want 0", count, fixtureID)
	}
}

// An existing fixture row whose snapshot names a dead definition must not be
// overwritten with the dangling reference either.
func TestApplyFixtureSnapshot_MissingDefinitionLeavesExistingFixtureUnchanged(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	fixture := createTestFixtureInstance(t, db, project.ID)
	snapshot := FixtureInstanceSnapshot{Fixture: &models.FixtureInstance{
		ID:           fixture.ID,
		RefID:        fixture.RefID,
		Name:         "Renamed",
		ProjectID:    project.ID,
		DefinitionID: "gone",
		Universe:     1,
		StartChannel: 1,
	}}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}

	if _, err := service.applyFixtureSnapshot(ctx, string(raw), OperationTypeUpdate, fixture.ID); err == nil ||
		!strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("error = %v, want one containing %q", err, "no longer exists")
	}

	var after models.FixtureInstance
	if err := db.First(&after, "id = ?", fixture.ID).Error; err != nil {
		t.Fatalf("reload fixture: %v", err)
	}
	if after.DefinitionID != fixture.DefinitionID || after.Name != fixture.Name {
		t.Fatalf("fixture changed: got (%q, %q), want (%q, %q)", after.DefinitionID, after.Name, fixture.DefinitionID, fixture.Name)
	}
}

func TestApplyFixtureSnapshot_RemapsDefinitionByRefID(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	service := createTestService(t, db)
	ctx := context.Background()
	project := createTestProject(t, db)

	def := &models.FixtureDefinition{
		ID:           "new",
		RefID:        "old",
		Manufacturer: "Test",
		Model:        "Remapped",
		Type:         "LED_PAR",
	}
	if err := db.Create(def).Error; err != nil {
		t.Fatalf("create definition: %v", err)
	}

	snapshotJSON, fixtureID := guardSnapshotJSON(t, project.ID, "old")

	resultID, err := service.applyFixtureSnapshot(ctx, snapshotJSON, OperationTypeDelete, fixtureID)
	if err != nil {
		t.Fatalf("applyFixtureSnapshot: %v", err)
	}
	if resultID != fixtureID {
		t.Errorf("result ID = %q, want %q", resultID, fixtureID)
	}

	var after models.FixtureInstance
	if err := db.First(&after, "id = ?", fixtureID).Error; err != nil {
		t.Fatalf("reload recreated fixture: %v", err)
	}
	if after.DefinitionID != "new" {
		t.Fatalf("definition_id = %q, want %q", after.DefinitionID, "new")
	}
	var count int64
	if err := db.Model(&models.InstanceChannel{}).Where("fixture_id = ?", fixtureID).Count(&count).Error; err != nil {
		t.Fatalf("count instance channels: %v", err)
	}
	if count != 1 {
		t.Errorf("got %d instance_channels, want 1", count)
	}
}
