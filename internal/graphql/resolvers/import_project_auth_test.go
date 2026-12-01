package resolvers

import (
	"context"
	"errors"
	"testing"

	"github.com/99designs/gqlgen/graphql"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
	"github.com/bbernstein/lacylights-go/internal/services/export"
)

// mergeExportJSON builds a minimal export with one non-built-in
// MergeAuth/<model> dimmer definition, so a test can tell whether the import
// service ran by looking that definition up afterwards.
func mergeExportJSON(t *testing.T, model string) string {
	t.Helper()
	exported := &export.ExportedProject{
		Version: "1.0",
		Project: &export.ExportProjectInfo{
			OriginalID: "orig",
			Name:       "Src",
		},
		FixtureDefinitions: []export.ExportedFixtureDefinition{
			{
				RefID:        "def-1",
				Manufacturer: "MergeAuth",
				Model:        model,
				Type:         "DIMMER",
				IsBuiltIn:    false,
				Channels: []export.ExportedChannelDefinition{
					{Name: "Dimmer", Type: "INTENSITY", Offset: 0, MinValue: 0, MaxValue: 255, DefaultValue: 0},
				},
			},
		},
	}
	jsonStr, err := exported.ToJSON()
	require.NoError(t, err)
	return jsonStr
}

// mergeAuthDefinitionExists reports whether a MergeAuth/<model> definition
// was written by an import.
func mergeAuthDefinitionExists(t *testing.T, r *Resolver, model string) bool {
	t.Helper()
	defs, err := r.FixtureRepo.FindDefinitionsByManufacturerModel(context.Background(), "MergeAuth", model)
	require.NoError(t, err)
	return len(defs) > 0
}

func mergeOptions(projectID string) generated.ImportOptionsInput {
	return generated.ImportOptionsInput{
		Mode:            generated.ImportModeMerge,
		TargetProjectID: graphql.OmittableOf(&projectID),
	}
}

func TestImportProject_MergeRequiresProjectAccess(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)

	group := createTestGroup(t, r, "g1")
	other := createTestGroup(t, r, "g2")
	target := &models.Project{Name: "Target", GroupID: &group.ID}
	require.NoError(t, r.ProjectRepo.Create(context.Background(), target))
	projectID := target.ID

	// Anonymous caller: rejected before the import service runs.
	_, err := m.ImportProject(context.Background(), mergeExportJSON(t, "Anon"), mergeOptions(projectID))
	if !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous: err = %v, want ErrNotAuthenticated", err)
	}
	if mergeAuthDefinitionExists(t, r, "Anon") {
		t.Error("anonymous: definition was imported despite rejection")
	}

	// Member of a different group: rejected.
	_, err = m.ImportProject(createMemberContext("u2", "u2@test.com", other.ID), mergeExportJSON(t, "OtherGroup"), mergeOptions(projectID))
	if !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("other group: err = %v, want ErrNotAuthorized", err)
	}
	if mergeAuthDefinitionExists(t, r, "OtherGroup") {
		t.Error("other group: definition was imported despite rejection")
	}

	// Member of the target project's group: allowed.
	result, err := m.ImportProject(createMemberContext("u1", "u1@test.com", group.ID), mergeExportJSON(t, "Member"), mergeOptions(projectID))
	require.NoError(t, err, "member of target group")
	require.NotNil(t, result)
	require.Equal(t, projectID, result.ProjectID)
	if !mergeAuthDefinitionExists(t, r, "Member") {
		t.Error("member: definition was not imported")
	}

	// System admin: allowed.
	result, err = m.ImportProject(createAdminContext(), mergeExportJSON(t, "Admin"), mergeOptions(projectID))
	require.NoError(t, err, "admin")
	require.NotNil(t, result)
	if !mergeAuthDefinitionExists(t, r, "Admin") {
		t.Error("admin: definition was not imported")
	}
}

func TestImportProject_MergeWithoutTargetRequiresAuthentication(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)

	opts := generated.ImportOptionsInput{Mode: generated.ImportModeMerge}

	// A direct resolver call has no gqlgen panic recovery. Without the guard
	// the service returns nil stats for a missing target and the resolver
	// dereferences it; NotPanics turns that into an explicit test FAIL instead
	// of crashing the whole package's test binary.
	var err error
	require.NotPanics(t, func() {
		_, err = m.ImportProject(context.Background(), mergeExportJSON(t, "NoTarget"), opts)
	})
	if !errors.Is(err, ErrNotAuthenticated) {
		t.Errorf("anonymous MERGE without target: err = %v, want ErrNotAuthenticated", err)
	}
}

func TestImportProject_CreateModeUnchanged(t *testing.T) {
	r, cleanup := setupGroupAdminTestResolver(t, true)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)

	group := createTestGroup(t, r, "g1")

	result, err := m.ImportProject(
		createMemberContext("u1", "u1@test.com", group.ID),
		mergeExportJSON(t, "Create"),
		generated.ImportOptionsInput{Mode: generated.ImportModeCreate},
	)
	require.NoError(t, err)
	require.NotNil(t, result)

	project, err := r.ProjectRepo.FindByID(context.Background(), result.ProjectID)
	require.NoError(t, err)
	require.NotNil(t, project)
	require.NotNil(t, project.GroupID, "CREATE should assign the caller's group")
	require.Equal(t, group.ID, *project.GroupID)
}

func TestImportProject_AuthDisabledMergeAllowsAnonymous(t *testing.T) {
	_, r, cleanup := testSetup(t)
	defer cleanup()
	m := r.Mutation().(*mutationResolver)

	target := &models.Project{Name: "Target"}
	require.NoError(t, r.ProjectRepo.Create(context.Background(), target))

	result, err := m.ImportProject(context.Background(), mergeExportJSON(t, "AuthOff"), mergeOptions(target.ID))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, target.ID, result.ProjectID)
	if !mergeAuthDefinitionExists(t, r, "AuthOff") {
		t.Error("auth off: definition was not imported")
	}
}
