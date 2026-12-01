package ofl

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

// Service handles OFL fixture import operations
type Service struct {
	db          *gorm.DB
	fixtureRepo *repositories.FixtureRepository
}

// NewService creates a new OFL import service
func NewService(db *gorm.DB, fixtureRepo *repositories.FixtureRepository) *Service {
	return &Service{
		db:          db,
		fixtureRepo: fixtureRepo,
	}
}

// ImportFixture imports a fixture from OFL JSON format
func (s *Service) ImportFixture(ctx context.Context, manufacturer, oflFixtureJSON string, replace bool) (*models.FixtureDefinition, error) {
	// Parse the OFL JSON
	oflFixture, err := parseOFLFixture(oflFixtureJSON)
	if err != nil {
		return nil, err
	}

	// Validate and resolve every mode channel before touching the database
	plan, err := buildImportPlan(oflFixture)
	if err != nil {
		return nil, err
	}

	model := oflFixture.Name

	// Check if an OFL definition already exists (other sources may share the name)
	existing, err := s.fixtureRepo.FindDefinitionBySourceManufacturerModel(ctx, models.FixtureSourceOFL, manufacturer, model)
	if err != nil {
		return nil, fmt.Errorf("error checking existing fixture: %w", err)
	}

	if existing != nil && !replace {
		// Count instances using this definition
		instanceCount, _ := s.fixtureRepo.CountInstancesByDefinitionID(ctx, existing.ID)
		return nil, fmt.Errorf("FIXTURE_EXISTS:%s %s:%d", manufacturer, model, instanceCount)
	}

	// Map fixture type from categories
	fixtureType := mapFixtureType(oflFixture.Categories)

	// Process in transaction
	var result *models.FixtureDefinition
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var fixtureID string
		if existing != nil {
			// Replace in place: keep the ID (instances reference it), RefID
			// and CreatedAt. A pasted-JSON replace carries no library hash.
			fixtureID = existing.ID
			if err := updateDefinitionInPlace(tx, fixtureID, fixtureType, nil, nil, plan); err != nil {
				return err
			}
		} else {
			fixtureID = cuid.New()
			definition := &models.FixtureDefinition{
				ID:           fixtureID,
				RefID:        refIDForImport(nil, fixtureID),
				Manufacturer: manufacturer,
				Model:        model,
				Type:         fixtureType,
				IsBuiltIn:    false,
				Source:       models.FixtureSourceOFL,
			}
			if err := tx.Create(definition).Error; err != nil {
				return fmt.Errorf("failed to create fixture definition: %w", err)
			}
			if err := writeImportPlan(tx, fixtureID, plan, nil); err != nil {
				return err
			}
		}

		// Load the complete result with relations
		var def models.FixtureDefinition
		if err := tx.Preload("Channels").Preload("Modes").First(&def, "id = ?", fixtureID).Error; err != nil {
			return fmt.Errorf("failed to load imported fixture: %w", err)
		}

		result = &def
		return nil
	})

	if err != nil {
		return nil, err
	}

	return result, nil
}

// mapChannelType maps OFL capability type to our ChannelType enum
func mapChannelType(capability *OFLCapability) string {
	capType := capability.Type

	switch capType {
	case "Intensity":
		return "INTENSITY"

	case "ColorIntensity":
		if capability.Color != "" {
			switch strings.ToLower(capability.Color) {
			case "red":
				return "RED"
			case "green":
				return "GREEN"
			case "blue":
				return "BLUE"
			case "white":
				return "WHITE"
			case "amber":
				return "AMBER"
			case "uv":
				return "UV"
			case "cyan":
				return "CYAN"
			case "magenta":
				return "MAGENTA"
			case "yellow":
				return "YELLOW"
			case "lime":
				return "LIME"
			case "indigo":
				return "INDIGO"
			case "cold white":
				return "COLD_WHITE"
			case "warm white":
				return "WARM_WHITE"
			}
		}
		return "OTHER"

	case "Pan":
		return "PAN"
	case "Tilt":
		return "TILT"
	case "Zoom":
		return "ZOOM"
	case "Focus":
		return "FOCUS"
	case "Iris":
		return "IRIS"
	case "Gobo":
		return "GOBO"
	case "WheelSlot":
		return "GOBO" // WheelSlot is typically gobo or color wheel
	case "ColorWheel":
		return "COLOR_WHEEL"
	case "Effect":
		return "EFFECT"
	case "ShutterStrobe":
		return "STROBE"
	case "Maintenance":
		return "MACRO"
	case "ColorPreset":
		return "COLOR_WHEEL"
	case "ColorTemperature":
		return "COLOR_TEMPERATURE"
	case "EffectSpeed", "Speed", "PanTiltSpeed":
		return "SPEED"
	case "Rotation":
		return "EFFECT"
	case "NoFunction":
		return "OTHER"
	default:
		return "OTHER"
	}
}

// mapFadeBehavior determines the appropriate fade behavior based on channel type
// This is the core of Phase 3: auto-detecting which channels should snap vs fade
func mapFadeBehavior(channelType string, isDiscrete bool) string {
	// Discrete channels (multiple DMX ranges) should always snap
	if isDiscrete {
		return "SNAP"
	}

	// Channel types that should SNAP (instant change)
	// These are channels where intermediate values don't make sense
	snapTypes := map[string]bool{
		"GOBO":        true, // Gobo wheel positions
		"COLOR_WHEEL": true, // Color wheel positions
		"MACRO":       true, // Program/macro selection
		"STROBE":      true, // Strobe effects (often have distinct modes)
	}

	if snapTypes[channelType] {
		return "SNAP"
	}

	// All other channels should FADE smoothly
	// This includes: INTENSITY, RED, GREEN, BLUE, WHITE, AMBER, UV,
	// COLOR_TEMPERATURE, HUE, SATURATION, PAN, TILT, ZOOM, FOCUS, IRIS,
	// EFFECT, SPEED, OTHER
	return "FADE"
}

// mapFixtureType maps OFL categories to our FixtureType enum
func mapFixtureType(categories []string) string {
	for _, category := range categories {
		catLower := strings.ToLower(category)

		if strings.Contains(catLower, "moving head") || strings.Contains(catLower, "scanner") {
			return "MOVING_HEAD"
		}
		if strings.Contains(catLower, "strobe") || strings.Contains(catLower, "blinder") {
			return "STROBE"
		}
		if strings.Contains(catLower, "dimmer") {
			return "DIMMER"
		}
		if strings.Contains(catLower, "color changer") || strings.Contains(catLower, "par") || strings.Contains(catLower, "wash") {
			return "LED_PAR"
		}
	}

	return "OTHER"
}

// getMinMaxValues extracts DMX range from OFL capability
func getMinMaxValues(capability *OFLCapability) (int, int) {
	if capability.DMXRange != nil {
		return capability.DMXRange[0], capability.DMXRange[1]
	}
	return 0, 255
}

// getDefaultValue determines the default DMX value for a capability
func getDefaultValue(capability *OFLCapability) int {
	// For intensity channels, default to 0 (off)
	if capability.Type == "Intensity" || capability.Type == "ColorIntensity" {
		return 0
	}

	// For position channels (pan/tilt), default to center
	if capability.Type == "Pan" || capability.Type == "Tilt" {
		if capability.DMXRange != nil {
			return (capability.DMXRange[0] + capability.DMXRange[1]) / 2
		}
		return 127 // Center of 0-255
	}

	// For other channels, use the minimum value if available
	if capability.DMXRange != nil {
		return capability.DMXRange[0]
	}

	return 0
}

// refIDForImport returns the RefID for a newly created OFL definition.
// fixture_definitions.ref_id is globally unique, so it must never be empty.
// It is only reached on the create path: a replace/update keeps the existing
// row (see updateDefinitionInPlace), so its RefID never changes. It defaults
// to the new ID, matching the repository convention; an existing RefID is
// returned when one is passed.
func refIDForImport(existing *models.FixtureDefinition, newID string) string {
	if existing != nil && existing.RefID != "" {
		return existing.RefID
	}
	return newID
}

// stringPtr returns a pointer to a string, or nil if empty
func stringPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ImportFixtureWithHash imports a fixture from OFL JSON format with hash tracking for change detection
func (s *Service) ImportFixtureWithHash(ctx context.Context, manufacturer, oflFixtureJSON, hash, version string, update bool) (*models.FixtureDefinition, error) {
	// Parse the OFL JSON
	oflFixture, err := parseOFLFixture(oflFixtureJSON)
	if err != nil {
		return nil, err
	}

	// Validate and resolve every mode channel before touching the database
	plan, err := buildImportPlan(oflFixture)
	if err != nil {
		return nil, err
	}

	model := oflFixture.Name

	// Check if an OFL definition already exists (other sources may share the name)
	existing, err := s.fixtureRepo.FindDefinitionBySourceManufacturerModel(ctx, models.FixtureSourceOFL, manufacturer, model)
	if err != nil {
		return nil, fmt.Errorf("error checking existing fixture: %w", err)
	}

	if existing != nil && !update {
		return nil, fmt.Errorf("FIXTURE_EXISTS:%s %s:0", manufacturer, model)
	}

	// Map fixture type from categories
	fixtureType := mapFixtureType(oflFixture.Categories)

	// Process in transaction
	var result *models.FixtureDefinition
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var fixtureID string
		if existing != nil {
			// Update in place: keep the ID (instances reference it), RefID
			// and CreatedAt; record the new library hash and version.
			fixtureID = existing.ID
			if err := updateDefinitionInPlace(tx, fixtureID, fixtureType, &hash, &version, plan); err != nil {
				return err
			}
		} else {
			// Create fixture definition with hash and version
			fixtureID = cuid.New()
			definition := &models.FixtureDefinition{
				ID:            fixtureID,
				RefID:         refIDForImport(nil, fixtureID),
				Manufacturer:  manufacturer,
				Model:         model,
				Type:          fixtureType,
				IsBuiltIn:     false,
				OFLSourceHash: &hash,
				OFLVersion:    &version,
				Source:        models.FixtureSourceOFL,
				SourceHash:    &hash,
				SourceVersion: &version,
			}
			if err := tx.Create(definition).Error; err != nil {
				return fmt.Errorf("failed to create fixture definition: %w", err)
			}
			if err := writeImportPlan(tx, fixtureID, plan, nil); err != nil {
				return err
			}
		}

		// Load the complete result with relations
		var def models.FixtureDefinition
		if err := tx.Preload("Channels").Preload("Modes").First(&def, "id = ?", fixtureID).Error; err != nil {
			return fmt.Errorf("failed to load imported fixture: %w", err)
		}

		result = &def
		return nil
	})

	if err != nil {
		return nil, err
	}

	return result, nil
}

// updateDefinitionInPlace rewrites the OFL definition id from plan inside
// tx. The definition row, its ID, RefID and CreatedAt are kept, so fixture
// instances stay linked; its channels, modes and mode channels are replaced.
// A mode whose name survives keeps its old mode ID, so clients holding a
// mode ID from before the update still resolve it. hash and version are
// written to both the OFL and the generic source columns; nil writes NULL.
// Instance-level data (fixture_instances, instance_channels) is untouched.
func updateDefinitionInPlace(tx *gorm.DB, id, fixtureType string, hash, version *string, plan *importPlan) error {
	reuse, err := repositories.ModeIDsByName(tx, id)
	if err != nil {
		return fmt.Errorf("failed to load existing modes: %w", err)
	}
	if err := repositories.DeleteDefinitionChildren(tx, id); err != nil {
		return fmt.Errorf("failed to delete existing children: %w", err)
	}
	// A map so NULL hash/version values are written too.
	res := tx.Model(&models.FixtureDefinition{}).Where("id = ?", id).Updates(map[string]any{
		"type":            fixtureType,
		"is_built_in":     false,
		"source":          models.FixtureSourceOFL,
		"ofl_source_hash": hash,
		"ofl_version":     version,
		"source_hash":     hash,
		"source_version":  version,
		"updated_at":      time.Now(),
	})
	if res.Error != nil {
		return fmt.Errorf("failed to update fixture definition: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("fixture definition %s no longer exists", id)
	}
	if err := writeImportPlan(tx, id, plan, reuse); err != nil {
		return err
	}
	return warnMissingInstanceModes(tx, id, plan)
}

// warnMissingInstanceModes logs each mode name that fixture instances of
// definition id still use but plan no longer has. Those instances keep their
// mode_name and instance channels, so they need re-patching by hand. The
// GDTF re-import reports the same case in its instanceWarnings.
func warnMissingInstanceModes(tx *gorm.DB, id string, plan *importPlan) error {
	var used []string
	if err := tx.Model(&models.FixtureInstance{}).
		Where("definition_id = ? AND mode_name IS NOT NULL AND mode_name <> ''", id).
		Distinct("mode_name").Order("mode_name").Pluck("mode_name", &used).Error; err != nil {
		return fmt.Errorf("failed to load instance mode names: %w", err)
	}
	for _, name := range used {
		if !slices.ContainsFunc(plan.Modes, func(m planMode) bool { return m.Name == name }) {
			log.Printf("Warning: OFL update of fixture definition %s removed mode %q, which patched fixtures still use; their channels were not changed", id, name)
		}
	}
	return nil
}

// writeImportPlan creates the channel definitions, modes and mode channels
// of a resolved plan for the definition fixtureID. Each mode gets one mode
// channel per DMX offset, in the order the OFL mode lists them.
//
// reuseModeIDs (nil on create) maps mode name to an ID to reuse. Each entry
// is consumed on first use, so a second mode with the same name gets a fresh
// ID instead of colliding on the fixture_modes primary key.
func writeImportPlan(tx *gorm.DB, fixtureID string, plan *importPlan, reuseModeIDs map[string]string) error {
	channelIDs := make([]string, len(plan.Channels))
	channels := make([]models.ChannelDefinition, 0, len(plan.Channels))
	for i, ch := range plan.Channels {
		channelIDs[i] = cuid.New()
		channels = append(channels, models.ChannelDefinition{
			ID:           channelIDs[i],
			Name:         ch.Name,
			Type:         ch.Type,
			Offset:       ch.Offset,
			MinValue:     ch.MinValue,
			MaxValue:     ch.MaxValue,
			DefaultValue: ch.DefaultValue,
			FadeBehavior: ch.FadeBehavior,
			IsDiscrete:   ch.IsDiscrete,
			DefinitionID: fixtureID,
		})
	}
	if len(channels) > 0 {
		if err := tx.CreateInBatches(&channels, 100).Error; err != nil {
			return fmt.Errorf("failed to create channels: %w", err)
		}
	}

	for _, pm := range plan.Modes {
		modeID, ok := reuseModeIDs[pm.Name]
		if ok {
			delete(reuseModeIDs, pm.Name)
		} else {
			modeID = cuid.New()
		}
		mode := &models.FixtureMode{
			ID:           modeID,
			Name:         pm.Name,
			ShortName:    stringPtr(pm.ShortName),
			ChannelCount: len(pm.channelIdx),
			DefinitionID: fixtureID,
		}
		if err := tx.Create(mode).Error; err != nil {
			return fmt.Errorf("failed to create mode %s: %w", pm.Name, err)
		}
		if len(pm.channelIdx) == 0 {
			continue
		}
		modeChannels := make([]models.ModeChannel, 0, len(pm.channelIdx))
		for offset, idx := range pm.channelIdx {
			modeChannels = append(modeChannels, models.ModeChannel{
				ID:        cuid.New(),
				ModeID:    modeID,
				ChannelID: channelIDs[idx],
				Offset:    offset,
			})
		}
		if err := tx.CreateInBatches(&modeChannels, 100).Error; err != nil {
			return fmt.Errorf("failed to create mode channels for mode %s: %w", pm.Name, err)
		}
	}
	return nil
}
