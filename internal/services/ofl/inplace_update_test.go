package ofl

import (
	"context"
	"sort"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
)

// replacementOFLFixture is minimalOFLFixture plus a "Strobe" channel and a
// "2 Channel" mode.
const replacementOFLFixture = `{
	"name": "Test Fixture",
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

// otherModeOFLFixture keeps the fixture name but its only mode is "Other".
const otherModeOFLFixture = `{
	"name": "Test Fixture",
	"categories": ["Color Changer"],
	"availableChannels": {
		"Dimmer": {"capability": {"type": "Intensity"}}
	},
	"modes": [
		{"name": "Other", "channels": ["Dimmer"]}
	]
}`

// duplicateModeOFLFixture has two modes named "1 Channel". Pasted JSON is not
// OFL-validated, so the importer must cope with it.
const duplicateModeOFLFixture = `{
	"name": "Test Fixture",
	"categories": ["Color Changer"],
	"availableChannels": {
		"Dimmer": {"capability": {"type": "Intensity"}},
		"Strobe": {"capability": {"type": "ShutterStrobe", "shutterEffect": "Strobe"}}
	},
	"modes": [
		{"name": "1 Channel", "channels": ["Dimmer"]},
		{"name": "1 Channel", "channels": ["Strobe"]}
	]
}`

// seedInstanceOn creates a project and a fixture instance (mode "1 Channel")
// on definition defID, with two instance channels. It returns the instance ID.
func seedInstanceOn(t *testing.T, service *Service, defID string) string {
	t.Helper()
	project := models.Project{ID: cuid.New(), Name: "P " + cuid.Slug()}
	if err := service.db.Create(&project).Error; err != nil {
		t.Fatalf("create project: %v", err)
	}
	modeName := "1 Channel"
	instanceID := cuid.New()
	instance := models.FixtureInstance{
		ID:           instanceID,
		Name:         "Fixture 1",
		DefinitionID: defID,
		ModeName:     &modeName,
		ProjectID:    project.ID,
		Universe:     1,
		StartChannel: 1,
		RefID:        instanceID,
	}
	if err := service.db.Create(&instance).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}
	channels := []models.InstanceChannel{
		{ID: cuid.New(), FixtureID: instanceID, Offset: 0, Name: "Dimmer", Type: "INTENSITY", MaxValue: 255},
		{ID: cuid.New(), FixtureID: instanceID, Offset: 1, Name: "Custom", Type: "OTHER", MaxValue: 255},
	}
	if err := service.db.Create(&channels).Error; err != nil {
		t.Fatalf("create instance channels: %v", err)
	}
	return instanceID
}

func instanceChannels(t *testing.T, service *Service, instanceID string) []models.InstanceChannel {
	t.Helper()
	var chans []models.InstanceChannel
	if err := service.db.Where("fixture_id = ?", instanceID).Order("offset ASC").Find(&chans).Error; err != nil {
		t.Fatalf("load instance channels: %v", err)
	}
	return chans
}

func loadDefinitionRow(t *testing.T, service *Service, id string) models.FixtureDefinition {
	t.Helper()
	var def models.FixtureDefinition
	if err := service.db.First(&def, "id = ?", id).Error; err != nil {
		t.Fatalf("load definition %s: %v", id, err)
	}
	return def
}

func channelIDsOf(t *testing.T, service *Service, defID string) []string {
	t.Helper()
	var ids []string
	if err := service.db.Model(&models.ChannelDefinition{}).Where("definition_id = ?", defID).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("pluck channel ids: %v", err)
	}
	return ids
}

func modesOf(t *testing.T, service *Service, defID string) []models.FixtureMode {
	t.Helper()
	var modes []models.FixtureMode
	if err := service.db.Where("definition_id = ?", defID).Find(&modes).Error; err != nil {
		t.Fatalf("load modes: %v", err)
	}
	return modes
}

func modeIDByName(t *testing.T, service *Service, defID, name string) string {
	t.Helper()
	for _, m := range modesOf(t, service, defID) {
		if m.Name == name {
			return m.ID
		}
	}
	return ""
}

func scalarCount(t *testing.T, service *Service, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := service.db.Raw(query, args...).Scan(&n).Error; err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return n
}

// assertNoDefinitionChildOrphans fails if any channel/mode lacks its
// definition or any mode channel lacks its mode or channel.
func assertNoDefinitionChildOrphans(t *testing.T, service *Service) {
	t.Helper()
	checks := map[string]string{
		"channel_definitions without definition": `SELECT COUNT(*) FROM channel_definitions WHERE definition_id NOT IN (SELECT id FROM fixture_definitions)`,
		"fixture_modes without definition":       `SELECT COUNT(*) FROM fixture_modes WHERE definition_id NOT IN (SELECT id FROM fixture_definitions)`,
		"mode_channels without mode":             `SELECT COUNT(*) FROM mode_channels WHERE mode_id NOT IN (SELECT id FROM fixture_modes)`,
		"mode_channels without channel":          `SELECT COUNT(*) FROM mode_channels WHERE channel_id NOT IN (SELECT id FROM channel_definitions)`,
		"fixture_instances without definition":   `SELECT COUNT(*) FROM fixture_instances WHERE definition_id NOT IN (SELECT id FROM fixture_definitions)`,
	}
	for label, q := range checks {
		if n := scalarCount(t, service, q); n != 0 {
			t.Errorf("%s: %d orphan rows", label, n)
		}
	}
}

func assertInstanceLinked(t *testing.T, service *Service, instanceID, wantDefID string) {
	t.Helper()
	var inst models.FixtureInstance
	if err := service.db.Preload("Definition").First(&inst, "id = ?", instanceID).Error; err != nil {
		t.Fatalf("load instance: %v", err)
	}
	if inst.Definition == nil {
		t.Fatalf("instance %s definition %s not found (orphaned)", instanceID, inst.DefinitionID)
	}
	if inst.Definition.ID != wantDefID {
		t.Errorf("instance definition = %s, want %s", inst.Definition.ID, wantDefID)
	}
}

func assertInstanceChannelsUnchanged(t *testing.T, before, after []models.InstanceChannel) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("instance channels = %d, want %d", len(after), len(before))
	}
	for i := range before {
		if before[i] != after[i] {
			t.Errorf("instance channel %d changed: %+v -> %+v", i, before[i], after[i])
		}
	}
}

// assertReplacedInPlace checks the shared post-conditions of an in-place
// replace/update to replacementOFLFixture.
func assertReplacedInPlace(t *testing.T, service *Service, first, def *models.FixtureDefinition, beforeRow models.FixtureDefinition, oldChannelIDs []string, instanceID string, beforeChans []models.InstanceChannel) {
	t.Helper()
	if def.ID != first.ID {
		t.Fatalf("replace/update must keep the definition ID: got %q, want %q", def.ID, first.ID)
	}
	afterRow := loadDefinitionRow(t, service, def.ID)
	if afterRow.RefID != beforeRow.RefID {
		t.Errorf("RefID = %q, want %q", afterRow.RefID, beforeRow.RefID)
	}
	if !afterRow.CreatedAt.Equal(beforeRow.CreatedAt) {
		t.Errorf("CreatedAt = %v, want %v", afterRow.CreatedAt, beforeRow.CreatedAt)
	}
	if n := scalarCount(t, service, `SELECT COUNT(*) FROM fixture_definitions WHERE source = ? AND manufacturer = ? AND model = ?`,
		models.FixtureSourceOFL, "Generic", "Test Fixture"); n != 1 {
		t.Errorf("OFL Generic/Test Fixture definitions = %d, want 1", n)
	}
	assertInstanceLinked(t, service, instanceID, first.ID)

	newChannelIDs := channelIDsOf(t, service, def.ID)
	if len(newChannelIDs) != 2 {
		t.Errorf("channel definitions = %d, want 2", len(newChannelIDs))
	}
	if n := len(modesOf(t, service, def.ID)); n != 2 {
		t.Errorf("modes = %d, want 2", n)
	}
	if len(def.Channels) != 2 || len(def.Modes) != 2 {
		t.Errorf("returned definition has %d channels and %d modes, want 2 and 2", len(def.Channels), len(def.Modes))
	}
	if n := scalarCount(t, service, `SELECT COUNT(*) FROM channel_definitions WHERE id IN ?`, oldChannelIDs); n != 0 {
		t.Errorf("%d old channel definitions still present", n)
	}
	assertNoDefinitionChildOrphans(t, service)
	assertInstanceChannelsUnchanged(t, beforeChans, instanceChannels(t, service, instanceID))
}

func TestImportFixture_ReplaceUpdatesInPlace(t *testing.T) {
	service := setupRefIDTestService(t)
	ctx := context.Background()

	first, err := service.ImportFixture(ctx, "Generic", minimalOFLFixture, false)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	instanceID := seedInstanceOn(t, service, first.ID)
	beforeRow := loadDefinitionRow(t, service, first.ID)
	oldChannelIDs := channelIDsOf(t, service, first.ID)
	beforeChans := instanceChannels(t, service, instanceID)

	def, err := service.ImportFixture(ctx, "Generic", replacementOFLFixture, true)
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	assertReplacedInPlace(t, service, first, def, beforeRow, oldChannelIDs, instanceID, beforeChans)
}

func TestImportFixtureWithHash_UpdateUpdatesInPlace(t *testing.T) {
	service := setupRefIDTestService(t)
	ctx := context.Background()

	first, err := service.ImportFixtureWithHash(ctx, "Generic", minimalOFLFixture, "h1", "v1", false)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	instanceID := seedInstanceOn(t, service, first.ID)
	beforeRow := loadDefinitionRow(t, service, first.ID)
	oldChannelIDs := channelIDsOf(t, service, first.ID)
	beforeChans := instanceChannels(t, service, instanceID)

	def, err := service.ImportFixtureWithHash(ctx, "Generic", replacementOFLFixture, "h2", "v2", true)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	assertReplacedInPlace(t, service, first, def, beforeRow, oldChannelIDs, instanceID, beforeChans)

	row := loadDefinitionRow(t, service, def.ID)
	if row.OFLSourceHash == nil || row.SourceHash == nil || *row.OFLSourceHash != "h2" || *row.SourceHash != "h2" {
		t.Errorf("hashes = %v / %v, want h2 / h2", row.OFLSourceHash, row.SourceHash)
	}
	if row.OFLVersion == nil || row.SourceVersion == nil || *row.OFLVersion != "v2" || *row.SourceVersion != "v2" {
		t.Errorf("versions = %v / %v, want v2 / v2", row.OFLVersion, row.SourceVersion)
	}
	if row.Source != models.FixtureSourceOFL {
		t.Errorf("source = %q, want %q", row.Source, models.FixtureSourceOFL)
	}
}

func TestImportFixture_ReplaceClearsLibraryHash(t *testing.T) {
	service := setupRefIDTestService(t)
	ctx := context.Background()

	first, err := service.ImportFixtureWithHash(ctx, "Generic", minimalOFLFixture, "h1", "v1", false)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	def, err := service.ImportFixture(ctx, "Generic", minimalOFLFixture, true)
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if def.ID != first.ID {
		t.Fatalf("replace must keep the definition ID: got %q, want %q", def.ID, first.ID)
	}
	row := loadDefinitionRow(t, service, def.ID)
	if row.OFLSourceHash != nil || row.OFLVersion != nil || row.SourceHash != nil || row.SourceVersion != nil {
		t.Errorf("hash/version columns not cleared: ofl_source_hash=%v ofl_version=%v source_hash=%v source_version=%v",
			row.OFLSourceHash, row.OFLVersion, row.SourceHash, row.SourceVersion)
	}
	if row.Source != models.FixtureSourceOFL || row.IsBuiltIn {
		t.Errorf("source = %q, is_built_in = %v; want OFL, false", row.Source, row.IsBuiltIn)
	}
}

func TestImportFixture_ReplaceKeepsModeIDsByName(t *testing.T) {
	service := setupRefIDTestService(t)
	ctx := context.Background()

	first, err := service.ImportFixture(ctx, "Generic", minimalOFLFixture, false)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	oldModeID := modeIDByName(t, service, first.ID, "1 Channel")
	if oldModeID == "" {
		t.Fatal("first import has no mode named 1 Channel")
	}

	def, err := service.ImportFixture(ctx, "Generic", replacementOFLFixture, true)
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if got := modeIDByName(t, service, def.ID, "1 Channel"); got != oldModeID {
		t.Errorf("mode 1 Channel ID = %q, want reused %q", got, oldModeID)
	}

	mcs, err := service.fixtureRepo.GetModeChannels(ctx, oldModeID)
	if err != nil {
		t.Fatalf("GetModeChannels: %v", err)
	}
	newChannelIDs := channelIDsOf(t, service, def.ID)
	if len(mcs) != 1 {
		t.Fatalf("mode channels for reused mode = %d, want 1", len(mcs))
	}
	for _, mc := range mcs {
		found := false
		for _, id := range newChannelIDs {
			if id == mc.ChannelID {
				found = true
			}
		}
		if !found {
			t.Errorf("mode channel %s references channel %s not in the new layout %v", mc.ID, mc.ChannelID, newChannelIDs)
		}
	}
	assertNoDefinitionChildOrphans(t, service)
}

func TestImportFixture_ReplaceDroppingModeKeepsInstanceLinked(t *testing.T) {
	service := setupRefIDTestService(t)
	ctx := context.Background()

	first, err := service.ImportFixture(ctx, "Generic", minimalOFLFixture, false)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	instanceID := seedInstanceOn(t, service, first.ID)
	beforeChans := instanceChannels(t, service, instanceID)

	def, err := service.ImportFixture(ctx, "Generic", otherModeOFLFixture, true)
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if def.ID != first.ID {
		t.Fatalf("replace must keep the definition ID: got %q, want %q", def.ID, first.ID)
	}
	assertInstanceLinked(t, service, instanceID, first.ID)
	assertInstanceChannelsUnchanged(t, beforeChans, instanceChannels(t, service, instanceID))
	if id := modeIDByName(t, service, def.ID, "1 Channel"); id != "" {
		t.Errorf("mode 1 Channel should be gone, found %s", id)
	}
	if id := modeIDByName(t, service, def.ID, "Other"); id == "" {
		t.Error("mode Other missing")
	}
	assertNoDefinitionChildOrphans(t, service)
}

func TestImportFixture_ReplaceWithDuplicateModeNames(t *testing.T) {
	service := setupRefIDTestService(t)
	ctx := context.Background()

	first, err := service.ImportFixture(ctx, "Generic", minimalOFLFixture, false)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	oldModeID := modeIDByName(t, service, first.ID, "1 Channel")

	def, err := service.ImportFixture(ctx, "Generic", duplicateModeOFLFixture, true)
	if err != nil {
		t.Fatalf("replace with duplicate mode names: %v", err)
	}
	modes := modesOf(t, service, def.ID)
	if len(modes) != 2 {
		t.Fatalf("modes = %d, want 2", len(modes))
	}
	ids := []string{modes[0].ID, modes[1].ID}
	sort.Strings(ids)
	if ids[0] == ids[1] {
		t.Fatalf("duplicate mode IDs %v", ids)
	}
	if modes[0].ID != oldModeID && modes[1].ID != oldModeID {
		t.Errorf("neither mode reuses the old 1 Channel ID %q: %v", oldModeID, ids)
	}
	assertNoDefinitionChildOrphans(t, service)
}

// A replace of a definition that was deleted between the existence check
// and the write must fail instead of silently creating nothing.
func TestUpdateDefinitionInPlace_MissingRowFails(t *testing.T) {
	service := setupRefIDTestService(t)
	oflFixture, err := parseOFLFixture(minimalOFLFixture)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	plan, err := buildImportPlan(oflFixture)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	err = updateDefinitionInPlace(service.db, "missing-id", "OTHER", nil, nil, plan)
	if err == nil || err.Error() != "fixture definition missing-id no longer exists" {
		t.Fatalf("err = %v, want \"fixture definition missing-id no longer exists\"", err)
	}
}
