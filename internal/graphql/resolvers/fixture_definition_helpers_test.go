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

// defChannelInput builds a minimal channel input for definition tests.
func defChannelInput(name string, offset int) *generated.CreateChannelDefinitionInput {
	return &generated.CreateChannelDefinitionInput{
		Name:         name,
		Type:         generated.ChannelTypeIntensity,
		Offset:       offset,
		MinValue:     0,
		MaxValue:     255,
		DefaultValue: 0,
	}
}

// defInput builds a definition input with the given channel names (offsets
// in order) and modes.
func defInput(manufacturer, model string, channels []string, modes graphql.Omittable[[]*generated.CreateModeInput]) generated.CreateFixtureDefinitionInput {
	in := generated.CreateFixtureDefinitionInput{
		Manufacturer: manufacturer,
		Model:        model,
		Type:         generated.FixtureTypeLedPar,
		Modes:        modes,
	}
	for i, name := range channels {
		in.Channels = append(in.Channels, defChannelInput(name, i))
	}
	return in
}

func modeInputs(modes ...*generated.CreateModeInput) graphql.Omittable[[]*generated.CreateModeInput] {
	return graphql.OmittableOf(modes)
}

func modeInput(name string, channels ...string) *generated.CreateModeInput {
	return &generated.CreateModeInput{Name: name, Channels: channels}
}

// seedDefinitionWithMode creates a USER definition with channels Dimmer and
// Red and one mode "M" = [Red, Dimmer]. Red comes first in the mode so that
// dropping it forces a renumber.
func seedDefinitionWithMode(t *testing.T, resolver *Resolver) (*models.FixtureDefinition, models.FixtureMode) {
	t.Helper()
	def, err := (&mutationResolver{resolver}).CreateFixtureDefinition(context.Background(),
		defInput("Acme", "Par", []string{"Dimmer", "Red"}, modeInputs(modeInput("M", "Red", "Dimmer"))))
	if err != nil {
		t.Fatalf("seed CreateFixtureDefinition: %v", err)
	}
	modes := loadModes(t, resolver.db, def.ID)
	if len(modes) != 1 {
		t.Fatalf("seed: got %d modes, want 1", len(modes))
	}
	return def, modes[0]
}

func loadModes(t *testing.T, db *gorm.DB, definitionID string) []models.FixtureMode {
	t.Helper()
	var modes []models.FixtureMode
	if err := db.Where("definition_id = ?", definitionID).Order("name ASC, id ASC").Find(&modes).Error; err != nil {
		t.Fatalf("load modes: %v", err)
	}
	return modes
}

func loadModeChannels(t *testing.T, db *gorm.DB, modeID string) []models.ModeChannel {
	t.Helper()
	var mcs []models.ModeChannel
	if err := db.Where("mode_id = ?", modeID).Order(`"offset" ASC`).Find(&mcs).Error; err != nil {
		t.Fatalf("load mode channels: %v", err)
	}
	return mcs
}

func channelIDsByName(t *testing.T, db *gorm.DB, definitionID string) map[string]string {
	t.Helper()
	var chans []models.ChannelDefinition
	if err := db.Where("definition_id = ?", definitionID).Find(&chans).Error; err != nil {
		t.Fatalf("load channels: %v", err)
	}
	out := make(map[string]string, len(chans))
	for _, c := range chans {
		out[c.Name] = c.ID
	}
	return out
}

// countDanglingModeChannels counts mode_channels whose channel row is gone.
func countDanglingModeChannels(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	if err := db.Raw(`SELECT COUNT(*) FROM mode_channels
		WHERE NOT EXISTS (SELECT 1 FROM channel_definitions cd WHERE cd.id = mode_channels.channel_id)`).
		Scan(&n).Error; err != nil {
		t.Fatalf("count dangling mode channels: %v", err)
	}
	return n
}

func countRawRows(t *testing.T, db *gorm.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.Raw(query, args...).Scan(&n).Error; err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func TestUpdateFixtureDefinition_RemapsModeChannelsByName(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	db := resolver.db
	// Legacy Prisma databases carry this unique index; the remap must not
	// violate it.
	if err := db.Exec(`CREATE UNIQUE INDEX mode_channels_mode_id_offset_key ON mode_channels("mode_id", "offset")`).Error; err != nil {
		t.Fatalf("create legacy index: %v", err)
	}
	def, mode := seedDefinitionWithMode(t, resolver)

	// Red is renamed to Green; modes omitted keeps and remaps the modes.
	_, err := (&mutationResolver{resolver}).UpdateFixtureDefinition(context.Background(), def.ID,
		defInput("Acme", "Par", []string{"Dimmer", "Green"}, graphql.Omittable[[]*generated.CreateModeInput]{}))
	if err != nil {
		t.Fatalf("UpdateFixtureDefinition: %v", err)
	}

	modes := loadModes(t, db, def.ID)
	if len(modes) != 1 || modes[0].ID != mode.ID || modes[0].Name != "M" {
		t.Fatalf("modes = %+v, want mode M with ID %s", modes, mode.ID)
	}
	if modes[0].ChannelCount != 1 {
		t.Errorf("channel_count = %d, want 1", modes[0].ChannelCount)
	}
	mcs := loadModeChannels(t, db, mode.ID)
	newIDs := channelIDsByName(t, db, def.ID)
	if len(mcs) != 1 {
		t.Fatalf("mode channels = %+v, want 1", mcs)
	}
	if mcs[0].Offset != 0 {
		t.Errorf("offset = %d, want 0 (renumbered)", mcs[0].Offset)
	}
	if mcs[0].ChannelID != newIDs["Dimmer"] {
		t.Errorf("channel_id = %s, want new Dimmer ID %s", mcs[0].ChannelID, newIDs["Dimmer"])
	}
	if n := countDanglingModeChannels(t, db); n != 0 {
		t.Errorf("dangling mode channels = %d, want 0", n)
	}
}

// The omitted-modes remap deletes and re-inserts the kept modes, so every
// mode column it does not recompute (short_name) must survive.
func TestUpdateFixtureDefinition_RemapKeepsModeShortName(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	db := resolver.db
	def, mode := seedDefinitionWithMode(t, resolver)
	if err := db.Model(&models.FixtureMode{}).Where("id = ?", mode.ID).Update("short_name", "m-short").Error; err != nil {
		t.Fatalf("set short_name: %v", err)
	}

	_, err := (&mutationResolver{resolver}).UpdateFixtureDefinition(context.Background(), def.ID,
		defInput("Acme", "Par", []string{"Dimmer", "Green"}, graphql.Omittable[[]*generated.CreateModeInput]{}))
	if err != nil {
		t.Fatalf("UpdateFixtureDefinition: %v", err)
	}

	modes := loadModes(t, db, def.ID)
	if len(modes) != 1 || modes[0].ID != mode.ID {
		t.Fatalf("modes = %+v, want mode M with ID %s", modes, mode.ID)
	}
	if modes[0].ShortName == nil || *modes[0].ShortName != "m-short" {
		t.Errorf("short_name = %v, want m-short", modes[0].ShortName)
	}
}

func TestUpdateFixtureDefinition_DuplicateModeNamesDoNotCollide(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	def, mode := seedDefinitionWithMode(t, resolver)

	_, err := (&mutationResolver{resolver}).UpdateFixtureDefinition(context.Background(), def.ID,
		defInput("Acme", "Par", []string{"Dimmer", "Red"},
			modeInputs(modeInput("M", "Dimmer"), modeInput("M", "Red"))))
	if err != nil {
		t.Fatalf("UpdateFixtureDefinition: %v", err)
	}

	modes := loadModes(t, resolver.db, def.ID)
	if len(modes) != 2 {
		t.Fatalf("modes = %+v, want 2", modes)
	}
	if modes[0].ID == modes[1].ID {
		t.Errorf("duplicate mode IDs: %s", modes[0].ID)
	}
	if modes[0].ID != mode.ID && modes[1].ID != mode.ID {
		t.Errorf("neither mode reused old ID %s: %+v", mode.ID, modes)
	}
}

func TestCreateFixtureDefinition_UnknownModeChannelWritesNothing(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()

	_, err := (&mutationResolver{resolver}).CreateFixtureDefinition(context.Background(),
		defInput("Acme", "Broken", []string{"Dimmer"}, modeInputs(modeInput("M", "Dimmer", "Nope"))))
	if err == nil || !strings.Contains(err.Error(), `references unknown channel "Nope"`) {
		t.Fatalf("err = %v, want references unknown channel \"Nope\"", err)
	}
	if n := countRawRows(t, resolver.db, `SELECT COUNT(*) FROM fixture_definitions WHERE manufacturer = ? AND model = ?`, "Acme", "Broken"); n != 0 {
		t.Errorf("fixture_definitions rows = %d, want 0", n)
	}
	if n := countRawRows(t, resolver.db, `SELECT COUNT(*) FROM channel_definitions`); n != 0 {
		t.Errorf("channel_definitions rows = %d, want 0", n)
	}
}

func TestUpdateFixtureDefinition_ReplacesModesWhenProvided(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	db := resolver.db
	def, mode := seedDefinitionWithMode(t, resolver)

	_, err := (&mutationResolver{resolver}).UpdateFixtureDefinition(context.Background(), def.ID,
		defInput("Acme", "Par", []string{"Dimmer", "Green"},
			modeInputs(modeInput("M", "Green", "Dimmer"), modeInput("N", "Dimmer"))))
	if err != nil {
		t.Fatalf("UpdateFixtureDefinition: %v", err)
	}

	modes := loadModes(t, db, def.ID)
	if len(modes) != 2 || modes[0].Name != "M" || modes[1].Name != "N" {
		t.Fatalf("modes = %+v, want M and N", modes)
	}
	if modes[0].ID != mode.ID {
		t.Errorf("mode M ID = %s, want reused %s", modes[0].ID, mode.ID)
	}
	if modes[1].ID == mode.ID {
		t.Errorf("mode N reused M's ID")
	}
	ids := channelIDsByName(t, db, def.ID)
	check := func(m models.FixtureMode, want []string) {
		t.Helper()
		if m.ChannelCount != len(want) {
			t.Errorf("mode %s channel_count = %d, want %d", m.Name, m.ChannelCount, len(want))
		}
		mcs := loadModeChannels(t, db, m.ID)
		if len(mcs) != len(want) {
			t.Fatalf("mode %s mode channels = %+v, want %v", m.Name, mcs, want)
		}
		for i, name := range want {
			if mcs[i].Offset != i || mcs[i].ChannelID != ids[name] {
				t.Errorf("mode %s[%d] = (offset %d, channel %s), want (%d, %s=%s)", m.Name, i, mcs[i].Offset, mcs[i].ChannelID, i, name, ids[name])
			}
		}
	}
	check(modes[0], []string{"Green", "Dimmer"})
	check(modes[1], []string{"Dimmer"})
	if n := countDanglingModeChannels(t, db); n != 0 {
		t.Errorf("dangling mode channels = %d, want 0", n)
	}
}

func TestUpdateFixtureDefinition_ModesOmittedNullEmpty(t *testing.T) {
	cases := []struct {
		name      string
		modes     graphql.Omittable[[]*generated.CreateModeInput]
		wantModes int
	}{
		{"omitted", graphql.Omittable[[]*generated.CreateModeInput]{}, 1},
		{"null", graphql.OmittableOf[[]*generated.CreateModeInput](nil), 1},
		{"empty", graphql.OmittableOf([]*generated.CreateModeInput{}), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, resolver, cleanup := testSetup(t)
			defer cleanup()
			db := resolver.db
			def, mode := seedDefinitionWithMode(t, resolver)

			_, err := (&mutationResolver{resolver}).UpdateFixtureDefinition(context.Background(), def.ID,
				defInput("Acme", "Par", []string{"Dimmer", "Red"}, tc.modes))
			if err != nil {
				t.Fatalf("UpdateFixtureDefinition: %v", err)
			}
			modes := loadModes(t, db, def.ID)
			if len(modes) != tc.wantModes {
				t.Fatalf("modes = %+v, want %d", modes, tc.wantModes)
			}
			mcs := loadModeChannels(t, db, mode.ID)
			if tc.wantModes == 0 {
				if len(mcs) != 0 {
					t.Errorf("mode channels of removed mode = %d, want 0", len(mcs))
				}
			} else {
				if modes[0].ID != mode.ID || len(mcs) != 2 {
					t.Errorf("kept mode = %+v with %d mode channels, want ID %s with 2", modes[0], len(mcs), mode.ID)
				}
			}
			if n := countDanglingModeChannels(t, db); n != 0 {
				t.Errorf("dangling mode channels = %d, want 0", n)
			}
		})
	}
}

func TestUpdateFixtureDefinition_UnknownModeChannelLeavesDefinitionUnchanged(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	db := resolver.db
	def, mode := seedDefinitionWithMode(t, resolver)
	before := channelIDsByName(t, db, def.ID)

	_, err := (&mutationResolver{resolver}).UpdateFixtureDefinition(context.Background(), def.ID,
		defInput("Other", "Renamed", []string{"Dimmer", "Red"}, modeInputs(modeInput("M", "Nope"))))
	if err == nil || !strings.Contains(err.Error(), `references unknown channel "Nope"`) {
		t.Fatalf("err = %v, want references unknown channel \"Nope\"", err)
	}
	assertDefinitionUnchanged(t, db, def, mode, before)
}

func TestUpdateFixtureDefinition_WriteFailureRollsBack(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	db := resolver.db
	def, mode := seedDefinitionWithMode(t, resolver)
	before := channelIDsByName(t, db, def.ID)

	const cbName = "test:fail_mode_channels"
	if err := db.Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement.Table == "mode_channels" {
			_ = tx.AddError(errors.New("injected"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Create().Remove(cbName) })

	_, err := (&mutationResolver{resolver}).UpdateFixtureDefinition(context.Background(), def.ID,
		defInput("X", "Par", []string{"Dimmer", "Red"}, graphql.Omittable[[]*generated.CreateModeInput]{}))
	if err == nil || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("err = %v, want injected", err)
	}
	assertDefinitionUnchanged(t, db, def, mode, before)
}

// assertDefinitionUnchanged checks that def still has its original
// manufacturer/model, channel IDs, mode and mode channels.
func assertDefinitionUnchanged(t *testing.T, db *gorm.DB, def *models.FixtureDefinition, mode models.FixtureMode, beforeChannels map[string]string) {
	t.Helper()
	var got models.FixtureDefinition
	if err := db.First(&got, "id = ?", def.ID).Error; err != nil {
		t.Fatalf("load definition: %v", err)
	}
	if got.Manufacturer != def.Manufacturer || got.Model != def.Model {
		t.Errorf("manufacturer/model = %s/%s, want %s/%s", got.Manufacturer, got.Model, def.Manufacturer, def.Model)
	}
	after := channelIDsByName(t, db, def.ID)
	if len(after) != len(beforeChannels) {
		t.Errorf("channels = %v, want %v", after, beforeChannels)
	}
	for name, id := range beforeChannels {
		if after[name] != id {
			t.Errorf("channel %s ID = %s, want %s", name, after[name], id)
		}
	}
	modes := loadModes(t, db, def.ID)
	if len(modes) != 1 || modes[0].ID != mode.ID {
		t.Fatalf("modes = %+v, want original mode %s", modes, mode.ID)
	}
	mcs := loadModeChannels(t, db, mode.ID)
	if len(mcs) != 2 || mcs[0].ChannelID != beforeChannels["Red"] || mcs[1].ChannelID != beforeChannels["Dimmer"] {
		t.Errorf("mode channels = %+v, want [Red, Dimmer] with original IDs", mcs)
	}
}

func TestDeleteFixtureDefinition_RemovesModesAndModeChannels(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	db := resolver.db
	def, mode := seedDefinitionWithMode(t, resolver)

	ok, err := (&mutationResolver{resolver}).DeleteFixtureDefinition(context.Background(), def.ID)
	if err != nil || !ok {
		t.Fatalf("DeleteFixtureDefinition = %v, %v", ok, err)
	}
	if n := countRawRows(t, db, `SELECT COUNT(*) FROM fixture_definitions WHERE id = ?`, def.ID); n != 0 {
		t.Errorf("definition rows = %d, want 0", n)
	}
	if n := countRawRows(t, db, `SELECT COUNT(*) FROM channel_definitions WHERE definition_id = ?`, def.ID); n != 0 {
		t.Errorf("channel_definitions = %d, want 0", n)
	}
	if n := countRawRows(t, db, `SELECT COUNT(*) FROM fixture_modes WHERE definition_id = ?`, def.ID); n != 0 {
		t.Errorf("fixture_modes = %d, want 0", n)
	}
	if n := countRawRows(t, db, `SELECT COUNT(*) FROM mode_channels WHERE mode_id = ?`, mode.ID); n != 0 {
		t.Errorf("mode_channels = %d, want 0", n)
	}
}

func TestDeleteFixtureDefinition_RefusesWhenInUse(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	db := resolver.db
	def, mode := seedDefinitionWithMode(t, resolver)
	before := channelIDsByName(t, db, def.ID)

	createParentProject(t, db, "p1") // parent row (foreign keys are enforced)
	instID := cuid.New()
	if err := db.Create(&models.FixtureInstance{
		ID: instID, RefID: instID, Name: "F1", DefinitionID: def.ID, ProjectID: "p1", Universe: 1, StartChannel: 1,
	}).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}

	ok, err := (&mutationResolver{resolver}).DeleteFixtureDefinition(context.Background(), def.ID)
	if ok || err == nil || err.Error() != "cannot delete fixture definition: 1 fixture instances are using it" {
		t.Fatalf("DeleteFixtureDefinition = %v, %v; want in-use refusal", ok, err)
	}
	assertDefinitionUnchanged(t, db, def, mode, before)
}

// TestBuildModes_NilReuseMapAssignsFreshIDs pins that buildModes works with a
// nil reuse map (the Create path) and gives every mode and mode channel a
// distinct ID.
func TestBuildModes_NilReuseMapAssignsFreshIDs(t *testing.T) {
	modes, mcs, err := buildModes("def", []*generated.CreateModeInput{
		modeInput("A", "X"), modeInput("A", "X", "Y"),
	}, map[string]string{"X": "cx", "Y": "cy"}, nil)
	if err != nil {
		t.Fatalf("buildModes: %v", err)
	}
	if len(modes) != 2 || modes[0].ID == "" || modes[0].ID == modes[1].ID {
		t.Fatalf("modes = %+v", modes)
	}
	ids := map[string]bool{}
	for _, mc := range mcs {
		ids[mc.ID] = true
	}
	if len(mcs) != 3 || len(ids) != 3 {
		t.Fatalf("mode channels = %+v", mcs)
	}
	counts := []int{modes[0].ChannelCount, modes[1].ChannelCount}
	sort.Ints(counts)
	if counts[0] != 1 || counts[1] != 2 {
		t.Errorf("channel counts = %v", counts)
	}
}

// 18 modes of 512 channels give 9216 mode channels; one INSERT of them
// would bind 36864 variables, over SQLite's 32766 limit. Create, replace and
// remap must all write them in batches.
func TestFixtureDefinition_ManyModeChannelsAreBatched(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	db := resolver.db
	m := &mutationResolver{resolver}

	const nChannels, nModes = 512, 18
	names := make([]string, nChannels)
	for i := range names {
		names[i] = fmt.Sprintf("Ch%03d", i)
	}
	modes := make([]*generated.CreateModeInput, nModes)
	for i := range modes {
		modes[i] = modeInput(fmt.Sprintf("Mode%02d", i), names...)
	}
	const want = int64(nChannels * nModes)
	countAll := func(defID string) int64 {
		return countRawRows(t, db, `SELECT COUNT(*) FROM mode_channels mc JOIN fixture_modes fm ON fm.id = mc.mode_id WHERE fm.definition_id = ?`, defID)
	}

	def, err := m.CreateFixtureDefinition(context.Background(), defInput("Acme", "Huge", names, modeInputs(modes...)))
	if err != nil {
		t.Fatalf("CreateFixtureDefinition: %v", err)
	}
	if n := countAll(def.ID); n != want {
		t.Fatalf("after create: mode channels = %d, want %d", n, want)
	}

	if _, err := m.UpdateFixtureDefinition(context.Background(), def.ID, defInput("Acme", "Huge", names, modeInputs(modes...))); err != nil {
		t.Fatalf("UpdateFixtureDefinition (replace modes): %v", err)
	}
	if n := countAll(def.ID); n != want {
		t.Fatalf("after replace: mode channels = %d, want %d", n, want)
	}

	if _, err := m.UpdateFixtureDefinition(context.Background(), def.ID,
		defInput("Acme", "Huge", names, graphql.Omittable[[]*generated.CreateModeInput]{})); err != nil {
		t.Fatalf("UpdateFixtureDefinition (modes omitted): %v", err)
	}
	if n := countAll(def.ID); n != want {
		t.Fatalf("after remap: mode channels = %d, want %d", n, want)
	}
}

// TestRemapExistingModes_ManyModes pins that the remap reads mode channels
// with a definition-scoped subquery rather than binding one variable per mode,
// so a definition with more modes than SQLite's variable limit (32766) still
// remaps when updateFixtureDefinition is called with modes omitted.
func TestRemapExistingModes_ManyModes(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	db := resolver.db
	def, mode := seedDefinitionWithMode(t, resolver)

	const n = 33000
	extra := make([]models.FixtureMode, n)
	for i := range extra {
		extra[i] = models.FixtureMode{ID: cuid.New(), Name: fmt.Sprintf("X%05d", i), DefinitionID: def.ID}
	}
	if err := db.CreateInBatches(&extra, 500).Error; err != nil {
		t.Fatalf("create modes: %v", err)
	}

	modes, modeChannels, err := remapExistingModes(db, def.ID, channelIDsByName(t, db, def.ID))
	if err != nil {
		t.Fatalf("remapExistingModes: %v", err)
	}
	if len(modes) != n+1 {
		t.Errorf("modes = %d, want %d", len(modes), n+1)
	}
	got := 0
	for _, mc := range modeChannels {
		if mc.ModeID == mode.ID {
			got++
		}
	}
	if got != 2 {
		t.Errorf("mode channels of M = %d, want 2", got)
	}
}
