package modulator

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseUpdateRateHz_Valid(t *testing.T) {
	tests := []struct {
		value string
		want  int
	}{
		{"1", 1},
		{"30", 30},
		{"44", 44},
		{"60", 60},
		{"90", 90},
		{"120", 120},
		{"240", 240},
		{"+45", 45},
		{"045", 45},
	}
	for _, tc := range tests {
		t.Run(tc.value, func(t *testing.T) {
			got, err := ParseUpdateRateHz(tc.value)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestParseUpdateRateHz_OutOfRange(t *testing.T) {
	for _, v := range []string{"0", "-10", "241", "1000"} {
		t.Run(v, func(t *testing.T) {
			got, err := ParseUpdateRateHz(v)
			assert.EqualError(t, err, "fade update rate must be between 1 and 240 Hz")
			assert.Equal(t, 0, got)
		})
	}
}

func TestParseUpdateRateHz_NotAWholeNumber(t *testing.T) {
	for _, v := range []string{"abc", "", " 60", "60.5", "1e2"} {
		t.Run(fmt.Sprintf("%q", v), func(t *testing.T) {
			got, err := ParseUpdateRateHz(v)
			assert.EqualError(t, err, fmt.Sprintf("fade update rate must be a whole number between 1 and 240 Hz, got %q", v))
			assert.Equal(t, 0, got)
		})
	}
}

func TestValidateUpdateRateHz(t *testing.T) {
	assert.NoError(t, ValidateUpdateRateHz(1))
	assert.NoError(t, ValidateUpdateRateHz(240))
	assert.EqualError(t, ValidateUpdateRateHz(0), "fade update rate must be between 1 and 240 Hz")
	assert.EqualError(t, ValidateUpdateRateHz(241), "fade update rate must be between 1 and 240 Hz")
}

func TestFadeUpdateRateSettingKey(t *testing.T) {
	assert.Equal(t, "fade_update_rate_hz", FadeUpdateRateSettingKey)
}
