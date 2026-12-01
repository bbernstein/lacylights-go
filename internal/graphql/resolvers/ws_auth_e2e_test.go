package resolvers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/lucsky/cuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
	"github.com/bbernstein/lacylights-go/internal/middleware"
	"github.com/bbernstein/lacylights-go/internal/services/pubsub"
)

// wsMessage is a graphql-transport-ws protocol message.
type wsMessage struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// subscribePreviewProject opens a graphql-transport-ws connection with the
// given connectionParams, subscribes to previewSessionUpdated(projectID)
// { id project { id } }, publishes preview updates until one arrives, and
// returns that first operation message.
func subscribePreviewProject(t *testing.T, r *Resolver, url, projectID string, params map[string]any) wsMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{Subprotocols: []string{"graphql-transport-ws"}})
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()

	require.NoError(t, wsjson.Write(ctx, conn, map[string]any{"type": "connection_init", "payload": params}))
	var ack wsMessage
	require.NoError(t, wsjson.Read(ctx, conn, &ack))
	require.Equal(t, "connection_ack", ack.Type, "connection must be accepted (auth never rejects at init)")

	require.NoError(t, wsjson.Write(ctx, conn, map[string]any{
		"id":   "1",
		"type": "subscribe",
		"payload": map[string]any{
			"query":     `subscription($p: ID!) { previewSessionUpdated(projectId: $p) { id project { id } } }`,
			"variables": map[string]any{"p": projectID},
		},
	}))

	got := make(chan wsMessage, 1)
	go func() {
		for {
			var msg wsMessage
			if err := wsjson.Read(ctx, conn, &msg); err != nil {
				return
			}
			if msg.Type == "ping" || msg.Type == "pong" || msg.Type == "ka" {
				continue
			}
			got <- msg
			return
		}
	}()

	// The subscription registers asynchronously; publish until it delivers.
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		r.PubSub.Publish(pubsub.TopicPreviewSession, projectID,
			&models.PreviewSession{ID: "ps-ws", ProjectID: projectID, IsActive: true})
		select {
		case msg := <-got:
			return msg
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("timed out waiting for a previewSessionUpdated message")
		}
	}
}

// TestWebsocketAuth_PreviewSessionUpdated_EndToEnd drives a real gqlgen
// server (WebSocket transport + AuthMiddleware, auth enabled) the way the fe's
// Apollo graphql-ws link does: credentials only in connectionParams
// ({authorization: "Bearer <token>" | "", "X-Device-Fingerprint": <id>}),
// since browsers cannot set headers on the upgrade and the fe's
// lacylights_token cookie is only a "1" flag. The PreviewSession.project
// back-reference (tenant-checked since go#123) must resolve for a group
// member, a group device and must be refused for outsiders and anonymous
// connections.
func TestWebsocketAuth_PreviewSessionUpdated_EndToEnd(t *testing.T) {
	_, r, cleanup := testSetup(t)
	defer cleanup()

	authService, err := auth.NewService(auth.Config{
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
	})
	require.NoError(t, err)
	r.SetAuthService(authService)

	f := seedTenantFixtures(t, r)
	bg := context.Background()

	member, err := authService.Register(bg, auth.RegisterInput{Email: "wsmember@test.com", Password: "password123"}, nil, nil)
	require.NoError(t, err)
	require.NoError(t, r.db.Create(&models.UserGroupMember{ID: cuid.New(), UserID: member.User.ID, GroupID: f.g1, Role: "MEMBER"}).Error)

	outsider, err := authService.Register(bg, auth.RegisterInput{Email: "wsoutsider@test.com", Password: "password123"}, nil, nil)
	require.NoError(t, err)

	device := &models.Device{
		ID: cuid.New(), Fingerprint: "ws-e2e-fp", Name: "Booth tablet",
		Status: models.DeviceStatusApproved, Permissions: models.DevicePermissionsOperator,
	}
	require.NoError(t, r.db.Create(device).Error)
	require.NoError(t, r.db.Create(&models.DeviceGroupMember{ID: cuid.New(), DeviceID: device.ID, GroupID: f.g1}).Error)

	mw := middleware.NewAuthMiddlewareWithDB(authService, r.db)
	srv := handler.New(generated.NewExecutableSchema(generated.Config{Resolvers: r}))
	srv.AddTransport(transport.Websocket{
		InitFunc:              mw.WebsocketInitFunc(),
		KeepAlivePingInterval: 10 * time.Second,
	})
	ts := httptest.NewServer(mw.Authenticate(srv))
	defer ts.Close()
	url := "ws" + strings.TrimPrefix(ts.URL, "http")

	projectIDOf := func(t *testing.T, msg wsMessage) string {
		t.Helper()
		require.Equal(t, "next", msg.Type, "payload: %s", msg.Payload)
		var p struct {
			Data struct {
				PreviewSessionUpdated struct {
					Project struct {
						ID string `json:"id"`
					} `json:"project"`
				} `json:"previewSessionUpdated"`
			} `json:"data"`
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		require.NoError(t, json.Unmarshal(msg.Payload, &p))
		require.Empty(t, p.Errors)
		return p.Data.PreviewSessionUpdated.Project.ID
	}

	t.Run("member_token_in_connectionParams", func(t *testing.T) {
		msg := subscribePreviewProject(t, r, url, f.p1.ID, map[string]any{"authorization": "Bearer " + member.AccessToken})
		assert.Equal(t, f.p1.ID, projectIDOf(t, msg))
	})

	t.Run("device_fingerprint_in_connectionParams", func(t *testing.T) {
		msg := subscribePreviewProject(t, r, url, f.p1.ID, map[string]any{
			"authorization":        "",
			"X-Device-Fingerprint": device.Fingerprint,
		})
		assert.Equal(t, f.p1.ID, projectIDOf(t, msg))
	})

	t.Run("outsider_token_not_authorized", func(t *testing.T) {
		msg := subscribePreviewProject(t, r, url, f.p1.ID, map[string]any{"authorization": "Bearer " + outsider.AccessToken})
		assert.Contains(t, string(msg.Payload), "not authorized")
	})

	t.Run("no_credentials_not_authenticated", func(t *testing.T) {
		msg := subscribePreviewProject(t, r, url, f.p1.ID, map[string]any{"authorization": ""})
		assert.Contains(t, string(msg.Payload), "not authenticated")
	})
}
