package repositories

import (
	"fmt"

	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// DeleteDefinitionChildren deletes the channel definitions, modes and mode
// channels of definitionID, keeping the definition row itself so fixture
// instances that reference it stay linked. Callers re-create the children
// in the same transaction (OFL replace/update, GDTF re-import).
//
// Mode channels are removed when either their mode or their channel belongs
// to the definition, so no mode channel is left pointing at a deleted row.
// IDs are plucked first rather than using subqueries.
func DeleteDefinitionChildren(tx *gorm.DB, definitionID string) error {
	var modeIDs []string
	if err := tx.Model(&models.FixtureMode{}).Where("definition_id = ?", definitionID).Pluck("id", &modeIDs).Error; err != nil {
		return fmt.Errorf("load modes: %w", err)
	}
	var channelIDs []string
	if err := tx.Model(&models.ChannelDefinition{}).Where("definition_id = ?", definitionID).Pluck("id", &channelIDs).Error; err != nil {
		return fmt.Errorf("load channels: %w", err)
	}

	if len(modeIDs) > 0 || len(channelIDs) > 0 {
		// GORM renders an empty slice as IN (NULL), which matches nothing.
		if err := tx.Where("mode_id IN ? OR channel_id IN ?", modeIDs, channelIDs).Delete(&models.ModeChannel{}).Error; err != nil {
			return fmt.Errorf("delete mode channels: %w", err)
		}
	}
	if err := tx.Where("definition_id = ?", definitionID).Delete(&models.FixtureMode{}).Error; err != nil {
		return fmt.Errorf("delete modes: %w", err)
	}
	if err := tx.Where("definition_id = ?", definitionID).Delete(&models.ChannelDefinition{}).Error; err != nil {
		return fmt.Errorf("delete channels: %w", err)
	}
	return nil
}

// ModeIDsByName returns the mode IDs of definitionID keyed by mode name.
// The map is empty (not nil) when the definition has no modes. If two modes
// share a name, the last one read wins.
func ModeIDsByName(tx *gorm.DB, definitionID string) (map[string]string, error) {
	var modes []models.FixtureMode
	if err := tx.Select("id", "name").Where("definition_id = ?", definitionID).Find(&modes).Error; err != nil {
		return nil, fmt.Errorf("load modes: %w", err)
	}
	byName := make(map[string]string, len(modes))
	for _, m := range modes {
		byName[m.Name] = m.ID
	}
	return byName, nil
}
