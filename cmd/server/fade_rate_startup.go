package main

import (
	"context"
	"log"
	"os"
	"strconv"

	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/bbernstein/lacylights-go/internal/services/modulator"
)

// loadFadeUpdateRate returns the update rate, in Hz, to start the fade engine
// with.
//
// A saved fade_update_rate_hz setting that is a positive whole number wins and
// is used as is, even over the FADE_UPDATE_RATE environment variable. If the
// variable is set to a different value, a warning says it is being ignored. The
// saved value is deliberately not limited to 1-240 Hz here: that keeps rows
// saved before the updateSetting check existed working as they always did. A
// saved value that is not a positive whole number is ignored with a warning. In
// all these cases the saved row is left alone.
//
// On first boot (the row is missing, or present with an empty value) the
// server saves a default so that reading the setting shows the real rate. The
// default is the rate the engine really runs at: configuredHz
// (FADE_UPDATE_RATE) when it is above 0, otherwise modulator.DefaultUpdateRateHz,
// which is what modulator.NewEngine falls back to for 0 or less. If that rate
// is outside the allowed range it is still used, but not saved, so the stored setting
// always passes the updateSetting check. If the setting cannot be read, nothing
// is saved and the configured rate is used.
func loadFadeUpdateRate(ctx context.Context, configuredHz int, settingRepo *repositories.SettingRepository) int {
	effective := configuredHz
	if effective <= 0 {
		effective = modulator.DefaultUpdateRateHz
	}

	saved, err := settingRepo.FindByKey(ctx, modulator.FadeUpdateRateSettingKey)
	if err != nil {
		log.Printf("Warning: could not read saved fade update rate: %v", err)
		return effective
	}

	if saved != nil && saved.Value != "" {
		if rateHz, err := strconv.Atoi(saved.Value); err == nil && rateHz > 0 {
			log.Printf("⚡ Loading saved fade update rate: %d Hz", rateHz)
			if env, set := os.LookupEnv("FADE_UPDATE_RATE"); set && env != "" && configuredHz != rateHz {
				log.Printf("Warning: FADE_UPDATE_RATE=%s is ignored because a saved fade update rate of %d Hz exists; change it with updateFadeUpdateRate", env, rateHz)
			}
			return rateHz
		}
		log.Printf("Warning: invalid saved fade update rate: %s", saved.Value)
		return effective
	}

	if err := modulator.ValidateUpdateRateHz(effective); err != nil {
		log.Printf("Warning: fade update rate %d Hz is outside %d-%d Hz; not saving it as the fade_update_rate_hz setting", effective, modulator.MinUpdateRateHz, modulator.MaxUpdateRateHz)
		return effective
	}
	if _, err := settingRepo.Upsert(ctx, modulator.FadeUpdateRateSettingKey, strconv.Itoa(effective)); err != nil {
		log.Printf("Warning: could not save default fade update rate: %v", err)
		return effective
	}
	log.Printf("⚡ Saved default fade update rate: %d Hz", effective)
	return effective
}
