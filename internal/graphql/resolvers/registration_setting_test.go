package resolvers

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// These tests send Mutation.register through the real auth gate as an
// anonymous caller (register is a pre-auth field), with self sign-up on and off.

const anonymousRegisterMutation = `mutation{register(input:{email:"new@example.com",password:"password123"}){accessToken}}`

// newRegistrationGateServer is newAuthGateServer with auth on and a service
// whose self sign-up is turned off when registrationDisabled is true. The gate
// checks r.isAuthEnabled on each request, so setting the service after the
// server is built is fine.
func newRegistrationGateServer(t *testing.T, registrationDisabled bool) (*handler.Server, *Resolver) {
	t.Helper()
	srv, r := newAuthGateServer(t, false)
	svc, err := auth.NewService(auth.Config{
		DB:                   r.db,
		JWTSecret:            "test-secret-key-at-least-32-bytes",
		JWTIssuer:            "test",
		JWTAccessTokenTTL:    15 * time.Minute,
		JWTRefreshTokenTTL:   7 * 24 * time.Hour,
		SessionDurationHours: 168,
		CacheMaxSize:         1000,
		CacheTTL:             5 * time.Minute,
		PasswordMinLength:    8,
		Enabled:              true,
		DeviceAuthEnabled:    true,
		RegistrationDisabled: registrationDisabled,
	})
	require.NoError(t, err)
	r.SetAuthService(svc)
	return srv, r
}

// countModelRows returns the number of rows in the table for model.
func countModelRows(t *testing.T, r *Resolver, model any) int64 {
	t.Helper()
	var n int64
	require.NoError(t, r.db.Model(model).Count(&n).Error)
	return n
}

func TestRegisterMutation_SignUpOff_Anonymous(t *testing.T) {
	srv, r := newRegistrationGateServer(t, true)

	res := postGraphQL(t, srv, context.Background(), anonymousRegisterMutation)

	assert.Equal(t, []string{auth.ErrRegistrationDisabled.Error()}, res.messages())
	assert.Zero(t, countModelRows(t, r, &models.User{}), "users")
	assert.Zero(t, countModelRows(t, r, &models.UserCredential{}), "user_credentials")
	assert.Zero(t, countModelRows(t, r, &models.UserGroup{}), "user_groups")
	assert.Zero(t, countModelRows(t, r, &models.UserGroupMember{}), "user_group_members")
	assert.Zero(t, countModelRows(t, r, &models.Session{}), "sessions")
}

func TestRegisterMutation_DefaultOpen_Anonymous(t *testing.T) {
	srv, r := newRegistrationGateServer(t, false)

	res := postGraphQL(t, srv, context.Background(), anonymousRegisterMutation)

	require.Empty(t, res.Errors, "body: %s", res.Body)
	var data struct {
		Register struct {
			AccessToken string `json:"accessToken"`
		} `json:"register"`
	}
	require.NoError(t, json.Unmarshal(res.Data, &data))
	assert.NotEmpty(t, data.Register.AccessToken)
	assert.Equal(t, int64(1), countModelRows(t, r, &models.User{}), "users")
}
