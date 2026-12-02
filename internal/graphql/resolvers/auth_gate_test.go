package resolvers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/lucsky/cuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/bbernstein/lacylights-go/internal/auth"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
)

// =============================================================================
// Default-deny authentication for GraphQL root fields (AuthGate).
// =============================================================================

const authGateGoldenFile = "testdata/auth_gate_root_fields.txt"

// The classes a root field can have in the golden file.
const (
	classPreAuth       = "pre-auth"
	classLocal         = "local"
	classAuthenticated = "authenticated"
)

// errResolverReached is what stubRootResolvers returns in place of running a
// root resolver.
var errResolverReached = errors.New("resolver reached")

// gqlResponse is a decoded GraphQL-over-HTTP response.
type gqlResponse struct {
	Status int             `json:"-"`
	Body   string          `json:"-"`
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message string `json:"message"`
		Path    []any  `json:"path"`
	} `json:"errors"`
}

// messages returns the error messages in response order.
func (g gqlResponse) messages() []string {
	out := make([]string, 0, len(g.Errors))
	for _, e := range g.Errors {
		out = append(out, e.Message)
	}
	return out
}

// rootField is one field of Query, Mutation or Subscription.
type rootField struct {
	object string
	def    *ast.FieldDefinition
}

func (f rootField) key() string { return f.object + "." + f.def.Name }

func authGateSchema() *ast.Schema {
	return generated.NewExecutableSchema(generated.Config{}).Schema()
}

// allRootFields returns every root field of the schema except the GraphQL
// introspection fields (names starting with "__").
func allRootFields(schema *ast.Schema) []rootField {
	var out []rootField
	for _, object := range []*ast.Definition{schema.Query, schema.Mutation, schema.Subscription} {
		for _, def := range object.Fields {
			if !strings.HasPrefix(def.Name, "__") {
				out = append(out, rootField{object: object.Name, def: def})
			}
		}
	}
	return out
}

// nonPreAuthRootFields returns the root fields that need an identity. It
// follows the golden file, not preAuthRootFields, so a change to the list alone
// cannot hide a field from the deny tests.
func nonPreAuthRootFields(t *testing.T, schema *ast.Schema) []rootField {
	t.Helper()
	classes := readAuthGateGolden(t)
	var out []rootField
	for _, f := range allRootFields(schema) {
		if classes[f.key()] != classPreAuth {
			out = append(out, f)
		}
	}
	require.NotEmpty(t, out)
	return out
}

// readAuthGateGolden parses the golden file into field key -> class.
func readAuthGateGolden(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(authGateGoldenFile)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	assert.True(t, slices.IsSorted(lines), "%s must stay sorted", authGateGoldenFile)

	classes := make(map[string]string, len(lines))
	for _, line := range lines {
		key, class, ok := strings.Cut(line, " ")
		require.True(t, ok, "malformed line %q in %s", line, authGateGoldenFile)
		require.Contains(t, []string{classPreAuth, classLocal, classAuthenticated}, class, "line %q", line)
		require.NotContains(t, classes, key, "duplicate line for %s", key)
		classes[key] = class
	}
	return classes
}

func newAuthGateService(t *testing.T, r *Resolver, enabled bool) *auth.Service {
	t.Helper()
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
		Enabled:              enabled,
		DeviceAuthEnabled:    true,
	})
	require.NoError(t, err)
	return svc
}

// newAuthGateServer builds a gqlgen server with the gate installed and real
// resolvers. Walk-every-field tests must use newStubbedAuthGateServer instead.
func newAuthGateServer(t *testing.T, authEnabled bool) (*handler.Server, *Resolver) {
	t.Helper()
	_, r, cleanup := testSetup(t)
	t.Cleanup(cleanup)
	require.NoError(t, r.db.AutoMigrate(&models.AuthSetting{}))
	if authEnabled {
		r.SetAuthService(newAuthGateService(t, r, true))
	}

	srv := handler.New(generated.NewExecutableSchema(generated.Config{Resolvers: r}))
	srv.AddTransport(transport.Websocket{KeepAlivePingInterval: 10 * time.Second})
	srv.AddTransport(transport.POST{})
	srv.Use(extension.Introspection{})
	srv.Use(r.AuthGate())
	return srv, r
}

// stubRootResolvers is a field middleware that stands in for every root
// resolver. Some root fields act on the host (Wi-Fi, Art-Net output, update
// scripts), so a test that walks all of them must never run the real ones, not
// even when the gate is broken.
func stubRootResolvers(ctx context.Context, next graphql.Resolver) (any, error) {
	fc := graphql.GetFieldContext(ctx)
	switch fc.Object {
	case "Query", "Mutation", "Subscription":
		if !strings.HasPrefix(fc.Field.Name, "__") {
			return nil, errResolverReached
		}
	}
	return next(ctx)
}

// newStubbedAuthGateServer is newAuthGateServer with stubRootResolvers inside
// the gate (gqlgen makes the first extension the outermost).
func newStubbedAuthGateServer(t *testing.T, authEnabled bool) (*handler.Server, *Resolver) {
	t.Helper()
	srv, r := newAuthGateServer(t, authEnabled)
	srv.AroundFields(stubRootResolvers)
	return srv, r
}

// minimalOperation returns the smallest valid document that selects f. It
// passes only the required arguments that have no default.
func minimalOperation(schema *ast.Schema, op string, f *ast.FieldDefinition) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s{%s", strings.ToLower(op), f.Name)
	var args []string
	for _, a := range f.Arguments {
		if a.Type.NonNull && a.DefaultValue == nil {
			args = append(args, a.Name+":"+minimalLiteral(schema, a.Type))
		}
	}
	if len(args) > 0 {
		fmt.Fprintf(&b, "(%s)", strings.Join(args, ","))
	}
	switch schema.Types[f.Type.Name()].Kind {
	case ast.Object, ast.Interface, ast.Union:
		b.WriteString("{__typename}")
	}
	b.WriteString("}")
	return b.String()
}

// minimalLiteral returns the smallest valid literal of type typ.
func minimalLiteral(schema *ast.Schema, typ *ast.Type) string {
	if typ.Elem != nil {
		return "[]"
	}
	def := schema.Types[typ.NamedType]
	switch {
	case def.Kind == ast.Enum:
		return def.EnumValues[0].Name
	case def.Kind == ast.InputObject:
		var fields []string
		for _, f := range def.Fields {
			if f.Type.NonNull && f.DefaultValue == nil {
				fields = append(fields, f.Name+":"+minimalLiteral(schema, f.Type))
			}
		}
		return "{" + strings.Join(fields, ",") + "}"
	case def.Name == "Int" || def.Name == "Float":
		return "1"
	case def.Name == "Boolean":
		return "true"
	default:
		return `"x"`
	}
}

func postGraphQL(t *testing.T, srv http.Handler, ctx context.Context, query string) gqlResponse {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": query})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	res := gqlResponse{Status: rec.Code, Body: rec.Body.String()}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res), "body: %s", res.Body)
	return res
}

// interceptField runs the gate's InterceptField for one field, without a
// server. It returns the error and whether the gate called next.
func interceptField(t *testing.T, r *Resolver, ctx context.Context, object, field string) (ran bool, err error) {
	t.Helper()
	gate, ok := r.AuthGate().(graphql.FieldInterceptor)
	require.True(t, ok, "AuthGate must be a graphql.FieldInterceptor")
	ctx = graphql.WithFieldContext(ctx, &graphql.FieldContext{
		Object: object,
		Field:  graphql.CollectedField{Field: &ast.Field{Name: field, Alias: field}},
	})
	_, err = gate.InterceptField(ctx, func(context.Context) (any, error) {
		ran = true
		return nil, nil
	})
	return ran, err
}

func TestAuthGate_Extension(t *testing.T) {
	gate := (&Resolver{}).AuthGate()
	assert.Equal(t, "AuthGate", gate.ExtensionName())
	assert.NoError(t, gate.Validate(nil))
}

func TestAuthGate_EveryRootFieldIsClassified(t *testing.T) {
	classes := readAuthGateGolden(t)
	inSchema := map[string]bool{}
	for _, f := range allRootFields(authGateSchema()) {
		inSchema[f.key()] = true
		if classes[f.key()] == "" {
			t.Errorf(`classify %s in %s; new fields should be "authenticated" unless a client needs them before login`,
				f.key(), authGateGoldenFile)
		}
	}
	preAuth := map[string]bool{}
	for key, class := range classes {
		if !inSchema[key] {
			t.Errorf("%s is in %s but not in the schema; remove or rename its line", key, authGateGoldenFile)
		}
		if class == classPreAuth {
			preAuth[key] = true
		}
	}
	assert.Equal(t, preAuth, preAuthRootFields, "the pre-auth lines must equal preAuthRootFields")
}

func TestAuthGate_DeniesAnonymous_EveryRootField(t *testing.T) {
	srv, _ := newStubbedAuthGateServer(t, true)
	schema := authGateSchema()
	for _, f := range nonPreAuthRootFields(t, schema) {
		t.Run(f.key(), func(t *testing.T) {
			query := minimalOperation(schema, f.object, f.def)
			res := postGraphQL(t, srv, context.Background(), query)
			require.Equal(t, http.StatusOK, res.Status, "query %s: %s", query, res.Body)
			require.Equal(t, []string{"not authenticated"}, res.messages(), "query %s", query)
			assert.Equal(t, []any{f.def.Name}, res.Errors[0].Path)
		})
	}
}

func TestAuthGate_DeniedResolverNeverRuns(t *testing.T) {
	_, r := newAuthGateServer(t, true)
	for _, f := range nonPreAuthRootFields(t, authGateSchema()) {
		ran, err := interceptField(t, r, context.Background(), f.object, f.def.Name)
		assert.ErrorIs(t, err, ErrNotAuthenticated, f.key())
		assert.False(t, ran, "%s: the resolver must not run", f.key())
	}
}

func TestAuthGate_AllowsPreAuthFields(t *testing.T) {
	srv, _ := newAuthGateServer(t, true)
	schema := authGateSchema()
	classes := readAuthGateGolden(t)
	anon := context.Background()

	count := 0
	for _, f := range allRootFields(schema) {
		if classes[f.key()] != classPreAuth {
			continue
		}
		count++
		t.Run(f.key(), func(t *testing.T) {
			res := postGraphQL(t, srv, anon, minimalOperation(schema, f.object, f.def))
			assert.Equal(t, http.StatusOK, res.Status, res.Body)
			assert.NotContains(t, res.messages(), "not authenticated")
		})
	}
	assert.Equal(t, 11, count)

	t.Run("me_is_null", func(t *testing.T) {
		res := postGraphQL(t, srv, anon, `{me{id}}`)
		assert.Empty(t, res.Errors)
		assert.JSONEq(t, `{"me":null}`, string(res.Data))
	})
	t.Run("authEnabled_is_true", func(t *testing.T) {
		res := postGraphQL(t, srv, anon, `{authEnabled}`)
		assert.Empty(t, res.Errors)
		assert.JSONEq(t, `{"authEnabled":true}`, string(res.Data))
	})
	t.Run("buildInfo_and_authSettings_return_data", func(t *testing.T) {
		res := postGraphQL(t, srv, anon, `{buildInfo{version} authSettings{deviceAuthEnabled passwordMinLength}}`)
		assert.Empty(t, res.Errors)
		var data struct {
			BuildInfo    *struct{ Version string }
			AuthSettings *struct{ PasswordMinLength int }
		}
		require.NoError(t, json.Unmarshal(res.Data, &data), res.Body)
		require.NotNil(t, data.BuildInfo)
		assert.NotEmpty(t, data.BuildInfo.Version)
		require.NotNil(t, data.AuthSettings)
		assert.Equal(t, 8, data.AuthSettings.PasswordMinLength)
	})
	t.Run("login_reaches_its_resolver", func(t *testing.T) {
		res := postGraphQL(t, srv, anon, `mutation{login(email:"a@b.c",password:"x"){accessToken}}`)
		assert.Equal(t, []string{"invalid email or password"}, res.messages())
	})
}

func TestAuthGate_AllowsAuthenticated(t *testing.T) {
	_, r := newAuthGateServer(t, true)
	fields := allRootFields(authGateSchema())
	require.Len(t, fields, len(readAuthGateGolden(t)))

	for name, ctx := range map[string]context.Context{
		"user":             createUserContext("u1", "u1@test.com"),
		"read_only_device": createDeviceContext(models.DevicePermissionsReadOnly),
	} {
		t.Run(name, func(t *testing.T) {
			for _, f := range fields {
				ran, err := interceptField(t, r, ctx, f.object, f.def.Name)
				assert.NoError(t, err, f.key())
				assert.True(t, ran, f.key())
			}
		})
	}
}

func TestAuthGate_AuthDisabled_AllowsEverything(t *testing.T) {
	for _, tc := range []struct {
		name        string
		withService bool
	}{
		{"no_auth_service", false},
		{"auth_service_disabled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, r := newAuthGateServer(t, false)
			if tc.withService {
				r.SetAuthService(newAuthGateService(t, r, false))
			}
			for _, f := range allRootFields(authGateSchema()) {
				ran, err := interceptField(t, r, context.Background(), f.object, f.def.Name)
				assert.NoError(t, err, f.key())
				assert.True(t, ran, f.key())
			}

			res := postGraphQL(t, srv, context.Background(), `mutation{createProject(input:{name:"Open"}){id}}`)
			require.Empty(t, res.Errors, res.Body)
			res = postGraphQL(t, srv, context.Background(), `{projects{name}}`)
			require.Empty(t, res.Errors, res.Body)
			assert.JSONEq(t, `{"projects":[{"name":"Open"}]}`, string(res.Data))
		})
	}
}

// The gate decides by schema field name. Aliases, fragments and mixed
// requests must not change the decision.
func TestAuthGate_FieldNameNotAlias(t *testing.T) {
	srv, _ := newAuthGateServer(t, true)

	type wantError struct{ message, path string }
	for _, tc := range []struct {
		name  string
		query string
		want  []wantError
	}{
		{"alias_of_allowed_name", `mutation{login:deleteProject(id:"x")}`,
			[]wantError{{"not authenticated", "login"}}},
		{"allowed_and_denied_mutation", `mutation{login(email:"a@b.c",password:"x"){accessToken} deleteProject(id:"x")}`,
			[]wantError{{"invalid email or password", "login"}, {"not authenticated", "deleteProject"}}},
		{"allowed_and_denied_query", `{authEnabled projects{id}}`,
			[]wantError{{"not authenticated", "projects"}}},
		{"fragment", `query{...F} fragment F on Query{projects{id}}`,
			[]wantError{{"not authenticated", "projects"}}},
		{"typename", `{__typename}`, nil},
		{"introspection", `{__schema{queryType{name}}}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := postGraphQL(t, srv, context.Background(), tc.query)
			require.Equal(t, http.StatusOK, res.Status, res.Body)
			var got []wantError
			for _, e := range res.Errors {
				require.Len(t, e.Path, 1)
				got = append(got, wantError{e.Message, fmt.Sprint(e.Path[0])})
			}
			assert.ElementsMatch(t, tc.want, got)
			if len(tc.want) == 0 {
				assert.NotContains(t, res.Body, "null")
			}
		})
	}
}

func TestAuthGate_WebSocket_EverySubscriptionDenied(t *testing.T) {
	srv, _ := newStubbedAuthGateServer(t, true)
	ts := httptest.NewServer(srv)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http"),
		&websocket.DialOptions{Subprotocols: []string{"graphql-transport-ws"}})
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()

	require.NoError(t, wsjson.Write(ctx, conn, map[string]any{"type": "connection_init"}))
	var ack wsMessage
	require.NoError(t, wsjson.Read(ctx, conn, &ack))
	require.Equal(t, "connection_ack", ack.Type)

	schema := authGateSchema()
	pending := map[string]bool{}
	for _, f := range schema.Subscription.Fields {
		if strings.HasPrefix(f.Name, "__") {
			continue
		}
		pending[f.Name] = true
		require.NoError(t, wsjson.Write(ctx, conn, map[string]any{
			"id":      f.Name,
			"type":    "subscribe",
			"payload": map[string]any{"query": minimalOperation(schema, "Subscription", f)},
		}))
	}
	require.Len(t, pending, 14)

	for len(pending) > 0 {
		var msg wsMessage
		require.NoError(t, wsjson.Read(ctx, conn, &msg), "still waiting for %v", pending)
		if msg.Type != "next" && msg.Type != "error" {
			continue
		}
		assert.True(t, pending[msg.ID], "unexpected message for %q", msg.ID)
		delete(pending, msg.ID)
		assert.Contains(t, string(msg.Payload), "not authenticated", msg.ID)
	}
}

func TestAuthGate_NestedGroupFields(t *testing.T) {
	srv, r := newAuthGateServer(t, true)
	groupID := cuid.New()
	createParentGroups(t, r.db, groupID)

	project := &models.Project{Name: "Group show", GroupID: &groupID}
	require.NoError(t, r.ProjectRepo.Create(context.Background(), project))

	userID := cuid.New()
	createParentUser(t, r.db, userID)
	membership := &models.UserGroupMember{ID: cuid.New(), UserID: userID, GroupID: groupID, Role: "MEMBER"}
	require.NoError(t, r.db.Create(membership).Error)

	addDevice := func(fingerprint, status string) *models.Device {
		d := &models.Device{
			ID: cuid.New(), Fingerprint: fingerprint, Name: fingerprint,
			Status: status, Permissions: models.DevicePermissionsReadOnly,
		}
		require.NoError(t, r.db.Create(d).Error)
		require.NoError(t, r.db.Create(&models.DeviceGroupMember{ID: cuid.New(), DeviceID: d.ID, GroupID: groupID}).Error)
		return d
	}
	addDevice("gate-revoked", models.DeviceStatusRevoked)
	other := addDevice("gate-other", models.DeviceStatusApproved)

	query := func(fields string) string {
		return `{checkDevice(fingerprint:"gate-revoked"){device{groups{id name isPersonal ` + fields + `}}}}`
	}
	member := createMemberContext(userID, "member@test.com", groupID)

	for field, secretID := range map[string]string{
		"projects": project.ID,
		"members":  membership.ID,
		"devices":  other.ID,
	} {
		t.Run(field+"_anonymous", func(t *testing.T) {
			res := postGraphQL(t, srv, context.Background(), query(field+"{id}"))
			assert.Equal(t, []string{"not authenticated"}, res.messages(), res.Body)
			assert.NotContains(t, res.Body, secretID)
		})
		t.Run(field+"_member", func(t *testing.T) {
			res := postGraphQL(t, srv, member, query(field+"{id}"))
			assert.Empty(t, res.Errors, res.Body)
			assert.Contains(t, res.Body, secretID)
		})
	}

	t.Run("plain_group_fields_anonymous", func(t *testing.T) {
		res := postGraphQL(t, srv, context.Background(), query(""))
		assert.Empty(t, res.Errors, res.Body)
		assert.Contains(t, res.Body, groupID)
	})

	t.Run("auth_disabled", func(t *testing.T) {
		_, off := newAuthGateServer(t, false)
		for _, field := range []string{"members", "projects", "devices"} {
			ran, err := interceptField(t, off, context.Background(), "UserGroup", field)
			assert.NoError(t, err, field)
			assert.True(t, ran, field)
		}
	})
}

// TestAuthGate_AnonymousReachableTypes pins which object types a caller
// without an identity can reach. If it fails, a schema change made a new type
// reachable from a pre-auth field: check its fields before accepting it.
func TestAuthGate_AnonymousReachableTypes(t *testing.T) {
	schema := authGateSchema()
	reached := map[string]bool{}
	var visit func(typeName string)
	visit = func(typeName string) {
		def := schema.Types[typeName]
		if reached[typeName] || (def.Kind != ast.Object && def.Kind != ast.Interface && def.Kind != ast.Union) {
			return
		}
		for _, possible := range schema.GetPossibleTypes(def) {
			if possible != def {
				visit(possible.Name)
			}
		}
		reached[typeName] = true
		for _, f := range def.Fields {
			if !authOnlyNestedFields[typeName+"."+f.Name] {
				visit(f.Type.Name())
			}
		}
	}
	for _, f := range allRootFields(schema) {
		if preAuthRootFields[f.key()] {
			visit(f.def.Type.Name())
		}
	}

	var got []string
	for name := range reached {
		got = append(got, name)
	}
	assert.ElementsMatch(t, []string{
		"AuthPayload", "AuthSettings", "AuthUser", "BuildInfo", "Device", "DeviceAuthStatus",
		"DeviceCheckResult", "DeviceRegistrationResult", "User", "UserGroup",
	}, got)
}
