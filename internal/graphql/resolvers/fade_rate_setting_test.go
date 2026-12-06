package resolvers

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
)

const fadeRateKey = "fade_update_rate_hz"

func updateSettingForTest(ctx context.Context, r *Resolver, key, value string) (string, error) {
	setting, err := r.Mutation().(*mutationResolver).UpdateSetting(ctx, generated.UpdateSettingInput{Key: key, Value: value})
	if err != nil {
		if setting != nil {
			return "", errors.New("returned a setting together with an error")
		}
		return "", err
	}
	if setting.Key != key {
		return "", errors.New("returned setting has the wrong key: " + setting.Key)
	}
	return setting.Value, nil
}

func storedSettingValue(t *testing.T, r *Resolver, key string) *string {
	t.Helper()
	row, err := r.SettingRepo.FindByKey(context.Background(), key)
	require.NoError(t, err)
	if row == nil {
		return nil
	}
	return &row.Value
}

func TestUpdateSetting_FadeUpdateRate_AcceptsValidRates(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, false)
	defer cleanup()

	for _, rate := range []string{"30", "44", "60", "90", "120", "1", "240"} {
		t.Run(rate, func(t *testing.T) {
			got, err := updateSettingForTest(context.Background(), r, fadeRateKey, rate)
			require.NoError(t, err)
			assert.Equal(t, rate, got)

			stored := storedSettingValue(t, r, fadeRateKey)
			require.NotNil(t, stored)
			assert.Equal(t, rate, *stored)
		})
	}
}

func TestUpdateSetting_FadeUpdateRate_SavesCanonicalForm(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, false)
	defer cleanup()

	for _, input := range []string{"+45", "045"} {
		t.Run(input, func(t *testing.T) {
			got, err := updateSettingForTest(context.Background(), r, fadeRateKey, input)
			require.NoError(t, err)
			assert.Equal(t, "45", got)

			stored := storedSettingValue(t, r, fadeRateKey)
			require.NotNil(t, stored)
			assert.Equal(t, "45", *stored)
		})
	}
}

func TestUpdateSetting_FadeUpdateRate_RefusesInvalid(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, false)
	defer cleanup()

	_, err := updateSettingForTest(context.Background(), r, fadeRateKey, "60")
	require.NoError(t, err)

	for _, bad := range []string{"0", "-10", "241", "abc", ""} {
		t.Run(bad, func(t *testing.T) {
			setting, err := r.Mutation().(*mutationResolver).UpdateSetting(context.Background(),
				generated.UpdateSettingInput{Key: fadeRateKey, Value: bad})
			require.Error(t, err)
			assert.Nil(t, setting)

			stored := storedSettingValue(t, r, fadeRateKey)
			require.NotNil(t, stored)
			assert.Equal(t, "60", *stored, "a refused value must leave the saved row unchanged")
		})
	}

	_, err = updateSettingForTest(context.Background(), r, fadeRateKey, "0")
	assert.EqualError(t, err, "fade update rate must be between 1 and 240 Hz")

	_, err = updateSettingForTest(context.Background(), r, fadeRateKey, "abc")
	assert.EqualError(t, err, `fade update rate must be a whole number between 1 and 240 Hz, got "abc"`)
}

func TestUpdateSetting_FadeUpdateRate_RefusedValueWritesNoRow(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, false)
	defer cleanup()

	_, err := updateSettingForTest(context.Background(), r, fadeRateKey, "0")
	require.Error(t, err)
	assert.Nil(t, storedSettingValue(t, r, fadeRateKey))
}

func TestUpdateSetting_FadeUpdateRate_DoesNotChangeRunningEngine(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, false)
	defer cleanup()

	before := r.FadeEngine.GetUpdateRateHz()
	_, err := updateSettingForTest(context.Background(), r, fadeRateKey, "30")
	require.NoError(t, err)
	assert.Equal(t, before, r.FadeEngine.GetUpdateRateHz())
}

func TestUpdateSetting_OtherKeysNotValidated(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, false)
	defer cleanup()

	got, err := updateSettingForTest(context.Background(), r, "some_other_setting", "abc")
	require.NoError(t, err)
	assert.Equal(t, "abc", got)

	stored := storedSettingValue(t, r, "some_other_setting")
	require.NotNil(t, stored)
	assert.Equal(t, "abc", *stored)
}

func TestUpdateSetting_FadeUpdateRate_AuthCheckedFirst(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()

	memberCtx := createMemberContext("user-1", "user@test.com", "group-1")
	_, err := updateSettingForTest(memberCtx, r, fadeRateKey, "0")
	assert.True(t, errors.Is(err, ErrNotAuthorized), "member should get the auth error, got %v", err)

	_, err = updateSettingForTest(context.Background(), r, fadeRateKey, "0")
	assert.True(t, errors.Is(err, ErrNotAuthenticated), "anonymous caller should get the auth error, got %v", err)

	assert.Nil(t, storedSettingValue(t, r, fadeRateKey))
}
