package integration

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// These integration tests send Mutation.register over HTTP as an anonymous
// caller, against a real SQLite database with auth on, with self sign-up
// (AUTH_ALLOW_REGISTRATION) on and off. They also check that an anonymous
// caller can read authSettings.allowRegistration in both cases.

const registerNewUserMutation = `mutation { register(input: {email: "new@example.com", password: "password123"}) { accessToken } }`

// registerResponse is the GraphQL response to registerNewUserMutation.
type registerResponse struct {
	Data struct {
		Register *struct {
			AccessToken string `json:"accessToken"`
		} `json:"register"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// registerAnonymously runs registerNewUserMutation over HTTP with no token.
func (s *authGateServer) registerAnonymously(t *testing.T) registerResponse {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": registerNewUserMutation})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, s.url, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var out registerResponse
	require.NoError(t, json.NewDecoder(res.Body).Decode(&out))
	return out
}

// rowCount returns the number of rows in the table for model.
func (s *authGateServer) rowCount(t *testing.T, model any) int64 {
	t.Helper()
	var n int64
	require.NoError(t, s.db.Model(model).Count(&n).Error)
	return n
}

func TestRegister_SignUpOff_RefusedAndWritesNothing_Integration(t *testing.T) {
	s := startAuthGateServerWith(t, func(c *auth.Config) { c.RegistrationDisabled = true })

	// The default admin already exists; register must add nothing to it.
	tables := map[string]any{
		"users":              &models.User{},
		"user_credentials":   &models.UserCredential{},
		"sessions":           &models.Session{},
		"user_groups":        &models.UserGroup{},
		"user_group_members": &models.UserGroupMember{},
	}
	before := map[string]int64{}
	for name, model := range tables {
		before[name] = s.rowCount(t, model)
	}

	res := s.registerAnonymously(t)

	require.Len(t, res.Errors, 1)
	assert.Equal(t, auth.ErrRegistrationDisabled.Error(), res.Errors[0].Message)
	assert.Nil(t, res.Data.Register)
	for name, model := range tables {
		assert.Equal(t, before[name], s.rowCount(t, model), "rows in %s", name)
	}
	var newUsers int64
	require.NoError(t, s.db.Model(&models.User{}).Where("email = ?", "new@example.com").Count(&newUsers).Error)
	assert.Zero(t, newUsers, "no account for new@example.com")
}

func TestRegister_SignUpOnByDefault_Integration(t *testing.T) {
	s := startAuthGateServer(t)
	usersBefore := s.rowCount(t, &models.User{})

	res := s.registerAnonymously(t)

	require.Empty(t, res.Errors)
	require.NotNil(t, res.Data.Register)
	assert.NotEmpty(t, res.Data.Register.AccessToken)
	assert.Equal(t, usersBefore+1, s.rowCount(t, &models.User{}))
}

// authSettingsAnonymously reads authSettings { authEnabled allowRegistration }
// over HTTP with no token.
func (s *authGateServer) authSettingsAnonymously(t *testing.T) (authEnabled, allowRegistration bool) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": `{ authSettings { authEnabled allowRegistration } }`})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, s.url, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var out struct {
		Data struct {
			AuthSettings *struct {
				AuthEnabled       bool `json:"authEnabled"`
				AllowRegistration bool `json:"allowRegistration"`
			} `json:"authSettings"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&out))
	require.Empty(t, out.Errors)
	require.NotNil(t, out.Data.AuthSettings)
	return out.Data.AuthSettings.AuthEnabled, out.Data.AuthSettings.AllowRegistration
}

func TestAuthSettings_AllowRegistration_Anonymous_Integration(t *testing.T) {
	t.Run("sign-up on by default", func(t *testing.T) {
		s := startAuthGateServer(t)

		authEnabled, allowRegistration := s.authSettingsAnonymously(t)

		assert.True(t, authEnabled, "authEnabled")
		assert.True(t, allowRegistration, "allowRegistration")
	})

	t.Run("sign-up off", func(t *testing.T) {
		s := startAuthGateServerWith(t, func(c *auth.Config) { c.RegistrationDisabled = true })

		authEnabled, allowRegistration := s.authSettingsAnonymously(t)

		assert.True(t, authEnabled, "authEnabled")
		assert.False(t, allowRegistration, "allowRegistration")
	})
}
