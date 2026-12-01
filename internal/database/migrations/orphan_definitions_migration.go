package migrations

import (
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

// orphanRepairTables are the tables RepairOrphanedFixtureDefinitions reads
// or writes. If any is missing the repair is a no-op.
var orphanRepairTables = []string{
	"fixture_definitions",
	"channel_definitions",
	"fixture_modes",
	"mode_channels",
	"fixture_instances",
	"instance_channels",
	"projects",
}

// fixtureSourcePrecedenceSettingKey mirrors
// repositories.FixtureSourcePrecedenceSettingKey. This package cannot import
// repositories (its tests import migrations), so the key is repeated here.
const fixtureSourcePrecedenceSettingKey = "fixture_source_precedence"

// OrphanRepairReport counts what RepairOrphanedFixtureDefinitions changed.
type OrphanRepairReport struct {
	Relinked            int      // fixture_instances rows re-pointed
	Rehydrated          int      // stub definitions created
	DeletedModeChannels int      // mode_channels whose mode or channel was missing
	DeletedModes        int      // fixture_modes whose definition was missing
	DeletedChannels     int      // channel_definitions whose definition was missing
	Unresolved          []string // orphan IDs that got a stub
}

// IsZero reports whether the repair changed nothing.
func (r OrphanRepairReport) IsZero() bool {
	return r.Relinked == 0 && r.Rehydrated == 0 && r.DeletedModeChannels == 0 &&
		r.DeletedModes == 0 && r.DeletedChannels == 0 && len(r.Unresolved) == 0
}

// orphanRepresentative is the earliest live-project instance that points at
// an orphan definition ID. Its denormalized columns describe the definition.
type orphanRepresentative struct {
	ID           string
	Manufacturer *string
	Model        *string
	Type         *string
	ModeName     *string
}

// relinkCandidate is a definition with the representative's manufacturer and
// model, in created_at ASC, id ASC order.
type relinkCandidate struct {
	ID      string
	Source  string
	HasMode bool
}

// RepairOrphanedFixtureDefinitions fixes fixture instances whose definition
// row no longer exists (left behind by older OFL replace/update code that
// deleted the definition and re-created it under a new ID). It runs on every
// start and is idempotent.
//
// Only instances whose project row exists are considered. For each missing
// definition ID it, in order:
//   - relinks the instances to the definition whose ref_id is the orphan ID
//     (the replacement's lineage);
//   - otherwise relinks them to a definition with the same manufacturer and
//     model, preferring OFL, then one that has the instance's mode, then the
//     fixture_source_precedence order, then the oldest;
//   - otherwise creates a SYNTHESIZED stub definition under the orphan ID,
//     re-using any channels and modes that still carry that ID or building
//     them from the instance's channels.
//
// It then deletes modes and channels whose definition is missing and
// mode_channels whose mode or channel is missing, renumbering the surviving
// mode_channels of affected modes to 0..n-1 and recomputing channel_count.
// Everything runs in one transaction.
func RepairOrphanedFixtureDefinitions(db *gorm.DB) (OrphanRepairReport, error) {
	m := db.Migrator()
	for _, table := range orphanRepairTables {
		if !m.HasTable(table) {
			return OrphanRepairReport{}, nil
		}
	}
	hasSettings := m.HasTable(models.Setting{}.TableName())

	var rep OrphanRepairReport
	err := db.Transaction(func(tx *gorm.DB) error {
		var orphanIDs []string
		if err := tx.Raw(`SELECT DISTINCT fi.definition_id FROM fixture_instances fi
			WHERE fi.definition_id <> ''
			  AND NOT EXISTS (SELECT 1 FROM fixture_definitions d WHERE d.id = fi.definition_id)
			  AND EXISTS (SELECT 1 FROM projects p WHERE p.id = fi.project_id)
			ORDER BY fi.definition_id`).Scan(&orphanIDs).Error; err != nil {
			return fmt.Errorf("detect orphans: %w", err)
		}
		var precedence []string
		if len(orphanIDs) > 0 {
			var err error
			if precedence, err = readSourcePrecedence(tx, hasSettings); err != nil {
				return err
			}
		}
		for _, orphanID := range orphanIDs {
			if err := repairOrphan(tx, orphanID, precedence, &rep); err != nil {
				return fmt.Errorf("orphan %s: %w", orphanID, err)
			}
		}
		return collectOrphanChildren(tx, &rep)
	})
	if err != nil {
		return OrphanRepairReport{}, fmt.Errorf("repair orphaned fixture definitions: %w", err)
	}
	return rep, nil
}

// repairOrphan relinks or rehydrates one missing definition ID.
func repairOrphan(tx *gorm.DB, orphanID string, precedence []string, rep *OrphanRepairReport) error {
	var reps []orphanRepresentative
	if err := tx.Raw(`SELECT fi.id, fi.manufacturer, fi.model, fi.type, fi.mode_name
		FROM fixture_instances fi
		WHERE fi.definition_id = ?
		  AND EXISTS (SELECT 1 FROM projects p WHERE p.id = fi.project_id)
		ORDER BY fi.created_at ASC, fi.id ASC LIMIT 1`, orphanID).Scan(&reps).Error; err != nil {
		return fmt.Errorf("load representative: %w", err)
	}
	if len(reps) == 0 {
		// Detection only returns IDs referenced by a live-project instance,
		// in the same transaction, so this cannot happen unless the two
		// queries disagree on what "live" means.
		return fmt.Errorf("no live-project instance references it")
	}
	r := reps[0]

	target, err := findRelinkTarget(tx, orphanID, r, precedence, rep.Unresolved)
	if err != nil {
		return err
	}
	if target != "" {
		res := tx.Exec(`UPDATE fixture_instances SET definition_id = ?
			WHERE definition_id = ?
			  AND EXISTS (SELECT 1 FROM projects p WHERE p.id = fixture_instances.project_id)`,
			target, orphanID)
		if res.Error != nil {
			return fmt.Errorf("relink: %w", res.Error)
		}
		rep.Relinked += int(res.RowsAffected)
		log.Printf("Orphan fixture definition repair: relinked %d fixture instance(s) from missing definition %s to %s",
			res.RowsAffected, orphanID, target)
		return nil
	}

	if err := rehydrateStub(tx, orphanID, r, rep); err != nil {
		return err
	}
	rep.Rehydrated++
	rep.Unresolved = append(rep.Unresolved, orphanID)
	log.Printf("Orphan fixture definition repair: created SYNTHESIZED stub definition %s", orphanID)
	return nil
}

// findRelinkTarget returns the definition the orphan's instances should
// point at, or "" when there is none. Stubs rehydrated earlier in this run
// (newStubs) are never candidates: they only describe their own orphan, and
// relinking another orphan to one would discard that orphan's surviving
// channels and modes in the garbage-collection step. Only this run's stubs
// are excluded: a SYNTHESIZED stub from an earlier start carries no marker
// that sets it apart from other SYNTHESIZED rows (such as Eos imports), so
// it is an ordinary same-model candidate, and relinking to it discards the
// orphan's surviving children exactly as relinking to any other match does.
// New orphans can only come from restored or imported pre-fix data.
func findRelinkTarget(tx *gorm.DB, orphanID string, r orphanRepresentative, precedence, newStubs []string) (string, error) {
	// B0: lineage. A definition re-created by the old OFL code kept the
	// original ID as its ref_id.
	var lineage []string
	if err := tx.Raw(`SELECT id FROM fixture_definitions WHERE ref_id = ? ORDER BY id LIMIT 1`, orphanID).
		Scan(&lineage).Error; err != nil {
		return "", fmt.Errorf("lineage lookup: %w", err)
	}
	if len(lineage) > 0 {
		return lineage[0], nil
	}

	// B: manufacturer + model.
	mfr, model := deref(r.Manufacturer), deref(r.Model)
	if strings.TrimSpace(mfr) == "" || strings.TrimSpace(model) == "" {
		return "", nil
	}
	modeName := deref(r.ModeName)
	var cands []relinkCandidate
	if err := tx.Raw(`SELECT d.id, d.source,
			(? <> '' AND EXISTS (SELECT 1 FROM fixture_modes m WHERE m.definition_id = d.id AND m.name = ?)) AS has_mode
		FROM fixture_definitions d
		WHERE d.manufacturer = ? AND d.model = ?
		ORDER BY d.created_at ASC, d.id ASC`, modeName, modeName, mfr, model).Scan(&cands).Error; err != nil {
		return "", fmt.Errorf("candidate lookup: %w", err)
	}
	cands = slices.DeleteFunc(cands, func(c relinkCandidate) bool { return slices.Contains(newStubs, c.ID) })
	if len(cands) == 0 {
		return "", nil
	}
	rank := func(source string) int {
		if i := slices.Index(precedence, source); i >= 0 {
			return i
		}
		return len(precedence) // unknown sources sort last
	}
	// Stable: ties keep the created_at ASC, id ASC order from the query.
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if aOFL, bOFL := a.Source == models.FixtureSourceOFL, b.Source == models.FixtureSourceOFL; aOFL != bOFL {
			return aOFL
		}
		if a.HasMode != b.HasMode {
			return a.HasMode
		}
		return rank(a.Source) < rank(b.Source)
	})
	return cands[0].ID, nil
}

// rehydrateStub creates a SYNTHESIZED definition under orphanID. Channels and
// modes still carrying the ID re-attach on their own; when no channel
// survives they are rebuilt from the representative's instance channels and
// mapped into the instance's mode (re-using a surviving mode of that name).
func rehydrateStub(tx *gorm.DB, orphanID string, r orphanRepresentative, rep *OrphanRepairReport) error {
	mfr := deref(r.Manufacturer)
	if strings.TrimSpace(mfr) == "" {
		mfr = "Unknown"
	}
	// The orphan ID keeps the fallback model unique, so stubs never collide
	// on the legacy UNIQUE (manufacturer, model) index.
	model := deref(r.Model)
	if strings.TrimSpace(model) == "" {
		model = "Orphaned fixture " + orphanID
	} else {
		// With no manufacturer the relink step is skipped, so an earlier
		// stub may already hold ("Unknown", model). Keep the pair unique.
		var taken int64
		if err := tx.Model(&models.FixtureDefinition{}).Where("manufacturer = ? AND model = ?", mfr, model).
			Count(&taken).Error; err != nil {
			return fmt.Errorf("check stub name: %w", err)
		}
		if taken > 0 {
			model = model + " (orphaned fixture " + orphanID + ")"
		}
	}
	fixtureType := deref(r.Type)
	if strings.TrimSpace(fixtureType) == "" {
		fixtureType = "OTHER"
	}
	def := models.FixtureDefinition{
		ID:           orphanID,
		RefID:        orphanID, // step B0 found no row holding it
		Manufacturer: mfr,
		Model:        model,
		Type:         fixtureType,
		Source:       models.FixtureSourceSynthesized,
		IsBuiltIn:    false,
	}
	if err := tx.Create(&def).Error; err != nil {
		return fmt.Errorf("create stub definition: %w", err)
	}

	var surviving int64
	if err := tx.Model(&models.ChannelDefinition{}).Where("definition_id = ?", orphanID).
		Count(&surviving).Error; err != nil {
		return fmt.Errorf("count surviving channels: %w", err)
	}
	if surviving > 0 {
		return nil
	}

	var instChannels []models.InstanceChannel
	if err := tx.Where("fixture_id = ?", r.ID).Order(`"offset" ASC, id ASC`).
		Find(&instChannels).Error; err != nil {
		return fmt.Errorf("load instance channels: %w", err)
	}
	channels := make([]models.ChannelDefinition, 0, len(instChannels))
	for _, ic := range instChannels {
		ch := models.ChannelDefinition{
			ID:           cuid.New(),
			Name:         ic.Name,
			Type:         ic.Type,
			Offset:       ic.Offset,
			MinValue:     ic.MinValue,
			MaxValue:     ic.MaxValue,
			DefaultValue: ic.DefaultValue,
			FadeBehavior: ic.FadeBehavior,
			IsDiscrete:   ic.IsDiscrete,
			DefinitionID: orphanID,
		}
		channels = append(channels, ch)
	}
	if len(channels) > 0 {
		if err := tx.CreateInBatches(&channels, 100).Error; err != nil {
			return fmt.Errorf("create stub channels: %w", err)
		}
	}

	modeName := deref(r.ModeName)
	if modeName == "" {
		return nil
	}
	// instance_channels has no unique offset index, so legacy data can hold
	// two channels at one offset. The legacy UNIQUE (mode_id, offset) index
	// would then fail the whole repair transaction on every start. Keep the
	// first channel per offset in the mode (channels are ordered by offset,
	// then id); every channel still becomes a definition channel.
	modeChs := make([]models.ChannelDefinition, 0, len(channels))
	seenOffset := make(map[int]bool, len(channels))
	for _, ch := range channels {
		if seenOffset[ch.Offset] {
			continue
		}
		seenOffset[ch.Offset] = true
		modeChs = append(modeChs, ch)
	}
	// Mode channels keep the instance's own offsets, gaps included, so a
	// fixture re-patched onto this mode later (its instance channels are
	// rebuilt from the mode channel offsets) keeps the same DMX addresses.
	// channel_count is the footprint, highest offset + 1, not the number of
	// mode channels.
	channelCount := 0
	for _, ch := range modeChs {
		if ch.Offset+1 > channelCount {
			channelCount = ch.Offset + 1
		}
	}
	// A mode of that name may survive with no surviving channels (the old
	// DeleteFixtureDefinition left modes and mode_channels behind). Creating
	// another would clash with the legacy UNIQUE (definition_id, name) index,
	// and leaving it alone would let collectOrphanChildren empty it. Reuse it:
	// drop its dangling mode_channels and refill it with the rebuilt channels.
	var existing []models.FixtureMode
	if err := tx.Where("definition_id = ? AND name = ?", orphanID, modeName).Order("id ASC").Limit(1).
		Find(&existing).Error; err != nil {
		return fmt.Errorf("check surviving mode: %w", err)
	}
	var mode models.FixtureMode
	if len(existing) > 0 {
		mode = existing[0]
		res := tx.Where("mode_id = ?", mode.ID).Delete(&models.ModeChannel{})
		if res.Error != nil {
			return fmt.Errorf("clear surviving mode channels: %w", res.Error)
		}
		rep.DeletedModeChannels += int(res.RowsAffected)
		if err := tx.Model(&models.FixtureMode{}).Where("id = ?", mode.ID).
			Update("channel_count", channelCount).Error; err != nil {
			return fmt.Errorf("update surviving mode channel_count: %w", err)
		}
	} else {
		mode = models.FixtureMode{
			ID:           cuid.New(),
			Name:         modeName,
			ChannelCount: channelCount,
			DefinitionID: orphanID,
		}
		if err := tx.Create(&mode).Error; err != nil {
			return fmt.Errorf("create stub mode: %w", err)
		}
	}
	modeChannels := make([]models.ModeChannel, 0, len(modeChs))
	for _, ch := range modeChs {
		modeChannels = append(modeChannels, models.ModeChannel{ID: cuid.New(), ModeID: mode.ID, ChannelID: ch.ID, Offset: ch.Offset})
	}
	if len(modeChannels) > 0 {
		if err := tx.CreateInBatches(&modeChannels, 100).Error; err != nil {
			return fmt.Errorf("create stub mode channels: %w", err)
		}
	}
	return nil
}

// collectOrphanChildren deletes definition children whose parent is missing.
// Modes and channels go first, so a live mode whose mode_channel points at a
// channel deleted here (a cross-definition reference) is still found and
// renumbered.
func collectOrphanChildren(tx *gorm.DB, rep *OrphanRepairReport) error {
	res := tx.Exec(`DELETE FROM fixture_modes
		WHERE NOT EXISTS (SELECT 1 FROM fixture_definitions d WHERE d.id = fixture_modes.definition_id)`)
	if res.Error != nil {
		return fmt.Errorf("delete orphan modes: %w", res.Error)
	}
	rep.DeletedModes += int(res.RowsAffected)

	res = tx.Exec(`DELETE FROM channel_definitions
		WHERE NOT EXISTS (SELECT 1 FROM fixture_definitions d WHERE d.id = channel_definitions.definition_id)`)
	if res.Error != nil {
		return fmt.Errorf("delete orphan channels: %w", res.Error)
	}
	rep.DeletedChannels += int(res.RowsAffected)

	// Surviving modes (their definition exists) that are about to lose a
	// mode_channel because its channel is missing.
	var affected []string
	if err := tx.Raw(`SELECT DISTINCT mc.mode_id FROM mode_channels mc
		WHERE EXISTS (SELECT 1 FROM fixture_modes m WHERE m.id = mc.mode_id)
		  AND NOT EXISTS (SELECT 1 FROM channel_definitions c WHERE c.id = mc.channel_id)
		ORDER BY mc.mode_id`).Scan(&affected).Error; err != nil {
		return fmt.Errorf("find affected modes: %w", err)
	}

	res = tx.Exec(`DELETE FROM mode_channels
		WHERE NOT EXISTS (SELECT 1 FROM fixture_modes m WHERE m.id = mode_channels.mode_id)
		   OR NOT EXISTS (SELECT 1 FROM channel_definitions c WHERE c.id = mode_channels.channel_id)`)
	if res.Error != nil {
		return fmt.Errorf("delete orphan mode channels: %w", res.Error)
	}
	rep.DeletedModeChannels += int(res.RowsAffected)

	for _, modeID := range affected {
		if err := RenumberModeChannels(tx, modeID); err != nil {
			return fmt.Errorf("renumber mode %s: %w", modeID, err)
		}
	}
	return nil
}

// RenumberModeChannels closes the offset gaps in a mode to 0..n-1, keeping
// their order, and sets channel_count = n. Rows are updated in ascending
// offset order; each new offset is no greater than the old one and every
// lower offset is already taken by an earlier row, so the legacy UNIQUE
// (mode_id, offset) index never sees a collision. It is exported for
// repositories.DeleteDefinitionChildren (this package cannot import
// repositories, but repositories may import it).
func RenumberModeChannels(tx *gorm.DB, modeID string) error {
	var rows []struct {
		ID     string
		Offset int
	}
	if err := tx.Raw(`SELECT id, "offset" FROM mode_channels WHERE mode_id = ? ORDER BY "offset" ASC, id ASC`, modeID).
		Scan(&rows).Error; err != nil {
		return err
	}
	for i, row := range rows {
		if row.Offset == i {
			continue
		}
		if err := tx.Exec(`UPDATE mode_channels SET "offset" = ? WHERE id = ?`, i, row.ID).Error; err != nil {
			return err
		}
	}
	return tx.Exec(`UPDATE fixture_modes SET channel_count = ? WHERE id = ?`, len(rows), modeID).Error
}

// readSourcePrecedence returns the stored fixture source precedence,
// validated and completed like repositories.FixtureSourcePrecedence: a
// stored list with an unknown or duplicate name is invalid and yields the
// default order; a valid list gets any missing default source appended in
// default order. A missing table or row also yields the default order. An
// invalid stored value (bad JSON, or an invalid list) is logged as a warning,
// as FixtureSourcePrecedence logs it, and yields the default order. A
// database error reading the setting is returned, as FixtureSourcePrecedence
// does, so the repair rolls back instead of ranking candidates by an order
// the admin did not choose.
func readSourcePrecedence(tx *gorm.DB, hasSettings bool) ([]string, error) {
	if !hasSettings {
		return slices.Clone(models.DefaultFixtureSourcePrecedence), nil
	}
	var values []string
	if err := tx.Raw(`SELECT value FROM settings WHERE key = ? LIMIT 1`, fixtureSourcePrecedenceSettingKey).
		Scan(&values).Error; err != nil {
		return nil, fmt.Errorf("read fixture source precedence: %w", err)
	}
	if len(values) == 0 || strings.TrimSpace(values[0]) == "" {
		return slices.Clone(models.DefaultFixtureSourcePrecedence), nil
	}
	var stored []string
	if err := json.Unmarshal([]byte(values[0]), &stored); err != nil {
		log.Printf("Warning: orphan fixture definition repair ignoring stored %s: %v", fixtureSourcePrecedenceSettingKey, err)
		return slices.Clone(models.DefaultFixtureSourcePrecedence), nil
	}
	order, err := completeSourcePrecedence(stored)
	if err != nil {
		log.Printf("Warning: orphan fixture definition repair ignoring stored %s: %v", fixtureSourcePrecedenceSettingKey, err)
		return slices.Clone(models.DefaultFixtureSourcePrecedence), nil
	}
	return order, nil
}

// completeSourcePrecedence mirrors repositories.ParseFixtureSourcePrecedence:
// any unknown or duplicate source makes the whole list invalid and returns
// an error (the caller then uses the default order, as the callers of
// ParseFixtureSourcePrecedence do). Otherwise the missing defaults are
// appended in default order.
func completeSourcePrecedence(order []string) ([]string, error) {
	out := make([]string, 0, len(models.DefaultFixtureSourcePrecedence))
	for _, src := range order {
		if !slices.Contains(models.DefaultFixtureSourcePrecedence, src) {
			return nil, fmt.Errorf("unknown fixture source %q", src)
		}
		if slices.Contains(out, src) {
			return nil, fmt.Errorf("fixture source %q listed more than once", src)
		}
		out = append(out, src)
	}
	for _, src := range models.DefaultFixtureSourcePrecedence {
		if !slices.Contains(out, src) {
			out = append(out, src)
		}
	}
	return out, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
