package modulator

import (
	"fmt"
	"strconv"
)

// FadeUpdateRateSettingKey is the settings key that stores the fade engine
// update rate in Hz.
const FadeUpdateRateSettingKey = "fade_update_rate_hz"

// MinUpdateRateHz and MaxUpdateRateHz are the lowest and highest fade update
// rates (in Hz) that a client may save.
const (
	MinUpdateRateHz = 1
	MaxUpdateRateHz = 240
)

// errUpdateRateOutOfRange is returned for a whole number outside the range.
// Its text is part of the API: clients have seen it from updateFadeUpdateRate.
var errUpdateRateOutOfRange = fmt.Errorf("fade update rate must be between %d and %d Hz",
	MinUpdateRateHz, MaxUpdateRateHz)

// ValidateUpdateRateHz checks that rateHz is between MinUpdateRateHz and
// MaxUpdateRateHz inclusive.
//
// This range check and ParseUpdateRateHz are the one rule for the fade update
// rate: both updateSetting (key fade_update_rate_hz) and updateFadeUpdateRate
// use them.
func ValidateUpdateRateHz(rateHz int) error {
	if rateHz < MinUpdateRateHz || rateHz > MaxUpdateRateHz {
		return errUpdateRateOutOfRange
	}
	return nil
}

// ParseUpdateRateHz parses a saved or submitted fade update rate. It accepts
// a base-10 whole number (strconv.Atoi) within the ValidateUpdateRateHz range
// and returns it. On any error the returned rate is 0.
func ParseUpdateRateHz(value string) (int, error) {
	rate, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("fade update rate must be a whole number between %d and %d Hz, got %q",
			MinUpdateRateHz, MaxUpdateRateHz, value)
	}
	if err := ValidateUpdateRateHz(rate); err != nil {
		return 0, err
	}
	return rate, nil
}
