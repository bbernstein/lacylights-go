package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// These integration tests pin that the fade update rate is admin-only when
// sign-in is on, on a real SQLite database and over HTTP through the auth
// middleware and gate. Only an admin's change is saved. The resolver tests in
// internal/graphql/resolvers/server_settings_admin_test.go cover every
// admin-only host-wide mutation and caller type.

const fadeRateMutation = `mutation { updateFadeUpdateRate(rateHz: 120) }`

// settingsAdminResponse is a GraphQL response body.
type settingsAdminResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message string `json:"message"`
		Path    []any  `json:"path"`
	} `json:"errors"`
}

// postSettingsMutation sends query over HTTP and returns the raw response body.
// token may be empty, for a caller without an identity.
func postSettingsMutation(t *testing.T, s *authGateServer, token, query string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": query})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, s.url, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var buf bytes.Buffer
	_, err = buf.ReadFrom(res.Body)
	require.NoError(t, err)
	return buf.String()
}

// assertFadeRateNotSaved checks that no fade_update_rate_hz row was written.
func assertFadeRateNotSaved(t *testing.T, s *authGateServer) {
	t.Helper()
	var setting models.Setting
	err := s.db.First(&setting, "key = ?", "fade_update_rate_hz").Error
	assert.True(t, errors.Is(err, gorm.ErrRecordNotFound),
		"fade_update_rate_hz was written by a refused caller: err = %v, value = %q", err, setting.Value)
}

// assertRefused checks that body is a single error with message on
// updateFadeUpdateRate and no data.
func assertRefused(t *testing.T, body, message string) {
	t.Helper()
	var res settingsAdminResponse
	require.NoError(t, json.Unmarshal([]byte(body), &res), body)
	assert.Equal(t, "null", string(res.Data), body)
	if assert.Len(t, res.Errors, 1, body) {
		assert.Equal(t, message, res.Errors[0].Message, body)
		assert.Equal(t, []any{"updateFadeUpdateRate"}, res.Errors[0].Path, body)
	}
}

func TestServerSettings_AuthOn_AnonymousFadeRateRefused_Integration(t *testing.T) {
	s := startAuthGateServer(t)

	body := postSettingsMutation(t, s, "", fadeRateMutation)

	assertRefused(t, body, "not authenticated")
	assertFadeRateNotSaved(t, s)
}

func TestServerSettings_AuthOn_MemberFadeRateRefused_Integration(t *testing.T) {
	s := startAuthGateServer(t)
	member, err := s.auth.Register(context.Background(),
		auth.RegisterInput{Email: "member@example.com", Password: "password123"}, nil, nil)
	require.NoError(t, err)
	require.Equal(t, "USER", member.User.Role)

	body := postSettingsMutation(t, s, member.AccessToken, fadeRateMutation)

	assertRefused(t, body, "not authorized")
	assertFadeRateNotSaved(t, s)
}

func TestServerSettings_AuthOn_AdminFadeRateSaved_Integration(t *testing.T) {
	s := startAuthGateServer(t)
	login, err := s.auth.Login(context.Background(), authGateAdminEmail, authGateAdminPassword, nil, nil)
	require.NoError(t, err)

	body := postSettingsMutation(t, s, login.AccessToken, fadeRateMutation)

	assert.JSONEq(t, `{"data":{"updateFadeUpdateRate":true}}`, body)
	var setting models.Setting
	require.NoError(t, s.db.First(&setting, "key = ?", "fade_update_rate_hz").Error)
	assert.Equal(t, "120", setting.Value, "the admin's fade rate must be saved")
}

// updateFadeRateSettingMutation builds an updateSetting call for the fade rate key.
func updateFadeRateSettingMutation(value string) string {
	return `mutation { updateSetting(input: {key: "fade_update_rate_hz", value: "` + value + `"}) { key value } }`
}

func TestServerSettings_AuthOn_AdminUpdateSettingFadeRateInvalidRefused_Integration(t *testing.T) {
	s := startAuthGateServer(t)
	login, err := s.auth.Login(context.Background(), authGateAdminEmail, authGateAdminPassword, nil, nil)
	require.NoError(t, err)

	for _, value := range []string{"0", "abc"} {
		body := postSettingsMutation(t, s, login.AccessToken, updateFadeRateSettingMutation(value))

		var res settingsAdminResponse
		require.NoError(t, json.Unmarshal([]byte(body), &res), body)
		assert.Len(t, res.Errors, 1, "value %q must be refused: %s", value, body)
		assertFadeRateNotSaved(t, s)
	}
}

func TestServerSettings_AuthOn_AdminUpdateSettingFadeRateSavedInPlainForm_Integration(t *testing.T) {
	s := startAuthGateServer(t)
	login, err := s.auth.Login(context.Background(), authGateAdminEmail, authGateAdminPassword, nil, nil)
	require.NoError(t, err)

	body := postSettingsMutation(t, s, login.AccessToken, updateFadeRateSettingMutation("+45"))

	assert.JSONEq(t, `{"data":{"updateSetting":{"key":"fade_update_rate_hz","value":"45"}}}`, body)
	var setting models.Setting
	require.NoError(t, s.db.First(&setting, "key = ?", "fade_update_rate_hz").Error)
	assert.Equal(t, "45", setting.Value)
}
