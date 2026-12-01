package resolvers

import (
	"context"
	"testing"

	"github.com/99designs/gqlgen/graphql"

	"github.com/bbernstein/lacylights-go/internal/database/migrations"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
)

// A legacy orphan instance whose channel offsets have a gap (0, 2) is
// rehydrated into a stub definition by the startup repair. Re-patching the
// fixture onto the stub's mode rebuilds its instance channels from the mode
// channel offsets, so every channel must keep its DMX address
// (StartChannel + offset).
func TestUpdateFixtureInstance_RepatchRepairedOrphanKeepsDMXAddresses(t *testing.T) {
	_, resolver, cleanup := testSetupNoFK(t) // seeds a legacy orphan instance
	defer cleanup()
	ctx := context.Background()

	project := refsSeedProject(t, resolver)
	mfr, model, modeName := "Chauvet", "SlimPAR", "2ch"
	fixture := &models.FixtureInstance{
		ID: "fi-orphan", RefID: "fi-orphan", Name: "Orphan", DefinitionID: "gone", ProjectID: project.ID,
		Manufacturer: &mfr, Model: &model, ModeName: &modeName, Universe: 1, StartChannel: 10,
	}
	if err := resolver.db.Create(fixture).Error; err != nil {
		t.Fatalf("seed orphan instance: %v", err)
	}
	for _, ic := range []models.InstanceChannel{
		{ID: "ic-red", FixtureID: fixture.ID, Offset: 0, Name: "Red", Type: "RED", MaxValue: 255},
		{ID: "ic-blue", FixtureID: fixture.ID, Offset: 2, Name: "Blue", Type: "BLUE", MaxValue: 255},
	} {
		if err := resolver.db.Create(&ic).Error; err != nil {
			t.Fatalf("seed instance channel: %v", err)
		}
	}
	addresses := func() map[string]int {
		t.Helper()
		reloaded := refsReloadInstance(t, resolver, fixture.ID)
		var chans []models.InstanceChannel
		if err := resolver.db.Where("fixture_id = ?", fixture.ID).Find(&chans).Error; err != nil {
			t.Fatalf("load instance channels: %v", err)
		}
		out := make(map[string]int, len(chans))
		for _, c := range chans {
			out[c.Name] = reloaded.StartChannel + c.Offset
		}
		return out
	}
	before := addresses()

	rep, err := migrations.RepairOrphanedFixtureDefinitions(resolver.db)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if rep.Rehydrated != 1 {
		t.Fatalf("report = %+v, want Rehydrated=1", rep)
	}
	stubMode := refsModeByName(t, resolver, "gone", modeName)

	if _, err := (&mutationResolver{resolver}).UpdateFixtureInstance(ctx, fixture.ID, generated.UpdateFixtureInstanceInput{
		ModeID: graphql.OmittableOf(&stubMode.ID),
	}); err != nil {
		t.Fatalf("re-patch onto stub mode: %v", err)
	}

	after := addresses()
	if len(after) != len(before) {
		t.Fatalf("channels after re-patch = %v, want %v", after, before)
	}
	for name, addr := range before {
		if after[name] != addr {
			t.Errorf("channel %q DMX address = %d after re-patch, want %d (unchanged)", name, after[name], addr)
		}
	}
	if before["Red"] != 10 || before["Blue"] != 12 {
		t.Fatalf("seeded addresses = %v, want Red 10 and Blue 12", before)
	}
}
