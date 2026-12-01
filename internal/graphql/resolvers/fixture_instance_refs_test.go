package resolvers

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/graphql"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
)

// refsSeedProject creates a project row for the instance reference tests.
func refsSeedProject(t *testing.T, resolver *Resolver) *models.Project {
	t.Helper()
	project := &models.Project{ID: cuid.New(), Name: "Refs " + cuid.Slug()}
	if err := resolver.db.Create(project).Error; err != nil {
		t.Fatalf("create project: %v", err)
	}
	return project
}

// refsSeedDefinition creates a USER definition through the resolver.
func refsSeedDefinition(t *testing.T, resolver *Resolver, model string, channels []string, modes ...*generated.CreateModeInput) *models.FixtureDefinition {
	t.Helper()
	var modesIn graphql.Omittable[[]*generated.CreateModeInput]
	if len(modes) > 0 {
		modesIn = modeInputs(modes...)
	}
	def, err := (&mutationResolver{resolver}).CreateFixtureDefinition(context.Background(),
		defInput("Acme", model, channels, modesIn))
	if err != nil {
		t.Fatalf("seed CreateFixtureDefinition(%s): %v", model, err)
	}
	return def
}

// refsModeByName returns the definition's mode with the given name.
func refsModeByName(t *testing.T, resolver *Resolver, definitionID, name string) models.FixtureMode {
	t.Helper()
	for _, m := range loadModes(t, resolver.db, definitionID) {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("mode %q not found on definition %s", name, definitionID)
	return models.FixtureMode{}
}

// refsSeedInstance creates an instance of def (no mode) in the project.
func refsSeedInstance(t *testing.T, resolver *Resolver, projectID string, def *models.FixtureDefinition) *models.FixtureInstance {
	t.Helper()
	fixture, err := (&mutationResolver{resolver}).CreateFixtureInstance(context.Background(), generated.CreateFixtureInstanceInput{
		Name:         "Fixture " + cuid.Slug(),
		DefinitionID: def.ID,
		ProjectID:    projectID,
		Universe:     1,
		StartChannel: 1,
	})
	if err != nil {
		t.Fatalf("seed CreateFixtureInstance: %v", err)
	}
	return fixture
}

func refsReloadInstance(t *testing.T, resolver *Resolver, id string) models.FixtureInstance {
	t.Helper()
	var fixture models.FixtureInstance
	if err := resolver.db.First(&fixture, "id = ?", id).Error; err != nil {
		t.Fatalf("reload fixture %s: %v", id, err)
	}
	return fixture
}

func refsInstanceChannelIDs(t *testing.T, resolver *Resolver, fixtureID string) []string {
	t.Helper()
	var chans []models.InstanceChannel
	if err := resolver.db.Where("fixture_id = ?", fixtureID).Find(&chans).Error; err != nil {
		t.Fatalf("load instance channels: %v", err)
	}
	ids := make([]string, 0, len(chans))
	for _, c := range chans {
		ids = append(ids, c.ID)
	}
	sort.Strings(ids)
	return ids
}

// refsDeref renders a nullable string, with "<nil>" for NULL.
func refsDeref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func refsEqualStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// assertInstanceUnchanged checks the instance row's definition, mode, name
// and channel IDs match what they were before a rejected update.
func assertInstanceUnchanged(t *testing.T, resolver *Resolver, before models.FixtureInstance, beforeChannels []string) {
	t.Helper()
	after := refsReloadInstance(t, resolver, before.ID)
	if after.DefinitionID != before.DefinitionID {
		t.Errorf("definition_id changed: got %q, want %q", after.DefinitionID, before.DefinitionID)
	}
	if after.Name != before.Name {
		t.Errorf("name changed: got %q, want %q", after.Name, before.Name)
	}
	if refsDeref(after.ModeName) != refsDeref(before.ModeName) {
		t.Errorf("mode_name changed: got %q, want %q", refsDeref(after.ModeName), refsDeref(before.ModeName))
	}
	if after.ChannelCount == nil || before.ChannelCount == nil || *after.ChannelCount != *before.ChannelCount {
		t.Errorf("channel_count changed: got %v, want %v", after.ChannelCount, before.ChannelCount)
	}
	got := refsInstanceChannelIDs(t, resolver, before.ID)
	if !refsEqualStrings(got, beforeChannels) {
		t.Errorf("instance_channels changed: got %v, want %v", got, beforeChannels)
	}
}

func TestUpdateFixtureInstance_RejectsUnknownDefinitionID(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	ctx := context.Background()

	project := refsSeedProject(t, resolver)
	defA := refsSeedDefinition(t, resolver, "A", []string{"Dimmer", "Red"})
	fixture := refsSeedInstance(t, resolver, project.ID, defA)
	before := refsReloadInstance(t, resolver, fixture.ID)
	beforeChannels := refsInstanceChannelIDs(t, resolver, fixture.ID)
	if len(beforeChannels) != 2 {
		t.Fatalf("seed: got %d instance channels, want 2", len(beforeChannels))
	}

	_, err := (&mutationResolver{resolver}).UpdateFixtureInstance(ctx, fixture.ID, generated.UpdateFixtureInstanceInput{
		Name:         graphql.OmittableOf(strPtr("Renamed")),
		DefinitionID: graphql.OmittableOf(strPtr("nope")),
	})
	if err == nil {
		t.Fatal("expected an error for an unknown definitionId, got nil")
	}
	if err.Error() != "fixture definition not found: nope" {
		t.Fatalf("error = %q, want %q", err.Error(), "fixture definition not found: nope")
	}
	assertInstanceUnchanged(t, resolver, before, beforeChannels)
}

func TestUpdateFixtureInstance_RejectsUnknownModeID(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	ctx := context.Background()

	project := refsSeedProject(t, resolver)
	defA := refsSeedDefinition(t, resolver, "A", []string{"Dimmer", "Red"}, modeInput("Full", "Dimmer", "Red"))
	fixture := refsSeedInstance(t, resolver, project.ID, defA)
	before := refsReloadInstance(t, resolver, fixture.ID)
	beforeChannels := refsInstanceChannelIDs(t, resolver, fixture.ID)

	_, err := (&mutationResolver{resolver}).UpdateFixtureInstance(ctx, fixture.ID, generated.UpdateFixtureInstanceInput{
		Name:   graphql.OmittableOf(strPtr("Renamed")),
		ModeID: graphql.OmittableOf(strPtr("nope")),
	})
	if err == nil {
		t.Fatal("expected an error for an unknown modeId, got nil")
	}
	if err.Error() != "fixture mode not found: nope" {
		t.Fatalf("error = %q, want %q", err.Error(), "fixture mode not found: nope")
	}
	assertInstanceUnchanged(t, resolver, before, beforeChannels)
}

func TestUpdateFixtureInstance_RejectsModeOfOtherDefinition(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	ctx := context.Background()

	project := refsSeedProject(t, resolver)
	defA := refsSeedDefinition(t, resolver, "A", []string{"Dimmer"})
	defB := refsSeedDefinition(t, resolver, "B", []string{"Dimmer", "Red", "Green"}, modeInput("Full", "Dimmer", "Red", "Green"))
	modeB := refsModeByName(t, resolver, defB.ID, "Full")
	fixture := refsSeedInstance(t, resolver, project.ID, defA)
	before := refsReloadInstance(t, resolver, fixture.ID)
	beforeChannels := refsInstanceChannelIDs(t, resolver, fixture.ID)

	_, err := (&mutationResolver{resolver}).UpdateFixtureInstance(ctx, fixture.ID, generated.UpdateFixtureInstanceInput{
		Name:   graphql.OmittableOf(strPtr("Renamed")),
		ModeID: graphql.OmittableOf(strPtr(modeB.ID)),
	})
	if err == nil {
		t.Fatal("expected an error for a mode of another definition, got nil")
	}
	want := fmt.Sprintf("fixture mode %s does not belong to fixture definition %s", modeB.ID, defA.ID)
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
	assertInstanceUnchanged(t, resolver, before, beforeChannels)
}

func TestCreateFixtureInstance_RejectsUnknownModeID(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	ctx := context.Background()

	project := refsSeedProject(t, resolver)
	defA := refsSeedDefinition(t, resolver, "A", []string{"Dimmer"})

	_, err := (&mutationResolver{resolver}).CreateFixtureInstance(ctx, generated.CreateFixtureInstanceInput{
		Name:         "Bad mode",
		DefinitionID: defA.ID,
		ModeID:       graphql.OmittableOf(strPtr("nope")),
		ProjectID:    project.ID,
		Universe:     1,
		StartChannel: 1,
	})
	if err == nil {
		t.Fatal("expected an error for an unknown modeId, got nil")
	}
	if err.Error() != "fixture mode not found: nope" {
		t.Fatalf("error = %q, want %q", err.Error(), "fixture mode not found: nope")
	}
	var count int64
	if err := resolver.db.Model(&models.FixtureInstance{}).Where("project_id = ?", project.ID).Count(&count).Error; err != nil {
		t.Fatalf("count instances: %v", err)
	}
	if count != 0 {
		t.Fatalf("got %d fixture_instances in the project, want 0", count)
	}
}

func TestCreateFixtureInstance_RejectsModeOfOtherDefinition(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	ctx := context.Background()

	project := refsSeedProject(t, resolver)
	defA := refsSeedDefinition(t, resolver, "A", []string{"Dimmer"})
	defB := refsSeedDefinition(t, resolver, "B", []string{"Dimmer", "Red"}, modeInput("Full", "Dimmer", "Red"))
	modeB := refsModeByName(t, resolver, defB.ID, "Full")

	_, err := (&mutationResolver{resolver}).CreateFixtureInstance(ctx, generated.CreateFixtureInstanceInput{
		Name:         "Foreign mode",
		DefinitionID: defA.ID,
		ModeID:       graphql.OmittableOf(strPtr(modeB.ID)),
		ProjectID:    project.ID,
		Universe:     1,
		StartChannel: 1,
	})
	want := fmt.Sprintf("fixture mode %s does not belong to fixture definition %s", modeB.ID, defA.ID)
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	var count int64
	if err := resolver.db.Model(&models.FixtureInstance{}).Where("project_id = ?", project.ID).Count(&count).Error; err != nil {
		t.Fatalf("count instances: %v", err)
	}
	if count != 0 {
		t.Fatalf("got %d fixture_instances in the project, want 0", count)
	}
}

// Regression guard for the fe Edit Fixture path: definitionId and modeId
// change together in one call and the channels are rebuilt from the new mode.
func TestUpdateFixtureInstance_ChangeDefinitionAndModeTogether(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	ctx := context.Background()

	project := refsSeedProject(t, resolver)
	defA := refsSeedDefinition(t, resolver, "A", []string{"Dimmer"})
	defB := refsSeedDefinition(t, resolver, "B", []string{"Dimmer", "Red", "Green"}, modeInput("Full", "Dimmer", "Red", "Green"))
	modeB := refsModeByName(t, resolver, defB.ID, "Full")
	fixture := refsSeedInstance(t, resolver, project.ID, defA)

	updated, err := (&mutationResolver{resolver}).UpdateFixtureInstance(ctx, fixture.ID, generated.UpdateFixtureInstanceInput{
		DefinitionID: graphql.OmittableOf(strPtr(defB.ID)),
		ModeID:       graphql.OmittableOf(strPtr(modeB.ID)),
	})
	if err != nil {
		t.Fatalf("UpdateFixtureInstance: %v", err)
	}
	if updated.DefinitionID != defB.ID {
		t.Errorf("returned definition_id = %q, want %q", updated.DefinitionID, defB.ID)
	}

	after := refsReloadInstance(t, resolver, fixture.ID)
	if after.DefinitionID != defB.ID {
		t.Errorf("definition_id = %q, want %q", after.DefinitionID, defB.ID)
	}
	if after.ModeName == nil || *after.ModeName != "Full" {
		t.Errorf("mode_name = %v, want Full", after.ModeName)
	}
	if after.ChannelCount == nil || *after.ChannelCount != 3 {
		t.Errorf("channel_count = %v, want 3", after.ChannelCount)
	}
	if after.Model == nil || *after.Model != "B" {
		t.Errorf("model = %v, want B", after.Model)
	}
	var chans []models.InstanceChannel
	if err := resolver.db.Where("fixture_id = ?", fixture.ID).Order(`"offset" ASC`).Find(&chans).Error; err != nil {
		t.Fatalf("load instance channels: %v", err)
	}
	if len(chans) != 3 {
		t.Fatalf("got %d instance_channels, want 3", len(chans))
	}
	for i, want := range []string{"Dimmer", "Red", "Green"} {
		if chans[i].Name != want || chans[i].Offset != i {
			t.Errorf("channel %d = (%q, %d), want (%q, %d)", i, chans[i].Name, chans[i].Offset, want, i)
		}
		if chans[i].ID == "" || chans[i].FixtureID != fixture.ID {
			t.Errorf("channel %d has ID %q / fixture %q", i, chans[i].ID, chans[i].FixtureID)
		}
	}
}

// Clearing the mode (modeId: null) rebuilds from the definition's channels.
func TestUpdateFixtureInstance_ClearModeRebuildsFromDefinition(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	ctx := context.Background()

	project := refsSeedProject(t, resolver)
	defB := refsSeedDefinition(t, resolver, "B", []string{"Dimmer", "Red", "Green"}, modeInput("Two", "Red", "Green"))
	modeB := refsModeByName(t, resolver, defB.ID, "Two")
	fixture := refsSeedInstance(t, resolver, project.ID, defB)

	if _, err := (&mutationResolver{resolver}).UpdateFixtureInstance(ctx, fixture.ID, generated.UpdateFixtureInstanceInput{
		ModeID: graphql.OmittableOf(strPtr(modeB.ID)),
	}); err != nil {
		t.Fatalf("set mode: %v", err)
	}
	if got := refsInstanceChannelIDs(t, resolver, fixture.ID); len(got) != 2 {
		t.Fatalf("after setting mode: got %d instance_channels, want 2", len(got))
	}

	var nilMode *string
	if _, err := (&mutationResolver{resolver}).UpdateFixtureInstance(ctx, fixture.ID, generated.UpdateFixtureInstanceInput{
		ModeID: graphql.OmittableOf(nilMode),
	}); err != nil {
		t.Fatalf("clear mode: %v", err)
	}
	after := refsReloadInstance(t, resolver, fixture.ID)
	if after.ModeName != nil {
		t.Errorf("mode_name = %q, want nil", *after.ModeName)
	}
	if after.ChannelCount == nil || *after.ChannelCount != 3 {
		t.Errorf("channel_count = %v, want 3", after.ChannelCount)
	}
	if got := refsInstanceChannelIDs(t, resolver, fixture.ID); len(got) != 3 {
		t.Errorf("after clearing mode: got %d instance_channels, want 3", len(got))
	}
}

// The channel rebuild and the fixture Save run in one transaction: if the
// Save fails, the old instance channels are still there.
func TestUpdateFixtureInstance_SaveFailureRollsBackChannelRebuild(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	ctx := context.Background()
	db := resolver.db

	project := refsSeedProject(t, resolver)
	defA := refsSeedDefinition(t, resolver, "A", []string{"Dimmer"})
	defB := refsSeedDefinition(t, resolver, "B", []string{"Dimmer", "Red", "Green"}, modeInput("Full", "Dimmer", "Red", "Green"))
	modeB := refsModeByName(t, resolver, defB.ID, "Full")
	fixture := refsSeedInstance(t, resolver, project.ID, defA)
	before := refsReloadInstance(t, resolver, fixture.ID)
	beforeChannels := refsInstanceChannelIDs(t, resolver, fixture.ID)

	const cbName = "test:fail_fixture_instance_save"
	if err := db.Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement.Table == "fixture_instances" {
			_ = tx.AddError(errors.New("injected"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(cbName) })

	_, err := (&mutationResolver{resolver}).UpdateFixtureInstance(ctx, fixture.ID, generated.UpdateFixtureInstanceInput{
		DefinitionID: graphql.OmittableOf(strPtr(defB.ID)),
		ModeID:       graphql.OmittableOf(strPtr(modeB.ID)),
	})
	if err == nil || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("err = %v, want injected", err)
	}
	if err := db.Callback().Update().Remove(cbName); err != nil {
		t.Fatalf("remove callback: %v", err)
	}
	assertInstanceUnchanged(t, resolver, before, beforeChannels)
}
