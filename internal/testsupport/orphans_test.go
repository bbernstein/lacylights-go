package testsupport

import (
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// orphanSchema is the minimal set of tables OrphanCounts reads: each table
// gets an id plus the reference columns OrphanCounts checks.
var orphanSchema = map[string][]string{
	"projects":              nil,
	"fixture_instances":     {"project_id"},
	"instance_channels":     {"fixture_id"},
	"looks":                 {"project_id"},
	"fixture_values":        {"look_id", "fixture_id"},
	"cue_lists":             {"project_id"},
	"cues":                  {"cue_list_id", "look_id"},
	"effects":               {"project_id"},
	"cue_effects":           {"cue_id", "effect_id"},
	"effect_fixtures":       {"effect_id", "fixture_id"},
	"effect_channels":       {"effect_fixture_id"},
	"look_boards":           {"project_id"},
	"look_board_buttons":    {"look_board_id", "look_id"},
	"fixture_groups":        {"project_id"},
	"fixture_group_members": {"group_id", "fixture_id"},
	"operations":            {"project_id"},
	"operation_pointers":    {"project_id"},
	"preview_sessions":      {"project_id"},
	"project_users":         {"project_id"},
}

func newOrphanSchemaDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := OpenMemoryDB(t, sqlite.Open(":memory:"), &gorm.Config{})
	for table, cols := range orphanSchema {
		defs := []string{"id TEXT PRIMARY KEY"}
		for _, c := range cols {
			defs = append(defs, c+" TEXT")
		}
		require.NoError(t, db.Exec("CREATE TABLE "+table+" ("+strings.Join(defs, ", ")+")").Error)
	}
	return db
}

func TestOrphanCounts_CleanSchemaAllZero(t *testing.T) {
	db := newOrphanSchemaDB(t)

	counts, err := OrphanCounts(db)
	require.NoError(t, err)
	assert.Len(t, counts, 24)
	for key, n := range counts {
		assert.Zero(t, n, key)
	}
	// Spot-check that the documented keys are present.
	for _, key := range []string{
		"instance_channels.fixture_id",
		"cue_effects.cue_id",
		"effect_channels.effect_fixture_id",
		"fixture_group_members.group_id",
		"project_users.project_id",
	} {
		_, ok := counts[key]
		assert.True(t, ok, "missing key %s", key)
	}
}

func TestOrphanCounts_ReportsOrphan(t *testing.T) {
	db := newOrphanSchemaDB(t)
	require.NoError(t, db.Exec("INSERT INTO instance_channels (id, fixture_id) VALUES ('ic1', 'missing')").Error)
	// Rows whose reference column is NULL or empty are not orphans.
	require.NoError(t, db.Exec("INSERT INTO instance_channels (id, fixture_id) VALUES ('ic2', NULL)").Error)
	require.NoError(t, db.Exec("INSERT INTO instance_channels (id, fixture_id) VALUES ('ic3', '')").Error)
	// A row whose parent exists is not an orphan.
	require.NoError(t, db.Exec("INSERT INTO fixture_instances (id, project_id) VALUES ('f1', NULL)").Error)
	require.NoError(t, db.Exec("INSERT INTO instance_channels (id, fixture_id) VALUES ('ic4', 'f1')").Error)

	counts, err := OrphanCounts(db)
	require.NoError(t, err)
	assert.Equal(t, int64(1), counts["instance_channels.fixture_id"])
	for key, n := range counts {
		if key != "instance_channels.fixture_id" {
			assert.Zero(t, n, key)
		}
	}
}

func TestOrphanCounts_MissingTableReturnsError(t *testing.T) {
	db := OpenMemoryDB(t, sqlite.Open(":memory:"), &gorm.Config{})

	counts, err := OrphanCounts(db)
	assert.Error(t, err)
	assert.Nil(t, counts)
}
