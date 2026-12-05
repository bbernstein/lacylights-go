package resolvers

// When sign-in is on (AUTH_ENABLED), the host-wide settings are admin-only:
// the fade update rate, turning Art-Net on or off, and Wi-Fi and AP mode.
// Only an ADMIN user or an approved ADMIN device may change them. Live output
// on the shared lighting rig (channel values, blackout, grand master) stays
// open to signed-in callers, so operators and MCP can still run the show.
//
// These tests never turn Art-Net on: the Art-Net tests use a hard-off DMX
// service that would only send to a local loopback listener, and they check
// that no packets arrive.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/middleware"
	"github.com/bbernstein/lacylights-go/internal/services/wifi"
)

// authCaller is one identity that calls a mutation, with the error it should get.
type authCaller struct {
	name    string
	ctx     context.Context
	wantErr error
}

// nonAdminCallers returns every identity that must be refused an admin-only
// mutation when sign-in is on.
func nonAdminCallers() []authCaller {
	return []authCaller{
		{"anonymous", context.Background(), ErrNotAuthenticated},
		{"member", createMemberContext("user-1", "user@test.com", "group-1"), ErrNotAuthorized},
		{"operator device", createDeviceContext(models.DevicePermissionsOperator), ErrNotAuthorized},
		{"read-only device", createDeviceContext(models.DevicePermissionsReadOnly), ErrNotAuthorized},
	}
}

// adminCallers returns the identities allowed to call an admin-only mutation.
func adminCallers() []authCaller {
	return []authCaller{
		{"admin user", createAdminContext(), nil},
		{"admin device", createDeviceContext(models.DevicePermissionsAdmin), nil},
	}
}

func TestUpdateFadeUpdateRate_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation()
	ctx := context.Background()

	for _, c := range nonAdminCallers() {
		t.Run(c.name, func(t *testing.T) {
			ok, err := m.UpdateFadeUpdateRate(c.ctx, 120)
			assert.False(t, ok)
			assert.True(t, errors.Is(err, c.wantErr), "err = %v, want %v", err, c.wantErr)
		})
	}

	t.Run("invalid input", func(t *testing.T) {
		// The admin check runs before the 1-240 range check.
		ok, err := m.UpdateFadeUpdateRate(createMemberContext("user-1", "user@test.com", "group-1"), 0)
		assert.False(t, ok)
		assert.True(t, errors.Is(err, ErrNotAuthorized), "err = %v, want %v", err, ErrNotAuthorized)
	})

	// Nothing changed after the refusals.
	assert.Equal(t, 60, r.FadeEngine.GetUpdateRateHz())
	setting, err := r.SettingRepo.FindByKey(ctx, "fade_update_rate_hz")
	require.NoError(t, err)
	assert.Nil(t, setting, "fade_update_rate_hz was written by a refused caller")

	t.Run("admin user", func(t *testing.T) {
		ok, err := m.UpdateFadeUpdateRate(createAdminContext(), 120)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, 120, r.FadeEngine.GetUpdateRateHz())
		setting, err := r.SettingRepo.FindByKey(ctx, "fade_update_rate_hz")
		require.NoError(t, err)
		require.NotNil(t, setting)
		assert.Equal(t, "120", setting.Value)
	})

	t.Run("admin device", func(t *testing.T) {
		ok, err := m.UpdateFadeUpdateRate(createDeviceContext(models.DevicePermissionsAdmin), 90)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, 90, r.FadeEngine.GetUpdateRateHz())
	})
}

func TestSetArtNetEnabled_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation()
	ctx := context.Background()

	conn, port := listenLoopback(t)
	useHardOffDMX(t, r, port)
	_, err := r.SettingRepo.Upsert(ctx, "artnet_broadcast_address", "127.0.0.1")
	require.NoError(t, err)

	for _, c := range nonAdminCallers() {
		t.Run(c.name, func(t *testing.T) {
			for _, enabled := range []bool{true, false} {
				res, err := m.SetArtNetEnabled(c.ctx, enabled, nil)
				assert.Nil(t, res, "enabled=%v", enabled)
				assert.True(t, errors.Is(err, c.wantErr), "enabled=%v: err = %v, want %v", enabled, err, c.wantErr)
			}
		})
	}

	t.Run("invalid input", func(t *testing.T) {
		// The admin check runs before the fadeTime range check.
		fadeTime := -1.0
		res, err := m.SetArtNetEnabled(createMemberContext("user-1", "user@test.com", "group-1"), false, &fadeTime)
		assert.Nil(t, res)
		assert.True(t, errors.Is(err, ErrNotAuthorized), "err = %v, want %v", err, ErrNotAuthorized)
	})

	// Nothing changed after the refusals.
	setting, err := r.SettingRepo.FindByKey(ctx, "artnet_enabled")
	require.NoError(t, err)
	assert.Nil(t, setting, "artnet_enabled was written by a refused caller")
	assert.Equal(t, 0, countUDPPackets(conn, 200*time.Millisecond))

	// Admins may turn Art-Net off. (Never turn it on in tests.)
	for _, c := range adminCallers() {
		t.Run(c.name, func(t *testing.T) {
			res, err := m.SetArtNetEnabled(c.ctx, false, nil)
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.False(t, res.Enabled)
			setting, err := r.SettingRepo.FindByKey(ctx, "artnet_enabled")
			require.NoError(t, err)
			require.NotNil(t, setting)
			assert.Equal(t, "false", setting.Value)
		})
	}

	assert.Equal(t, 0, countUDPPackets(conn, 200*time.Millisecond))
}

func TestServerSettingsMutations_AuthDisabledAllowsAnonymous(t *testing.T) {
	_, r, cleanup := testSetup(t)
	defer cleanup()
	m := r.Mutation()
	ctx := context.Background()

	conn, port := listenLoopback(t)
	useHardOffDMX(t, r, port)
	_, err := r.SettingRepo.Upsert(ctx, "artnet_broadcast_address", "127.0.0.1")
	require.NoError(t, err)

	ok, err := m.UpdateFadeUpdateRate(ctx, 30)
	require.NoError(t, err)
	assert.True(t, ok)

	_, err = m.SetArtNetEnabled(ctx, false, nil)
	require.NoError(t, err)

	assert.Equal(t, 0, countUDPPackets(conn, 200*time.Millisecond))

	useStubWiFi(t, r)
	mr := &mutationResolver{r}
	for _, w := range wifiAdminMutations {
		_, err := w.call(mr, ctx)
		assert.False(t, isAuthErr(err), "%s: err = %v", w.name, err)
	}
	_, err = mr.StartAPMode(ctx)
	assert.False(t, isAuthErr(err), "startAPMode: err = %v", err)
}

// There is one shared lighting rig, and live output stays open to every
// signed-in identity on purpose. READ_ONLY devices are handled by a later
// change, so this test does not include them.
func TestSharedRigMutations_StayOpenToSignedInCallers(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation()

	conn, port := listenLoopback(t)
	useHardOffDMX(t, r, port)

	callers := []authCaller{
		{"member", createMemberContext("user-1", "user@test.com", "group-1"), nil},
		{"operator device", createDeviceContext(models.DevicePermissionsOperator), nil},
	}
	for _, c := range callers {
		t.Run(c.name, func(t *testing.T) {
			ok, err := m.SetChannelValue(c.ctx, 1, 1, 0)
			require.NoError(t, err, "setChannelValue")
			assert.True(t, ok, "setChannelValue")

			ok, err = m.SetGrandMaster(c.ctx, 1.0)
			require.NoError(t, err, "setGrandMaster")
			assert.True(t, ok, "setGrandMaster")

			ok, err = m.FadeToBlack(c.ctx, 0)
			require.NoError(t, err, "fadeToBlack")
			assert.True(t, ok, "fadeToBlack")
		})
	}

	assert.Equal(t, 0, countUDPPackets(conn, 200*time.Millisecond))
}

// isAuthErr reports whether err is one of the auth refusals.
func isAuthErr(err error) bool {
	return errors.Is(err, ErrNotAuthenticated) || errors.Is(err, ErrNotAuthorized)
}

var errStubWiFi = errors.New("stub wifi executor: commands are not run in tests")

// wifiModeDetectCall is the read-only check wifi.NewService runs once, in the
// background, shortly after it starts. On Linux it can land on the stub, so
// the "never reached the Wi-Fi service" checks ignore it.
const wifiModeDetectCall = "nmcli -t -f NAME,TYPE,DEVICE connection show --active"

// stubWiFiExecutor records the commands the Wi-Fi service asks for and runs
// none of them. Every command fails with errStubWiFi.
type stubWiFiExecutor struct {
	mu    sync.Mutex
	calls []string
}

func (s *stubWiFiExecutor) record(name string, args []string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, name+" "+strings.Join(args, " "))
	return nil, errStubWiFi
}

func (s *stubWiFiExecutor) Execute(name string, args ...string) ([]byte, error) {
	return s.record(name, args)
}

func (s *stubWiFiExecutor) ExecuteWithTimeout(_ time.Duration, name string, args ...string) ([]byte, error) {
	return s.record(name, args)
}

// Calls returns a copy of the recorded commands.
func (s *stubWiFiExecutor) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// actionCalls returns the recorded commands other than wifiModeDetectCall.
func (s *stubWiFiExecutor) actionCalls() []string {
	var out []string
	for _, c := range s.Calls() {
		if c != wifiModeDetectCall {
			out = append(out, c)
		}
	}
	return out
}

var _ wifi.CommandExecutor = (*stubWiFiExecutor)(nil)

// useStubWiFi installs a stub command executor in the resolver's Wi-Fi
// service. Call it before any Wi-Fi or AP mutation, so no mutation under test
// runs nmcli (or any other command) on the host.
//
// One exception: wifi.NewService starts a read-only mode check
// (wifiModeDetectCall) 100 ms after the resolver is built. If test setup takes
// longer than that, the check runs with the real executor before this stub is
// installed. It only reads the active connections and changes nothing.
func useStubWiFi(t *testing.T, r *Resolver) *stubWiFiExecutor {
	t.Helper()
	stub := &stubWiFiExecutor{}
	r.WiFiService.SetExecutor(stub)
	return stub
}

// directLoopbackContext runs the auth middleware on a POST from remoteAddr and
// returns the request context it produced. When header is not empty, that
// header is set (as a reverse proxy or a browser would set it).
func directLoopbackContext(t *testing.T, r *Resolver, remoteAddr, header string) context.Context {
	t.Helper()
	var ctx context.Context
	req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
	req.RemoteAddr = remoteAddr
	if header != "" {
		req.Header.Set(header, "http://10.0.0.7")
	}
	middleware.NewAuthMiddlewareWithDB(r.AuthService, r.db).Authenticate(
		http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			ctx = req.Context()
		}),
	).ServeHTTP(httptest.NewRecorder(), req)
	require.NotNil(t, ctx)
	return ctx
}

// wifiAdminMutations are the Wi-Fi and AP mutations that only an admin may
// call when sign-in is on. Each call reports refused=true when its result is
// the refusal shape (nil, or false for a bool result).
var wifiAdminMutations = []struct {
	name string
	call func(m *mutationResolver, ctx context.Context) (refused bool, err error)
}{
	{"connectWiFi", func(m *mutationResolver, ctx context.Context) (bool, error) {
		res, err := m.ConnectWiFi(ctx, "auth-test-ssid", nil)
		return res == nil, err
	}},
	{"disconnectWiFi", func(m *mutationResolver, ctx context.Context) (bool, error) {
		res, err := m.DisconnectWiFi(ctx)
		return res == nil, err
	}},
	{"setWiFiEnabled", func(m *mutationResolver, ctx context.Context) (bool, error) {
		res, err := m.SetWiFiEnabled(ctx, true)
		return res == nil, err
	}},
	{"forgetWiFiNetwork", func(m *mutationResolver, ctx context.Context) (bool, error) {
		ok, err := m.ForgetWiFiNetwork(ctx, "auth-test-ssid")
		return !ok, err
	}},
	{"stopAPMode", func(m *mutationResolver, ctx context.Context) (bool, error) {
		res, err := m.StopAPMode(ctx, nil)
		return res == nil, err
	}},
	{"resetAPTimeout", func(m *mutationResolver, ctx context.Context) (bool, error) {
		ok, err := m.ResetAPTimeout(ctx)
		return !ok, err
	}},
}

func TestWiFiMutations_RequireAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	stub := useStubWiFi(t, r)
	m := &mutationResolver{r}

	for _, w := range wifiAdminMutations {
		t.Run(w.name, func(t *testing.T) {
			for _, c := range nonAdminCallers() {
				refused, err := w.call(m, c.ctx)
				assert.True(t, refused, "%s: result should be the refusal shape", c.name)
				assert.True(t, errors.Is(err, c.wantErr), "%s: err = %v, want %v", c.name, err, c.wantErr)
			}
		})
	}

	// A refused call never reaches the Wi-Fi service. (This only bites on
	// Linux: on other systems the service returns before running a command.)
	assert.Empty(t, stub.actionCalls(), "a refused caller reached the Wi-Fi service")

	for _, w := range wifiAdminMutations {
		t.Run(w.name+" by admin", func(t *testing.T) {
			for _, c := range adminCallers() {
				// The result depends on the system; on Linux the stub makes
				// every command fail. Only the auth check is tested here.
				_, err := w.call(m, c.ctx)
				assert.False(t, isAuthErr(err), "%s: err = %v", c.name, err)
			}
		})
	}
}

func TestStartAPMode_AdminOrDirectLoopback(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	useStubWiFi(t, r)
	m := &mutationResolver{r}

	const loopback = "127.0.0.1:5000"

	// wifi.Service.StartAPMode never returns an error, so an allowed call
	// returns a result and no error at all.
	allowed := func(t *testing.T, ctx context.Context) {
		t.Helper()
		res, err := m.StartAPMode(ctx)
		require.NoError(t, err)
		assert.NotNil(t, res)
	}
	refused := func(t *testing.T, ctx context.Context, want error) {
		t.Helper()
		res, err := m.StartAPMode(ctx)
		assert.Nil(t, res)
		assert.True(t, errors.Is(err, want), "err = %v, want %v", err, want)
	}

	t.Run("loopback script", func(t *testing.T) {
		allowed(t, directLoopbackContext(t, r, loopback, ""))
	})
	t.Run("ipv6 loopback script", func(t *testing.T) {
		allowed(t, directLoopbackContext(t, r, "[::1]:5000", ""))
	})
	t.Run("proxied", func(t *testing.T) {
		refused(t, directLoopbackContext(t, r, loopback, "X-Real-IP"), ErrNotAuthenticated)
	})
	t.Run("browser", func(t *testing.T) {
		refused(t, directLoopbackContext(t, r, loopback, "Origin"), ErrNotAuthenticated)
	})
	t.Run("remote", func(t *testing.T) {
		refused(t, directLoopbackContext(t, r, "10.0.0.7:5555", ""), ErrNotAuthenticated)
	})
	for _, c := range nonAdminCallers() {
		t.Run(c.name, func(t *testing.T) {
			refused(t, c.ctx, c.wantErr)
		})
	}
	for _, c := range adminCallers() {
		t.Run(c.name, func(t *testing.T) {
			allowed(t, c.ctx)
		})
	}

	t.Run("loopback does not open other AP mutations", func(t *testing.T) {
		ctx := directLoopbackContext(t, r, loopback, "")
		res, err := m.StopAPMode(ctx, nil)
		assert.Nil(t, res)
		assert.True(t, errors.Is(err, ErrNotAuthenticated), "stopAPMode: err = %v", err)
		ok, err := m.ResetAPTimeout(ctx)
		assert.False(t, ok)
		assert.True(t, errors.Is(err, ErrNotAuthenticated), "resetAPTimeout: err = %v", err)
	})
}

// TestStartAPMode_PiRecoveryScriptPath sends the request the Raspberry Pi's
// Wi-Fi recovery and button scripts send (lacylights-rpi
// scripts/wifi-mode-check.sh and gpio-button-monitor.sh): a POST from this
// host with no token, proxy header or Origin. It runs through the auth
// middleware, the auth gate and the real resolver.
func TestStartAPMode_PiRecoveryScriptPath(t *testing.T) {
	srv, r := newAuthGateServer(t, true)
	useStubWiFi(t, r)
	h := middleware.NewAuthMiddlewareWithDB(r.AuthService, r.db).Authenticate(srv)

	post := func(query string) gqlResponse {
		req := newGraphQLRequest(t, query)
		req.RemoteAddr = "127.0.0.1:5000"
		return serveGraphQL(t, h, req)
	}

	res := post(`mutation { startAPMode { success message mode } }`)
	require.Equal(t, http.StatusOK, res.Status, res.Body)
	assert.Empty(t, res.messages())
	assert.Contains(t, string(res.Data), `"startAPMode"`)

	res = post(`{ wifiStatus { available } }`)
	require.Equal(t, http.StatusOK, res.Status, res.Body)
	assert.Empty(t, res.messages())

	res = post(`mutation { stopAPMode { success } }`)
	require.Equal(t, http.StatusOK, res.Status, res.Body)
	assert.Equal(t, []string{"not authenticated"}, res.messages())
}
