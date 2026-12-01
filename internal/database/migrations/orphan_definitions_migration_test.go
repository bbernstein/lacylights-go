package migrations

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"gorm.io/gorm"
)

// openRepairTestDB returns an in-memory DB with every table the orphan
// repair touches, plus the runtime ref_id unique indexes.
func openRepairTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := openTestDB(t)
	if err := db.AutoMigrate(
		&models.Project{},
		&models.FixtureDefinition{},
		&models.ChannelDefinition{},
		&models.FixtureMode{},
		&models.ModeChannel{},
		&models.FixtureInstance{},
		&models.InstanceChannel{},
		&models.Setting{},
	); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	if err := CreateRefIDIndexes(db); err != nil {
		t.Fatalf("ref_id indexes: %v", err)
	}
	return db
}

var repairEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func strp(s string) *string { return &s }

func mustCreate(t *testing.T, db *gorm.DB, v any) {
	t.Helper()
	if err := db.Create(v).Error; err != nil {
		t.Fatalf("create %T: %v", v, err)
	}
}

func seedProject(t *testing.T, db *gorm.DB, id string) {
	t.Helper()
	mustCreate(t, db, &models.Project{ID: id, Name: id})
}

// seedDef creates a definition; ageMinutes sets created_at relative to the epoch.
func seedDef(t *testing.T, db *gorm.DB, id, mfr, model, source string, ageMinutes int) {
	t.Helper()
	mustCreate(t, db, &models.FixtureDefinition{
		ID: id, RefID: id, Manufacturer: mfr, Model: model, Type: "LED_PAR",
		Source: source, CreatedAt: repairEpoch.Add(time.Duration(ageMinutes) * time.Minute),
	})
}

// seedInstance creates an instance pointing at defID. mfr/model/mode may be
// empty, in which case the column is left NULL.
func seedInstance(t *testing.T, db *gorm.DB, id, projectID, defID, mfr, model, mode string) {
	t.Helper()
	fi := &models.FixtureInstance{
		ID: id, RefID: id, Name: id, DefinitionID: defID, ProjectID: projectID,
		Universe: 1, StartChannel: 1, CreatedAt: repairEpoch,
	}
	if mfr != "" {
		fi.Manufacturer = strp(mfr)
	}
	if model != "" {
		fi.Model = strp(model)
	}
	if mode != "" {
		fi.ModeName = strp(mode)
	}
	mustCreate(t, db, fi)
}

func instanceDefID(t *testing.T, db *gorm.DB, id string) string {
	t.Helper()
	var defID string
	if err := db.Raw(`SELECT definition_id FROM fixture_instances WHERE id = ?`, id).Scan(&defID).Error; err != nil {
		t.Fatalf("read instance %s: %v", id, err)
	}
	return defID
}

func countRows(t *testing.T, db *gorm.DB, table, where string, args ...any) int64 {
	t.Helper()
	var n int64
	q := db.Table(table)
	if where != "" {
		q = q.Where(where, args...)
	}
	if err := q.Count(&n).Error; err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func runRepair(t *testing.T, db *gorm.DB) OrphanRepairReport {
	t.Helper()
	rep, err := RepairOrphanedFixtureDefinitions(db)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	return rep
}

func TestRepairOrphans_NoTables(t *testing.T) {
	db := openTestDB(t)
	rep, err := RepairOrphanedFixtureDefinitions(db)
	if err != nil {
		t.Fatalf("repair on empty DB: %v", err)
	}
	if !rep.IsZero() {
		t.Fatalf("report = %+v, want zero", rep)
	}
}

func TestRepairOrphans_RelinksByRefIDLineage(t *testing.T) {
	db := openRepairTestDB(t)
	seedProject(t, db, "p1")
	// The replacement definition carries the orphan's ID as its RefID but a
	// different manufacturer/model, so only lineage can find it.
	mustCreate(t, db, &models.FixtureDefinition{
		ID: "newdef", RefID: "gone", Manufacturer: "Renamed", Model: "Other", Type: "LED_PAR",
		Source: models.FixtureSourceOFL,
	})
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "")

	rep := runRepair(t, db)
	if got := instanceDefID(t, db, "fi1"); got != "newdef" {
		t.Fatalf("definition_id = %q, want newdef", got)
	}
	if rep.Relinked != 1 || rep.Rehydrated != 0 {
		t.Fatalf("report = %+v, want Relinked=1 Rehydrated=0", rep)
	}
	if n := countRows(t, db, "fixture_definitions", "id = ?", "gone"); n != 0 {
		t.Fatalf("stub created for lineage-relinked orphan")
	}
}

func TestRepairOrphans_RelinksToOFLByManufacturerModel(t *testing.T) {
	db := openRepairTestDB(t)
	seedProject(t, db, "p1")
	seedDef(t, db, "user", "Chauvet", "SlimPAR", models.FixtureSourceUser, 0)
	seedDef(t, db, "ofl", "Chauvet", "SlimPAR", models.FixtureSourceOFL, 5)
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "")

	rep := runRepair(t, db)
	if got := instanceDefID(t, db, "fi1"); got != "ofl" {
		t.Fatalf("definition_id = %q, want ofl", got)
	}
	if rep.Relinked != 1 || rep.Rehydrated != 0 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestRepairOrphans_PrefersDefinitionWithInstanceMode(t *testing.T) {
	db := openRepairTestDB(t)
	seedProject(t, db, "p1")
	seedDef(t, db, "user", "Chauvet", "SlimPAR", models.FixtureSourceUser, 0)
	seedDef(t, db, "gdtf", "Chauvet", "SlimPAR", models.FixtureSourceGDTF, 5)
	mustCreate(t, db, &models.FixtureMode{ID: "m-user", Name: "3ch", DefinitionID: "user"})
	mustCreate(t, db, &models.FixtureMode{ID: "m-gdtf", Name: "7ch", DefinitionID: "gdtf"})
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "7ch")

	runRepair(t, db)
	if got := instanceDefID(t, db, "fi1"); got != "gdtf" {
		t.Fatalf("definition_id = %q, want gdtf (has the instance's mode)", got)
	}
}

func TestRepairOrphans_UsesStoredPrecedence(t *testing.T) {
	db := openRepairTestDB(t)
	seedProject(t, db, "p1")
	seedDef(t, db, "user", "Chauvet", "SlimPAR", models.FixtureSourceUser, 0)
	seedDef(t, db, "gdtf", "Chauvet", "SlimPAR", models.FixtureSourceGDTF, 5)
	mustCreate(t, db, &models.Setting{ID: "s1", Key: "fixture_source_precedence",
		Value: `["GDTF","USER","OFL","BUILTIN","EOS","SYNTHESIZED"]`})
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "")

	runRepair(t, db)
	if got := instanceDefID(t, db, "fi1"); got != "gdtf" {
		t.Fatalf("definition_id = %q, want gdtf (stored precedence)", got)
	}
}

func TestRepairOrphans_PartialStoredPrecedence(t *testing.T) {
	db := openRepairTestDB(t)
	seedProject(t, db, "p1")
	// BUILTIN is older, so it would win a created_at tie-break if USER and
	// BUILTIN were both treated as unknown sources.
	seedDef(t, db, "builtin", "Chauvet", "SlimPAR", models.FixtureSourceBuiltIn, 0)
	seedDef(t, db, "user", "Chauvet", "SlimPAR", models.FixtureSourceUser, 5)
	mustCreate(t, db, &models.Setting{ID: "s1", Key: "fixture_source_precedence", Value: `["GDTF"]`})
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "")

	runRepair(t, db)
	if got := instanceDefID(t, db, "fi1"); got != "user" {
		t.Fatalf("definition_id = %q, want user (GDTF, then missing defaults USER > ... > BUILTIN)", got)
	}
}

func TestRepairOrphans_RehydratesFromSurvivingChildren(t *testing.T) {
	db := openRepairTestDB(t)
	seedProject(t, db, "p1")
	mustCreate(t, db, &models.ChannelDefinition{ID: "c1", Name: "Red", Type: "RED", Offset: 0, DefinitionID: "gone"})
	mustCreate(t, db, &models.ChannelDefinition{ID: "c2", Name: "Green", Type: "GREEN", Offset: 1, DefinitionID: "gone"})
	mustCreate(t, db, &models.FixtureMode{ID: "m1", Name: "2ch", ChannelCount: 2, DefinitionID: "gone"})
	mustCreate(t, db, &models.ModeChannel{ID: "mc1", ModeID: "m1", ChannelID: "c1", Offset: 0})
	mustCreate(t, db, &models.ModeChannel{ID: "mc2", ModeID: "m1", ChannelID: "c2", Offset: 1})
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "2ch")

	rep := runRepair(t, db)
	if rep.Rehydrated != 1 || rep.Relinked != 0 {
		t.Fatalf("report = %+v, want Rehydrated=1", rep)
	}
	if len(rep.Unresolved) != 1 || rep.Unresolved[0] != "gone" {
		t.Fatalf("Unresolved = %v, want [gone]", rep.Unresolved)
	}
	var def models.FixtureDefinition
	if err := db.Preload("Channels").Preload("Modes").First(&def, "id = ?", "gone").Error; err != nil {
		t.Fatalf("stub not found: %v", err)
	}
	if def.RefID != "gone" || def.Source != models.FixtureSourceSynthesized {
		t.Fatalf("stub RefID=%q Source=%q", def.RefID, def.Source)
	}
	if def.Manufacturer != "Chauvet" || def.Model != "SlimPAR" {
		t.Fatalf("stub mfr/model = %q/%q", def.Manufacturer, def.Model)
	}
	if len(def.Channels) != 2 || len(def.Modes) != 1 {
		t.Fatalf("stub has %d channels, %d modes; want 2, 1", len(def.Channels), len(def.Modes))
	}
	if n := countRows(t, db, "mode_channels", "mode_id = ?", "m1"); n != 2 {
		t.Fatalf("mode_channels = %d, want 2", n)
	}
	if got := instanceDefID(t, db, "fi1"); got != "gone" {
		t.Fatalf("instance definition_id changed to %q", got)
	}
}

func TestRepairOrphans_RehydratesFromInstanceChannels(t *testing.T) {
	db := openRepairTestDB(t)
	seedProject(t, db, "p1")
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "8ch")
	chans := []models.InstanceChannel{
		{ID: "ic3", FixtureID: "fi1", Offset: 2, Name: "Blue", Type: "BLUE", MaxValue: 255, FadeBehavior: "FADE"},
		{ID: "ic1", FixtureID: "fi1", Offset: 0, Name: "Red", Type: "RED", MaxValue: 255, FadeBehavior: "FADE"},
		{ID: "ic2", FixtureID: "fi1", Offset: 1, Name: "Green", Type: "GREEN", MaxValue: 200, DefaultValue: 10, FadeBehavior: "SNAP", IsDiscrete: true},
	}
	for i := range chans {
		mustCreate(t, db, &chans[i])
	}

	rep := runRepair(t, db)
	if rep.Rehydrated != 1 {
		t.Fatalf("report = %+v, want Rehydrated=1", rep)
	}
	var got []models.ChannelDefinition
	if err := db.Where("definition_id = ?", "gone").Order("offset ASC").Find(&got).Error; err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("stub channels = %d, want 3", len(got))
	}
	want := []struct {
		name, typ string
		offset    int
	}{{"Red", "RED", 0}, {"Green", "GREEN", 1}, {"Blue", "BLUE", 2}}
	for i, w := range want {
		if got[i].Name != w.name || got[i].Type != w.typ || got[i].Offset != w.offset {
			t.Errorf("channel %d = %s/%s/%d, want %s/%s/%d", i, got[i].Name, got[i].Type, got[i].Offset, w.name, w.typ, w.offset)
		}
	}
	if got[1].MaxValue != 200 || got[1].DefaultValue != 10 || got[1].FadeBehavior != "SNAP" || !got[1].IsDiscrete {
		t.Errorf("channel Green attributes not copied: %+v", got[1])
	}
	var modes []models.FixtureMode
	if err := db.Preload("ModeChannels").Where("definition_id = ?", "gone").Find(&modes).Error; err != nil {
		t.Fatal(err)
	}
	if len(modes) != 1 || modes[0].Name != "8ch" || modes[0].ChannelCount != 3 || len(modes[0].ModeChannels) != 3 {
		t.Fatalf("stub modes = %+v, want one 8ch mode with 3 channels", modes)
	}
	byChannel := map[string]int{}
	for _, c := range got {
		byChannel[c.ID] = c.Offset
	}
	for _, mc := range modes[0].ModeChannels {
		off, ok := byChannel[mc.ChannelID]
		if !ok || off != mc.Offset {
			t.Errorf("mode channel %+v does not match a stub channel offset", mc)
		}
	}
}

func TestRepairOrphans_NullManufacturerRehydratesUniqueStubs(t *testing.T) {
	db := openRepairTestDB(t)
	if err := db.Exec(`CREATE UNIQUE INDEX fixture_definitions_manufacturer_model_key ON fixture_definitions(manufacturer, model)`).Error; err != nil {
		t.Fatalf("legacy index: %v", err)
	}
	seedProject(t, db, "p1")
	seedInstance(t, db, "fi1", "p1", "gone1", "", "", "")
	seedInstance(t, db, "fi2", "p1", "gone2", "", "", "")

	rep := runRepair(t, db)
	if rep.Rehydrated != 2 {
		t.Fatalf("report = %+v, want Rehydrated=2", rep)
	}
	var defs []models.FixtureDefinition
	if err := db.Order("id").Find(&defs).Error; err != nil {
		t.Fatal(err)
	}
	if len(defs) != 2 {
		t.Fatalf("defs = %d, want 2", len(defs))
	}
	if defs[0].Model == defs[1].Model {
		t.Fatalf("stub models collide: %q", defs[0].Model)
	}
	for _, d := range defs {
		if d.Manufacturer != "Unknown" || d.Model != "Orphaned fixture "+d.ID || d.Type != "OTHER" {
			t.Errorf("stub %s = %q/%q/%q", d.ID, d.Manufacturer, d.Model, d.Type)
		}
	}
}

func TestRepairOrphans_IgnoresInstancesOfPurgedProjects(t *testing.T) {
	db := openRepairTestDB(t)
	seedDef(t, db, "ofl", "Chauvet", "SlimPAR", models.FixtureSourceOFL, 0)
	// No project row for "purged".
	seedInstance(t, db, "fi1", "purged", "gone", "Chauvet", "SlimPAR", "")
	seedInstance(t, db, "fi2", "purged", "gone2", "", "", "")

	rep := runRepair(t, db)
	if rep.Relinked != 0 || rep.Rehydrated != 0 {
		t.Fatalf("report = %+v, want no relink/rehydrate", rep)
	}
	if n := countRows(t, db, "fixture_definitions", ""); n != 1 {
		t.Fatalf("definitions = %d, want 1 (no stub)", n)
	}
	if got := instanceDefID(t, db, "fi1"); got != "gone" {
		t.Fatalf("purged-project instance changed to %q", got)
	}
}

func TestRepairOrphans_DeletesOrphanChildren(t *testing.T) {
	db := openRepairTestDB(t)
	if err := db.Exec(`CREATE UNIQUE INDEX mode_channels_mode_id_offset_key ON mode_channels("mode_id", "offset")`).Error; err != nil {
		t.Fatalf("legacy index: %v", err)
	}
	// Children of a definition that no longer exists (and no instance uses it).
	mustCreate(t, db, &models.ChannelDefinition{ID: "oc", Name: "X", Type: "OTHER", DefinitionID: "missing"})
	mustCreate(t, db, &models.FixtureMode{ID: "om", Name: "1ch", ChannelCount: 1, DefinitionID: "missing"})
	mustCreate(t, db, &models.ModeChannel{ID: "omc", ModeID: "om", ChannelID: "oc", Offset: 0})
	// A live definition whose mode references a missing channel at offset 0.
	seedDef(t, db, "live", "Chauvet", "SlimPAR", models.FixtureSourceUser, 0)
	mustCreate(t, db, &models.ChannelDefinition{ID: "lc", Name: "Dimmer", Type: "INTENSITY", Offset: 0, DefinitionID: "live"})
	mustCreate(t, db, &models.FixtureMode{ID: "lm", Name: "2ch", ChannelCount: 2, DefinitionID: "live"})
	mustCreate(t, db, &models.ModeChannel{ID: "dangling", ModeID: "lm", ChannelID: "nochannel", Offset: 0})
	mustCreate(t, db, &models.ModeChannel{ID: "keep", ModeID: "lm", ChannelID: "lc", Offset: 1})

	rep := runRepair(t, db)
	if n := countRows(t, db, "channel_definitions", "id = ?", "oc"); n != 0 {
		t.Errorf("orphan channel not deleted")
	}
	if n := countRows(t, db, "fixture_modes", "id = ?", "om"); n != 0 {
		t.Errorf("orphan mode not deleted")
	}
	if n := countRows(t, db, "mode_channels", "id IN ?", []string{"dangling", "omc"}); n != 0 {
		t.Errorf("dangling mode_channels remain: %d", n)
	}
	var keep models.ModeChannel
	if err := db.First(&keep, "id = ?", "keep").Error; err != nil {
		t.Fatalf("surviving mode_channel: %v", err)
	}
	if keep.Offset != 0 {
		t.Errorf("surviving mode_channel offset = %d, want 0", keep.Offset)
	}
	var lm models.FixtureMode
	if err := db.First(&lm, "id = ?", "lm").Error; err != nil {
		t.Fatal(err)
	}
	if lm.ChannelCount != 1 {
		t.Errorf("live mode channel_count = %d, want 1", lm.ChannelCount)
	}
	if rep.DeletedChannels != 1 || rep.DeletedModes != 1 || rep.DeletedModeChannels != 2 {
		t.Errorf("report = %+v, want DeletedChannels=1 DeletedModes=1 DeletedModeChannels=2", rep)
	}
}

func TestRepairOrphans_CrossDefinitionModeChannel(t *testing.T) {
	db := openRepairTestDB(t)
	// The channel belongs to a missing definition; a live mode references it.
	mustCreate(t, db, &models.ChannelDefinition{ID: "foreign", Name: "X", Type: "OTHER", DefinitionID: "missing"})
	seedDef(t, db, "live", "Chauvet", "SlimPAR", models.FixtureSourceUser, 0)
	mustCreate(t, db, &models.ChannelDefinition{ID: "lc", Name: "Dimmer", Type: "INTENSITY", Offset: 0, DefinitionID: "live"})
	mustCreate(t, db, &models.FixtureMode{ID: "lm", Name: "2ch", ChannelCount: 2, DefinitionID: "live"})
	mustCreate(t, db, &models.ModeChannel{ID: "mc-lc", ModeID: "lm", ChannelID: "lc", Offset: 0})
	mustCreate(t, db, &models.ModeChannel{ID: "mc-foreign", ModeID: "lm", ChannelID: "foreign", Offset: 1})

	rep := runRepair(t, db)
	if n := countRows(t, db, "channel_definitions", "id = ?", "foreign"); n != 0 {
		t.Errorf("foreign channel not deleted")
	}
	if n := countRows(t, db, "mode_channels", "id = ?", "mc-foreign"); n != 0 {
		t.Errorf("mode_channel to deleted channel remains")
	}
	var lm models.FixtureMode
	if err := db.First(&lm, "id = ?", "lm").Error; err != nil {
		t.Fatal(err)
	}
	if lm.ChannelCount != 1 {
		t.Errorf("live mode channel_count = %d, want 1", lm.ChannelCount)
	}
	if rep.DeletedChannels != 1 || rep.DeletedModeChannels != 1 {
		t.Errorf("report = %+v", rep)
	}
}

func TestRepairOrphans_Idempotent(t *testing.T) {
	db := openRepairTestDB(t)
	seedProject(t, db, "p1")
	seedDef(t, db, "ofl", "Chauvet", "SlimPAR", models.FixtureSourceOFL, 0)
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "")
	seedInstance(t, db, "fi2", "p1", "gone2", "Acme", "Thing", "4ch")
	mustCreate(t, db, &models.InstanceChannel{ID: "ic1", FixtureID: "fi2", Offset: 0, Name: "Dim", Type: "INTENSITY"})
	mustCreate(t, db, &models.ChannelDefinition{ID: "oc", Name: "X", Type: "OTHER", DefinitionID: "missing"})

	first := runRepair(t, db)
	if first.IsZero() {
		t.Fatalf("first run did nothing")
	}
	second := runRepair(t, db)
	if !second.IsZero() {
		t.Fatalf("second run report = %+v, want zero", second)
	}
}

// Two orphans with no manufacturer but the same model skip the
// manufacturer+model relink, so each gets a stub. The second stub must not
// reuse the first one's ("Unknown", model) pair, which the legacy UNIQUE
// (manufacturer, model) index would reject and roll back the whole repair.
func TestRepairOrphans_NullManufacturerSameModelGetsUniqueStubs(t *testing.T) {
	db := openRepairTestDB(t)
	if err := db.Exec(`CREATE UNIQUE INDEX fixture_definitions_manufacturer_model_key ON fixture_definitions(manufacturer, model)`).Error; err != nil {
		t.Fatalf("legacy index: %v", err)
	}
	seedProject(t, db, "p1")
	seedInstance(t, db, "fi1", "p1", "gone1", "", "Par 64", "")
	seedInstance(t, db, "fi2", "p1", "gone2", "", "Par 64", "")

	rep := runRepair(t, db)
	if rep.Rehydrated != 2 {
		t.Fatalf("report = %+v, want Rehydrated=2", rep)
	}
	var defs []models.FixtureDefinition
	if err := db.Order("id").Find(&defs).Error; err != nil {
		t.Fatal(err)
	}
	if len(defs) != 2 || defs[0].Model == defs[1].Model {
		t.Fatalf("stubs = %+v, want 2 with distinct models", defs)
	}
	if defs[0].Model != "Par 64" {
		t.Errorf("first stub model = %q, want Par 64", defs[0].Model)
	}
	if want := "Par 64 (orphaned fixture gone2)"; defs[1].Model != want {
		t.Errorf("second stub model = %q, want %q", defs[1].Model, want)
	}
}

// The old DeleteFixtureDefinition removed a definition's channels and row but
// left its modes and mode_channels. Undoing an instance delete then leaves an
// orphan whose mode survives with mode_channels pointing at missing channels.
// The stub rebuilds the channels from the instance, so the surviving mode
// must be refilled with them rather than left for GC to empty.
func TestRepairOrphans_RehydrateRefillsSurvivingModeWithoutChannels(t *testing.T) {
	db := openRepairTestDB(t)
	for _, idx := range []string{
		`CREATE UNIQUE INDEX fixture_modes_definition_id_name_key ON fixture_modes(definition_id, name)`,
		`CREATE UNIQUE INDEX mode_channels_mode_id_offset_key ON mode_channels("mode_id", "offset")`,
	} {
		if err := db.Exec(idx).Error; err != nil {
			t.Fatalf("legacy index: %v", err)
		}
	}
	seedProject(t, db, "p1")
	mustCreate(t, db, &models.FixtureMode{ID: "m1", Name: "3ch", ChannelCount: 2, DefinitionID: "gone"})
	mustCreate(t, db, &models.ModeChannel{ID: "mc1", ModeID: "m1", ChannelID: "deleted1", Offset: 0})
	mustCreate(t, db, &models.ModeChannel{ID: "mc2", ModeID: "m1", ChannelID: "deleted2", Offset: 1})
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "3ch")
	for i, name := range []string{"Red", "Green", "Blue"} {
		mustCreate(t, db, &models.InstanceChannel{
			ID: "ic" + name, FixtureID: "fi1", Offset: i, Name: name, Type: "OTHER", MaxValue: 255, FadeBehavior: "FADE",
		})
	}

	rep := runRepair(t, db)
	if rep.Rehydrated != 1 || rep.DeletedModeChannels != 2 {
		t.Fatalf("report = %+v, want Rehydrated=1 DeletedModeChannels=2", rep)
	}
	var chans []models.ChannelDefinition
	if err := db.Where("definition_id = ?", "gone").Order(`"offset" ASC`).Find(&chans).Error; err != nil {
		t.Fatal(err)
	}
	if len(chans) != 3 {
		t.Fatalf("stub channels = %d, want 3", len(chans))
	}
	var modes []models.FixtureMode
	if err := db.Preload("ModeChannels").Where("definition_id = ?", "gone").Find(&modes).Error; err != nil {
		t.Fatal(err)
	}
	if len(modes) != 1 || modes[0].ID != "m1" {
		t.Fatalf("stub modes = %+v, want the surviving mode m1 only", modes)
	}
	m := modes[0]
	if m.ChannelCount != 3 || len(m.ModeChannels) != 3 {
		t.Fatalf("mode %q channel_count=%d mode_channels=%d, want 3 and 3", m.Name, m.ChannelCount, len(m.ModeChannels))
	}
	byID := map[string]int{}
	for _, c := range chans {
		byID[c.ID] = c.Offset
	}
	for _, mc := range m.ModeChannels {
		if off, ok := byID[mc.ChannelID]; !ok || off != mc.Offset {
			t.Errorf("mode channel %+v does not match a stub channel offset", mc)
		}
	}
	if n := countRows(t, db, "mode_channels", "id IN ?", []string{"mc1", "mc2"}); n != 0 {
		t.Errorf("dangling mode_channels remain: %d", n)
	}
	if second := runRepair(t, db); !second.IsZero() {
		t.Fatalf("second run report = %+v, want zero", second)
	}
}

// Two orphans share a manufacturer/model and nothing matches it. The first
// gets a stub; the second must not be relinked to that stub (which would
// discard its own surviving channels and mode), but get a stub of its own.
func TestRepairOrphans_SameModelOrphansKeepOwnStubs(t *testing.T) {
	db := openRepairTestDB(t)
	seedProject(t, db, "p1")
	// "gone-b" sorts after "gone-a", so gone-a is rehydrated first.
	seedInstance(t, db, "fi-a", "p1", "gone-a", "Chauvet", "SlimPAR", "")
	mustCreate(t, db, &models.ChannelDefinition{ID: "cb1", Name: "Red", Type: "RED", Offset: 0, DefinitionID: "gone-b"})
	mustCreate(t, db, &models.ChannelDefinition{ID: "cb2", Name: "Green", Type: "GREEN", Offset: 1, DefinitionID: "gone-b"})
	mustCreate(t, db, &models.FixtureMode{ID: "mb", Name: "2ch", ChannelCount: 2, DefinitionID: "gone-b"})
	mustCreate(t, db, &models.ModeChannel{ID: "mcb1", ModeID: "mb", ChannelID: "cb1", Offset: 0})
	mustCreate(t, db, &models.ModeChannel{ID: "mcb2", ModeID: "mb", ChannelID: "cb2", Offset: 1})
	seedInstance(t, db, "fi-b", "p1", "gone-b", "Chauvet", "SlimPAR", "2ch")

	rep := runRepair(t, db)
	if rep.Rehydrated != 2 || rep.Relinked != 0 {
		t.Fatalf("report = %+v, want Rehydrated=2 Relinked=0", rep)
	}
	if got := instanceDefID(t, db, "fi-a"); got != "gone-a" {
		t.Errorf("fi-a definition_id = %q, want gone-a", got)
	}
	if got := instanceDefID(t, db, "fi-b"); got != "gone-b" {
		t.Errorf("fi-b definition_id = %q, want gone-b (its own stub)", got)
	}
	if n := countRows(t, db, "channel_definitions", "definition_id = ?", "gone-b"); n != 2 {
		t.Errorf("gone-b channels = %d, want 2 (surviving children kept)", n)
	}
	if n := countRows(t, db, "mode_channels", "mode_id = ?", "mb"); n != 2 {
		t.Errorf("gone-b mode channels = %d, want 2", n)
	}
	if n := countRows(t, db, "fixture_definitions", "manufacturer = ? AND model LIKE ?", "Chauvet", "SlimPAR%"); n != 2 {
		t.Errorf("stub definitions = %d, want 2", n)
	}
}

// A database error reading the precedence setting is returned, like
// FixtureSourcePrecedence, and rolls the whole repair back: the orphan is
// neither relinked by the default order nor replaced by a stub.
func TestRepairOrphans_SettingsReadErrorRollsBack(t *testing.T) {
	db := openRepairTestDB(t)
	// A settings table without a value column makes the read fail while
	// HasTable still reports the table.
	if err := db.Exec(`DROP TABLE settings`).Error; err != nil {
		t.Fatalf("drop settings: %v", err)
	}
	if err := db.Exec(`CREATE TABLE settings (id TEXT PRIMARY KEY, key TEXT)`).Error; err != nil {
		t.Fatalf("create settings: %v", err)
	}
	seedProject(t, db, "p1")
	seedDef(t, db, "user", "Chauvet", "SlimPAR", models.FixtureSourceUser, 0)
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "")

	if _, err := RepairOrphanedFixtureDefinitions(db); err == nil {
		t.Fatal("expected an error when the precedence setting cannot be read")
	}
	if got := instanceDefID(t, db, "fi1"); got != "gone" {
		t.Fatalf("definition_id = %q, want gone (repair rolled back)", got)
	}
	var n int64
	if err := db.Model(&models.FixtureDefinition{}).Count(&n).Error; err != nil {
		t.Fatalf("count definitions: %v", err)
	}
	if n != 1 {
		t.Fatalf("definitions = %d, want 1 (no stub created)", n)
	}
}

// A stored precedence with an unknown or duplicate source is invalid, so the
// default order (USER first) applies, exactly as FixtureSourcePrecedence
// does for every other manufacturer/model lookup.
// TestRepairOrphans_InvalidStoredPrecedenceLogsWarning pins that the repair
// logs an invalid stored precedence (bad JSON, unknown or duplicate source)
// before falling back to the default order, as
// repositories.FixtureSourcePrecedence does, and stays quiet for a valid one.
func TestRepairOrphans_InvalidStoredPrecedenceLogsWarning(t *testing.T) {
	for name, tc := range map[string]struct {
		value string
		warn  bool
	}{
		"unknown":   {`["GDTF","BOGUS"]`, true},
		"duplicate": {`["GDTF","GDTF"]`, true},
		"bad json":  {`not json`, true},
		"valid":     {`["USER","GDTF"]`, false},
	} {
		t.Run(name, func(t *testing.T) {
			db := openRepairTestDB(t)
			seedProject(t, db, "p1")
			seedDef(t, db, "user", "Chauvet", "SlimPAR", models.FixtureSourceUser, 0)
			mustCreate(t, db, &models.Setting{ID: "s1", Key: "fixture_source_precedence", Value: tc.value})
			seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "")

			var buf bytes.Buffer
			prevOut, prevFlags := log.Writer(), log.Flags()
			log.SetOutput(&buf)
			log.SetFlags(0)
			defer func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) }()

			runRepair(t, db)
			got := strings.Contains(buf.String(), "ignoring stored fixture_source_precedence")
			if got != tc.warn {
				t.Fatalf("warning logged = %v, want %v; log:\n%s", got, tc.warn, buf.String())
			}
		})
	}
}

func TestRepairOrphans_InvalidStoredPrecedenceUsesDefault(t *testing.T) {
	for name, value := range map[string]string{
		"unknown":   `["GDTF","BOGUS"]`,
		"duplicate": `["GDTF","GDTF"]`,
	} {
		t.Run(name, func(t *testing.T) {
			db := openRepairTestDB(t)
			seedProject(t, db, "p1")
			seedDef(t, db, "gdtf", "Chauvet", "SlimPAR", models.FixtureSourceGDTF, 0)
			seedDef(t, db, "user", "Chauvet", "SlimPAR", models.FixtureSourceUser, 5)
			mustCreate(t, db, &models.Setting{ID: "s1", Key: "fixture_source_precedence", Value: value})
			seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "")

			runRepair(t, db)
			if got := instanceDefID(t, db, "fi1"); got != "user" {
				t.Fatalf("definition_id = %q, want user (invalid %s falls back to the default order)", got, value)
			}
		})
	}
}

// Legacy instance_channels can hold two channels at one offset (the table has
// no unique offset index). The stub mode must keep one channel per offset, or
// the legacy UNIQUE (mode_id, offset) index fails the whole repair on every
// start and no orphan is ever repaired.
func TestRepairOrphans_DuplicateInstanceOffsetsDoNotBlockRepair(t *testing.T) {
	db := openRepairTestDB(t)
	if err := db.Exec(`CREATE UNIQUE INDEX mode_channels_mode_id_offset_key ON mode_channels("mode_id", "offset")`).Error; err != nil {
		t.Fatalf("legacy index: %v", err)
	}
	seedProject(t, db, "p1")
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "3ch")
	chans := []models.InstanceChannel{
		{ID: "ic1", FixtureID: "fi1", Offset: 0, Name: "Red", Type: "RED", MaxValue: 255},
		{ID: "ic2", FixtureID: "fi1", Offset: 1, Name: "Green", Type: "GREEN", MaxValue: 255},
		{ID: "ic3", FixtureID: "fi1", Offset: 1, Name: "Green dup", Type: "GREEN", MaxValue: 255},
	}
	for i := range chans {
		mustCreate(t, db, &chans[i])
	}
	// A second, healthy orphan in the same run must be repaired too.
	seedInstance(t, db, "fi2", "p1", "gone2", "Chauvet", "Rogue", "")

	rep, err := RepairOrphanedFixtureDefinitions(db)
	if err != nil {
		t.Fatalf("repair failed on duplicate instance offsets: %v", err)
	}
	if rep.Rehydrated != 2 {
		t.Fatalf("report = %+v, want Rehydrated=2", rep)
	}
	if n := countRows(t, db, "channel_definitions", "definition_id = ?", "gone"); n != 3 {
		t.Errorf("stub channels = %d, want 3 (every instance channel kept)", n)
	}
	var modes []models.FixtureMode
	if err := db.Preload("ModeChannels").Where("definition_id = ?", "gone").Find(&modes).Error; err != nil {
		t.Fatal(err)
	}
	if len(modes) != 1 || modes[0].ChannelCount != 2 || len(modes[0].ModeChannels) != 2 {
		t.Fatalf("stub modes = %+v, want one mode with 2 mode channels (one per offset)", modes)
	}
	var green models.ChannelDefinition
	if err := db.First(&green, "definition_id = ? AND name = ?", "gone", "Green").Error; err != nil {
		t.Fatal(err)
	}
	found := false
	for _, mc := range modes[0].ModeChannels {
		if mc.Offset == 1 {
			found = mc.ChannelID == green.ID
		}
	}
	if !found {
		t.Errorf("offset 1 mode channel should reference the first channel at that offset (Green)")
	}
	if got := instanceDefID(t, db, "fi2"); got != "gone2" {
		t.Errorf("second orphan instance definition = %q, want stub gone2", got)
	}
	if n := countRows(t, db, "fixture_definitions", "id = ?", "gone2"); n != 1 {
		t.Errorf("second orphan stub missing")
	}
}

// An instance whose channel offsets have a gap (0, 2) gives a stub mode whose
// mode channels keep those offsets, so re-patching the fixture onto the mode
// keeps its DMX addresses. channel_count is the footprint, highest offset + 1.
func TestRepairOrphans_GappedInstanceOffsetsKeepStubModeOffsets(t *testing.T) {
	db := openRepairTestDB(t)
	seedProject(t, db, "p1")
	seedInstance(t, db, "fi1", "p1", "gone", "Chauvet", "SlimPAR", "2ch")
	chans := []models.InstanceChannel{
		{ID: "ic2", FixtureID: "fi1", Offset: 2, Name: "Blue", Type: "BLUE", MaxValue: 255},
		{ID: "ic1", FixtureID: "fi1", Offset: 0, Name: "Red", Type: "RED", MaxValue: 255},
	}
	for i := range chans {
		mustCreate(t, db, &chans[i])
	}

	rep, err := RepairOrphanedFixtureDefinitions(db)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if rep.Rehydrated != 1 {
		t.Fatalf("report = %+v, want Rehydrated=1", rep)
	}
	var modes []models.FixtureMode
	if err := db.Preload("ModeChannels", func(db *gorm.DB) *gorm.DB { return db.Order("mode_channels.offset ASC") }).
		Where("definition_id = ?", "gone").Find(&modes).Error; err != nil {
		t.Fatal(err)
	}
	if len(modes) != 1 || modes[0].ChannelCount != 3 || len(modes[0].ModeChannels) != 2 {
		t.Fatalf("stub modes = %+v, want one mode with channel_count 3 (highest offset + 1) and 2 mode channels", modes)
	}
	nameByID := map[string]string{}
	var defs []models.ChannelDefinition
	if err := db.Where("definition_id = ?", "gone").Find(&defs).Error; err != nil {
		t.Fatal(err)
	}
	for _, d := range defs {
		nameByID[d.ID] = d.Name
	}
	want := []struct {
		offset int
		name   string
	}{{0, "Red"}, {2, "Blue"}}
	for i, mc := range modes[0].ModeChannels {
		if mc.Offset != want[i].offset || nameByID[mc.ChannelID] != want[i].name {
			t.Errorf("mode channel %d = offset %d / %q, want offset %d / %q", i, mc.Offset, nameByID[mc.ChannelID], want[i].offset, want[i].name)
		}
	}
	// The instance's own channels are left as they were.
	if n := countRows(t, db, "instance_channels", "fixture_id = ? AND \"offset\" = ?", "fi1", 2); n != 1 {
		t.Errorf("instance channel at offset 2 = %d rows, want 1 (instance channels unchanged)", n)
	}
}
