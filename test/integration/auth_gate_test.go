package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/glebarez/sqlite"
	"github.com/lucsky/cuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
	"github.com/bbernstein/lacylights-go/internal/graphql/resolvers"
	"github.com/bbernstein/lacylights-go/internal/middleware"
	"github.com/bbernstein/lacylights-go/internal/services/dmx"
	"github.com/bbernstein/lacylights-go/internal/services/modulator"
	"github.com/bbernstein/lacylights-go/internal/services/playback"
	"github.com/bbernstein/lacylights-go/internal/testsupport"
)

// These integration tests pin default-deny authentication on a real SQLite
// database with auth on: a caller without an identity changes nothing, and an
// admin's change is saved. cmd/server/graphql_server_test.go covers the server
// exactly as main builds it; that code is in package main, so this file puts
// the same parts together itself.

const (
	authGateAdminEmail    = "admin@example.com"
	authGateAdminPassword = "password123"
	authGateProjectName   = "Spring musical"
)

// authGateServer is a running GraphQL server with auth on and one project.
type authGateServer struct {
	url       string
	db        *gorm.DB
	auth      *auth.Service
	projectID string
	dmx       *dmx.Service
}

func startAuthGateServer(t *testing.T) *authGateServer {
	t.Helper()
	return startAuthGateServerWith(t, nil)
}

// startAuthGateServerWith is startAuthGateServer, but configure (when not nil)
// can change the auth config before the service is built.
func startAuthGateServerWith(t *testing.T, configure func(*auth.Config)) *authGateServer {
	t.Helper()
	dmxCfg := dmx.DefaultConfig()
	dmxCfg.Enabled = false
	// Loopback only: this service is never initialized, so nothing is sent.
	dmxCfg.BroadcastAddr = "127.0.0.1"
	dmxService := dmx.NewService(dmxCfg)
	return startAuthGateServerOn(t, configure, dmxService, modulator.NewEngine(dmxService, 60))
}

// startAuthGateServerOn is startAuthGateServerWith on the given DMX service and
// fade engine. It stops the DMX service when the test ends.
func startAuthGateServerOn(t *testing.T, configure func(*auth.Config), dmxService *dmx.Service, fadeEngine *modulator.Engine) *authGateServer {
	t.Helper()
	db := testsupport.OpenMemoryDBWithFK(t, sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, db.AutoMigrate(
		&models.User{}, &models.UserCredential{}, &models.Session{}, &models.AuthSetting{},
		&models.Device{}, &models.UserGroup{}, &models.UserGroupMember{},
		&models.DeviceGroupMember{}, &models.Project{}, &models.ProjectUser{},
		&models.Operation{}, &models.OperationPointer{}, &models.Setting{},
	))

	authCfg := auth.Config{
		DB:                   db,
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
	}
	if configure != nil {
		configure(&authCfg)
	}
	svc, err := auth.NewService(authCfg)
	require.NoError(t, err)
	require.NoError(t, svc.EnsureDefaultAdmin(context.Background(), authGateAdminEmail, authGateAdminPassword))

	t.Cleanup(dmxService.Stop)
	resolver := resolvers.NewResolver(db, dmxService, fadeEngine,
		playback.NewService(db, dmxService, fadeEngine), t.TempDir())
	resolver.SetAuthService(svc)

	srv := handler.New(generated.NewExecutableSchema(generated.Config{Resolvers: resolver}))
	srv.AddTransport(transport.POST{})
	srv.Use(resolver.AuthGate())
	ts := httptest.NewServer(middleware.NewAuthMiddlewareWithDB(svc, db).Authenticate(srv))
	t.Cleanup(ts.Close)

	project := models.Project{ID: cuid.New(), Name: authGateProjectName}
	require.NoError(t, db.Create(&project).Error)
	return &authGateServer{url: ts.URL, db: db, auth: svc, projectID: project.ID, dmx: dmxService}
}

// renameProject runs updateProject over HTTP and returns the response body.
// token may be empty, for a caller without an identity.
func (s *authGateServer) renameProject(t *testing.T, token, name string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"query":     `mutation($id: ID!, $name: String!) { updateProject(id: $id, input: {name: $name}) { id name } }`,
		"variables": map[string]any{"id": s.projectID, "name": name},
	})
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

// project reads the project row.
func (s *authGateServer) project(t *testing.T) models.Project {
	t.Helper()
	var project models.Project
	require.NoError(t, s.db.First(&project, "id = ?", s.projectID).Error)
	return project
}

func TestAuthGate_AuthOn_AnonymousUpdateRefused_Integration(t *testing.T) {
	s := startAuthGateServer(t)
	before := s.project(t)
	require.Equal(t, authGateProjectName, before.Name)

	body := s.renameProject(t, "", "Renamed show")

	var res struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
			Path    []any  `json:"path"`
		} `json:"errors"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &res), body)
	assert.Equal(t, "null", string(res.Data), body)
	if assert.Len(t, res.Errors, 1, body) {
		assert.Equal(t, "not authenticated", res.Errors[0].Message)
		assert.Equal(t, []any{"updateProject"}, res.Errors[0].Path)
	}
	assert.Equal(t, before, s.project(t), "the project row must not change")
}

func TestAuthGate_AuthOn_AdminUpdateSucceeds_Integration(t *testing.T) {
	s := startAuthGateServer(t)
	login, err := s.auth.Login(context.Background(), authGateAdminEmail, authGateAdminPassword, nil, nil)
	require.NoError(t, err)

	body := s.renameProject(t, login.AccessToken, "Renamed show")

	assert.JSONEq(t, `{"data":{"updateProject":{"id":"`+s.projectID+`","name":"Renamed show"}}}`, body)
	assert.Equal(t, "Renamed show", s.project(t).Name, "the new name must be saved")
}
