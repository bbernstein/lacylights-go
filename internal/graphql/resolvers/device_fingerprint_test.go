package resolvers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

// TestDeviceFingerprint_Visibility checks who sees the real Device.fingerprint
// when auth is on: system admins and the device itself. Everyone else gets the
// mask, and nobody gets an error (the field is non-null in the schema).
func TestDeviceFingerprint_Visibility(t *testing.T) {
	resolver, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()

	// createDeviceContext identifies the caller as this same device ID.
	device := &models.Device{ID: "test-device-id", Fingerprint: "real-fp"}
	otherDevice := &models.Device{ID: "other-device", Fingerprint: "other-fp"}

	// A signed-in USER whose request also carries an approved ADMIN device.
	// The role comes from the user, so it stays USER.
	userWithAdminDevice := context.WithValue(
		createUserContext("u", "u@test.com"),
		middleware.ContextKeyDevice,
		&models.Device{
			ID:          "test-device-id",
			Status:      models.DeviceStatusApproved,
			Permissions: models.DevicePermissionsAdmin,
		},
	)

	tests := []struct {
		name   string
		ctx    context.Context
		device *models.Device
		want   string
	}{
		{"anonymous", context.Background(), device, "********"},
		{"user", createUserContext("u", "u@test.com"), device, "********"},
		{"group member", createMemberContext("u", "u@test.com", "g"), device, "********"},
		{"group admin", createGroupAdminContext("u", "u@test.com", "g"), device, "********"},
		{"system admin", createAdminContext(), device, "real-fp"},
		{"operator device, itself", createDeviceContext(models.DevicePermissionsOperator), device, "real-fp"},
		{"read-only device, itself", createDeviceContext(models.DevicePermissionsReadOnly), device, "real-fp"},
		{"operator device, other device", createDeviceContext(models.DevicePermissionsOperator), otherDevice, "********"},
		{"admin device, other device", createDeviceContext(models.DevicePermissionsAdmin), otherDevice, "other-fp"},
		{"user plus admin device, other device", userWithAdminDevice, otherDevice, "********"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolver.Device().Fingerprint(tt.ctx, tt.device)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestDeviceFingerprint_AuthOff checks that the real value is returned when auth
// is off, both with no auth service and with a disabled one (as in production).
func TestDeviceFingerprint_AuthOff(t *testing.T) {
	device := &models.Device{ID: "test-device-id", Fingerprint: "real-fp"}

	t.Run("no auth service", func(t *testing.T) {
		resolver, cleanup := setupGroupAdminTestResolver(t, false)
		defer cleanup()
		require.Nil(t, resolver.AuthService)

		got, err := resolver.Device().Fingerprint(context.Background(), device)
		require.NoError(t, err)
		assert.Equal(t, "real-fp", got)
	})

	t.Run("auth service disabled", func(t *testing.T) {
		resolver, cleanup := setupGroupAdminTestResolver(t, false)
		defer cleanup()

		authService, err := auth.NewService(auth.Config{
			DB:                   resolver.db,
			JWTSecret:            "test-secret-key-at-least-32-bytes",
			JWTIssuer:            "test",
			JWTAccessTokenTTL:    15 * time.Minute,
			JWTRefreshTokenTTL:   7 * 24 * time.Hour,
			SessionDurationHours: 168,
			CacheMaxSize:         1000,
			CacheTTL:             5 * time.Minute,
			PasswordMinLength:    8,
			Enabled:              false,
			DeviceAuthEnabled:    true,
		})
		require.NoError(t, err)
		resolver.SetAuthService(authService)

		got, err := resolver.Device().Fingerprint(context.Background(), device)
		require.NoError(t, err)
		assert.Equal(t, "real-fp", got)
	})
}

// fingerprintDevice and the types below decode the responses of the end-to-end
// tests. Each field is filled only when the query selects it.
type fingerprintDevice struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Fingerprint string             `json:"fingerprint"`
	Groups      []fingerprintGroup `json:"groups"`
}

type fingerprintGroup struct {
	ID      string              `json:"id"`
	Devices []fingerprintDevice `json:"devices"`
}

type fingerprintProject struct {
	ID    string            `json:"id"`
	Group *fingerprintGroup `json:"group"`
}

type fingerprintResult struct {
	Status  string             `json:"status"`
	Success bool               `json:"success"`
	Device  *fingerprintDevice `json:"device"`
}

type fingerprintData struct {
	UserGroup     *fingerprintGroup    `json:"userGroup"`
	MyGroups      []fingerprintGroup   `json:"myGroups"`
	Projects      []fingerprintProject `json:"projects"`
	MyInvitations []struct {
		Group fingerprintGroup `json:"group"`
	} `json:"myInvitations"`
	Devices                  []fingerprintDevice `json:"devices"`
	PendingDevices           []fingerprintDevice `json:"pendingDevices"`
	Device                   *fingerprintDevice  `json:"device"`
	UpdateDevice             *fingerprintDevice  `json:"updateDevice"`
	CheckDevice              *fingerprintResult  `json:"checkDevice"`
	CheckDeviceAuthorization *fingerprintResult  `json:"checkDeviceAuthorization"`
	RegisterDevice           *fingerprintResult  `json:"registerDevice"`
	PreviewSessionUpdated    *struct {
		Project *fingerprintProject `json:"project"`
	} `json:"previewSessionUpdated"`
}

type fingerprintResponse struct {
	Data   fingerprintData `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// deviceFingerprintEnv is a GraphQL server with auth on, real auth middleware,
// and four devices that all belong to group g1 (the owner of project p1).
type deviceFingerprintEnv struct {
	r      *Resolver
	url    string
	g1, p1 string

	memberToken  string // member of g1
	adminToken   string // system admin
	inviteeToken string // not a member of g1; has a pending invitation to it

	adminDev   *models.Device // APPROVED, ADMIN
	opDev      *models.Device // APPROVED, OPERATOR
	pendingDev *models.Device // PENDING, READ_ONLY
	revokedDev *models.Device // REVOKED, OPERATOR
}

func newDeviceFingerprintServer(t *testing.T) *deviceFingerprintEnv {
	t.Helper()
	ctx := context.Background()

	r, cleanup := setupDeviceAuthTestResolver(t, true, true)
	t.Cleanup(cleanup)
	f := seedTenantFixtures(t, r)
	env := &deviceFingerprintEnv{r: r, g1: f.g1, p1: f.p1.ID}

	const password = "password123"
	register := func(email string) *auth.AuthResult {
		t.Helper()
		res, err := r.AuthService.Register(ctx, auth.RegisterInput{Email: email, Password: password}, nil, nil)
		require.NoError(t, err)
		return res
	}

	member := register("fp-member@test.com")
	env.memberToken = member.AccessToken
	require.NoError(t, r.db.Create(&models.UserGroupMember{
		ID: cuid.New(), UserID: member.User.ID, GroupID: f.g1, Role: "MEMBER",
	}).Error)

	// Log in after the role change, so the token carries the ADMIN role.
	admin := register("fp-admin@test.com")
	require.NoError(t, r.db.Model(&models.User{}).Where("id = ?", admin.User.ID).Update("role", "ADMIN").Error)
	login, err := r.AuthService.Login(ctx, "fp-admin@test.com", password, nil, nil)
	require.NoError(t, err)
	env.adminToken = login.AccessToken

	invitee := register("fp-invitee@test.com")
	env.inviteeToken = invitee.AccessToken
	require.NoError(t, r.db.Create(&models.GroupInvitation{
		ID: cuid.New(), GroupID: f.g1, Email: invitee.User.Email, InvitedByID: admin.User.ID,
		Role: "MEMBER", Status: models.InvitationStatusPending, ExpiresAt: time.Now().Add(24 * time.Hour),
	}).Error)

	newDevice := func(name, status, permissions string) *models.Device {
		t.Helper()
		d := createTestDevice(t, r, name)
		require.NoError(t, r.db.Model(d).Updates(map[string]any{"status": status, "permissions": permissions}).Error)
		require.NoError(t, r.db.Create(&models.DeviceGroupMember{ID: cuid.New(), DeviceID: d.ID, GroupID: f.g1}).Error)
		return d
	}
	env.adminDev = newDevice("Admin device", models.DeviceStatusApproved, models.DevicePermissionsAdmin)
	env.opDev = newDevice("Operator device", models.DeviceStatusApproved, models.DevicePermissionsOperator)
	env.pendingDev = newDevice("Pending device", models.DeviceStatusPending, models.DevicePermissionsReadOnly)
	env.revokedDev = newDevice("Revoked device", models.DeviceStatusRevoked, models.DevicePermissionsOperator)

	mw := middleware.NewAuthMiddlewareWithDB(r.AuthService, r.db)
	srv := handler.New(generated.NewExecutableSchema(generated.Config{Resolvers: r}))
	srv.AddTransport(transport.Websocket{InitFunc: mw.WebsocketInitFunc()})
	srv.AddTransport(transport.POST{})
	ts := httptest.NewServer(mw.Authenticate(srv))
	t.Cleanup(ts.Close)
	env.url = ts.URL

	return env
}

// post sends a GraphQL request over HTTP and returns its data and error messages.
// The token and the device header are sent only when they are not empty.
func (e *deviceFingerprintEnv) post(t *testing.T, query, token, fingerprintHeader string) (fingerprintData, []string) {
	t.Helper()
	body, err := json.Marshal(map[string]string{"query": query})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.url, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if fingerprintHeader != "" {
		req.Header.Set("X-Device-Fingerprint", fingerprintHeader)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()

	var decoded fingerprintResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&decoded))
	var messages []string
	for _, gqlErr := range decoded.Errors {
		messages = append(messages, gqlErr.Message)
	}
	return decoded.Data, messages
}

// subscribe opens a graphql-transport-ws connection with the given
// connection_init payload, subscribes to the devices of project p1's group, and
// publishes preview updates until one message arrives. It returns that group.
func (e *deviceFingerprintEnv) subscribe(t *testing.T, params map[string]any) *fingerprintGroup {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.url, "http"),
		&websocket.DialOptions{Subprotocols: []string{"graphql-transport-ws"}})
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()

	require.NoError(t, wsjson.Write(ctx, conn, map[string]any{"type": "connection_init", "payload": params}))
	var ack wsMessage
	require.NoError(t, wsjson.Read(ctx, conn, &ack))
	require.Equal(t, "connection_ack", ack.Type)

	require.NoError(t, wsjson.Write(ctx, conn, map[string]any{
		"id":   "1",
		"type": "subscribe",
		"payload": map[string]any{
			"query": `subscription($p: ID!) {
				previewSessionUpdated(projectId: $p) { project { group { devices { id fingerprint } } } }
			}`,
			"variables": map[string]any{"p": e.p1},
		},
	}))

	got := make(chan wsMessage, 1)
	readErr := make(chan error, 1)
	go func() {
		for {
			var msg wsMessage
			if err := wsjson.Read(ctx, conn, &msg); err != nil {
				readErr <- err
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
		e.r.PubSub.Publish(pubsub.TopicPreviewSession, e.p1,
			&models.PreviewSession{ID: "ps-fp", ProjectID: e.p1, IsActive: true})
		select {
		case msg := <-got:
			require.Equal(t, "next", msg.Type, "payload: %s", msg.Payload)
			var decoded fingerprintResponse
			require.NoError(t, json.Unmarshal(msg.Payload, &decoded))
			require.Empty(t, decoded.Errors)
			require.NotNil(t, decoded.Data.PreviewSessionUpdated)
			require.NotNil(t, decoded.Data.PreviewSessionUpdated.Project)
			require.NotNil(t, decoded.Data.PreviewSessionUpdated.Project.Group)
			return decoded.Data.PreviewSessionUpdated.Project.Group
		case err := <-readErr:
			t.Fatalf("websocket read: %v", err)
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("timed out waiting for a previewSessionUpdated message")
		}
	}
}

// groupDevices are the four devices of group g1.
func (e *deviceFingerprintEnv) groupDevices() []*models.Device {
	return []*models.Device{e.adminDev, e.opDev, e.pendingDev, e.revokedDev}
}

// assertGroupDevices checks that got is exactly the four devices of g1, and that
// only the devices in unmasked show their real fingerprint.
func (e *deviceFingerprintEnv) assertGroupDevices(t *testing.T, got []fingerprintDevice, unmasked ...*models.Device) {
	t.Helper()
	want := make(map[string]string)
	for _, d := range e.groupDevices() {
		want[d.ID] = "********"
	}
	for _, d := range unmasked {
		want[d.ID] = d.Fingerprint
	}
	seen := make(map[string]string)
	for _, d := range got {
		seen[d.ID] = d.Fingerprint
	}
	assert.Len(t, got, len(want))
	assert.Equal(t, want, seen)
}

// assertDevice checks one returned device against the expected fingerprint.
func assertDevice(t *testing.T, got *fingerprintDevice, id, want string) {
	t.Helper()
	require.NotNil(t, got)
	assert.Equal(t, id, got.ID)
	assert.Equal(t, want, got.Fingerprint)
}

// findGroup returns the group with the given ID.
func findGroup(t *testing.T, groups []fingerprintGroup, id string) fingerprintGroup {
	t.Helper()
	for _, g := range groups {
		if g.ID == id {
			return g
		}
	}
	require.Failf(t, "group not found", "id %s in %+v", id, groups)
	return fingerprintGroup{}
}

// findProjectGroup returns the group of the project with the given ID.
func findProjectGroup(t *testing.T, projects []fingerprintProject, id string) fingerprintGroup {
	t.Helper()
	for _, p := range projects {
		if p.ID == id {
			require.NotNil(t, p.Group)
			return *p.Group
		}
	}
	require.Failf(t, "project not found", "id %s in %+v", id, projects)
	return fingerprintGroup{}
}

// TestDeviceFingerprint_HTTP checks Device.fingerprint over HTTP on root fields,
// nested fields and mutations, with real auth middleware.
func TestDeviceFingerprint_HTTP(t *testing.T) {
	env := newDeviceFingerprintServer(t)
	opFP, adminFP := env.opDev.Fingerprint, env.adminDev.Fingerprint
	const masked = "********"
	const deviceFields = "{ id fingerprint }"
	all := env.groupDevices()

	userGroupQuery := fmt.Sprintf(`{ userGroup(id: %q) { id devices %s } }`, env.g1, deviceFields)
	fromUserGroup := func(t *testing.T, d fingerprintData) []fingerprintDevice {
		require.NotNil(t, d.UserGroup)
		return d.UserGroup.Devices
	}
	myGroupsQuery := `{ myGroups { id devices ` + deviceFields + ` } }`
	fromMyGroups := func(t *testing.T, d fingerprintData) []fingerprintDevice {
		return findGroup(t, d.MyGroups, env.g1).Devices
	}
	projectsQuery := `{ projects { id group { id devices ` + deviceFields + ` } } }`
	fromProjects := func(t *testing.T, d fingerprintData) []fingerprintDevice {
		return findProjectGroup(t, d.Projects, env.p1).Devices
	}
	invitationsQuery := `{ myInvitations { group { id devices ` + deviceFields + ` } } }`
	fromInvitations := func(t *testing.T, d fingerprintData) []fingerprintDevice {
		require.Len(t, d.MyInvitations, 1)
		return d.MyInvitations[0].Group.Devices
	}
	fromDevices := func(_ *testing.T, d fingerprintData) []fingerprintDevice { return d.Devices }

	groupTests := []struct {
		name, query, token, header string
		devices                    func(*testing.T, fingerprintData) []fingerprintDevice
		unmasked                   []*models.Device
	}{
		{"member, userGroup", userGroupQuery, env.memberToken, "", fromUserGroup, nil},
		{"member, myGroups", myGroupsQuery, env.memberToken, "", fromMyGroups, nil},
		{"member, projects", projectsQuery, env.memberToken, "", fromProjects, nil},
		{"member plus operator device, userGroup", userGroupQuery, env.memberToken, opFP, fromUserGroup, []*models.Device{env.opDev}},
		{"member plus operator device, myGroups", myGroupsQuery, env.memberToken, opFP, fromMyGroups, []*models.Device{env.opDev}},
		{"member plus operator device, projects", projectsQuery, env.memberToken, opFP, fromProjects, []*models.Device{env.opDev}},
		{"member plus admin device, userGroup", userGroupQuery, env.memberToken, adminFP, fromUserGroup, []*models.Device{env.adminDev}},
		{"invitee, myInvitations", invitationsQuery, env.inviteeToken, "", fromInvitations, nil},
		{"operator device, userGroup", userGroupQuery, "", opFP, fromUserGroup, []*models.Device{env.opDev}},
		{"admin device, userGroup", userGroupQuery, "", adminFP, fromUserGroup, all},
		{"admin, userGroup", userGroupQuery, env.adminToken, "", fromUserGroup, all},
		{"admin, devices", `{ devices ` + deviceFields + ` }`, env.adminToken, "", fromDevices, all},
	}
	for _, tt := range groupTests {
		t.Run(tt.name, func(t *testing.T) {
			data, errs := env.post(t, tt.query, tt.token, tt.header)
			require.Empty(t, errs)
			env.assertGroupDevices(t, tt.devices(t, data), tt.unmasked...)
		})
	}

	t.Run("admin, pendingDevices", func(t *testing.T) {
		data, errs := env.post(t, `{ pendingDevices `+deviceFields+` }`, env.adminToken, "")
		require.Empty(t, errs)
		require.Len(t, data.PendingDevices, 1)
		assertDevice(t, &data.PendingDevices[0], env.pendingDev.ID, env.pendingDev.Fingerprint)
	})

	t.Run("admin, device", func(t *testing.T) {
		data, errs := env.post(t, fmt.Sprintf(`{ device(id: %q) %s }`, env.opDev.ID, deviceFields), env.adminToken, "")
		require.Empty(t, errs)
		assertDevice(t, data.Device, env.opDev.ID, opFP)
	})

	t.Run("admin, updateDevice", func(t *testing.T) {
		data, errs := env.post(t, fmt.Sprintf(
			`mutation { updateDevice(id: %q, input: {name: "Renamed"}) { id name fingerprint } }`, env.opDev.ID), env.adminToken, "")
		require.Empty(t, errs)
		assertDevice(t, data.UpdateDevice, env.opDev.ID, opFP)
		assert.Equal(t, "Renamed", data.UpdateDevice.Name)
	})

	t.Run("pending device, checkDevice", func(t *testing.T) {
		fp := env.pendingDev.Fingerprint
		data, errs := env.post(t, fmt.Sprintf(
			`{ checkDevice(fingerprint: %q) { status device { id fingerprint groups { id devices %s } } } }`, fp, deviceFields), "", fp)
		require.Empty(t, errs)
		require.NotNil(t, data.CheckDevice)
		assert.Equal(t, "PENDING", data.CheckDevice.Status)
		assertDevice(t, data.CheckDevice.Device, env.pendingDev.ID, masked)
		env.assertGroupDevices(t, findGroup(t, data.CheckDevice.Device.Groups, env.g1).Devices)
	})

	t.Run("revoked device, checkDevice", func(t *testing.T) {
		fp := env.revokedDev.Fingerprint
		data, errs := env.post(t, fmt.Sprintf(`{ checkDevice(fingerprint: %q) { status device %s } }`, fp, deviceFields), "", fp)
		require.Empty(t, errs)
		require.NotNil(t, data.CheckDevice)
		assert.Equal(t, "REVOKED", data.CheckDevice.Status)
		assertDevice(t, data.CheckDevice.Device, env.revokedDev.ID, masked)
	})

	t.Run("operator device, checkDevice", func(t *testing.T) {
		data, errs := env.post(t, fmt.Sprintf(`{ checkDevice(fingerprint: %q) { status device %s } }`, opFP, deviceFields), "", opFP)
		require.Empty(t, errs)
		require.NotNil(t, data.CheckDevice)
		assert.Equal(t, "APPROVED", data.CheckDevice.Status)
		assertDevice(t, data.CheckDevice.Device, env.opDev.ID, opFP)
	})

	t.Run("no credentials, checkDeviceAuthorization", func(t *testing.T) {
		data, errs := env.post(t, fmt.Sprintf(`{ checkDeviceAuthorization(fingerprint: %q) { device %s } }`, opFP, deviceFields), "", "")
		require.Empty(t, errs)
		require.NotNil(t, data.CheckDeviceAuthorization)
		assertDevice(t, data.CheckDeviceAuthorization.Device, env.opDev.ID, masked)
	})

	t.Run("mask as device header, devices", func(t *testing.T) {
		_, errs := env.post(t, `{ devices `+deviceFields+` }`, "", masked)
		assert.Equal(t, []string{"not authenticated"}, errs)
	})

	// Last: it adds a fifth device, which would change the results above.
	t.Run("no credentials, registerDevice", func(t *testing.T) {
		data, errs := env.post(t, `mutation { registerDevice(fingerprint: "new-fp", name: "New") { success device `+deviceFields+` } }`, "", "")
		require.Empty(t, errs)
		require.NotNil(t, data.RegisterDevice)
		assert.True(t, data.RegisterDevice.Success)
		var created models.Device
		require.NoError(t, env.r.db.First(&created, "fingerprint = ?", "new-fp").Error)
		assertDevice(t, data.RegisterDevice.Device, created.ID, masked)
	})
}

// TestDeviceFingerprint_Subscription checks Device.fingerprint nested in a
// subscription payload, with the caller identified by connection_init.
func TestDeviceFingerprint_Subscription(t *testing.T) {
	env := newDeviceFingerprintServer(t)

	tests := []struct {
		name     string
		params   map[string]any
		unmasked []*models.Device
	}{
		{"member", map[string]any{"authorization": "Bearer " + env.memberToken}, nil},
		{"operator device", map[string]any{"X-Device-Fingerprint": env.opDev.Fingerprint}, []*models.Device{env.opDev}},
		{"admin", map[string]any{"authorization": "Bearer " + env.adminToken}, env.groupDevices()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env.assertGroupDevices(t, env.subscribe(t, tt.params).Devices, tt.unmasked...)
		})
	}
}
