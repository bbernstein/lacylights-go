package resolvers

import (
	"context"
	"testing"

	"github.com/99designs/gqlgen/graphql"

	"github.com/bbernstein/lacylights-go/internal/database/migrations"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
)

// footprintSeedRepairedGappedOrphan seeds an orphan instance (definition
// "gone", mode "2ch") at universe 1 / start channel 10 whose instance channels
// sit at offsets 0 (Red) and 2 (Blue), then runs the startup repair. The repair
// rehydrates a stub definition "gone" whose channels and "2ch" mode keep those
// gapped offsets, so the layout spans three DMX addresses (10-12) with two
// channel rows. It returns the project, the instance and the stub mode.
func footprintSeedRepairedGappedOrphan(t *testing.T, resolver *Resolver) (*models.Project, *models.FixtureInstance, models.FixtureMode) {
	t.Helper()
	project := refsSeedProject(t, resolver)
	mfr, model, modeName := "Chauvet", "SlimPAR", "2ch"
	fixture := &models.FixtureInstance{
		ID: "fi-gapped", RefID: "fi-gapped", Name: "Gapped", DefinitionID: "gone", ProjectID: project.ID,
		Manufacturer: &mfr, Model: &model, ModeName: &modeName, Universe: 1, StartChannel: 10,
	}
	if err := resolver.db.Create(fixture).Error; err != nil {
		t.Fatalf("seed orphan instance: %v", err)
	}
	for _, ic := range []models.InstanceChannel{
		{ID: "ic-gapped-red", FixtureID: fixture.ID, Offset: 0, Name: "Red", Type: "RED", MaxValue: 255},
		{ID: "ic-gapped-blue", FixtureID: fixture.ID, Offset: 2, Name: "Blue", Type: "BLUE", MaxValue: 255},
	} {
		if err := resolver.db.Create(&ic).Error; err != nil {
			t.Fatalf("seed instance channel: %v", err)
		}
	}
	rep, err := migrations.RepairOrphanedFixtureDefinitions(resolver.db)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if rep.Rehydrated != 1 {
		t.Fatalf("report = %+v, want Rehydrated=1", rep)
	}
	return project, fixture, refsModeByName(t, resolver, "gone", modeName)
}

func footprintChannelCount(t *testing.T, resolver *Resolver, fixtureID string) int {
	t.Helper()
	reloaded := refsReloadInstance(t, resolver, fixtureID)
	if reloaded.ChannelCount == nil {
		t.Fatalf("fixture %s channel_count = nil, want a value", fixtureID)
	}
	return *reloaded.ChannelCount
}

// Re-patching a repaired fixture onto its gapped stub mode must store the
// layout's footprint (highest offset + 1 = 3), not its row count (2), so the
// channel suggestion never hands out Blue's address (12) to another fixture.
func TestUpdateFixtureInstance_RepatchGappedStubModeStoresFootprint(t *testing.T) {
	_, resolver, cleanup := testSetupNoFK(t) // seeds a legacy orphan instance
	defer cleanup()
	ctx := context.Background()

	project, fixture, stubMode := footprintSeedRepairedGappedOrphan(t, resolver)

	if _, err := (&mutationResolver{resolver}).UpdateFixtureInstance(ctx, fixture.ID, generated.UpdateFixtureInstanceInput{
		ModeID: graphql.OmittableOf(&stubMode.ID),
	}); err != nil {
		t.Fatalf("re-patch onto stub mode: %v", err)
	}

	if got := footprintChannelCount(t, resolver, fixture.ID); got != 3 {
		t.Errorf("channel_count after re-patch = %d, want 3 (offsets 0 and 2 span 10-12)", got)
	}

	start, need := 11, 2
	suggestion, err := (&queryResolver{resolver}).SuggestChannelAssignment(ctx, generated.ChannelAssignmentInput{
		ProjectID:       project.ID,
		Universe:        graphql.OmittableOf(intPtr(1)),
		StartingChannel: graphql.OmittableOf(&start),
		FixtureSpecs: []*generated.FixtureSpecInput{
			{Name: "Next", Manufacturer: "Acme", Model: "Par", ChannelCount: graphql.OmittableOf(&need)},
		},
	})
	if err != nil {
		t.Fatalf("SuggestChannelAssignment: %v", err)
	}
	if len(suggestion.Assignments) != 1 || suggestion.Assignments[0].StartChannel != 13 {
		t.Fatalf("suggested assignments = %+v, want start channel 13 (10-12 are used)", suggestion.Assignments)
	}
}

// Moving a fixture onto the gapped stub definition without a mode rebuilds its
// channels from the definition's channels; the stored count is the footprint.
func TestUpdateFixtureInstance_RepatchOntoGappedStubDefinitionStoresFootprint(t *testing.T) {
	_, resolver, cleanup := testSetupNoFK(t) // seeds a legacy orphan instance
	defer cleanup()
	ctx := context.Background()

	project, _, _ := footprintSeedRepairedGappedOrphan(t, resolver)
	other := refsSeedInstance(t, resolver, project.ID, refsSeedDefinition(t, resolver, "Footprint Par", []string{"Dimmer"}))

	gone := "gone"
	if _, err := (&mutationResolver{resolver}).UpdateFixtureInstance(ctx, other.ID, generated.UpdateFixtureInstanceInput{
		DefinitionID: graphql.OmittableOf(&gone),
	}); err != nil {
		t.Fatalf("move onto stub definition: %v", err)
	}

	if got := footprintChannelCount(t, resolver, other.ID); got != 3 {
		t.Errorf("channel_count after definition change = %d, want 3 (stub channels at offsets 0 and 2)", got)
	}
}

// Creating a new fixture on the gapped stub stores the footprint, with and
// without a mode.
func TestCreateFixtureInstance_OnGappedStubStoresFootprint(t *testing.T) {
	_, resolver, cleanup := testSetupNoFK(t) // seeds a legacy orphan instance
	defer cleanup()
	ctx := context.Background()

	project, _, stubMode := footprintSeedRepairedGappedOrphan(t, resolver)

	for _, tc := range []struct {
		name   string
		modeID graphql.Omittable[*string]
		start  int
	}{
		{name: "with mode", modeID: graphql.OmittableOf(&stubMode.ID), start: 20},
		{name: "without mode", start: 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created, err := (&mutationResolver{resolver}).CreateFixtureInstance(ctx, generated.CreateFixtureInstanceInput{
				Name:         "New " + tc.name,
				DefinitionID: "gone",
				ModeID:       tc.modeID,
				ProjectID:    project.ID,
				Universe:     1,
				StartChannel: tc.start,
			})
			if err != nil {
				t.Fatalf("CreateFixtureInstance: %v", err)
			}
			if got := footprintChannelCount(t, resolver, created.ID); got != 3 {
				t.Errorf("channel_count = %d, want 3 (offsets 0 and 2)", got)
			}
		})
	}
}

func TestChannelFootprint(t *testing.T) {
	offset := func(o int) int { return o }
	for _, tc := range []struct {
		name    string
		offsets []int
		want    int
	}{
		{name: "empty", offsets: nil, want: 0},
		{name: "contiguous", offsets: []int{0, 1, 2}, want: 3},
		{name: "gapped", offsets: []int{0, 2}, want: 3},
		{name: "unordered", offsets: []int{4, 0, 1}, want: 5},
		{name: "duplicate offsets", offsets: []int{0, 0, 1}, want: 2},
	} {
		if got := channelFootprint(tc.offsets, offset); got != tc.want {
			t.Errorf("%s: channelFootprint(%v) = %d, want %d", tc.name, tc.offsets, got, tc.want)
		}
	}
}
