package integration

import (
	"context"
	"testing"

	"github.com/lucsky/cuid"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/bbernstein/lacylights-go/internal/graphql/resolvers"
	"github.com/bbernstein/lacylights-go/internal/services/dmx"
	"github.com/bbernstein/lacylights-go/internal/services/modulator"
	"github.com/bbernstein/lacylights-go/internal/services/playback"
)

// TestDuplicateLook_NumbersCopies_Integration duplicates looks through the
// GraphQL resolvers on a real SQLite database. Copies are numbered after the
// looks saved in the same project, keep the source's fixture values, and undoing
// a copy frees its number.
func TestDuplicateLook_NumbersCopies_Integration(t *testing.T) {
	db, cleanup := setupUndoTestDB(t)
	defer cleanup()
	ctx := context.Background()

	projectRepo := repositories.NewProjectRepository(db)
	show := &models.Project{ID: cuid.New(), Name: "Show"}
	otherShow := &models.Project{ID: cuid.New(), Name: "Other Show"}
	require.NoError(t, projectRepo.Create(ctx, show))
	require.NoError(t, projectRepo.Create(ctx, otherShow))

	fixtureRepo := repositories.NewFixtureRepository(db)
	def := &models.FixtureDefinition{ID: cuid.New(), Manufacturer: "Test", Model: "Dimmer", Type: "DIMMER"}
	require.NoError(t, fixtureRepo.CreateDefinition(ctx, def))
	fixture := &models.FixtureInstance{ID: cuid.New(), Name: "Front", ProjectID: show.ID, DefinitionID: def.ID, Universe: 1, StartChannel: 1}
	require.NoError(t, fixtureRepo.Create(ctx, fixture))

	lookRepo := repositories.NewLookRepository(db)
	original := createLookWithValue(t, ctx, lookRepo, show.ID, fixture.ID, "Evening")
	require.NoError(t, lookRepo.Create(ctx, &models.Look{ID: cuid.New(), Name: "Evening (7)", ProjectID: otherShow.ID}))
	originalValues, err := lookRepo.GetFixtureValues(ctx, original.ID)
	require.NoError(t, err)
	require.Len(t, originalValues, 1)

	dmxCfg := dmx.DefaultConfig()
	dmxCfg.Enabled = false
	dmxService := dmx.NewService(dmxCfg)
	t.Cleanup(dmxService.Stop)
	fadeEngine := modulator.NewEngine(dmxService, 60)
	m := resolvers.NewResolver(db, dmxService, fadeEngine, playback.NewService(db, dmxService, fadeEngine), t.TempDir()).Mutation()

	first, err := m.DuplicateLook(ctx, original.ID)
	require.NoError(t, err)
	require.Equal(t, "Evening (2)", first.Name, "looks in another project must not affect the number")

	second, err := m.DuplicateLook(ctx, first.ID)
	require.NoError(t, err)

	saved, err := lookRepo.FindByID(ctx, second.ID)
	require.NoError(t, err)
	require.NotNil(t, saved)
	require.Equal(t, "Evening (3)", saved.Name)
	require.Equal(t, show.ID, saved.ProjectID)
	values, err := lookRepo.GetFixtureValues(ctx, second.ID)
	require.NoError(t, err)
	require.Len(t, values, 1)
	require.Equal(t, fixture.ID, values[0].FixtureID)
	require.Equal(t, originalValues[0].Channels, values[0].Channels)

	undone, err := m.Undo(ctx, show.ID)
	require.NoError(t, err)
	require.True(t, undone.Success)
	again, err := m.DuplicateLook(ctx, original.ID)
	require.NoError(t, err)
	require.Equal(t, "Evening (3)", again.Name, "undoing a copy frees its number")
}
