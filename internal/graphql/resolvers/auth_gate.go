package resolvers

import (
	"context"
	"strings"

	"github.com/99designs/gqlgen/graphql"

	"github.com/bbernstein/lacylights-go/internal/middleware"
)

// preAuthRootFields are the root fields that run without an identity when auth
// is enabled. Keys are "Object.field". Every other root field is denied, so a
// new root field needs no entry here unless a client calls it before login.
// testdata/auth_gate_root_fields.txt must classify every root field.
var preAuthRootFields = map[string]bool{
	// The fe's AuthContext calls these on page load to find out whether auth
	// is on, who is logged in, and whether this device is approved. It also
	// uses refreshToken to replace an expired access token.
	"Query.me":                       true, // null, not an error, when anonymous
	"Query.authEnabled":              true,
	"Query.checkDeviceAuthorization": true,
	"Mutation.login":                 true,
	"Mutation.register":              true,
	"Mutation.refreshToken":          true,

	// The MCP server calls these at startup to register itself as a device.
	// The fe's DeviceRegistration page also calls registerDevice.
	"Query.authSettings":      true,
	"Query.checkDevice":       true,
	"Mutation.registerDevice": true,

	// Device authorization with a code. The caller has no identity yet.
	"Mutation.authorizeDevice": true,

	// Version information. GET /health publishes the same values.
	"Query.buildInfo": true,
}

// directLoopbackRootFields are the root fields that also run without an identity
// when the request comes straight from a program on this host (see
// middleware.IsDirectLoopback). Keys are "Object.field". The Raspberry Pi's
// Wi-Fi recovery and health scripts call these two and have no credentials.
var directLoopbackRootFields = map[string]bool{
	"Mutation.startAPMode": true,
	"Query.wifiStatus":     true,
}

// authOnlyNestedFields are the non-root fields that also need an identity when
// auth is enabled. Keys are "Object.field". The fe reads groups { id name
// isPersonal } of its own device before login, so the other UserGroup fields
// stay open; these three return project, user and device data.
var authOnlyNestedFields = map[string]bool{
	"UserGroup.members":  true,
	"UserGroup.projects": true,
	"UserGroup.devices":  true,
}

// authGate is a gqlgen extension that applies default-deny authentication to
// the root fields of Query, Mutation and Subscription. See AuthGate.
type authGate struct {
	resolver *Resolver
}

var (
	_ graphql.HandlerExtension = (*authGate)(nil)
	_ graphql.FieldInterceptor = (*authGate)(nil)
)

// AuthGate returns the gqlgen extension that requires an identity (a JWT
// session or an approved device) for every root field when auth is enabled.
// New root fields are denied by default; the exceptions are preAuthRootFields,
// directLoopbackRootFields (only for direct loopback requests), and GraphQL
// introspection (names starting with "__"; the schema is public).
// A denied field returns ErrNotAuthenticated and its resolver does not run.
// When auth is disabled, the gate does nothing.
//
// The gate adds to the checks inside the resolvers and replaces none of them.
//
// It is a FieldInterceptor, not a RootFieldInterceptor (AroundRootFields),
// because gqlgen's generated _Subscription never calls root-field interceptors.
// With those, subscriptions would not be checked.
func (r *Resolver) AuthGate() graphql.HandlerExtension {
	return &authGate{resolver: r}
}

// ExtensionName implements graphql.HandlerExtension.
func (g *authGate) ExtensionName() string { return "AuthGate" }

// Validate implements graphql.HandlerExtension.
func (g *authGate) Validate(graphql.ExecutableSchema) error { return nil }

// InterceptField implements graphql.FieldInterceptor. It runs for every field
// of every type, so the auth-off check and the map lookups come first.
func (g *authGate) InterceptField(ctx context.Context, next graphql.Resolver) (any, error) {
	if !g.resolver.isAuthEnabled(ctx) {
		return next(ctx)
	}

	fc := graphql.GetFieldContext(ctx)
	object, field := fc.Object, fc.Field.Name
	if !needsIdentity(object, field) || middleware.IsAuthenticated(ctx) {
		return next(ctx)
	}
	if directLoopbackRootFields[object+"."+field] && middleware.IsDirectLoopback(ctx) {
		return next(ctx)
	}
	return nil, ErrNotAuthenticated
}

// needsIdentity reports whether a field is closed to callers without an
// identity when auth is enabled. field is the schema name, never the alias.
func needsIdentity(object, field string) bool {
	switch object {
	case "Query", "Mutation", "Subscription":
		return !strings.HasPrefix(field, "__") && !preAuthRootFields[object+"."+field]
	default:
		return authOnlyNestedFields[object+"."+field]
	}
}
