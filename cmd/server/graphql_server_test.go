package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/lucsky/cuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
	"github.com/bbernstein/lacylights-go/internal/graphql/resolvers"
	authmiddleware "github.com/bbernstein/lacylights-go/internal/middleware"
	"github.com/bbernstein/lacylights-go/internal/services/dmx"
	"github.com/bbernstein/lacylights-go/internal/services/modulator"
	"github.com/bbernstein/lacylights-go/internal/services/playback"
	"github.com/bbernstein/lacylights-go/internal/services/pubsub"
)

// =============================================================================
// The GraphQL server as main builds it: database startup, auth middleware,
// transports and the auth gate, driven over real HTTP and WebSocket.
// =============================================================================

const (
	testJWTSecret     = "test-secret-key-at-least-32-bytes"
	testJWTIssuer     = "test"
	testAdminEmail    = "admin@example.com"
	testAdminPassword = "password123"
	// testCueListName is what the published playback status carries.
	testCueListName = "seeded cue list"
)

// authServer is a running GraphQL server with one live project (which has one
// look) and one soft-deleted project.
type authServer struct {
	url      string
	db       *gorm.DB
	resolver *resolvers.Resolver
	auth     *auth.Service // nil when auth is off
	live     models.Project
	deleted  models.Project
}

// startAuthServer starts the server on a new database file. Everything is
// stopped when the test ends.
func startAuthServer(t *testing.T, authEnabled bool) *authServer {
	t.Helper()
	cfg, _ := startupConfig(t)
	db := bootDatabase(t, cfg)

	dmxCfg := dmx.DefaultConfig()
	dmxCfg.Enabled = false
	dmxService := dmx.NewService(dmxCfg)
	t.Cleanup(dmxService.Stop)
	fadeEngine := modulator.NewEngine(dmxService, 60)
	require.NoError(t, fadeEngine.Start())
	t.Cleanup(func() { _ = fadeEngine.Stop() })
	playbackService := playback.NewService(db, dmxService, fadeEngine)
	resolver := resolvers.NewResolver(db, dmxService, fadeEngine, playbackService, t.TempDir())

	s := &authServer{db: db, resolver: resolver}
	var h http.Handler
	if authEnabled {
		svc, err := auth.NewService(auth.Config{
			DB:                   db,
			JWTSecret:            testJWTSecret,
			JWTIssuer:            testJWTIssuer,
			JWTAccessTokenTTL:    15 * time.Minute,
			JWTRefreshTokenTTL:   7 * 24 * time.Hour,
			SessionDurationHours: 168,
			CacheMaxSize:         1000,
			CacheTTL:             5 * time.Minute,
			PasswordMinLength:    8,
			Enabled:              true,
			DeviceAuthEnabled:    true,
		})
		require.NoError(t, err)
		require.NoError(t, svc.EnsureDefaultAdmin(context.Background(), testAdminEmail, testAdminPassword))
		resolver.SetAuthService(svc)
		s.auth = svc

		mw := authmiddleware.NewAuthMiddlewareWithDB(svc, db)
		h = mw.Authenticate(newGraphQLServer(resolver, mw.WebsocketInitFunc()))
	} else {
		// Like main: no auth service, no middleware and no init func.
		h = newGraphQLServer(resolver, nil)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	s.url = ts.URL

	deletedAt := time.Now().Add(-time.Hour)
	s.live = models.Project{ID: cuid.New(), Name: "Seeded live show"}
	s.deleted = models.Project{ID: cuid.New(), Name: "Seeded deleted show", DeletedAt: &deletedAt}
	require.NoError(t, db.Create(&s.live).Error)
	require.NoError(t, db.Create(&s.deleted).Error)
	require.NoError(t, db.Create(&models.Look{ID: cuid.New(), Name: "Seeded look", ProjectID: s.live.ID, RefID: cuid.New()}).Error)
	return s
}

// loginAdmin returns a new admin session.
func (s *authServer) loginAdmin(t *testing.T) *auth.AuthResult {
	t.Helper()
	res, err := s.auth.Login(context.Background(), testAdminEmail, testAdminPassword, nil, nil)
	require.NoError(t, err)
	require.Equal(t, "ADMIN", res.User.Role)
	return res
}

// createDevice inserts an OPERATOR device and returns its fingerprint.
func (s *authServer) createDevice(t *testing.T, status string) string {
	t.Helper()
	device := models.Device{
		ID: cuid.New(), Fingerprint: cuid.New(), Name: "Booth tablet",
		Status: status, Permissions: models.DevicePermissionsOperator,
	}
	require.NoError(t, s.db.Create(&device).Error)
	return device.Fingerprint
}

// lookCount is the number of looks in the live project.
func (s *authServer) lookCount(t *testing.T) int64 {
	t.Helper()
	return countWhere(t, s.db, "SELECT COUNT(*) FROM looks WHERE project_id = ?", s.live.ID)
}

// requireUnchanged checks that the seeded rows are still as they were seeded.
func (s *authServer) requireUnchanged(t *testing.T) {
	t.Helper()
	var live, deleted models.Project
	require.NoError(t, s.db.First(&live, "id = ?", s.live.ID).Error, "the live project must still be present")
	assert.Equal(t, s.live.Name, live.Name)
	assert.Nil(t, live.DeletedAt, "the live project must not be deleted")

	require.NoError(t, s.db.First(&deleted, "id = ?", s.deleted.ID).Error, "the soft-deleted project must still be present")
	assert.Equal(t, s.deleted.Name, deleted.Name)
	if assert.NotNil(t, deleted.DeletedAt) {
		assert.True(t, s.deleted.DeletedAt.Equal(*deleted.DeletedAt),
			"deleted_at changed from %s to %s", s.deleted.DeletedAt, deleted.DeletedAt)
	}
	assert.EqualValues(t, 1, s.lookCount(t), "look count")
}

// serverResponse is a decoded GraphQL-over-HTTP response.
type serverResponse struct {
	Status int             `json:"-"`
	Body   string          `json:"-"`
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func (r serverResponse) messages() []string {
	out := make([]string, 0, len(r.Errors))
	for _, e := range r.Errors {
		out = append(out, e.Message)
	}
	return out
}

func requireRefused(t *testing.T, res serverResponse) {
	t.Helper()
	require.Equal(t, http.StatusOK, res.Status, res.Body)
	require.Equal(t, []string{"not authenticated"}, res.messages(), res.Body)
	require.Equal(t, "null", string(res.Data), res.Body)
}

func requireSucceeded(t *testing.T, res serverResponse) {
	t.Helper()
	require.Equal(t, http.StatusOK, res.Status, res.Body)
	require.Empty(t, res.Errors, res.Body)
	require.NotEmpty(t, res.Data, res.Body)
}

// Request headers that identify a caller. anonymous sends none.
func anonymous() http.Header { return http.Header{} }

func bearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

func deviceFingerprint(fingerprint string) http.Header {
	h := http.Header{}
	h.Set("X-Device-Fingerprint", fingerprint)
	return h
}

// post runs one GraphQL operation over HTTP POST.
func (s *authServer) post(t *testing.T, header http.Header, query string, variables map[string]any) serverResponse {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, s.url+"/graphql", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header = header.Clone()
	req.Header.Set("Content-Type", "application/json")
	return doGraphQL(t, req)
}

func doGraphQL(t *testing.T, req *http.Request) serverResponse {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	httpRes, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = httpRes.Body.Close() }()
	raw, err := io.ReadAll(httpRes.Body)
	require.NoError(t, err)

	res := serverResponse{Status: httpRes.StatusCode, Body: string(raw)}
	require.NoError(t, json.Unmarshal(raw, &res), "body: %s", raw)
	return res
}

// operation is one GraphQL operation on a seeded project.
type operation struct {
	name      string
	query     string
	variables map[string]any
}

const (
	createLookMutation    = `mutation($p: ID!) { createLook(input: {name: "Added look", projectId: $p, fixtureValues: []}) { id } }`
	updateProjectMutation = `mutation($p: ID!) { updateProject(id: $p, input: {name: "Renamed show"}) { id name } }`
	projectsByIdsQuery    = `query($p: ID!) { projectsByIds(ids: [$p]) { id name } }`
)

// projectOperations are the six project operations, in an order in which all of
// them can succeed. permanentlyDeleteProject uses the soft-deleted project: for
// a live one the resolver itself refuses, which would prove nothing about auth.
func (s *authServer) projectOperations() []operation {
	live := map[string]any{"p": s.live.ID}
	deleted := map[string]any{"p": s.deleted.ID}
	return []operation{
		{"createLook", createLookMutation, live},
		{"updateProject", updateProjectMutation, live},
		{"projectsByIds", projectsByIdsQuery, live},
		{"deleteProject", `mutation($p: ID!) { deleteProject(id: $p) }`, live},
		{"deletedProjects", `{ deletedProjects { id name } }`, nil},
		{"permanentlyDeleteProject", `mutation($p: ID!) { permanentlyDeleteProject(id: $p) }`, deleted},
	}
}

// wsMessage is a graphql-transport-ws protocol message.
type wsMessage struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// subscribeGlobalPlayback opens a graphql-transport-ws connection with the given
// connectionParams, subscribes to globalPlaybackStatusUpdated, publishes status
// updates until one operation message arrives, and returns that message.
func (s *authServer) subscribeGlobalPlayback(t *testing.T, params map[string]any) wsMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.url, "http")+"/graphql",
		&websocket.DialOptions{Subprotocols: []string{"graphql-transport-ws"}})
	require.NoError(t, err)
	defer func() {
		_ = conn.CloseNow()
		// Wait for the server to unsubscribe, so the next call starts with no
		// leftover subscriber and closing the connection is shown to end it.
		require.Eventually(t, func() bool {
			return s.resolver.PubSub.SubscriberCount(pubsub.TopicGlobalPlaybackStatus) == 0
		}, 5*time.Second, 5*time.Millisecond, "the subscription must end with its connection")
	}()

	require.NoError(t, wsjson.Write(ctx, conn, map[string]any{"type": "connection_init", "payload": params}))
	var ack wsMessage
	require.NoError(t, wsjson.Read(ctx, conn, &ack))
	require.Equal(t, "connection_ack", ack.Type, "auth never rejects a connection at init")

	require.NoError(t, wsjson.Write(ctx, conn, map[string]any{
		"id":      "1",
		"type":    "subscribe",
		"payload": map[string]any{"query": `subscription { globalPlaybackStatusUpdated { isPlaying cueListName } }`},
	}))

	got := make(chan wsMessage, 1)
	go func() {
		for {
			var msg wsMessage
			if err := wsjson.Read(ctx, conn, &msg); err != nil {
				return
			}
			if msg.Type == "ping" || msg.Type == "pong" {
				continue
			}
			got <- msg
			return
		}
	}()

	// The subscription registers asynchronously; publish until it delivers.
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	cueListName := testCueListName
	for {
		s.resolver.PubSub.Publish(pubsub.TopicGlobalPlaybackStatus, "",
			&generated.GlobalPlaybackStatus{IsPlaying: true, CueListName: &cueListName})
		select {
		case msg := <-got:
			return msg
		case <-ticker.C:
		case <-ctx.Done():
			require.FailNow(t, "timed out waiting for a globalPlaybackStatusUpdated message")
		}
	}
}

// requireStatusDelivered checks that msg is a data message without errors.
func requireStatusDelivered(t *testing.T, msg wsMessage) {
	t.Helper()
	require.Equal(t, "next", msg.Type, "payload: %s", msg.Payload)
	var res serverResponse
	require.NoError(t, json.Unmarshal(msg.Payload, &res))
	require.Empty(t, res.Errors, "payload: %s", msg.Payload)
	assert.JSONEq(t, `{"globalPlaybackStatusUpdated":{"isPlaying":true,"cueListName":"`+testCueListName+`"}}`, string(res.Data))
}

func TestGraphQLServer_AuthOn_AnonymousProjectOperationsRefused(t *testing.T) {
	s := startAuthServer(t, true)
	for _, op := range s.projectOperations() {
		t.Run(op.name, func(t *testing.T) {
			res := s.post(t, anonymous(), op.query, op.variables)
			// Not require: the checks below must also run when this fails.
			assert.Equal(t, []string{"not authenticated"}, res.messages(), res.Body)
			assert.Equal(t, "null", string(res.Data), res.Body)
			for _, project := range []models.Project{s.live, s.deleted} {
				assert.NotContains(t, res.Body, project.ID)
				assert.NotContains(t, res.Body, project.Name)
			}
			s.requireUnchanged(t)
		})
	}
	s.requireUnchanged(t)
}

func TestGraphQLServer_AuthOn_InvalidToken(t *testing.T) {
	s := startAuthServer(t, true)

	// Same secret and issuer as the server, but its access tokens are born expired.
	expiredJWT, err := auth.NewJWTService(auth.JWTConfig{
		Secret: testJWTSecret, Issuer: testJWTIssuer,
		AccessTokenTTL: -time.Hour, RefreshTokenTTL: time.Hour,
	})
	require.NoError(t, err)

	cases := []struct {
		name  string
		token func(t *testing.T, login *auth.AuthResult) string
	}{
		{"garbage", func(*testing.T, *auth.AuthResult) string { return "garbage" }},
		{"expired", func(t *testing.T, login *auth.AuthResult) string {
			token, _, err := expiredJWT.GenerateAccessToken(login.User.ID, login.User.Email, login.User.Role, login.SessionID)
			require.NoError(t, err)
			_, err = s.auth.JWTService().ValidateAccessToken(token)
			require.ErrorIs(t, err, auth.ErrExpiredToken, "only the expiry may make this token invalid")
			return token
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			login := s.loginAdmin(t)
			badToken := tc.token(t, login)

			requireRefused(t, s.post(t, bearer(badToken), updateProjectMutation, map[string]any{"p": s.live.ID}))
			s.requireUnchanged(t)

			me := s.post(t, bearer(badToken), `{ me { id } }`, nil)
			requireSucceeded(t, me)
			assert.JSONEq(t, `{"me":null}`, string(me.Data))

			refreshed := s.post(t, bearer(badToken),
				`mutation($r: String!) { refreshToken(refreshToken: $r) { accessToken } }`,
				map[string]any{"r": login.RefreshToken})
			requireSucceeded(t, refreshed)
			var payload struct {
				RefreshToken struct {
					AccessToken string `json:"accessToken"`
				} `json:"refreshToken"`
			}
			require.NoError(t, json.Unmarshal(refreshed.Data, &payload))
			newToken := payload.RefreshToken.AccessToken
			require.NotEmpty(t, newToken)
			require.NotEqual(t, badToken, newToken)

			projects := s.post(t, bearer(newToken), `{ projects { id } }`, nil)
			requireSucceeded(t, projects)
			assert.JSONEq(t, `{"projects":[{"id":"`+s.live.ID+`"}]}`, string(projects.Data))
		})
	}
}

func TestGraphQLServer_AuthOn_AdminAndDeviceAllowed(t *testing.T) {
	s := startAuthServer(t, true)
	live := map[string]any{"p": s.live.ID}

	t.Run("pending_device_refused", func(t *testing.T) {
		pending := s.createDevice(t, models.DeviceStatusPending)
		requireRefused(t, s.post(t, deviceFingerprint(pending), createLookMutation, live))
		s.requireUnchanged(t)
	})

	t.Run("approved_device", func(t *testing.T) {
		approved := s.createDevice(t, models.DeviceStatusApproved)
		requireSucceeded(t, s.post(t, deviceFingerprint(approved), createLookMutation, live))
		assert.EqualValues(t, 2, s.lookCount(t), "the look must be created")
	})

	t.Run("admin", func(t *testing.T) {
		admin := bearer(s.loginAdmin(t).AccessToken)
		want := `[{"id":"` + s.live.ID + `","name":"Renamed show"}]`

		updated := s.post(t, admin, updateProjectMutation, live)
		requireSucceeded(t, updated)
		assert.JSONEq(t, `{"updateProject":{"id":"`+s.live.ID+`","name":"Renamed show"}}`, string(updated.Data))

		byIDs := s.post(t, admin, projectsByIdsQuery, live)
		requireSucceeded(t, byIDs)
		assert.JSONEq(t, `{"projectsByIds":`+want+`}`, string(byIDs.Data))
	})
}

func TestGraphQLServer_AuthOn_WebSocket(t *testing.T) {
	s := startAuthServer(t, true)

	t.Run("anonymous", func(t *testing.T) {
		msg := s.subscribeGlobalPlayback(t, map[string]any{"authorization": ""})
		var res serverResponse
		require.NoError(t, json.Unmarshal(msg.Payload, &res), "payload: %s", msg.Payload)
		assert.Equal(t, []string{"not authenticated"}, res.messages(), "payload: %s", msg.Payload)
		assert.NotContains(t, string(msg.Payload), testCueListName)
	})

	t.Run("token_in_connection_params", func(t *testing.T) {
		requireStatusDelivered(t, s.subscribeGlobalPlayback(t, map[string]any{
			"authorization": "Bearer " + s.loginAdmin(t).AccessToken,
		}))
	})

	t.Run("approved_device_in_connection_params", func(t *testing.T) {
		requireStatusDelivered(t, s.subscribeGlobalPlayback(t, map[string]any{
			"authorization":        "",
			"X-Device-Fingerprint": s.createDevice(t, models.DeviceStatusApproved),
		}))
	})
}

func TestGraphQLServer_AuthOn_GETQueryRefused(t *testing.T) {
	s := startAuthServer(t, true)
	// The gate applies to GET requests as it does to POST.
	for _, query := range []string{`{projects{id}}`, `{deletedProjects{id}}`} {
		t.Run(query, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, s.url+"/graphql?query="+url.QueryEscape(query), nil)
			require.NoError(t, err)
			res := doGraphQL(t, req)
			requireRefused(t, res)
			assert.NotContains(t, res.Body, s.live.ID)
			assert.NotContains(t, res.Body, s.deleted.ID)
		})
	}
}

func TestGraphQLServer_AuthOn_MultipartRefused(t *testing.T) {
	s := startAuthServer(t, true)
	// The gate applies to multipart requests as it does to JSON ones.
	post := func(header http.Header) serverResponse {
		operations, err := json.Marshal(map[string]any{
			"query": updateProjectMutation, "variables": map[string]any{"p": s.live.ID},
		})
		require.NoError(t, err)
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		require.NoError(t, form.WriteField("operations", string(operations)))
		require.NoError(t, form.WriteField("map", "{}"))
		require.NoError(t, form.Close())
		req, err := http.NewRequest(http.MethodPost, s.url+"/graphql", &body)
		require.NoError(t, err)
		req.Header = header.Clone()
		req.Header.Set("Content-Type", form.FormDataContentType())
		return doGraphQL(t, req)
	}

	requireRefused(t, post(anonymous()))
	s.requireUnchanged(t)

	// The same request with an identity succeeds, so it was well formed.
	requireSucceeded(t, post(bearer(s.loginAdmin(t).AccessToken)))
	var live models.Project
	require.NoError(t, s.db.First(&live, "id = ?", s.live.ID).Error)
	assert.Equal(t, "Renamed show", live.Name)
}

func TestGraphQLServer_AuthOn_GETMutationRefused(t *testing.T) {
	s := startAuthServer(t, true)
	// The GET transport refuses every mutation before the gate sees it, even with
	// an identity or for a field that the gate would allow.
	for _, tc := range []struct {
		name   string
		header http.Header
		query  string
	}{
		{"pre_auth_field", anonymous(), `mutation{login(email:"` + testAdminEmail + `",password:"` + testAdminPassword + `"){accessToken}}`},
		{"admin", bearer(s.loginAdmin(t).AccessToken), `mutation{deleteProject(id:"` + s.live.ID + `")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, s.url+"/graphql?query="+url.QueryEscape(tc.query), nil)
			require.NoError(t, err)
			req.Header = tc.header
			res := doGraphQL(t, req)
			assert.Equal(t, http.StatusNotAcceptable, res.Status, res.Body)
			assert.Equal(t, []string{"GET requests only allow query operations"}, res.messages(), res.Body)
		})
	}
	s.requireUnchanged(t)
}

func TestGraphQLServer_AuthOff_AnonymousAllowed(t *testing.T) {
	s := startAuthServer(t, false)

	// Each operation's effect on the database or its answer.
	check := map[string]func(t *testing.T, res serverResponse){
		"createLook": func(t *testing.T, _ serverResponse) {
			assert.EqualValues(t, 2, s.lookCount(t))
		},
		"updateProject": func(t *testing.T, _ serverResponse) {
			var live models.Project
			require.NoError(t, s.db.First(&live, "id = ?", s.live.ID).Error)
			assert.Equal(t, "Renamed show", live.Name)
		},
		"projectsByIds": func(t *testing.T, res serverResponse) {
			assert.Contains(t, res.Body, s.live.ID)
		},
		"deleteProject": func(t *testing.T, _ serverResponse) {
			var live models.Project
			require.NoError(t, s.db.First(&live, "id = ?", s.live.ID).Error)
			assert.NotNil(t, live.DeletedAt)
		},
		"deletedProjects": func(t *testing.T, res serverResponse) {
			assert.Contains(t, res.Body, s.live.ID)
			assert.Contains(t, res.Body, s.deleted.ID)
		},
		"permanentlyDeleteProject": func(t *testing.T, _ serverResponse) {
			assert.Zero(t, countWhere(t, s.db, "SELECT COUNT(*) FROM projects WHERE id = ?", s.deleted.ID))
		},
	}
	for _, op := range s.projectOperations() {
		t.Run(op.name, func(t *testing.T) {
			res := s.post(t, anonymous(), op.query, op.variables)
			requireSucceeded(t, res)
			require.Contains(t, check, op.name)
			check[op.name](t, res)
		})
	}

	t.Run("websocket", func(t *testing.T) {
		requireStatusDelivered(t, s.subscribeGlobalPlayback(t, nil))
	})
}

func TestGraphQLServer_HealthProbe(t *testing.T) {
	for name, authEnabled := range map[string]bool{"auth_on": true, "auth_off": false} {
		t.Run(name, func(t *testing.T) {
			s := startAuthServer(t, authEnabled)
			res := s.post(t, anonymous(), `{__typename}`, nil)
			requireSucceeded(t, res)
			assert.JSONEq(t, `{"__typename":"Query"}`, string(res.Data))
		})
	}
}
