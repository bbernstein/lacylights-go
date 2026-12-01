package resolvers

import (
	"context"
	"errors"
	"testing"

	"github.com/99designs/gqlgen/graphql"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
	"github.com/bbernstein/lacylights-go/internal/middleware"
)

// authTestOFLFixture is the same minimal OFL fixture JSON as
// minimalOFLFixture in internal/services/ofl/service_test.go.
const authTestOFLFixture = `{
	"name": "Test Fixture",
	"categories": ["Color Changer"],
	"availableChannels": {
		"Dimmer": {
			"capability": {
				"type": "Intensity"
			}
		}
	},
	"modes": [
		{
			"name": "1 Channel",
			"channels": ["Dimmer"]
		}
	]
}`

// createDeviceContext builds the context the auth middleware produces for an
// approved device with no JWT session (the device-only fallback in
// internal/middleware/auth.go). MCP clients authenticate this way as OPERATOR
// devices.
func createDeviceContext(permissions string) context.Context {
	role := "USER"
	switch permissions {
	case models.DevicePermissionsAdmin:
		role = "ADMIN"
	case models.DevicePermissionsOperator:
		role = "OPERATOR"
	}
	device := &models.Device{
		ID:          "test-device-id",
		Status:      models.DeviceStatusApproved,
		Permissions: permissions,
	}
	ctx := context.Background()
	ctx = context.WithValue(ctx, middleware.ContextKeyDevice, device)
	ctx = context.WithValue(ctx, middleware.ContextKeyDevicePermissions, permissions)
	ctx = context.WithValue(ctx, middleware.ContextKeyUserRole, role)
	return ctx
}

// authDimmerInput returns a two-channel user dimmer definition input.
func authDimmerInput(model string) generated.CreateFixtureDefinitionInput {
	return generated.CreateFixtureDefinitionInput{
		Manufacturer: "AuthTest",
		Model:        model,
		Type:         generated.FixtureTypeDimmer,
		Channels: []*generated.CreateChannelDefinitionInput{
			{Name: "Dimmer", Type: generated.ChannelTypeIntensity, Offset: 0, MinValue: 0, MaxValue: 255, DefaultValue: 0},
			{Name: "Strobe", Type: generated.ChannelTypeStrobe, Offset: 1, MinValue: 0, MaxValue: 255, DefaultValue: 0},
		},
	}
}

func TestCreateFixtureDefinition_RequiresAuthentication(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)
	ctx := context.Background()

	if _, err := m.CreateFixtureDefinition(context.Background(), authDimmerInput("Anon")); !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous: err = %v, want ErrNotAuthenticated", err)
	}
	existing, err := r.FixtureRepo.FindDefinitionBySourceManufacturerModel(ctx, models.FixtureSourceUser, "AuthTest", "Anon")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if existing != nil {
		t.Errorf("anonymous create persisted definition %s", existing.ID)
	}

	if _, err := m.CreateFixtureDefinition(createUserContext("u", "u@test.com"), authDimmerInput("ByUser")); err != nil {
		t.Errorf("USER: unexpected err %v", err)
	}

	// The MCP path: an approved OPERATOR device with no JWT session.
	if _, err := m.CreateFixtureDefinition(createDeviceContext(models.DevicePermissionsOperator), authDimmerInput("ByDevice")); err != nil {
		t.Errorf("OPERATOR device: unexpected err %v", err)
	}
}

func TestBulkCreateFixtureDefinitions_RequiresAuthentication(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)

	empty := generated.BulkFixtureDefinitionCreateInput{Definitions: []*generated.CreateFixtureDefinitionInput{}}
	if _, err := m.BulkCreateFixtureDefinitions(context.Background(), empty); !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous empty list: err = %v, want ErrNotAuthenticated", err)
	}

	one := authDimmerInput("BulkAnon")
	if _, err := m.BulkCreateFixtureDefinitions(context.Background(), generated.BulkFixtureDefinitionCreateInput{
		Definitions: []*generated.CreateFixtureDefinitionInput{&one},
	}); !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous one: err = %v, want ErrNotAuthenticated", err)
	}

	byUser := authDimmerInput("BulkUser")
	result, err := m.BulkCreateFixtureDefinitions(createUserContext("u", "u@test.com"), generated.BulkFixtureDefinitionCreateInput{
		Definitions: []*generated.CreateFixtureDefinitionInput{&byUser},
	})
	if err != nil {
		t.Fatalf("USER: unexpected err %v", err)
	}
	if len(result) != 1 {
		t.Errorf("USER: len(result) = %d, want 1", len(result))
	}
}

func TestImportOFLFixture_RequiresAuthentication(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)
	ctx := context.Background()

	input := generated.ImportOFLFixtureInput{Manufacturer: "Generic", OflFixtureJSON: authTestOFLFixture}
	if _, err := m.ImportOFLFixture(context.Background(), input); !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous: err = %v, want ErrNotAuthenticated", err)
	}
	existing, err := r.FixtureRepo.FindDefinitionBySourceManufacturerModel(ctx, models.FixtureSourceOFL, "Generic", "Test Fixture")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if existing != nil {
		t.Errorf("anonymous import persisted definition %s", existing.ID)
	}

	userCtx := createUserContext("u", "u@test.com")
	if _, err := m.ImportOFLFixture(userCtx, input); err != nil {
		t.Fatalf("USER: unexpected err %v", err)
	}

	// Phase 2 ruling: replace=true stays at the authenticated tier.
	trueVal := true
	replaceInput := generated.ImportOFLFixtureInput{
		Manufacturer:   "Generic",
		OflFixtureJSON: authTestOFLFixture,
		Replace:        graphql.OmittableOf(&trueVal),
	}
	if _, err := m.ImportOFLFixture(userCtx, replaceInput); err != nil {
		t.Errorf("USER replace=true: unexpected err %v", err)
	}
}

func TestUpdateFixtureDefinition_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)
	ctx := context.Background()

	def, err := m.CreateFixtureDefinition(createAdminContext(), authDimmerInput("UpdTarget"))
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	assertIntact := func(label string) {
		t.Helper()
		channels, err := r.FixtureRepo.GetDefinitionChannels(ctx, def.ID)
		if err != nil {
			t.Fatalf("%s: channels: %v", label, err)
		}
		if len(channels) != 2 {
			t.Errorf("%s: len(channels) = %d, want 2", label, len(channels))
		}
		reloaded, err := r.FixtureRepo.FindDefinitionByID(ctx, def.ID)
		if err != nil || reloaded == nil {
			t.Fatalf("%s: reload: %v %v", label, reloaded, err)
		}
		if reloaded.Model != "UpdTarget" {
			t.Errorf("%s: model = %q, want UpdTarget", label, reloaded.Model)
		}
	}

	if _, err := m.UpdateFixtureDefinition(context.Background(), def.ID, authDimmerInput("Hacked")); !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous: err = %v, want ErrNotAuthenticated", err)
	}
	assertIntact("anonymous")

	if _, err := m.UpdateFixtureDefinition(createUserContext("u", "u@test.com"), def.ID, authDimmerInput("Hacked")); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("USER: err = %v, want ErrNotAuthorized", err)
	}
	assertIntact("USER")

	if _, err := m.UpdateFixtureDefinition(createDeviceContext(models.DevicePermissionsOperator), def.ID, authDimmerInput("Hacked")); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("OPERATOR device: err = %v, want ErrNotAuthorized", err)
	}
	assertIntact("OPERATOR device")

	if _, err := m.UpdateFixtureDefinition(createAdminContext(), def.ID, authDimmerInput("Renamed")); err != nil {
		t.Fatalf("admin: unexpected err %v", err)
	}
	reloaded, err := r.FixtureRepo.FindDefinitionByID(ctx, def.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("reload after admin update: %v %v", reloaded, err)
	}
	if reloaded.Model != "Renamed" {
		t.Errorf("admin: model = %q, want Renamed", reloaded.Model)
	}

	// An ADMIN-permission device (no JWT) passes the admin tier.
	if _, err := m.UpdateFixtureDefinition(createDeviceContext(models.DevicePermissionsAdmin), def.ID, authDimmerInput("RenamedByDevice")); err != nil {
		t.Fatalf("ADMIN device: unexpected err %v", err)
	}
	reloaded, err = r.FixtureRepo.FindDefinitionByID(ctx, def.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("reload after ADMIN device update: %v %v", reloaded, err)
	}
	if reloaded.Model != "RenamedByDevice" {
		t.Errorf("ADMIN device: model = %q, want RenamedByDevice", reloaded.Model)
	}
}

func TestBulkUpdateFixtureDefinitions_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)
	ctx := context.Background()

	def, err := m.CreateFixtureDefinition(createAdminContext(), authDimmerInput("BulkUpdTarget"))
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	newModel := "BulkRenamed"
	input := generated.BulkFixtureDefinitionUpdateInput{
		Definitions: []*generated.FixtureDefinitionUpdateItem{
			{DefinitionID: def.ID, Model: graphql.OmittableOf(&newModel)},
		},
	}
	modelOf := func() string {
		t.Helper()
		reloaded, err := r.FixtureRepo.FindDefinitionByID(ctx, def.ID)
		if err != nil || reloaded == nil {
			t.Fatalf("reload: %v %v", reloaded, err)
		}
		return reloaded.Model
	}

	empty := generated.BulkFixtureDefinitionUpdateInput{Definitions: []*generated.FixtureDefinitionUpdateItem{}}
	if _, err := m.BulkUpdateFixtureDefinitions(context.Background(), empty); !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous empty list: err = %v, want ErrNotAuthenticated", err)
	}

	if _, err := m.BulkUpdateFixtureDefinitions(context.Background(), input); !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous: err = %v, want ErrNotAuthenticated", err)
	}
	if got := modelOf(); got != "BulkUpdTarget" {
		t.Errorf("after anonymous: model = %q, want BulkUpdTarget", got)
	}

	if _, err := m.BulkUpdateFixtureDefinitions(createUserContext("u", "u@test.com"), input); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("USER: err = %v, want ErrNotAuthorized", err)
	}
	if got := modelOf(); got != "BulkUpdTarget" {
		t.Errorf("after USER: model = %q, want BulkUpdTarget", got)
	}

	if _, err := m.BulkUpdateFixtureDefinitions(createAdminContext(), input); err != nil {
		t.Fatalf("admin: unexpected err %v", err)
	}
	if got := modelOf(); got != newModel {
		t.Errorf("after admin: model = %q, want %q", got, newModel)
	}
}

func TestDeleteFixtureDefinition_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)
	ctx := context.Background()

	def, err := m.CreateFixtureDefinition(createAdminContext(), authDimmerInput("DelTarget"))
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	assertExists := func(label string) {
		t.Helper()
		found, err := r.FixtureRepo.FindDefinitionByID(ctx, def.ID)
		if err != nil {
			t.Fatalf("%s: lookup: %v", label, err)
		}
		if found == nil {
			t.Errorf("%s: definition was deleted", label)
		}
	}

	ok, err := m.DeleteFixtureDefinition(context.Background(), def.ID)
	if ok || !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous: (%v, %v), want (false, ErrNotAuthenticated)", ok, err)
	}
	assertExists("anonymous")

	ok, err = m.DeleteFixtureDefinition(createUserContext("u", "u@test.com"), def.ID)
	if ok || !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("USER: (%v, %v), want (false, ErrNotAuthorized)", ok, err)
	}
	assertExists("USER")

	ok, err = m.DeleteFixtureDefinition(createAdminContext(), def.ID)
	if err != nil || !ok {
		t.Fatalf("admin: (%v, %v), want (true, nil)", ok, err)
	}
	found, err := r.FixtureRepo.FindDefinitionByID(ctx, def.ID)
	if err != nil {
		t.Fatalf("lookup after admin delete: %v", err)
	}
	if found != nil {
		t.Errorf("admin delete left definition %s in place", def.ID)
	}
}

func TestBulkDeleteFixtureDefinitions_RequiresAdmin(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)
	ctx := context.Background()
	userCtx := createUserContext("u", "u@test.com")

	if _, err := m.BulkDeleteFixtureDefinitions(context.Background(), []string{}); !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous empty list: err = %v, want ErrNotAuthenticated", err)
	}
	if _, err := m.BulkDeleteFixtureDefinitions(userCtx, []string{}); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("USER empty list: err = %v, want ErrNotAuthorized", err)
	}

	def, err := m.CreateFixtureDefinition(createAdminContext(), authDimmerInput("BulkDelTarget"))
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	assertExists := func(label string) {
		t.Helper()
		found, err := r.FixtureRepo.FindDefinitionByID(ctx, def.ID)
		if err != nil {
			t.Fatalf("%s: lookup: %v", label, err)
		}
		if found == nil {
			t.Errorf("%s: definition was deleted", label)
		}
	}

	if _, err := m.BulkDeleteFixtureDefinitions(context.Background(), []string{def.ID}); !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous: err = %v, want ErrNotAuthenticated", err)
	}
	assertExists("anonymous")

	if _, err := m.BulkDeleteFixtureDefinitions(userCtx, []string{def.ID}); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("USER: err = %v, want ErrNotAuthorized", err)
	}
	assertExists("USER")

	result, err := m.BulkDeleteFixtureDefinitions(createAdminContext(), []string{def.ID})
	if err != nil {
		t.Fatalf("admin: unexpected err %v", err)
	}
	if result.DeletedCount != 1 {
		t.Errorf("admin: DeletedCount = %d, want 1", result.DeletedCount)
	}
}

// With auth disabled (the rpi/mac default and the lacylights-test hub),
// every definition mutation stays open to anonymous callers.
func TestDefinitionMutations_AuthDisabledAllowsAnonymous(t *testing.T) {
	_, r, cleanup := testSetup(t)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)
	ctx := context.Background()

	def, err := m.CreateFixtureDefinition(ctx, authDimmerInput("Open"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := m.UpdateFixtureDefinition(ctx, def.ID, authDimmerInput("OpenRenamed")); err != nil {
		t.Errorf("update: %v", err)
	}

	bulkInput := authDimmerInput("OpenBulk")
	created, err := m.BulkCreateFixtureDefinitions(ctx, generated.BulkFixtureDefinitionCreateInput{
		Definitions: []*generated.CreateFixtureDefinitionInput{&bulkInput},
	})
	if err != nil {
		t.Fatalf("bulkCreate: %v", err)
	}
	if len(created) != 1 {
		t.Fatalf("bulkCreate: len = %d, want 1", len(created))
	}

	bulkModel := "OpenBulkRenamed"
	if _, err := m.BulkUpdateFixtureDefinitions(ctx, generated.BulkFixtureDefinitionUpdateInput{
		Definitions: []*generated.FixtureDefinitionUpdateItem{
			{DefinitionID: created[0].ID, Model: graphql.OmittableOf(&bulkModel)},
		},
	}); err != nil {
		t.Errorf("bulkUpdate: %v", err)
	}

	if _, err := m.ImportOFLFixture(ctx, generated.ImportOFLFixtureInput{
		Manufacturer:   "Generic",
		OflFixtureJSON: authTestOFLFixture,
	}); err != nil {
		t.Errorf("importOFLFixture: %v", err)
	}

	if _, err := m.DeleteFixtureDefinition(ctx, def.ID); err != nil {
		t.Errorf("delete: %v", err)
	}
	if _, err := m.BulkDeleteFixtureDefinitions(ctx, []string{created[0].ID}); err != nil {
		t.Errorf("bulkDelete: %v", err)
	}
}
