package repositories

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// EffectRepository handles effect data access.
type EffectRepository struct {
	db *gorm.DB
}

// NewEffectRepository creates a new EffectRepository.
func NewEffectRepository(db *gorm.DB) *EffectRepository {
	return &EffectRepository{db: db}
}

// ----------------------
// Basic CRUD Operations
// ----------------------

// Create creates a new effect.
func (r *EffectRepository) Create(ctx context.Context, effect *models.Effect) error {
	if effect.ID == "" {
		effect.ID = cuid.New()
	}
	return r.db.WithContext(ctx).Create(effect).Error
}

// Update updates an existing effect.
func (r *EffectRepository) Update(ctx context.Context, effect *models.Effect) error {
	return r.db.WithContext(ctx).Save(effect).Error
}

// Delete deletes an effect by ID.
// This cascades to delete associated EffectFixtures and EffectChannels.
func (r *EffectRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// First, get all EffectFixture IDs for this effect
		var effectFixtureIDs []string
		if err := tx.Model(&models.EffectFixture{}).
			Where("effect_id = ?", id).
			Pluck("id", &effectFixtureIDs).Error; err != nil {
			return err
		}

		// Delete associated EffectChannels
		if len(effectFixtureIDs) > 0 {
			if err := tx.Where("effect_fixture_id IN ?", effectFixtureIDs).
				Delete(&models.EffectChannel{}).Error; err != nil {
				return err
			}
		}

		// Delete EffectFixtures
		if err := tx.Where("effect_id = ?", id).
			Delete(&models.EffectFixture{}).Error; err != nil {
			return err
		}

		// Delete CueEffects that reference this effect
		if err := tx.Where("effect_id = ?", id).
			Delete(&models.CueEffect{}).Error; err != nil {
			return err
		}

		// Finally, delete the effect itself
		return tx.Delete(&models.Effect{}, "id = ?", id).Error
	})
}

// FindByID returns an effect by ID.
func (r *EffectRepository) FindByID(ctx context.Context, id string) (*models.Effect, error) {
	var effect models.Effect
	result := r.db.WithContext(ctx).First(&effect, "id = ?", id)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, result.Error
	}
	return &effect, nil
}

// FindByProjectID returns all effects in a project.
func (r *EffectRepository) FindByProjectID(ctx context.Context, projectID string) ([]*models.Effect, error) {
	var effects []*models.Effect
	result := r.db.WithContext(ctx).
		Where("project_id = ?", projectID).
		Order("created_at DESC").
		Find(&effects)
	return effects, result.Error
}

// ---------------------------------
// Relationship Loading Methods
// ---------------------------------

// FindWithFixtures returns an effect with its fixtures and channels preloaded.
func (r *EffectRepository) FindWithFixtures(ctx context.Context, id string) (*models.Effect, error) {
	var effect models.Effect
	result := r.db.WithContext(ctx).
		Preload("Fixtures").
		Preload("Fixtures.Channels").
		Preload("Fixtures.Fixture").
		First(&effect, "id = ?", id)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, result.Error
	}
	return &effect, nil
}

// GetEffectFixtures returns all fixtures for an effect.
func (r *EffectRepository) GetEffectFixtures(ctx context.Context, effectID string) ([]models.EffectFixture, error) {
	var fixtures []models.EffectFixture
	result := r.db.WithContext(ctx).
		Preload("Channels").
		Where("effect_id = ?", effectID).
		Order("effect_order ASC, created_at ASC").
		Find(&fixtures)
	return fixtures, result.Error
}

// AddFixtureToEffect adds a fixture to an effect with optional phase offset and amplitude scale.
func (r *EffectRepository) AddFixtureToEffect(ctx context.Context, effectID, fixtureID string, phaseOffset, amplitudeScale *float64) error {
	effectFixture := &models.EffectFixture{
		ID:             cuid.New(),
		EffectID:       effectID,
		FixtureID:      fixtureID,
		PhaseOffset:    phaseOffset,
		AmplitudeScale: amplitudeScale,
	}
	return r.db.WithContext(ctx).Create(effectFixture).Error
}

// RemoveFixtureFromEffect removes a fixture from an effect.
// This also deletes associated EffectChannels.
func (r *EffectRepository) RemoveFixtureFromEffect(ctx context.Context, effectID, fixtureID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Find the EffectFixture
		var effectFixture models.EffectFixture
		if err := tx.Where("effect_id = ? AND fixture_id = ?", effectID, fixtureID).
			First(&effectFixture).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil // Not found, nothing to delete
			}
			return err
		}

		// Delete associated EffectChannels
		if err := tx.Where("effect_fixture_id = ?", effectFixture.ID).
			Delete(&models.EffectChannel{}).Error; err != nil {
			return err
		}

		// Delete the EffectFixture
		return tx.Delete(&effectFixture).Error
	})
}

// GetEffectFixture returns a specific effect-fixture relationship.
func (r *EffectRepository) GetEffectFixture(ctx context.Context, effectID, fixtureID string) (*models.EffectFixture, error) {
	var effectFixture models.EffectFixture
	result := r.db.WithContext(ctx).
		Preload("Channels").
		Where("effect_id = ? AND fixture_id = ?", effectID, fixtureID).
		First(&effectFixture)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, result.Error
	}
	return &effectFixture, nil
}

// UpdateEffectFixture updates an existing effect-fixture relationship.
func (r *EffectRepository) UpdateEffectFixture(ctx context.Context, effectFixture *models.EffectFixture) error {
	return r.db.WithContext(ctx).Save(effectFixture).Error
}

// ---------------------------------
// EffectChannel Methods
// ---------------------------------

// AddChannelToEffectFixture adds a channel override to an effect fixture.
func (r *EffectRepository) AddChannelToEffectFixture(ctx context.Context, effectFixtureID string, channelOffset *int, channelType *string) error {
	effectChannel := &models.EffectChannel{
		ID:              cuid.New(),
		EffectFixtureID: effectFixtureID,
		ChannelOffset:   channelOffset,
		ChannelType:     channelType,
	}
	return r.db.WithContext(ctx).Create(effectChannel).Error
}

// AddChannelToEffectFixtureWithScales adds a channel override with amplitude and frequency scales.
func (r *EffectRepository) AddChannelToEffectFixtureWithScales(ctx context.Context, effectFixtureID string, channelOffset *int, channelType *string, amplitudeScale, frequencyScale *float64) error {
	effectChannel := &models.EffectChannel{
		ID:              cuid.New(),
		EffectFixtureID: effectFixtureID,
		ChannelOffset:   channelOffset,
		ChannelType:     channelType,
		AmplitudeScale:  amplitudeScale,
		FrequencyScale:  frequencyScale,
	}
	return r.db.WithContext(ctx).Create(effectChannel).Error
}

// GetEffectChannels returns all channels for an effect fixture.
func (r *EffectRepository) GetEffectChannels(ctx context.Context, effectFixtureID string) ([]models.EffectChannel, error) {
	var channels []models.EffectChannel
	result := r.db.WithContext(ctx).
		Where("effect_fixture_id = ?", effectFixtureID).
		Order("created_at ASC").
		Find(&channels)
	return channels, result.Error
}

// DeleteEffectChannel deletes an effect channel by ID.
func (r *EffectRepository) DeleteEffectChannel(ctx context.Context, channelID string) error {
	return r.db.WithContext(ctx).Delete(&models.EffectChannel{}, "id = ?", channelID).Error
}

// FindEffectChannelByID returns an effect channel by its ID.
func (r *EffectRepository) FindEffectChannelByID(ctx context.Context, id string) (*models.EffectChannel, error) {
	var channel models.EffectChannel
	result := r.db.WithContext(ctx).First(&channel, "id = ?", id)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, result.Error
	}
	return &channel, nil
}

// UpdateEffectChannel updates an existing effect channel.
func (r *EffectRepository) UpdateEffectChannel(ctx context.Context, channel *models.EffectChannel) error {
	return r.db.WithContext(ctx).Save(channel).Error
}

// ---------------------------------
// CueEffect Methods
// ---------------------------------

// AddEffectToCue adds an effect to a cue with specified intensity and speed.
func (r *EffectRepository) AddEffectToCue(ctx context.Context, cueID, effectID string, intensity, speed float64) error {
	cueEffect := &models.CueEffect{
		ID:        cuid.New(),
		CueID:     cueID,
		EffectID:  effectID,
		Intensity: intensity,
		Speed:     speed,
	}
	return r.db.WithContext(ctx).Create(cueEffect).Error
}

// RemoveEffectFromCue removes an effect from a cue.
func (r *EffectRepository) RemoveEffectFromCue(ctx context.Context, cueID, effectID string) error {
	return r.db.WithContext(ctx).
		Where("cue_id = ? AND effect_id = ?", cueID, effectID).
		Delete(&models.CueEffect{}).Error
}

// FindEffectsByCueID returns all effects attached to a cue.
func (r *EffectRepository) FindEffectsByCueID(ctx context.Context, cueID string) ([]*models.CueEffect, error) {
	var cueEffects []*models.CueEffect
	result := r.db.WithContext(ctx).
		Preload("Effect").
		Where("cue_id = ?", cueID).
		Order("created_at ASC").
		Find(&cueEffects)
	return cueEffects, result.Error
}

// UpdateCueEffect updates an existing cue-effect relationship.
func (r *EffectRepository) UpdateCueEffect(ctx context.Context, cueEffect *models.CueEffect) error {
	return r.db.WithContext(ctx).Save(cueEffect).Error
}

// GetCueEffect returns a specific cue-effect relationship.
func (r *EffectRepository) GetCueEffect(ctx context.Context, cueID, effectID string) (*models.CueEffect, error) {
	var cueEffect models.CueEffect
	result := r.db.WithContext(ctx).
		Where("cue_id = ? AND effect_id = ?", cueID, effectID).
		First(&cueEffect)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, result.Error
	}
	return &cueEffect, nil
}

// FindCueEffectByID returns a cue effect by its ID.
func (r *EffectRepository) FindCueEffectByID(ctx context.Context, id string) (*models.CueEffect, error) {
	var cueEffect models.CueEffect
	result := r.db.WithContext(ctx).
		Preload("Effect").
		First(&cueEffect, "id = ?", id)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, result.Error
	}
	return &cueEffect, nil
}

// ---------------------------------
// Count Methods
// ---------------------------------

// CountFixtures returns the number of fixtures in an effect.
func (r *EffectRepository) CountFixtures(ctx context.Context, effectID string) (int64, error) {
	var count int64
	result := r.db.WithContext(ctx).
		Model(&models.EffectFixture{}).
		Where("effect_id = ?", effectID).
		Count(&count)
	return count, result.Error
}

// CountEffectsByCueID returns the number of effects attached to a cue.
func (r *EffectRepository) CountEffectsByCueID(ctx context.Context, cueID string) (int64, error) {
	var count int64
	result := r.db.WithContext(ctx).
		Model(&models.CueEffect{}).
		Where("cue_id = ?", cueID).
		Count(&count)
	return count, result.Error
}

// ---------------------------------
// Bulk Operations
// ---------------------------------

// CreateWithFixtures creates an effect with its fixtures in a transaction.
func (r *EffectRepository) CreateWithFixtures(ctx context.Context, effect *models.Effect, fixtures []models.EffectFixture) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if effect.ID == "" {
			effect.ID = cuid.New()
		}
		if err := tx.Create(effect).Error; err != nil {
			return err
		}

		if len(fixtures) > 0 {
			for i := range fixtures {
				if fixtures[i].ID == "" {
					fixtures[i].ID = cuid.New()
				}
				fixtures[i].EffectID = effect.ID
			}
			if err := tx.Create(&fixtures).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// RestoreWithFixtures writes effect and replaces all of its effect fixtures
// and their channels in one transaction. It is the undo restore of an effect
// snapshot. When create is true the effect row is inserted (Create, with the
// ID defaulted as in Create); otherwise it is saved (Save, as in Update).
// Then the effect's current effect_fixtures and effect_channels are deleted,
// and each of fixtures is inserted under a new ID with its FixtureID,
// PhaseOffset, AmplitudeScale and EffectOrder. Each of channels is inserted
// under a new ID with its ChannelOffset, ChannelType, AmplitudeScale and
// FrequencyScale, attached to the new row of the fixture whose old ID its
// EffectFixtureID names; a channel whose fixture is not in fixtures is
// skipped.
//
// If any step fails, for example an effect fixture whose fixture instance the
// effect_fixtures.fixture_id foreign key rejects because it was deleted, the
// whole change rolls back: the effect keeps its previous row, fixtures and
// channels (or is not created), and the error is returned.
func (r *EffectRepository) RestoreWithFixtures(ctx context.Context, effect *models.Effect, create bool, fixtures []models.EffectFixture, channels []models.EffectChannel) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if create {
			if effect.ID == "" {
				effect.ID = cuid.New()
			}
			if err := tx.Create(effect).Error; err != nil {
				return err
			}
		} else if err := tx.Save(effect).Error; err != nil {
			return err
		}

		var oldFixtureIDs []string
		if err := tx.Model(&models.EffectFixture{}).
			Where("effect_id = ?", effect.ID).
			Pluck("id", &oldFixtureIDs).Error; err != nil {
			return err
		}
		if len(oldFixtureIDs) > 0 {
			if err := tx.Where("effect_fixture_id IN ?", oldFixtureIDs).
				Delete(&models.EffectChannel{}).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("effect_id = ?", effect.ID).
			Delete(&models.EffectFixture{}).Error; err != nil {
			return err
		}

		newFixtureID := make(map[string]string, len(fixtures))
		for _, f := range fixtures {
			ef := &models.EffectFixture{
				ID:             cuid.New(),
				EffectID:       effect.ID,
				FixtureID:      f.FixtureID,
				PhaseOffset:    f.PhaseOffset,
				AmplitudeScale: f.AmplitudeScale,
				EffectOrder:    f.EffectOrder,
			}
			if err := tx.Create(ef).Error; err != nil {
				return err
			}
			newFixtureID[f.ID] = ef.ID
		}
		for _, c := range channels {
			fixtureID, ok := newFixtureID[c.EffectFixtureID]
			if !ok {
				continue
			}
			ec := &models.EffectChannel{
				ID:              cuid.New(),
				EffectFixtureID: fixtureID,
				ChannelOffset:   c.ChannelOffset,
				ChannelType:     c.ChannelType,
				AmplitudeScale:  c.AmplitudeScale,
				FrequencyScale:  c.FrequencyScale,
			}
			if err := tx.Create(ec).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteEffectFixtures deletes all fixtures for an effect.
func (r *EffectRepository) DeleteEffectFixtures(ctx context.Context, effectID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// First, get all EffectFixture IDs
		var effectFixtureIDs []string
		if err := tx.Model(&models.EffectFixture{}).
			Where("effect_id = ?", effectID).
			Pluck("id", &effectFixtureIDs).Error; err != nil {
			return err
		}

		// Delete associated EffectChannels
		if len(effectFixtureIDs) > 0 {
			if err := tx.Where("effect_fixture_id IN ?", effectFixtureIDs).
				Delete(&models.EffectChannel{}).Error; err != nil {
				return err
			}
		}

		// Delete EffectFixtures
		return tx.Where("effect_id = ?", effectID).
			Delete(&models.EffectFixture{}).Error
	})
}

// FindEffectFixtureByID returns an effect fixture by its ID.
func (r *EffectRepository) FindEffectFixtureByID(ctx context.Context, id string) (*models.EffectFixture, error) {
	var effectFixture models.EffectFixture
	result := r.db.WithContext(ctx).
		Preload("Channels").
		Preload("Fixture").
		First(&effectFixture, "id = ?", id)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, result.Error
	}
	return &effectFixture, nil
}

// ---------------------------------
// Undo capture / restore helpers
// ---------------------------------

// FindEffectMembershipsByFixtureID returns the effect_fixtures rows of a
// fixture and the effect_channels rows that belong to them, each ordered by
// id. Associations are not preloaded, so the rows marshal flat into undo
// snapshots.
func (r *EffectRepository) FindEffectMembershipsByFixtureID(ctx context.Context, fixtureID string) ([]models.EffectFixture, []models.EffectChannel, error) {
	db := r.db.WithContext(ctx)
	var fixtures []models.EffectFixture
	if err := db.Where("fixture_id = ?", fixtureID).Order("id ASC").Find(&fixtures).Error; err != nil {
		return nil, nil, err
	}
	if len(fixtures) == 0 {
		return fixtures, nil, nil
	}
	ids := make([]string, len(fixtures))
	for i := range fixtures {
		ids[i] = fixtures[i].ID
	}
	var channels []models.EffectChannel
	for _, chunk := range chunkIDs(ids) {
		var rows []models.EffectChannel
		if err := db.Where("effect_fixture_id IN ?", chunk).Order("id ASC").Find(&rows).Error; err != nil {
			return nil, nil, err
		}
		channels = append(channels, rows...)
	}
	sort.Slice(channels, func(i, j int) bool { return channels[i].ID < channels[j].ID })
	return fixtures, channels, nil
}

// FindCueEffectsByCueIDs returns the cue_effects rows of the given cues,
// ordered by id, without preloaded associations. It returns nil, nil for
// empty input.
func (r *EffectRepository) FindCueEffectsByCueIDs(ctx context.Context, cueIDs []string) ([]models.CueEffect, error) {
	if len(cueIDs) == 0 {
		return nil, nil
	}
	var out []models.CueEffect
	for _, chunk := range chunkIDs(cueIDs) {
		var rows []models.CueEffect
		if err := r.db.WithContext(ctx).Where("cue_id IN ?", chunk).Order("id ASC").Find(&rows).Error; err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// rowExists reports whether model has at least one row matching where/args.
func rowExists(tx *gorm.DB, model any, where string, args ...any) (bool, error) {
	var n int64
	if err := tx.Model(model).Where(where, args...).Limit(1).Count(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// RestoreEffectMemberships re-inserts effect_fixtures and effect_channels
// rows captured for undo, keeping their original IDs, in one transaction.
// An effect_fixture is inserted only if its effect and fixture exist, no row
// has its ID, and no row linked the same (effect_id, fixture_id) before the
// restore began. Captured rows that share a pair are all restored, because
// the add APIs allow several rows per pair. A channel is inserted only if its
// effect_fixture row exists (after the fixture inserts) with the captured
// (effect_id, fixture_id) when that row was captured too, and no row has its
// ID. Empty input is a no-op that never
// touches the database, so snapshots recorded before these fields existed
// still apply.
func (r *EffectRepository) RestoreEffectMemberships(ctx context.Context, fixtures []models.EffectFixture, channels []models.EffectChannel) error {
	if len(fixtures) == 0 && len(channels) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Pair conflicts are judged against the rows present before any
		// insert, so a captured row is not blocked by one restored here.
		efPairLinked := make([]bool, len(fixtures))
		for i := range fixtures {
			linked, err := rowExists(tx, &models.EffectFixture{}, "effect_id = ? AND fixture_id = ?",
				fixtures[i].EffectID, fixtures[i].FixtureID)
			if err != nil {
				return err
			}
			efPairLinked[i] = linked
		}
		for i := range fixtures {
			if efPairLinked[i] {
				continue
			}
			ef := fixtures[i]
			ok, err := canRestoreEffectFixture(tx, &ef)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			ef.Fixture = nil
			ef.Channels = nil
			if err := tx.Omit(clause.Associations).Create(&ef).Error; err != nil {
				return err
			}
		}
		// A channel's parent must be the captured membership itself: when
		// the captured row was skipped because its ID now belongs to a
		// different (effect, fixture), the channel must not be attached to
		// that unrelated row.
		capturedPair := make(map[string]*models.EffectFixture, len(fixtures))
		for i := range fixtures {
			capturedPair[fixtures[i].ID] = &fixtures[i]
		}
		for i := range channels {
			ec := channels[i]
			where, args := "id = ?", []any{ec.EffectFixtureID}
			if ef, ok := capturedPair[ec.EffectFixtureID]; ok {
				where = "id = ? AND effect_id = ? AND fixture_id = ?"
				args = append(args, ef.EffectID, ef.FixtureID)
			}
			parent, err := rowExists(tx, &models.EffectFixture{}, where, args...)
			if err != nil {
				return err
			}
			if !parent {
				continue
			}
			taken, err := rowExists(tx, &models.EffectChannel{}, "id = ?", ec.ID)
			if err != nil {
				return err
			}
			if taken {
				continue
			}
			if err := tx.Omit(clause.Associations).Create(&ec).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// canRestoreEffectFixture reports whether ef's parents exist and its ID is
// not already present. The caller checks the (effect_id, fixture_id) pair.
func canRestoreEffectFixture(tx *gorm.DB, ef *models.EffectFixture) (bool, error) {
	checks := []struct {
		model any
		where string
		args  []any
		want  bool
	}{
		{&models.Effect{}, "id = ?", []any{ef.EffectID}, true},
		{&models.FixtureInstance{}, "id = ?", []any{ef.FixtureID}, true},
		{&models.EffectFixture{}, "id = ?", []any{ef.ID}, false},
	}
	for _, c := range checks {
		exists, err := rowExists(tx, c.model, c.where, c.args...)
		if err != nil {
			return false, err
		}
		if exists != c.want {
			return false, nil
		}
	}
	return true, nil
}

// RestoreCueEffects re-inserts cue_effects rows captured for undo, keeping
// their original IDs, in one transaction. A row is inserted only if its cue
// and effect exist, no row has its ID, and no row linked the same
// (cue_id, effect_id) before the restore began (captured rows that share a
// pair are all restored, since AddEffectToCue allows that). Rows are inserted from a column map, not a struct:
// the default:100.0 / default:1.0 tags would make GORM store a zero
// Intensity or Speed as the default. Empty input is a no-op that never
// touches the database.
func (r *EffectRepository) RestoreCueEffects(ctx context.Context, cueEffects []models.CueEffect) error {
	if len(cueEffects) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Pair conflicts are judged against the rows present before any
		// insert, so a captured row is not blocked by one restored here.
		cePairLinked := make([]bool, len(cueEffects))
		for i := range cueEffects {
			linked, err := rowExists(tx, &models.CueEffect{}, "cue_id = ? AND effect_id = ?",
				cueEffects[i].CueID, cueEffects[i].EffectID)
			if err != nil {
				return err
			}
			cePairLinked[i] = linked
		}
		for i := range cueEffects {
			if cePairLinked[i] {
				continue
			}
			ce := cueEffects[i]
			ok, err := canRestoreCueEffect(tx, &ce)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			row := map[string]any{
				"id":            ce.ID,
				"cue_id":        ce.CueID,
				"effect_id":     ce.EffectID,
				"intensity":     ce.Intensity,
				"speed":         ce.Speed,
				"on_cue_change": ce.OnCueChange,
			}
			// GORM skips autoCreateTime for a map Create, so a zero
			// CreatedAt gets the restore time here instead of NULL.
			createdAt := ce.CreatedAt
			if createdAt.IsZero() {
				createdAt = time.Now()
			}
			row["created_at"] = createdAt
			if err := tx.Model(&models.CueEffect{}).Create(row).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// canRestoreCueEffect reports whether ce's parents exist and its ID is not
// already present. The caller checks the (cue_id, effect_id) pair.
func canRestoreCueEffect(tx *gorm.DB, ce *models.CueEffect) (bool, error) {
	checks := []struct {
		model any
		where string
		args  []any
		want  bool
	}{
		{&models.Cue{}, "id = ?", []any{ce.CueID}, true},
		{&models.Effect{}, "id = ?", []any{ce.EffectID}, true},
		{&models.CueEffect{}, "id = ?", []any{ce.ID}, false},
	}
	for _, c := range checks {
		exists, err := rowExists(tx, c.model, c.where, c.args...)
		if err != nil {
			return false, err
		}
		if exists != c.want {
			return false, nil
		}
	}
	return true, nil
}
