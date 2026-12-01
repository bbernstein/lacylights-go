package repositories

import (
	"context"
	"errors"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

// ErrChannelOffsetNotFound is returned by UpdateInstanceChannelFadeBehavior
// when the targeted offset doesn't exist on the instance. Mappers convert it
// to a SIDECAR_UNRESOLVED warning rather than failing the import.
var ErrChannelOffsetNotFound = errors.New("instance channel offset not found")

// FixtureRepository handles fixture data access.
type FixtureRepository struct {
	db *gorm.DB
}

// NewFixtureRepository creates a new FixtureRepository.
func NewFixtureRepository(db *gorm.DB) *FixtureRepository {
	return &FixtureRepository{db: db}
}

// FindByProjectID returns all fixtures in a project.
func (r *FixtureRepository) FindByProjectID(ctx context.Context, projectID string) ([]models.FixtureInstance, error) {
	var fixtures []models.FixtureInstance
	result := r.db.WithContext(ctx).
		Where("project_id = ?", projectID).
		Order("universe ASC, start_channel ASC").
		Find(&fixtures)
	return fixtures, result.Error
}

// FindByID returns a fixture by ID.
func (r *FixtureRepository) FindByID(ctx context.Context, id string) (*models.FixtureInstance, error) {
	var fixture models.FixtureInstance
	result := r.db.WithContext(ctx).First(&fixture, "id = ?", id)
	if result.Error != nil {
		if result.Error == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, result.Error
	}
	return &fixture, nil
}

// FindByIDs batches FindByID into a single SELECT … WHERE id IN (…). Returns
// rows in arbitrary order; callers that need a specific order should index
// the result by ID. Empty input returns an empty slice without a query.
func (r *FixtureRepository) FindByIDs(ctx context.Context, ids []string) ([]models.FixtureInstance, error) {
	if len(ids) == 0 {
		return []models.FixtureInstance{}, nil
	}
	var fixtures []models.FixtureInstance
	for _, chunk := range chunkIDs(ids) {
		var part []models.FixtureInstance
		if err := r.db.WithContext(ctx).Where("id IN ?", chunk).Find(&part).Error; err != nil {
			return nil, err
		}
		fixtures = append(fixtures, part...)
	}
	return fixtures, nil
}

// Create creates a new fixture instance.
func (r *FixtureRepository) Create(ctx context.Context, fixture *models.FixtureInstance) error {
	if fixture.ID == "" {
		fixture.ID = cuid.New()
	}
	if fixture.RefID == "" {
		fixture.RefID = fixture.ID
	}
	return r.db.WithContext(ctx).Create(fixture).Error
}

// Update updates an existing fixture instance.
func (r *FixtureRepository) Update(ctx context.Context, fixture *models.FixtureInstance) error {
	return r.db.WithContext(ctx).Save(fixture).Error
}

// Delete deletes a fixture instance by ID and, in one transaction, every row
// that references it: its effect_channels and effect_fixtures (the fixture is
// silently removed from effects), its fixture_values in every look, its
// InstanceChannel rows and its FixtureGroupMember rows. Children are deleted
// before parents, set-based, so a failure rolls the whole delete back.
//
// SQLite foreign keys are off and the FixtureInstance.Channels association
// has no delete constraint (GORM does not delete has-many children on
// Delete unless they are Select-ed), so nothing cascades on its own. The
// undo service calls Delete directly; leftover channel rows would keep
// their IDs and collide with the snapshot IDs when undo/redo recreates the
// fixture (go#119: UNIQUE constraint failed: instance_channels.id).
//
// GORM's tag-based cascade on a composite-PK junction is unreliable, so
// group memberships are also removed explicitly here.
func (r *FixtureRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&models.EffectChannel{},
			"effect_fixture_id IN (SELECT id FROM effect_fixtures WHERE fixture_id = ?)", id).Error; err != nil {
			return err
		}
		if err := tx.Delete(&models.EffectFixture{}, "fixture_id = ?", id).Error; err != nil {
			return err
		}
		if err := tx.Delete(&models.FixtureValue{}, "fixture_id = ?", id).Error; err != nil {
			return err
		}
		if err := tx.Delete(&models.InstanceChannel{}, "fixture_id = ?", id).Error; err != nil {
			return err
		}
		if err := tx.Delete(&models.FixtureGroupMember{}, "fixture_id = ?", id).Error; err != nil {
			return err
		}
		return tx.Delete(&models.FixtureInstance{}, "id = ?", id).Error
	})
}

// FindDefinitionByID returns a fixture definition by ID.
func (r *FixtureRepository) FindDefinitionByID(ctx context.Context, id string) (*models.FixtureDefinition, error) {
	var def models.FixtureDefinition
	result := r.db.WithContext(ctx).First(&def, "id = ?", id)
	if result.Error != nil {
		if result.Error == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, result.Error
	}
	return &def, nil
}

// FindDefinitionByManufacturerModel returns a fixture definition by manufacturer and model.
func (r *FixtureRepository) FindDefinitionByManufacturerModel(ctx context.Context, manufacturer, model string) (*models.FixtureDefinition, error) {
	var def models.FixtureDefinition
	result := r.db.WithContext(ctx).
		Where("manufacturer = ? AND model = ?", manufacturer, model).
		First(&def)
	if result.Error != nil {
		if result.Error == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, result.Error
	}
	return &def, nil
}

// FindAllDefinitions returns all fixture definitions.
func (r *FixtureRepository) FindAllDefinitions(ctx context.Context) ([]models.FixtureDefinition, error) {
	var defs []models.FixtureDefinition
	result := r.db.WithContext(ctx).
		Order("manufacturer ASC, model ASC").
		Find(&defs)
	return defs, result.Error
}

// GetInstanceChannels returns all channels for a fixture instance.
func (r *FixtureRepository) GetInstanceChannels(ctx context.Context, fixtureID string) ([]models.InstanceChannel, error) {
	var channels []models.InstanceChannel
	result := r.db.WithContext(ctx).
		Where("fixture_id = ?", fixtureID).
		Order("offset ASC").
		Find(&channels)
	return channels, result.Error
}

// GetInstanceChannelsByFixtureIDs batches GetInstanceChannels into a single
// SELECT … WHERE fixture_id IN (…). Returns a map keyed by fixture ID with
// each value sorted by Offset ASC. Used by the EOS exporter to avoid an
// O(fixtures) round-trip pattern when emitting fade_behavior records.
// Empty input returns an empty map without a query.
func (r *FixtureRepository) GetInstanceChannelsByFixtureIDs(ctx context.Context, fixtureIDs []string) (map[string][]models.InstanceChannel, error) {
	out := make(map[string][]models.InstanceChannel, len(fixtureIDs))
	if len(fixtureIDs) == 0 {
		return out, nil
	}
	for _, chunk := range chunkIDs(fixtureIDs) {
		var channels []models.InstanceChannel
		if err := r.db.WithContext(ctx).
			Where("fixture_id IN ?", chunk).
			Order("fixture_id ASC, offset ASC").
			Find(&channels).Error; err != nil {
			return nil, err
		}
		for _, c := range channels {
			out[c.FixtureID] = append(out[c.FixtureID], c)
		}
	}
	return out, nil
}

// GetDefinitionChannels returns all channels for a fixture definition.
func (r *FixtureRepository) GetDefinitionChannels(ctx context.Context, definitionID string) ([]models.ChannelDefinition, error) {
	var channels []models.ChannelDefinition
	result := r.db.WithContext(ctx).
		Where("definition_id = ?", definitionID).
		Order("offset ASC").
		Find(&channels)
	return channels, result.Error
}

// FindModeByID returns a fixture mode by ID.
func (r *FixtureRepository) FindModeByID(ctx context.Context, id string) (*models.FixtureMode, error) {
	var mode models.FixtureMode
	result := r.db.WithContext(ctx).First(&mode, "id = ?", id)
	if result.Error != nil {
		if result.Error == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, result.Error
	}
	return &mode, nil
}

// GetModeChannels returns all mode channels for a mode with their channel definitions.
func (r *FixtureRepository) GetModeChannels(ctx context.Context, modeID string) ([]models.ModeChannel, error) {
	var modeChannels []models.ModeChannel
	result := r.db.WithContext(ctx).
		Where("mode_id = ?", modeID).
		Order("offset ASC").
		Find(&modeChannels)
	return modeChannels, result.Error
}

// GetChannelDefinitionByID returns a channel definition by ID.
func (r *FixtureRepository) GetChannelDefinitionByID(ctx context.Context, id string) (*models.ChannelDefinition, error) {
	var channel models.ChannelDefinition
	result := r.db.WithContext(ctx).First(&channel, "id = ?", id)
	if result.Error != nil {
		if result.Error == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, result.Error
	}
	return &channel, nil
}

// CreateInstanceChannels creates instance channels for a fixture.
func (r *FixtureRepository) CreateInstanceChannels(ctx context.Context, channels []models.InstanceChannel) error {
	if len(channels) == 0 {
		return nil
	}
	for i := range channels {
		if channels[i].ID == "" {
			channels[i].ID = cuid.New()
		}
	}
	return r.db.WithContext(ctx).Create(&channels).Error
}

// DeleteInstanceChannels deletes all instance channels for a fixture.
func (r *FixtureRepository) DeleteInstanceChannels(ctx context.Context, fixtureID string) error {
	return r.db.WithContext(ctx).Delete(&models.InstanceChannel{}, "fixture_id = ?", fixtureID).Error
}

// CreateWithChannels creates a fixture instance with its channels in a transaction.
func (r *FixtureRepository) CreateWithChannels(ctx context.Context, fixture *models.FixtureInstance, channels []models.InstanceChannel) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if fixture.ID == "" {
			fixture.ID = cuid.New()
		}
		if fixture.RefID == "" {
			fixture.RefID = fixture.ID
		}
		if err := tx.Create(fixture).Error; err != nil {
			return err
		}

		if len(channels) > 0 {
			for i := range channels {
				if channels[i].ID == "" {
					channels[i].ID = cuid.New()
				}
				channels[i].FixtureID = fixture.ID
			}
			if err := tx.Create(&channels).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// CreateDefinition creates a new fixture definition.
func (r *FixtureRepository) CreateDefinition(ctx context.Context, definition *models.FixtureDefinition) error {
	if definition.ID == "" {
		definition.ID = cuid.New()
	}
	if definition.RefID == "" {
		definition.RefID = definition.ID
	}
	return r.db.WithContext(ctx).Create(definition).Error
}

// UpdateDefinition updates an existing fixture definition.
func (r *FixtureRepository) UpdateDefinition(ctx context.Context, definition *models.FixtureDefinition) error {
	return r.db.WithContext(ctx).Save(definition).Error
}

// DeleteDefinition deletes a fixture definition by ID.
func (r *FixtureRepository) DeleteDefinition(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&models.FixtureDefinition{}, "id = ?", id).Error
}

// CreateChannelDefinition creates a new channel definition.
func (r *FixtureRepository) CreateChannelDefinition(ctx context.Context, channel *models.ChannelDefinition) error {
	if channel.ID == "" {
		channel.ID = cuid.New()
	}
	return r.db.WithContext(ctx).Create(channel).Error
}

// CreateChannelDefinitions creates multiple channel definitions.
func (r *FixtureRepository) CreateChannelDefinitions(ctx context.Context, channels []models.ChannelDefinition) error {
	if len(channels) == 0 {
		return nil
	}
	for i := range channels {
		if channels[i].ID == "" {
			channels[i].ID = cuid.New()
		}
	}
	return r.db.WithContext(ctx).Create(&channels).Error
}

// DeleteChannelDefinitions deletes all channel definitions for a fixture definition.
func (r *FixtureRepository) DeleteChannelDefinitions(ctx context.Context, definitionID string) error {
	return r.db.WithContext(ctx).Delete(&models.ChannelDefinition{}, "definition_id = ?", definitionID).Error
}

// CreateDefinitionWithChannels creates a fixture definition with its channels in a transaction.
func (r *FixtureRepository) CreateDefinitionWithChannels(ctx context.Context, definition *models.FixtureDefinition, channels []models.ChannelDefinition) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if definition.ID == "" {
			definition.ID = cuid.New()
		}
		if definition.RefID == "" {
			definition.RefID = definition.ID
		}
		if err := tx.Create(definition).Error; err != nil {
			return err
		}

		if len(channels) > 0 {
			for i := range channels {
				if channels[i].ID == "" {
					channels[i].ID = cuid.New()
				}
				channels[i].DefinitionID = definition.ID
			}
			if err := tx.Create(&channels).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// CountInstancesByDefinitionID returns the count of fixture instances using a definition.
func (r *FixtureRepository) CountInstancesByDefinitionID(ctx context.Context, definitionID string) (int64, error) {
	var count int64
	result := r.db.WithContext(ctx).
		Model(&models.FixtureInstance{}).
		Where("definition_id = ?", definitionID).
		Count(&count)
	return count, result.Error
}

// CountDefinitions returns the total count of fixture definitions in the database.
func (r *FixtureRepository) CountDefinitions(ctx context.Context) (int64, error) {
	var count int64
	result := r.db.WithContext(ctx).
		Model(&models.FixtureDefinition{}).
		Count(&count)
	return count, result.Error
}

// GetDefinitionModes returns all modes for a fixture definition.
func (r *FixtureRepository) GetDefinitionModes(ctx context.Context, definitionID string) ([]models.FixtureMode, error) {
	var modes []models.FixtureMode
	result := r.db.WithContext(ctx).
		Where("definition_id = ?", definitionID).
		Order("name ASC").
		Find(&modes)
	return modes, result.Error
}

// FindAllModes returns every fixture mode of an existing definition,
// ordered by definition then mode name. Orphaned modes (deleting a
// definition does not delete its modes) are skipped, matching
// RowCounter.CountLibraryRows. Used by bulk exports (e.g. the fixture
// library spreadsheet) to avoid one query per definition.
func (r *FixtureRepository) FindAllModes(ctx context.Context) ([]models.FixtureMode, error) {
	var modes []models.FixtureMode
	result := r.db.WithContext(ctx).
		Where("EXISTS (SELECT 1 FROM fixture_definitions WHERE fixture_definitions.id = fixture_modes.definition_id)").
		Order("definition_id ASC, name ASC").
		Find(&modes)
	return modes, result.Error
}

// CountChannelsByDefinition returns the number of channel definitions for
// every fixture definition, keyed by definition ID. Definitions with no
// channels are absent from the map.
func (r *FixtureRepository) CountChannelsByDefinition(ctx context.Context) (map[string]int, error) {
	type row struct {
		DefinitionID string
		Count        int
	}
	var rows []row
	if err := r.db.WithContext(ctx).
		Model(&models.ChannelDefinition{}).
		Select("definition_id, COUNT(*) AS count").
		Group("definition_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]int, len(rows))
	for _, rw := range rows {
		out[rw.DefinitionID] = rw.Count
	}
	return out, nil
}

// CreateMode creates a new fixture mode.
func (r *FixtureRepository) CreateMode(ctx context.Context, mode *models.FixtureMode) error {
	if mode.ID == "" {
		mode.ID = cuid.New()
	}
	return r.db.WithContext(ctx).Create(mode).Error
}

// modeChannelInsertBatch bounds each mode_channels INSERT so a large
// definition (many modes of many channels) stays under SQLite's
// bound-variable limit.
const modeChannelInsertBatch = 100

// CreateModeChannels creates multiple mode channels, in batches of
// modeChannelInsertBatch rows.
func (r *FixtureRepository) CreateModeChannels(ctx context.Context, modeChannels []models.ModeChannel) error {
	if len(modeChannels) == 0 {
		return nil
	}
	for i := range modeChannels {
		if modeChannels[i].ID == "" {
			modeChannels[i].ID = cuid.New()
		}
	}
	return r.db.WithContext(ctx).CreateInBatches(&modeChannels, modeChannelInsertBatch).Error
}

// FindInstanceByRefID resolves a fixture instance by (project, refID).
// Returns (nil, nil) on miss — convention shared with FindByID.
func (r *FixtureRepository) FindInstanceByRefID(ctx context.Context, projectID, refID string) (*models.FixtureInstance, error) {
	var fi models.FixtureInstance
	result := r.db.WithContext(ctx).
		Where("project_id = ? AND ref_id = ?", projectID, refID).
		First(&fi)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, result.Error
	}
	return &fi, nil
}

// UpdateInstanceChannelFadeBehavior updates the FadeBehavior on a single
// (instanceID, offset) row. Returns ErrChannelOffsetNotFound if no matching
// row exists — callers convert this to a structured warning.
func (r *FixtureRepository) UpdateInstanceChannelFadeBehavior(ctx context.Context, instanceID string, offset int, behavior string) error {
	// "offset" is a SQL reserved word; quote with double quotes (SQL
	// standard) so the query works across SQLite/Postgres without the
	// MySQL-specific backtick syntax.
	res := r.db.WithContext(ctx).
		Model(&models.InstanceChannel{}).
		Where(`fixture_id = ? AND "offset" = ?`, instanceID, offset).
		Update("fade_behavior", behavior)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrChannelOffsetNotFound
	}
	return nil
}

// FindDefinitionByRefID resolves a fixture definition by refID.
// Returns (nil, nil) on miss.
func (r *FixtureRepository) FindDefinitionByRefID(ctx context.Context, refID string) (*models.FixtureDefinition, error) {
	var d models.FixtureDefinition
	result := r.db.WithContext(ctx).Where("ref_id = ?", refID).First(&d)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, result.Error
	}
	return &d, nil
}

// DeleteDefinitionModes deletes all modes for a fixture definition.
func (r *FixtureRepository) DeleteDefinitionModes(ctx context.Context, definitionID string) error {
	// Delete mode channels using a subquery (more efficient than fetching IDs first)
	subQuery := r.db.Model(&models.FixtureMode{}).Select("id").Where("definition_id = ?", definitionID)
	if err := r.db.WithContext(ctx).
		Where("mode_id IN (?)", subQuery).
		Delete(&models.ModeChannel{}).Error; err != nil {
		return err
	}

	// Delete the modes
	return r.db.WithContext(ctx).Delete(&models.FixtureMode{}, "definition_id = ?", definitionID).Error
}
