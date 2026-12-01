package repositories

import (
	"fmt"

	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/database/migrations"
	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// DeleteDefinitionChildren deletes the channel definitions, modes and mode
// channels of definitionID, keeping the definition row itself so fixture
// instances that reference it stay linked. Callers re-create the children
// in the same transaction (OFL replace/update, GDTF re-import).
//
// Mode channels are removed when either their mode or their channel belongs
// to the definition, so no mode channel is left pointing at a deleted row.
// A mode of another definition that loses such a cross-definition mode
// channel (legacy data) has its remaining mode channels renumbered to
// 0..n-1 and its channel_count recomputed, so it never keeps a gap or a
// stale count.
//
// The children are selected with subqueries rather than plucked ID lists,
// so a definition with tens of thousands of channels never exceeds SQLite's
// bound-variable limit.
func DeleteDefinitionChildren(tx *gorm.DB, definitionID string) error {
	var foreignModeIDs []string
	if err := tx.Raw(`SELECT DISTINCT mc.mode_id FROM mode_channels mc
		JOIN fixture_modes m ON m.id = mc.mode_id
		WHERE m.definition_id <> ?
		  AND mc.channel_id IN (SELECT id FROM channel_definitions WHERE definition_id = ?)
		ORDER BY mc.mode_id`, definitionID, definitionID).Scan(&foreignModeIDs).Error; err != nil {
		return fmt.Errorf("load affected foreign modes: %w", err)
	}
	if err := tx.Exec(`DELETE FROM mode_channels
		WHERE mode_id IN (SELECT id FROM fixture_modes WHERE definition_id = ?)
		   OR channel_id IN (SELECT id FROM channel_definitions WHERE definition_id = ?)`,
		definitionID, definitionID).Error; err != nil {
		return fmt.Errorf("delete mode channels: %w", err)
	}
	if err := tx.Where("definition_id = ?", definitionID).Delete(&models.FixtureMode{}).Error; err != nil {
		return fmt.Errorf("delete modes: %w", err)
	}
	if err := tx.Where("definition_id = ?", definitionID).Delete(&models.ChannelDefinition{}).Error; err != nil {
		return fmt.Errorf("delete channels: %w", err)
	}
	for _, modeID := range foreignModeIDs {
		if err := migrations.RenumberModeChannels(tx, modeID); err != nil {
			return fmt.Errorf("renumber mode %s: %w", modeID, err)
		}
	}
	return nil
}

// ModeIDsByName returns the mode IDs of definitionID keyed by mode name.
// The map is empty (not nil) when the definition has no modes. If two modes
// share a name (legacy data), rows are read in id order and the one with the
// highest ID wins, so the reused ID is the same on every run.
func ModeIDsByName(tx *gorm.DB, definitionID string) (map[string]string, error) {
	var modes []models.FixtureMode
	if err := tx.Select("id", "name").Where("definition_id = ?", definitionID).
		Order("id ASC").Find(&modes).Error; err != nil {
		return nil, fmt.Errorf("load modes: %w", err)
	}
	byName := make(map[string]string, len(modes))
	for _, m := range modes {
		byName[m.Name] = m.ID
	}
	return byName, nil
}
