package integration

import (
	"context"
	"testing"
	"time"

	gqlgraphql "github.com/99designs/gqlgen/graphql"
	"github.com/lucsky/cuid"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
	"github.com/bbernstein/lacylights-go/internal/graphql/resolvers"
	"github.com/bbernstein/lacylights-go/internal/services/dmx"
	"github.com/bbernstein/lacylights-go/internal/services/export"
	"github.com/bbernstein/lacylights-go/internal/services/modulator"
	"github.com/bbernstein/lacylights-go/internal/services/playback"
	"github.com/bbernstein/lacylights-go/internal/services/version"
)

// TestProjectExport_Description_Integration exports a project through the
// GraphQL resolvers on a real SQLite database with a description in the
// export options. The file must carry metadata.description, exportedAt and
// lacyLightsVersion, and it must import into a new project exactly like the
// same export without a description (same stats and warnings).
func TestProjectExport_Description_Integration(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	// The resolvers record undo history and read fixture groups and effects.
	require.NoError(t, db.AutoMigrate(
		&models.Operation{}, &models.OperationPointer{},
		&models.FixtureGroup{}, &models.FixtureGroupMember{},
		&models.Effect{}, &models.EffectFixture{}, &models.EffectChannel{}, &models.CueEffect{},
	))
	ctx := context.Background()

	// Seed one of each thing the import counts: definition, fixture, look,
	// cue list and cue.
	project := &models.Project{ID: cuid.New(), Name: "Export Description Source"}
	require.NoError(t, repositories.NewProjectRepository(db).Create(ctx, project))
	fixtureRepo := repositories.NewFixtureRepository(db)
	def := &models.FixtureDefinition{ID: cuid.New(), Manufacturer: "DescMfg", Model: "DescModel", Type: "LED_PAR"}
	require.NoError(t, fixtureRepo.CreateDefinition(ctx, def))
	require.NoError(t, db.Create(&models.ChannelDefinition{ID: cuid.New(), Name: "Dimmer", Type: "INTENSITY", Offset: 0, DefinitionID: def.ID}).Error)
	fixture := &models.FixtureInstance{ID: cuid.New(), Name: "Desc Fixture", ProjectID: project.ID, DefinitionID: def.ID, Universe: 1, StartChannel: 1}
	require.NoError(t, fixtureRepo.Create(ctx, fixture))
	require.NoError(t, db.Create(&models.InstanceChannel{ID: cuid.New(), Name: "Dimmer", Type: "INTENSITY", Offset: 0, FixtureID: fixture.ID}).Error)
	lookRepo := repositories.NewLookRepository(db)
	look := &models.Look{ID: cuid.New(), Name: "Desc Look", ProjectID: project.ID}
	require.NoError(t, lookRepo.Create(ctx, look))
	require.NoError(t, lookRepo.CreateFixtureValue(ctx, &models.FixtureValue{ID: cuid.New(), LookID: look.ID, FixtureID: fixture.ID, Channels: `[{"offset":0,"value":200}]`}))
	cueList := &models.CueList{ID: cuid.New(), Name: "Desc Cues", ProjectID: project.ID}
	require.NoError(t, repositories.NewCueListRepository(db).Create(ctx, cueList))
	require.NoError(t, repositories.NewCueRepository(db).Create(ctx, &models.Cue{ID: cuid.New(), Name: "Cue 1", CueNumber: 1, CueListID: cueList.ID, LookID: look.ID, FadeInTime: 1, FadeOutTime: 1}))

	dmxCfg := dmx.DefaultConfig()
	dmxCfg.Enabled = false
	dmxService := dmx.NewService(dmxCfg)
	t.Cleanup(dmxService.Stop)
	fadeEngine := modulator.NewEngine(dmxService, 60)
	r := resolvers.NewResolver(db, dmxService, fadeEngine, playback.NewService(db, dmxService, fadeEngine), t.TempDir())
	q, m := r.Query(), r.Mutation()

	const desc = "Spring show, final \"tech\" run\nsecond line"
	withDesc, err := q.ProjectExport(ctx, project.ID, &generated.ExportOptionsInput{Description: gqlgraphql.OmittableOf(new(desc))})
	require.NoError(t, err)
	plain, err := q.ProjectExport(ctx, project.ID, nil)
	require.NoError(t, err)

	parsed, err := export.ParseExportedProject(withDesc.JSONContent)
	require.NoError(t, err)
	require.NotNil(t, parsed.Metadata)
	require.NotNil(t, parsed.Metadata.Description)
	require.Equal(t, desc, *parsed.Metadata.Description)
	require.Equal(t, version.GetBuildInfo().Version, parsed.Metadata.LacyLightsVersion)
	require.NotEmpty(t, parsed.Metadata.LacyLightsVersion)
	exportedAt, err := time.Parse(time.RFC3339, parsed.Metadata.ExportedAt)
	require.NoError(t, err)
	require.WithinDuration(t, time.Now(), exportedAt, time.Minute)

	plainParsed, err := export.ParseExportedProject(plain.JSONContent)
	require.NoError(t, err)
	require.Nil(t, plainParsed.Metadata, "an export without a description has no metadata block")

	importInto := func(jsonContent, name string) *generated.ImportResult {
		t.Helper()
		res, err := m.ImportProject(ctx, jsonContent, generated.ImportOptionsInput{
			Mode:        generated.ImportModeCreate,
			ProjectName: gqlgraphql.OmittableOf(new(name)),
		})
		require.NoError(t, err, name)
		require.NotEmpty(t, res.ProjectID, name)
		return res
	}
	a := importInto(withDesc.JSONContent, "Imported With Description")
	b := importInto(plain.JSONContent, "Imported Plain")
	require.NotEqual(t, a.ProjectID, b.ProjectID)
	require.Equal(t, b.Stats, a.Stats)
	require.Equal(t, b.Warnings, a.Warnings)
	// The stats compare real work, not two empty imports.
	require.Equal(t, 1, a.Stats.FixtureInstancesCreated)
	require.Equal(t, 1, a.Stats.LooksCreated)
	require.Equal(t, 1, a.Stats.CueListsCreated)
	require.Equal(t, 1, a.Stats.CuesCreated)
}
