package integration

import (
	"context"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/migrations"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/bbernstein/lacylights-go/internal/services/ofl"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

const lifecycleOFLv1 = `{
	"name": "Lifecycle Par",
	"categories": ["Color Changer"],
	"availableChannels": {
		"Dimmer": {"capability": {"type": "Intensity"}}
	},
	"modes": [
		{"name": "1 Channel", "channels": ["Dimmer"]}
	]
}`

// lifecycleOFLv2 adds a Strobe channel and a "2 Channel" mode.
const lifecycleOFLv2 = `{
	"name": "Lifecycle Par",
	"categories": ["Color Changer"],
	"availableChannels": {
		"Dimmer": {"capability": {"type": "Intensity"}},
		"Strobe": {"capability": {"type": "ShutterStrobe", "shutterEffect": "Strobe"}}
	},
	"modes": [
		{"name": "1 Channel", "channels": ["Dimmer"]},
		{"name": "2 Channel", "channels": ["Dimmer", "Strobe"]}
	]
}`

// seedLifecycleInstance creates a project and an instance of definitionID in
// mode "1 Channel", with the given manufacturer/model copied onto the row.
func seedLifecycleInstance(t *testing.T, ctx context.Context, db *gorm.DB, fixtureRepo *repositories.FixtureRepository, definitionID, manufacturer, model string) *models.FixtureInstance {
	t.Helper()
	project := &models.Project{ID: cuid.New(), Name: "Lifecycle " + cuid.Slug()}
	if err := db.Create(project).Error; err != nil {
		t.Fatalf("create project: %v", err)
	}
	modeName := "1 Channel"
	channelCount := 1
	fixture := &models.FixtureInstance{
		ID:           cuid.New(),
		Name:         "Par 1",
		ProjectID:    project.ID,
		DefinitionID: definitionID,
		Manufacturer: &manufacturer,
		Model:        &model,
		ModeName:     &modeName,
		ChannelCount: &channelCount,
		Universe:     1,
		StartChannel: 1,
	}
	if err := fixtureRepo.Create(ctx, fixture); err != nil {
		t.Fatalf("create fixture: %v", err)
	}
	ch := &models.InstanceChannel{ID: cuid.New(), FixtureID: fixture.ID, Name: "Dimmer", Type: "INTENSITY", Offset: 0, MaxValue: 255}
	if err := db.Create(ch).Error; err != nil {
		t.Fatalf("create instance channel: %v", err)
	}
	return fixture
}

// Re-importing an OFL fixture with replace updates the definition in place:
// the instance created on it still resolves its definition, keeps its mode
// by name, and the startup repair has nothing to do.
func TestOFLReplace_KeepsInstancesLinked_Integration(t *testing.T) {
	db, cleanup := setupUndoTestDB(t)
	defer cleanup()
	ctx := context.Background()
	fixtureRepo := repositories.NewFixtureRepository(db)
	oflService := ofl.NewService(db, fixtureRepo)

	def, err := oflService.ImportFixture(ctx, "Acme", lifecycleOFLv1, false)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	var modeBefore models.FixtureMode
	if err := db.Where("definition_id = ? AND name = ?", def.ID, "1 Channel").First(&modeBefore).Error; err != nil {
		t.Fatalf("load mode: %v", err)
	}
	fixture := seedLifecycleInstance(t, ctx, db, fixtureRepo, def.ID, def.Manufacturer, def.Model)

	replaced, err := oflService.ImportFixture(ctx, "Acme", lifecycleOFLv2, true)
	if err != nil {
		t.Fatalf("replace import: %v", err)
	}
	if replaced.ID != def.ID {
		t.Fatalf("replace changed the definition ID: %s -> %s", def.ID, replaced.ID)
	}

	reloaded, err := fixtureRepo.FindByID(ctx, fixture.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("reload fixture: %v (nil=%v)", err, reloaded == nil)
	}
	linked, err := fixtureRepo.FindDefinitionByID(ctx, reloaded.DefinitionID)
	if err != nil {
		t.Fatalf("find definition: %v", err)
	}
	if linked == nil {
		t.Fatalf("fixture %s points at missing definition %s", fixture.ID, reloaded.DefinitionID)
	}
	var modes []models.FixtureMode
	if err := db.Where("definition_id = ?", def.ID).Order("name ASC").Find(&modes).Error; err != nil {
		t.Fatalf("load modes: %v", err)
	}
	if len(modes) != 2 || modes[0].Name != "1 Channel" || modes[0].ID != modeBefore.ID {
		t.Fatalf("modes after replace = %+v, want \"1 Channel\" (ID %s) and \"2 Channel\"", modes, modeBefore.ID)
	}

	rep, err := migrations.RepairOrphanedFixtureDefinitions(db)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if !rep.IsZero() {
		t.Fatalf("repair after in-place replace = %+v, want nothing to do", rep)
	}
}

// An instance left dangling by the old delete-and-recreate OFL code is
// relinked at startup to the OFL definition with its manufacturer/model, and
// a second run is a no-op.
func TestOrphanRepair_RelinksLegacyOrphan_Integration(t *testing.T) {
	db, cleanup := setupUndoTestDBNoFK(t) // models a legacy orphan instance
	defer cleanup()
	ctx := context.Background()
	fixtureRepo := repositories.NewFixtureRepository(db)
	oflService := ofl.NewService(db, fixtureRepo)

	def, err := oflService.ImportFixture(ctx, "Acme", lifecycleOFLv1, false)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	fixture := seedLifecycleInstance(t, ctx, db, fixtureRepo, "legacy-deleted-definition", def.Manufacturer, def.Model)

	rep, err := migrations.RepairOrphanedFixtureDefinitions(db)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if rep.Relinked != 1 || rep.Rehydrated != 0 {
		t.Fatalf("report = %+v, want Relinked=1 Rehydrated=0", rep)
	}
	reloaded, err := fixtureRepo.FindByID(ctx, fixture.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("reload fixture: %v (nil=%v)", err, reloaded == nil)
	}
	if reloaded.DefinitionID != def.ID {
		t.Fatalf("definition_id = %s, want OFL definition %s", reloaded.DefinitionID, def.ID)
	}

	again, err := migrations.RepairOrphanedFixtureDefinitions(db)
	if err != nil {
		t.Fatalf("second repair: %v", err)
	}
	if !again.IsZero() {
		t.Fatalf("second repair = %+v, want nothing to do", again)
	}
}
