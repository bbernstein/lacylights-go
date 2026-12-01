package resolvers

import (
	"context"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/lucsky/cuid"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
)

// definitionInsertBatch bounds each INSERT of definition children in
// updateFixtureDefinition, as the OFL and GDTF writers do.
const definitionInsertBatch = 100

// buildChannelDefinitions turns channel inputs into channel definitions of
// definitionID with fresh IDs, and returns them with a channel name -> ID map.
// FadeBehavior defaults to FADE (SNAP for discrete channels) and IsDiscrete
// to false unless the input sets them.
func buildChannelDefinitions(definitionID string, inputs []*generated.CreateChannelDefinitionInput) ([]models.ChannelDefinition, map[string]string) {
	channels := make([]models.ChannelDefinition, 0, len(inputs))
	idByName := make(map[string]string, len(inputs))
	for _, ch := range inputs {
		channelDef := models.ChannelDefinition{
			ID:           cuid.New(),
			DefinitionID: definitionID,
			Name:         ch.Name,
			Type:         string(ch.Type),
			Offset:       ch.Offset,
			MinValue:     ch.MinValue,
			MaxValue:     ch.MaxValue,
			DefaultValue: ch.DefaultValue,
			FadeBehavior: "FADE", // Default to FADE
			IsDiscrete:   false,  // Default to non-discrete
		}

		// Apply IsDiscrete if provided
		if ch.IsDiscrete.IsSet() && ch.IsDiscrete.Value() != nil {
			channelDef.IsDiscrete = *ch.IsDiscrete.Value()
		}

		// Apply FadeBehavior if provided, otherwise auto-detect based on IsDiscrete
		if ch.FadeBehavior.IsSet() && ch.FadeBehavior.Value() != nil {
			channelDef.FadeBehavior = string(*ch.FadeBehavior.Value())
		} else if channelDef.IsDiscrete {
			// Auto-detect: discrete channels should SNAP
			channelDef.FadeBehavior = "SNAP"
		}

		channels = append(channels, channelDef)
		idByName[ch.Name] = channelDef.ID
	}
	return channels, idByName
}

// buildModes turns mode inputs into modes and mode channels of definitionID.
// Mode channel names are resolved through channelIDByName; an unknown name
// returns an error before anything is written. A mode whose name is in
// reuseModeIDs keeps that ID; each reused ID is consumed once, so a second
// mode with the same name gets a fresh ID. reuseModeIDs may be nil.
func buildModes(definitionID string, inputs []*generated.CreateModeInput, channelIDByName map[string]string, reuseModeIDs map[string]string) ([]models.FixtureMode, []models.ModeChannel, error) {
	var modes []models.FixtureMode
	var modeChannels []models.ModeChannel
	for _, in := range inputs {
		modeID, ok := reuseModeIDs[in.Name]
		if ok {
			delete(reuseModeIDs, in.Name)
		} else {
			modeID = cuid.New()
		}
		mode := models.FixtureMode{
			ID:           modeID,
			Name:         in.Name,
			ChannelCount: len(in.Channels),
			DefinitionID: definitionID,
		}
		if in.ShortName.IsSet() {
			mode.ShortName = in.ShortName.Value()
		}
		for offset, channelName := range in.Channels {
			channelID, ok := channelIDByName[channelName]
			if !ok {
				return nil, nil, fmt.Errorf("mode %q references unknown channel %q", in.Name, channelName)
			}
			modeChannels = append(modeChannels, models.ModeChannel{
				ID:        cuid.New(),
				ModeID:    modeID,
				ChannelID: channelID,
				Offset:    offset,
			})
		}
		modes = append(modes, mode)
	}
	return modes, modeChannels, nil
}

// remapExistingModes reads the current modes of definitionID and rebuilds
// their mode channels against new channel IDs, matching by channel name.
// Each mode keeps its ID, name and short name. Mode channels whose channel
// name is not in channelIDByName (or whose channel row is already gone) are
// dropped, the survivors are renumbered to offsets 0..n-1 in their old
// order, and channel_count becomes n.
//
// Call it before DeleteDefinitionChildren: it reads the old children.
func remapExistingModes(tx *gorm.DB, definitionID string, channelIDByName map[string]string) ([]models.FixtureMode, []models.ModeChannel, error) {
	var modes []models.FixtureMode
	if err := tx.Where("definition_id = ?", definitionID).Order("name ASC, id ASC").Find(&modes).Error; err != nil {
		return nil, nil, fmt.Errorf("load modes: %w", err)
	}
	if len(modes) == 0 {
		return nil, nil, nil
	}

	type row struct {
		ModeID      string
		ChannelName string
	}
	var rows []row
	if err := tx.Table("mode_channels").
		Select("mode_channels.mode_id AS mode_id, channel_definitions.name AS channel_name").
		Joins("JOIN channel_definitions ON channel_definitions.id = mode_channels.channel_id").
		// A subquery, not a bound ID list, so a definition with more modes
		// than SQLite's variable limit still remaps (as in
		// DeleteDefinitionChildren).
		Where("mode_channels.mode_id IN (SELECT id FROM fixture_modes WHERE definition_id = ?)", definitionID).
		Order(`mode_channels.mode_id ASC, mode_channels."offset" ASC, mode_channels.id ASC`).
		Scan(&rows).Error; err != nil {
		return nil, nil, fmt.Errorf("load mode channels: %w", err)
	}
	namesByMode := make(map[string][]string, len(modes))
	for _, rw := range rows {
		namesByMode[rw.ModeID] = append(namesByMode[rw.ModeID], rw.ChannelName)
	}

	var modeChannels []models.ModeChannel
	for i := range modes {
		modes[i].ModeChannels = nil
		offset := 0
		for _, name := range namesByMode[modes[i].ID] {
			channelID, ok := channelIDByName[name]
			if !ok {
				continue
			}
			modeChannels = append(modeChannels, models.ModeChannel{
				ID:        cuid.New(),
				ModeID:    modes[i].ID,
				ChannelID: channelID,
				Offset:    offset,
			})
			offset++
		}
		modes[i].ChannelCount = offset
	}
	return modes, modeChannels, nil
}

// updateFixtureDefinition replaces a definition's manufacturer, model, type
// and channels, keeping its ID, in one transaction.
//
// Modes: when input.Modes is omitted or null, the existing modes are kept
// and their mode channels are remapped by channel name (see
// remapExistingModes). When it is a list (including []), it replaces all
// modes; a mode whose name existed before keeps its old ID.
func (r *mutationResolver) updateFixtureDefinition(ctx context.Context, id string, input generated.CreateFixtureDefinitionInput) (*models.FixtureDefinition, error) {
	definition, err := r.FixtureRepo.FindDefinitionByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if definition == nil {
		return nil, fmt.Errorf("fixture definition not found: %s", id)
	}

	// Check if changing manufacturer/model would conflict
	if definition.Manufacturer != input.Manufacturer || definition.Model != input.Model {
		existing, err := r.FixtureRepo.FindDefinitionBySourceManufacturerModel(ctx, definition.Source, input.Manufacturer, input.Model)
		if err != nil {
			return nil, err
		}
		if existing != nil && existing.ID != id {
			return nil, fmt.Errorf("fixture definition already exists for %s %s", input.Manufacturer, input.Model)
		}
	}

	channels, channelIDByName := buildChannelDefinitions(id, input.Channels)
	replaceModes := input.Modes.IsSet() && input.Modes.Value() != nil
	now := time.Now()

	// Only tx may be used inside the closure: the test DB has one
	// connection, which the transaction holds.
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var modes []models.FixtureMode
		var modeChannels []models.ModeChannel
		if replaceModes {
			reuse, err := repositories.ModeIDsByName(tx, id)
			if err != nil {
				return err
			}
			modes, modeChannels, err = buildModes(id, input.Modes.Value(), channelIDByName, reuse)
			if err != nil {
				return err
			}
			if err := warnRemovedInstanceModes(tx, id, modes); err != nil {
				return err
			}
		} else {
			var err error
			modes, modeChannels, err = remapExistingModes(tx, id, channelIDByName)
			if err != nil {
				return err
			}
		}

		if err := repositories.DeleteDefinitionChildren(tx, id); err != nil {
			return err
		}
		res := tx.Model(&models.FixtureDefinition{}).Where("id = ?", id).Updates(map[string]any{
			"manufacturer": input.Manufacturer,
			"model":        input.Model,
			"type":         string(input.Type),
			"updated_at":   now,
		})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("fixture definition not found: %s", id)
		}
		// GORM rejects creating an empty slice. Batched like the OFL and
		// GDTF writers, so many modes of many channels stay under SQLite's
		// bound-variable limit.
		if len(channels) > 0 {
			if err := tx.CreateInBatches(&channels, definitionInsertBatch).Error; err != nil {
				return err
			}
		}
		if len(modes) > 0 {
			if err := tx.CreateInBatches(&modes, definitionInsertBatch).Error; err != nil {
				return err
			}
		}
		if len(modeChannels) > 0 {
			if err := tx.CreateInBatches(&modeChannels, definitionInsertBatch).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	definition.Manufacturer = input.Manufacturer
	definition.Model = input.Model
	definition.Type = string(input.Type)
	definition.UpdatedAt = now
	return definition, nil
}

// warnRemovedInstanceModes logs each mode name that fixture instances of
// definition id still use but the replacement modes no longer contain, as
// the OFL in-place update does. The instances are left unchanged. A query
// error is returned, so the caller's transaction rolls back.
func warnRemovedInstanceModes(tx *gorm.DB, id string, modes []models.FixtureMode) error {
	var used []string
	if err := tx.Model(&models.FixtureInstance{}).
		Where("definition_id = ? AND mode_name IS NOT NULL AND mode_name <> ''", id).
		Distinct("mode_name").Order("mode_name").Pluck("mode_name", &used).Error; err != nil {
		return fmt.Errorf("failed to load instance mode names: %w", err)
	}
	for _, name := range used {
		if !slices.ContainsFunc(modes, func(m models.FixtureMode) bool { return m.Name == name }) {
			log.Printf("Warning: update of fixture definition %s removed mode %q, which patched fixtures still use; their channels were not changed", id, name)
		}
	}
	return nil
}

// deleteFixtureDefinition deletes a definition with its channels, modes and
// mode channels in one transaction. It refuses while any fixture instance
// uses the definition; the in-use count runs inside the same transaction as
// the deletes, so the check and the delete see the same database state.
func (r *mutationResolver) deleteFixtureDefinition(ctx context.Context, id string) (bool, error) {
	definition, err := r.FixtureRepo.FindDefinitionByID(ctx, id)
	if err != nil {
		return false, err
	}
	if definition == nil {
		return false, fmt.Errorf("fixture definition not found: %s", id)
	}

	// Only tx may be used inside the closure (see updateFixtureDefinition).
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&models.FixtureInstance{}).Where("definition_id = ?", id).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return fmt.Errorf("cannot delete fixture definition: %d fixture instances are using it", count)
		}
		if err := repositories.DeleteDefinitionChildren(tx, id); err != nil {
			return err
		}
		return tx.Delete(&models.FixtureDefinition{}, "id = ?", id).Error
	})
	if err != nil {
		return false, err
	}
	return true, nil
}
