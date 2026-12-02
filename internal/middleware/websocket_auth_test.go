package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/auth/session"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"gorm.io/gorm"
)

// wsTestToken creates a session row and returns a valid access token for it.
func wsTestToken(t *testing.T, svc *auth.Service, db *gorm.DB, sessionID, userID, email, role string) string {
	t.Helper()
	createTestSession(t, db, sessionID, userID)
	pair, err := svc.JWTService().GenerateTokenPair(userID, email, role, sessionID)
	if err != nil {
		t.Fatalf("failed to generate token pair: %v", err)
	}
	return pair.AccessToken
}

// upgradeContext runs Authenticate on a WebSocket upgrade request and returns
// the context the GraphQL WebSocket transport would hand to its InitFunc.
func upgradeContext(t *testing.T, mw *AuthMiddleware, prepare func(r *http.Request)) context.Context {
	t.Helper()
	var ctx context.Context
	req := httptest.NewRequest("GET", "/graphql", nil)
	req.RemoteAddr = "10.0.0.7:5555"
	if prepare != nil {
		prepare(req)
	}
	mw.Authenticate(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctx = r.Context()
	})).ServeHTTP(httptest.NewRecorder(), req)
	if ctx == nil {
		t.Fatal("Authenticate did not call the next handler")
	}
	return ctx
}

// waitForDeviceLastSeen polls until the asynchronous last-seen update has run.
func waitForDeviceLastSeen(t *testing.T, db *gorm.DB, deviceID string) models.Device {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var d models.Device
		if err := db.First(&d, "id = ?", deviceID).Error; err != nil {
			t.Fatalf("failed to fetch device: %v", err)
		}
		if d.LastSeenAt != nil {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatal("device last_seen_at was never updated")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWebsocketInitFunc_AuthenticatesFromConnectionParams(t *testing.T) {
	svc, db := createTestAuthServiceWithDB(t, true)
	mw := NewAuthMiddleware(svc)
	token := wsTestToken(t, svc, db, "ws-sess", "ws-user", "ws@example.com", "USER")

	ctx, ack, err := mw.WebsocketInitFunc()(context.Background(), transport.InitPayload{
		"authorization": "Bearer " + token,
	})
	if err != nil {
		t.Fatalf("InitFunc must never reject a connection, got %v", err)
	}
	if ack != nil {
		t.Errorf("expected no connection_ack payload, got %v", *ack)
	}
	sess := GetSessionFromContext(ctx)
	if sess == nil || sess.UserID != "ws-user" || sess.SessionID != "ws-sess" {
		t.Fatalf("expected session for ws-user, got %+v", sess)
	}
	if GetUserIDFromContext(ctx) != "ws-user" || GetUserEmailFromContext(ctx) != "ws@example.com" || GetUserRoleFromContext(ctx) != "USER" {
		t.Errorf("user context not set: id=%q email=%q role=%q",
			GetUserIDFromContext(ctx), GetUserEmailFromContext(ctx), GetUserRoleFromContext(ctx))
	}
}

func TestAuthenticateConnectionParams_AuthDisabled(t *testing.T) {
	svc, db := createTestAuthServiceWithDB(t, false)
	mw := NewAuthMiddlewareWithDB(svc, db)
	base := context.WithValue(context.Background(), ContextKeyUserRole, "sentinel")

	ctx := mw.AuthenticateConnectionParams(base, map[string]any{"authorization": "Bearer whatever"})
	if ctx != base {
		t.Error("expected the context to be returned unchanged when auth is disabled")
	}
}

func TestAuthenticateConnectionParams_TokenKeys(t *testing.T) {
	svc, db := createTestAuthServiceWithDB(t, true)
	mw := NewAuthMiddleware(svc)
	token := wsTestToken(t, svc, db, "keys-sess", "keys-user", "k@example.com", "USER")

	cases := []struct {
		name   string
		params map[string]any
		want   bool
	}{
		{"canonical key", map[string]any{"Authorization": "Bearer " + token}, true},
		{"lower-case key (graphql-ws / fe)", map[string]any{"authorization": "Bearer " + token}, true},
		{"empty canonical falls back to lower-case", map[string]any{"Authorization": "", "authorization": "Bearer " + token}, true},
		{"no Bearer scheme", map[string]any{"authorization": token}, false},
		{"non-string value", map[string]any{"authorization": 42}, false},
		{"empty value (fe without a token)", map[string]any{"authorization": ""}, false},
		{"invalid token", map[string]any{"authorization": "Bearer not-a-jwt"}, false},
		{"nil payload", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := mw.AuthenticateConnectionParams(context.Background(), tc.params)
			if got := GetSessionFromContext(ctx) != nil; got != tc.want {
				t.Errorf("authenticated = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAuthenticateConnectionParams_RevokedSession(t *testing.T) {
	svc, db := createTestAuthServiceWithDB(t, true)
	mw := NewAuthMiddleware(svc)
	token := wsTestToken(t, svc, db, "gone-sess", "gone-user", "g@example.com", "USER")
	if err := db.Delete(&models.Session{}, "id = ?", "gone-sess").Error; err != nil {
		t.Fatalf("failed to revoke session: %v", err)
	}

	ctx := mw.AuthenticateConnectionParams(context.Background(), map[string]any{"authorization": "Bearer " + token})
	if GetSessionFromContext(ctx) != nil {
		t.Error("a revoked session must not authenticate the connection")
	}
}

func TestAuthenticateConnectionParams_LoadsUserGroups(t *testing.T) {
	svc, db := createTestAuthServiceWithDeviceAuth(t, true, true)
	mw := NewAuthMiddlewareWithDB(svc, db)
	token := wsTestToken(t, svc, db, "grp-sess", "grp-user", "grp@example.com", "USER")
	ensureTestGroups(t, db, "group-ws") // parent row (foreign keys are enforced)
	if err := db.Create(&models.UserGroupMember{ID: "ugm-ws", UserID: "grp-user", GroupID: "group-ws", Role: "MEMBER"}).Error; err != nil {
		t.Fatalf("failed to create membership: %v", err)
	}

	ctx := mw.AuthenticateConnectionParams(context.Background(), map[string]any{"authorization": "Bearer " + token})
	if !IsGroupMember(ctx, "group-ws") {
		t.Error("expected the connection's user groups to be loaded")
	}
}

func TestAuthenticateConnectionParams_DeviceFingerprint(t *testing.T) {
	svc, db := createTestAuthServiceWithDeviceAuth(t, true, true)
	mw := NewAuthMiddlewareWithDB(svc, db)
	defaultUser := "dev-default-user"
	// Parent rows for the device and its membership (foreign keys are enforced).
	ensureTestUser(t, db, defaultUser)
	ensureTestGroups(t, db, "group-dev")
	device := &models.Device{
		ID: "ws-dev", Fingerprint: "ws-fp", Name: "WS Device",
		Status: models.DeviceStatusApproved, Permissions: models.DevicePermissionsOperator,
		DefaultUserID: &defaultUser,
	}
	if err := db.Create(device).Error; err != nil {
		t.Fatalf("failed to create device: %v", err)
	}
	if err := db.Create(&models.DeviceGroupMember{ID: "dgm-ws", DeviceID: "ws-dev", GroupID: "group-dev"}).Error; err != nil {
		t.Fatalf("failed to create device membership: %v", err)
	}

	for _, key := range []string{"X-Device-Fingerprint", "x-device-fingerprint"} {
		t.Run(key, func(t *testing.T) {
			ctx := mw.AuthenticateConnectionParams(context.Background(), map[string]any{
				"authorization": "", // what the fe sends when it has no token
				key:             "ws-fp",
			})
			if d := GetDeviceFromContext(ctx); d == nil || d.ID != "ws-dev" {
				t.Fatalf("expected device ws-dev in context, got %+v", d)
			}
			if GetDevicePermissionsFromContext(ctx) != models.DevicePermissionsOperator {
				t.Errorf("permissions = %q", GetDevicePermissionsFromContext(ctx))
			}
			if GetUserRoleFromContext(ctx) != "OPERATOR" {
				t.Errorf("fallback role = %q, want OPERATOR", GetUserRoleFromContext(ctx))
			}
			if GetUserIDFromContext(ctx) != defaultUser {
				t.Errorf("fallback user = %q, want %q", GetUserIDFromContext(ctx), defaultUser)
			}
			if !IsGroupMember(ctx, "group-dev") {
				t.Error("expected device groups as the fallback identity")
			}
			if GetSessionFromContext(ctx) != nil {
				t.Error("device auth must not create a session")
			}
		})
	}

	t.Run("pending device ignored", func(t *testing.T) {
		createTestDevice(t, db, "ws-dev-pending", "ws-fp-pending", models.DeviceStatusPending, models.DevicePermissionsOperator)
		ctx := mw.AuthenticateConnectionParams(context.Background(), map[string]any{"X-Device-Fingerprint": "ws-fp-pending"})
		if GetDeviceFromContext(ctx) != nil || GetUserRoleFromContext(ctx) != "" {
			t.Error("a pending device must not authenticate the connection")
		}
	})
}

func TestAuthenticateConnectionParams_JWTPriorityOverDevice(t *testing.T) {
	svc, db := createTestAuthServiceWithDeviceAuth(t, true, true)
	mw := NewAuthMiddlewareWithDB(svc, db)
	createTestDevice(t, db, "prio-dev", "prio-fp", models.DeviceStatusApproved, models.DevicePermissionsOperator)
	token := wsTestToken(t, svc, db, "prio-sess", "prio-user", "p@example.com", "ADMIN")

	ctx := mw.AuthenticateConnectionParams(context.Background(), map[string]any{
		"authorization":        "Bearer " + token,
		"X-Device-Fingerprint": "prio-fp",
	})
	if GetUserIDFromContext(ctx) != "prio-user" || GetUserRoleFromContext(ctx) != "ADMIN" {
		t.Errorf("JWT identity must win: user=%q role=%q", GetUserIDFromContext(ctx), GetUserRoleFromContext(ctx))
	}
	if d := GetDeviceFromContext(ctx); d == nil || d.ID != "prio-dev" {
		t.Error("device context must still be set alongside the JWT user")
	}
}

// TestAuthenticateConnectionParams_LayersOnUpgradeContext covers the two
// sources together: the upgrade request (cookie / headers, via Authenticate)
// and the connection_init payload.
func TestAuthenticateConnectionParams_LayersOnUpgradeContext(t *testing.T) {
	svc, db := createTestAuthServiceWithDeviceAuth(t, true, true)
	mw := NewAuthMiddlewareWithDB(svc, db)
	cookieToken := wsTestToken(t, svc, db, "cookie-sess", "cookie-user", "c@example.com", "USER")
	paramToken := wsTestToken(t, svc, db, "param-sess", "param-user", "pp@example.com", "ADMIN")
	createTestDevice(t, db, "layer-dev", "layer-fp", models.DeviceStatusApproved, models.DevicePermissionsAdmin)

	withCookie := func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "lacylights_token", Value: cookieToken})
	}

	t.Run("upgrade cookie authenticates when the payload has no token", func(t *testing.T) {
		ctx := mw.AuthenticateConnectionParams(upgradeContext(t, mw, withCookie), map[string]any{"authorization": ""})
		if GetUserIDFromContext(ctx) != "cookie-user" {
			t.Errorf("user = %q, want cookie-user", GetUserIDFromContext(ctx))
		}
	})

	t.Run("invalid payload token keeps the upgrade identity", func(t *testing.T) {
		ctx := mw.AuthenticateConnectionParams(upgradeContext(t, mw, withCookie), map[string]any{"authorization": "Bearer bogus"})
		if GetUserIDFromContext(ctx) != "cookie-user" {
			t.Errorf("user = %q, want cookie-user", GetUserIDFromContext(ctx))
		}
	})

	t.Run("valid payload token takes precedence over the upgrade cookie", func(t *testing.T) {
		ctx := mw.AuthenticateConnectionParams(upgradeContext(t, mw, withCookie), map[string]any{"authorization": "Bearer " + paramToken})
		if GetUserIDFromContext(ctx) != "param-user" || GetUserRoleFromContext(ctx) != "ADMIN" {
			t.Errorf("user=%q role=%q, want param-user/ADMIN", GetUserIDFromContext(ctx), GetUserRoleFromContext(ctx))
		}
	})

	t.Run("payload device does not replace an upgrade user", func(t *testing.T) {
		ctx := mw.AuthenticateConnectionParams(upgradeContext(t, mw, withCookie), map[string]any{"X-Device-Fingerprint": "layer-fp"})
		if GetUserIDFromContext(ctx) != "cookie-user" || GetUserRoleFromContext(ctx) != "USER" {
			t.Errorf("user=%q role=%q, want cookie-user/USER (device must not override)", GetUserIDFromContext(ctx), GetUserRoleFromContext(ctx))
		}
		if d := GetDeviceFromContext(ctx); d == nil || d.ID != "layer-dev" {
			t.Error("device context must still be set")
		}
	})

	t.Run("payload device without a default user clears the upgrade device's user", func(t *testing.T) {
		upgradeUser := "upgrade-default-user"
		ensureTestUser(t, db, upgradeUser) // parent row (foreign keys are enforced)
		upgradeDevice := &models.Device{
			ID: "upgrade-dev", Fingerprint: "upgrade-fp", Name: "Upgrade Device",
			Status: models.DeviceStatusApproved, Permissions: models.DevicePermissionsAdmin,
			DefaultUserID: &upgradeUser,
		}
		if err := db.Create(upgradeDevice).Error; err != nil {
			t.Fatalf("failed to create device: %v", err)
		}
		createTestDevice(t, db, "init-dev", "init-fp", models.DeviceStatusApproved, models.DevicePermissionsReadOnly)
		withUpgradeDevice := func(r *http.Request) { r.Header.Set("X-Device-Fingerprint", "upgrade-fp") }

		upgradeCtx := upgradeContext(t, mw, withUpgradeDevice)
		if GetUserIDFromContext(upgradeCtx) != upgradeUser {
			t.Fatalf("precondition: upgrade user = %q, want %q", GetUserIDFromContext(upgradeCtx), upgradeUser)
		}
		ctx := mw.AuthenticateConnectionParams(upgradeCtx, map[string]any{"X-Device-Fingerprint": "init-fp"})
		if d := GetDeviceFromContext(ctx); d == nil || d.ID != "init-dev" {
			t.Fatalf("expected device init-dev in context, got %+v", d)
		}
		if GetUserRoleFromContext(ctx) != "USER" {
			t.Errorf("role = %q, want USER (init-dev's)", GetUserRoleFromContext(ctx))
		}
		if got := GetUserIDFromContext(ctx); got != "" {
			t.Errorf("user = %q, want none: upgrade-dev's default user must not act for init-dev", got)
		}
	})

	t.Run("payload device records the upgrade client address", func(t *testing.T) {
		// A device no earlier subtest touched: layer-dev's address was already
		// written on the JWT path above, which would mask a regression on the
		// device-fallback path.
		createTestDevice(t, db, "addr-dev", "addr-fp", models.DeviceStatusApproved, models.DevicePermissionsOperator)
		_ = mw.AuthenticateConnectionParams(upgradeContext(t, mw, nil), map[string]any{"X-Device-Fingerprint": "addr-fp"})
		d := waitForDeviceLastSeen(t, db, "addr-dev")
		if d.LastIPAddress == nil || *d.LastIPAddress != "10.0.0.7:5555" {
			t.Errorf("LastIPAddress = %v, want 10.0.0.7:5555", d.LastIPAddress)
		}
	})
}

func TestUpdateDeviceLastSeen_EmptyAddressKeepsLastIP(t *testing.T) {
	svc, db := createTestAuthServiceWithDeviceAuth(t, true, true)
	mw := NewAuthMiddlewareWithDB(svc, db)
	ip := "192.168.1.50"
	device := &models.Device{
		ID: "keep-ip", Fingerprint: "keep-ip-fp", Name: "Keep IP",
		Status: models.DeviceStatusApproved, Permissions: models.DevicePermissionsOperator,
		LastIPAddress: &ip,
	}
	if err := db.Create(device).Error; err != nil {
		t.Fatalf("failed to create device: %v", err)
	}

	// A connection_init without a recorded upgrade address.
	ctx := mw.AuthenticateConnectionParams(context.Background(), map[string]any{"X-Device-Fingerprint": "keep-ip-fp"})
	if GetDeviceFromContext(ctx) == nil {
		t.Fatal("expected device in context")
	}
	d := waitForDeviceLastSeen(t, db, "keep-ip")
	if d.LastIPAddress == nil || *d.LastIPAddress != ip {
		t.Errorf("LastIPAddress = %v, want the previous %s", d.LastIPAddress, ip)
	}
}

func TestAuthenticate_StoresRemoteAddr(t *testing.T) {
	svc := createTestAuthService(t, true)
	mw := NewAuthMiddleware(svc)
	ctx := upgradeContext(t, mw, nil)
	if got, _ := ctx.Value(contextKeyRemoteAddr).(string); got != "10.0.0.7:5555" {
		t.Errorf("remote addr in context = %q, want 10.0.0.7:5555", got)
	}
	// The existing session key type is unaffected.
	if _, ok := ctx.Value(ContextKeySession).(*session.CachedSession); ok {
		t.Error("no session expected without credentials")
	}
}
