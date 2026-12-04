package resolvers

import (
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/stretchr/testify/require"

	"github.com/bbernstein/lacylights-go/internal/graphql/generated"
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
