package resolvers

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"
	"github.com/99designs/gqlgen/graphql"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
	"github.com/bbernstein/lacylights-go/internal/services/export"
	exporttables "github.com/bbernstein/lacylights-go/internal/services/export_tables"
	"github.com/bbernstein/lacylights-go/internal/services/version"
)

// TestExportMetadataFor checks how the export options turn into the
// metadata block of a JSON project export: no usable description means no
// block, and a real description is kept exactly as typed, with the export
// time in UTC and the server version.
func TestExportMetadataFor(t *testing.T) {
	now := time.Date(2026, 12, 4, 15, 4, 5, 0, time.FixedZone("EST", -5*60*60))
	str := func(s string) *string { return &s }
	withDesc := func(p *string) *generated.ExportOptionsInput {
		return &generated.ExportOptionsInput{Description: graphql.OmittableOf(p)}
	}

	// No usable description -> no metadata block.
	for name, opts := range map[string]*generated.ExportOptionsInput{
		"nil options":       nil,
		"description unset": {IncludeLooks: graphql.OmittableOf(func() *bool { b := false; return &b }())},
		"description null":  withDesc(nil),
		"empty string":      withDesc(str("")),
		"whitespace only":   withDesc(str(" \t\n ")),
	} {
		require.Nil(t, exportMetadataFor(opts, now), name)
	}

	// A real description is stored verbatim with time and version.
	in := "  Keep my spaces  "
	md := exportMetadataFor(withDesc(&in), now)
	require.NotNil(t, md)
	require.NotNil(t, md.Description)
	require.Equal(t, "  Keep my spaces  ", *md.Description)
	require.Equal(t, "2026-12-04T20:04:05Z", md.ExportedAt) // converted to UTC, RFC 3339
	require.Equal(t, version.GetBuildInfo().Version, md.LacyLightsVersion)
	require.NotEmpty(t, md.LacyLightsVersion)

	// The result does not alias the caller's string.
	in = "changed"
	require.Equal(t, "  Keep my spaces  ", *md.Description)
}

// projectExportJSON runs Query.projectExport (or, with useMutation, the
// deprecated Mutation.exportProject) through the GraphQL client and returns
// jsonContent. opts is sent as the options variable; nil leaves it out.
func projectExportJSON(t *testing.T, c *client.Client, projectID string, opts map[string]any, useMutation bool) string {
	t.Helper()
	op := "query"
	field := "projectExport"
	if useMutation {
		op = "mutation"
		field = "exportProject"
	}
	q := op + `($id: ID!, $o: ExportOptionsInput) { ` + field + `(projectId: $id, options: $o) { jsonContent } }`
	vars := []client.Option{client.Var("id", projectID)}
	if opts != nil {
		vars = append(vars, client.Var("o", opts))
	}
	var resp map[string]struct{ JSONContent string }
	require.NoError(t, c.Post(q, &resp, vars...))
	return resp[field].JSONContent
}

// TestProjectExport_WritesDescriptionToMetadata checks that a description
// passed in the export options ends up in metadata.description, through
// both the query and the deprecated mutation, together with the export
// time and the server version.
func TestProjectExport_WritesDescriptionToMetadata(t *testing.T) {
	c, r, cleanup := testSetup(t)
	defer cleanup()
	s := seedDataExport(t, r, nil, nil)
	const desc = "Custom export description for testing"

	for _, useMutation := range []bool{false, true} {
		name := "query"
		if useMutation {
			name = "mutation"
		}
		jsonContent := projectExportJSON(t, c, s.projectID, map[string]any{"description": desc}, useMutation)
		parsed, err := export.ParseExportedProject(jsonContent)
		require.NoError(t, err, name)
		require.NotNil(t, parsed.Metadata, name)
		require.NotNil(t, parsed.Metadata.Description, name)
		require.Equal(t, desc, *parsed.Metadata.Description, name)
		require.Equal(t, version.GetBuildInfo().Version, parsed.Metadata.LacyLightsVersion, name)
		exportedAt, err := time.Parse(time.RFC3339, parsed.Metadata.ExportedAt)
		require.NoError(t, err, name)
		require.WithinDuration(t, time.Now(), exportedAt, time.Minute, name)
		// The exact check the lacylights-test contract test makes.
		require.Contains(t, jsonContent, desc, name)
	}

	// The include flags still work alongside a description.
	jsonContent := projectExportJSON(t, c, s.projectID, map[string]any{"description": "x", "includeLooks": false}, false)
	parsed, err := export.ParseExportedProject(jsonContent)
	require.NoError(t, err)
	require.Empty(t, parsed.Looks)
	require.NotNil(t, parsed.Metadata)
	require.NotNil(t, parsed.Metadata.Description)
	require.Equal(t, "x", *parsed.Metadata.Description)
}

// TestProjectExport_NoDescription_OutputUnchanged checks that an export
// without a usable description is byte-for-byte the same as an export with
// no options at all, with no "metadata" key. This is what the fe app sends.
func TestProjectExport_NoDescription_OutputUnchanged(t *testing.T) {
	c, r, cleanup := testSetup(t)
	defer cleanup()
	s := seedDataExport(t, r, nil, nil)

	base := projectExportJSON(t, c, s.projectID, nil, false)
	require.NotContains(t, base, `"metadata"`)

	cases := []struct {
		name string
		opts map[string]any
	}{
		{"empty options", map[string]any{}},
		{"description null", map[string]any{"description": nil}},
		{"description empty", map[string]any{"description": ""}},
		{"description spaces", map[string]any{"description": "   "}},
		{"fe include flags", map[string]any{"includeFixtures": true, "includeLooks": true, "includeCueLists": true}},
	}
	for _, tc := range cases {
		got := projectExportJSON(t, c, s.projectID, tc.opts, false)
		require.Equal(t, base, got, tc.name)
		require.NotContains(t, got, `"metadata"`, tc.name)
		parsed, err := export.ParseExportedProject(got)
		require.NoError(t, err, tc.name)
		require.Nil(t, parsed.Metadata, tc.name)
	}
}

// TestProjectExport_DescriptionRoundTrip checks that a description with
// quotes, a newline, emoji and HTML characters survives a parse round trip
// exactly, and that a file with a metadata block imports exactly like the
// same export without one (same stats and warnings).
func TestProjectExport_DescriptionRoundTrip(t *testing.T) {
	c, r, cleanup := testSetup(t)
	defer cleanup()
	s := seedDataExport(t, r, nil, nil)
	const desc = "Act 2 \"finale\"\nline two — ✨ <b>&</b>"

	withDesc := projectExportJSON(t, c, s.projectID, map[string]any{"description": desc}, false)
	parsed, err := export.ParseExportedProject(withDesc)
	require.NoError(t, err)
	require.NotNil(t, parsed.Metadata)
	require.NotNil(t, parsed.Metadata.Description)
	require.Equal(t, desc, *parsed.Metadata.Description)

	plain := projectExportJSON(t, c, s.projectID, nil, false)

	type importResult struct {
		ProjectID string
		Warnings  []string
		Stats     struct {
			FixtureDefinitionsCreated int
			FixtureInstancesCreated   int
			LooksCreated              int
			CueListsCreated           int
			CuesCreated               int
			LookBoardsCreated         int
		}
	}
	importJSON := func(jsonContent, name string) importResult {
		t.Helper()
		var resp struct{ ImportProject importResult }
		require.NoError(t, c.Post(`mutation($j: String!, $n: String) {
			importProject(jsonContent: $j, options: {mode: CREATE, projectName: $n}) {
				projectId warnings
				stats { fixtureDefinitionsCreated fixtureInstancesCreated looksCreated cueListsCreated cuesCreated lookBoardsCreated }
			}
		}`, &resp, client.Var("j", jsonContent), client.Var("n", name)), name)
		require.NotEmpty(t, resp.ImportProject.ProjectID, name)
		return resp.ImportProject
	}

	a := importJSON(withDesc, "Round Trip")
	b := importJSON(plain, "Round Trip Plain")
	require.Equal(t, b.Stats, a.Stats)
	require.Equal(t, b.Warnings, a.Warnings)
	require.NotEqual(t, a.ProjectID, b.ProjectID)
}

// TestProjectExport_DescriptionCountsTowardSizeLimit checks that the
// metadata block is added before the opt-in EXPORT_MAX_BYTES check, so the
// limit still covers the whole file.
func TestProjectExport_DescriptionCountsTowardSizeLimit(t *testing.T) {
	_, r, cleanup := testSetup(t)
	defer cleanup()
	restoreProjectExportBound(t)
	s := seedDataExport(t, r, nil, nil)
	q := r.Query().(*queryResolver)
	ctx := context.Background()

	base, err := q.ProjectExport(ctx, s.projectID, nil)
	require.NoError(t, err)

	r.SetExportLimits(ExportLimits{MaxBytes: len(base.JSONContent)})
	t.Cleanup(func() { r.SetExportLimits(ExportLimits{}) })

	// Unchanged: exactly at the limit is fine.
	_, err = q.ProjectExport(ctx, s.projectID, nil)
	require.NoError(t, err)

	// A long description pushes the file over the limit.
	long := strings.Repeat("d", 200)
	_, err = q.ProjectExport(ctx, s.projectID, &generated.ExportOptionsInput{Description: graphql.OmittableOf(&long)})
	require.ErrorIs(t, err, exporttables.ErrTooLarge)
}
