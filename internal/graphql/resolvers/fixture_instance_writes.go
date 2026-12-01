package resolvers

import (
	"context"
	"fmt"

	"github.com/lucsky/cuid"

	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// findModeForDefinition loads a fixture mode and checks that it belongs to
// definitionID. It returns an error (and no mode) when the mode does not
// exist or belongs to another definition, so instance writes never record a
// mode the definition does not have and never build channels from a foreign
// mode's layout.
func (r *mutationResolver) findModeForDefinition(ctx context.Context, modeID, definitionID string) (*models.FixtureMode, error) {
	mode, err := r.FixtureRepo.FindModeByID(ctx, modeID)
	if err != nil {
		return nil, err
	}
	if mode == nil {
		return nil, fmt.Errorf("fixture mode not found: %s", modeID)
	}
	if mode.DefinitionID != definitionID {
		return nil, fmt.Errorf("fixture mode %s does not belong to fixture definition %s", modeID, definitionID)
	}
	return mode, nil
}

// buildRebuiltInstanceChannels reads the channel layout for an instance whose
// definition or mode changed: the mode's channels when modeID is non-nil,
// otherwise the definition's channels. It returns the new instance channels
// (each with a fresh ID and FixtureID set) and the channel count to store.
//
// It only reads through the root-DB repository, so callers must run it
// before opening the write transaction (the single-connection test DB would
// otherwise deadlock).
//
// Only Offset, Name and Type are copied, as before this helper existed.
func (r *mutationResolver) buildRebuiltInstanceChannels(ctx context.Context, fixtureID, definitionID string, modeID *string) ([]models.InstanceChannel, int, error) {
	var channels []models.InstanceChannel
	if modeID != nil {
		modeChannels, err := r.FixtureRepo.GetModeChannels(ctx, *modeID)
		if err != nil {
			return nil, 0, err
		}
		for _, mc := range modeChannels {
			channelDef, err := r.FixtureRepo.GetChannelDefinitionByID(ctx, mc.ChannelID)
			if err != nil {
				return nil, 0, err
			}
			if channelDef != nil {
				channels = append(channels, models.InstanceChannel{
					ID:        cuid.New(),
					FixtureID: fixtureID,
					Offset:    mc.Offset,
					Name:      channelDef.Name,
					Type:      channelDef.Type,
				})
			}
		}
		return channels, len(modeChannels), nil
	}

	defChannels, err := r.FixtureRepo.GetDefinitionChannels(ctx, definitionID)
	if err != nil {
		return nil, 0, err
	}
	for _, dc := range defChannels {
		channels = append(channels, models.InstanceChannel{
			ID:        cuid.New(),
			FixtureID: fixtureID,
			Offset:    dc.Offset,
			Name:      dc.Name,
			Type:      dc.Type,
		})
	}
	return channels, len(defChannels), nil
}
