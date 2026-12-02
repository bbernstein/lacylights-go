package migrations

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// openNormalizedEnforceFileDB opens a file DB and runs EnforceForeignKeys
// once on it, so the schema is canonical and one backup exists. It returns
// the DB, its path, and options whose backup fails the test, for a later
// run that must change nothing.
func openNormalizedEnforceFileDB(t *testing.T) (*gorm.DB, string, EnforceOptions) {
	t.Helper()
	db, path := openEnforceFileDB(t)
	captureLog(t)
	first, err := EnforceForeignKeys(db, path, enforceOpts())
	require.NoError(t, err)
	require.True(t, first.Enforce)
	require.Len(t, preFKFiles(t, path), 1)

	opts := enforceOpts()
	opts.Now = func() time.Time { return enforceNow.Add(time.Hour) }
	opts.Backup = func(*gorm.DB, string) error {
		t.Fatal("backup must not run when cleanup keeps every violating row")
		return nil
	}
	return db, path, opts
}

// A real purge: the purged project's look has values on the project's own
// fixtures, its own board and cue list use the look, and a live cue and a
// live board button use it too. The live cue (a Report relation) taints the
// project, so every one of its rows is kept, and nothing else changes, so
// no backup is taken.
func TestEnforceForeignKeys_RealisticPurge_TaintedProjectKeptWhole(t *testing.T) {
	db, path, opts := openNormalizedEnforceFileDB(t)
	execAll(t, db,
		"INSERT INTO projects (id, name) VALUES ('p1', 'Live')",
		"INSERT INTO fixture_definitions (id, manufacturer, model, ref_id) VALUES ('d1', 'M', 'X', 'd1')",
		"INSERT INTO fixture_instances (id, name, definition_id, project_id, ref_id) VALUES ('fg1', 'F1', 'd1', 'gone', 'fg1')",
		"INSERT INTO fixture_instances (id, name, definition_id, project_id, ref_id) VALUES ('fg2', 'F2', 'd1', 'gone', 'fg2')",
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('icg1', 'fg1', 0, 'Dimmer')",
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('icg2', 'fg2', 0, 'Dimmer')",
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l-gone', 'Shared', 'gone', 'l-gone')",
		"INSERT INTO fixture_values (id, look_id, fixture_id) VALUES ('fvg1', 'l-gone', 'fg1')",
		"INSERT INTO fixture_values (id, look_id, fixture_id) VALUES ('fvg2', 'l-gone', 'fg2')",
		"INSERT INTO look_boards (id, name, project_id, ref_id) VALUES ('bg', 'B', 'gone', 'bg')",
		"INSERT INTO look_board_buttons (id, look_board_id, look_id, layout_x, layout_y) VALUES ('bbg', 'bg', 'l-gone', 0, 0)",
		"INSERT INTO cue_lists (id, name, project_id) VALUES ('clg', 'CL', 'gone')",
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('cg', 'Cue', 1, 'clg', 'l-gone')",
		// The live project's cue and board button use the purged look.
		"INSERT INTO cue_lists (id, name, project_id) VALUES ('cl1', 'CL', 'p1')",
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('c1', 'Cue', 1, 'cl1', 'l-gone')",
		"INSERT INTO look_boards (id, name, project_id, ref_id) VALUES ('b1', 'B', 'p1', 'b1')",
		"INSERT INTO look_board_buttons (id, look_board_id, look_id, layout_x, layout_y) VALUES ('bb1', 'b1', 'l-gone', 0, 0)",
	)
	logs := captureLog(t)

	report, err := EnforceForeignKeys(db, path, opts)
	require.NoError(t, err)
	assert.False(t, report.Enforce)
	assert.Equal(t, "", report.BackupPath)
	assert.Empty(t, report.Deleted)
	assert.Empty(t, report.Nulled)
	assert.Equal(t, map[string]int64{
		"fixture_instances.project_id": 2,
		"looks.project_id":             1,
		"look_boards.project_id":       1,
		"cue_lists.project_id":         1,
	}, report.Unresolved)
	// fg1, fg2, l-gone, bg, clg, icg1, icg2, fvg1, fvg2, bbg, cg, bb1.
	assert.Equal(t, map[string]int64{"gone": 12}, report.Tainted)
	assert.Len(t, preFKFiles(t, path), 1)
	assert.Contains(t, logs.String(), "Foreign keys: kept all 12 orphan row(s) of purged project gone")

	for table, n := range map[string]int64{
		"fixture_instances": 2, "instance_channels": 2, "looks": 1, "fixture_values": 2,
		"look_boards": 2, "look_board_buttons": 2, "cue_lists": 2, "cues": 2,
	} {
		assert.Equal(t, n, queryCount(t, db, "SELECT count(*) FROM "+table), table)
	}
}

// Taint follows the whole chain: a live cue (two levels below its project)
// uses an instance channel (two levels below the purged project) through a
// relation cleanup only reports, so the purged fixture and all its channels
// are kept, not only the channel the cue uses.
func TestCleanupForeignKeyViolations_DeepChainTaintsProject(t *testing.T) {
	db := openTestDB(t)
	execAll(t, db,
		"CREATE TABLE projects (id TEXT PRIMARY KEY)",
		"CREATE TABLE fixture_instances (id TEXT PRIMARY KEY, project_id TEXT REFERENCES projects(id))",
		"CREATE TABLE instance_channels (id TEXT PRIMARY KEY, fixture_id TEXT REFERENCES fixture_instances(id))",
		"CREATE TABLE cue_lists (id TEXT PRIMARY KEY, project_id TEXT REFERENCES projects(id))",
		"CREATE TABLE cues (id TEXT PRIMARY KEY, cue_list_id TEXT REFERENCES cue_lists(id), channel_ref TEXT REFERENCES instance_channels(id))",
		"INSERT INTO projects (id) VALUES ('p1')",
		"INSERT INTO cue_lists (id, project_id) VALUES ('cl1', 'p1')",
		"INSERT INTO fixture_instances (id, project_id) VALUES ('f-gone', 'gone')",
		"INSERT INTO instance_channels (id, fixture_id) VALUES ('ic-used', 'f-gone'), ('ic-other', 'f-gone')",
		"INSERT INTO cues (id, cue_list_id, channel_ref) VALUES ('c1', 'cl1', 'ic-used')",
	)
	captureLog(t)

	var res cleanupResult
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		var err error
		res, err = cleanupForeignKeyViolations(tx)
		return err
	}))
	assert.Empty(t, res.deleted)
	assert.Equal(t, map[string]int64{"fixture_instances.project_id": 1}, res.unresolved)
	assert.Equal(t, map[string]int64{"gone": 3}, res.tainted)
	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM fixture_instances"))
	assert.Equal(t, int64(2), queryCount(t, db, "SELECT count(*) FROM instance_channels"))
	// The temporary table is gone after the cleanup.
	assert.Zero(t, queryCount(t, db, "SELECT count(*) FROM sqlite_temp_master WHERE name = ?", taintKeepTable))
}

// A purged project that nothing outside it uses is cleaned as before, even
// when another purged project is tainted and kept. A cue of the purged
// project that uses the project's own look does not taint it.
func TestEnforceForeignKeys_UntaintedPurgedProjectCleanedBesideTaintedOne(t *testing.T) {
	db, path := openEnforceFileDB(t)
	seedCrossProjectCue(t, db)
	execAll(t, db,
		// A look of the tainted project that nothing uses is kept too.
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l-gone-unused', 'Unused', 'gone', 'l-gone-unused')",
		"INSERT INTO fixture_instances (id, name, definition_id, project_id, ref_id) VALUES ('f-old', 'F', 'd1', 'old', 'f-old')",
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('ic-old', 'f-old', 0, 'Dimmer')",
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l-old', 'Old', 'old', 'l-old')",
		"INSERT INTO fixture_values (id, look_id, fixture_id) VALUES ('fv-old', 'l-old', 'f-old')",
		"INSERT INTO cue_lists (id, name, project_id) VALUES ('cl-old', 'CL', 'old')",
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('c-old', 'Cue', 1, 'cl-old', 'l-old')",
	)
	captureLog(t)

	report, err := EnforceForeignKeys(db, path, enforceOpts())
	require.NoError(t, err)
	assert.False(t, report.Enforce)
	assert.Equal(t, enforceBackup(path), report.BackupPath)
	assert.Equal(t, map[string]int64{
		"fixture_instances.project_id": 1,
		"cue_lists.project_id":         1,
		"cues.cue_list_id":             1,
		"fixture_values.fixture_id":    1,
		"instance_channels.fixture_id": 1,
		"looks.project_id":             1,
	}, report.Deleted)
	assert.Equal(t, map[string]int64{"looks.project_id": 2}, report.Unresolved)
	// l-gone, l-gone-unused, fv1 and bb1.
	assert.Equal(t, map[string]int64{"gone": 4}, report.Tainted)

	for _, q := range []string{
		"SELECT count(*) FROM fixture_instances WHERE id = 'f-old'",
		"SELECT count(*) FROM instance_channels WHERE id = 'ic-old'",
		"SELECT count(*) FROM looks WHERE id = 'l-old'",
		"SELECT count(*) FROM fixture_values WHERE id = 'fv-old'",
		"SELECT count(*) FROM cue_lists WHERE id = 'cl-old'",
		"SELECT count(*) FROM cues WHERE id = 'c-old'",
	} {
		assert.Zero(t, queryCount(t, db, q), q)
	}
	for _, q := range []string{
		"SELECT count(*) FROM looks WHERE id = 'l-gone'",
		"SELECT count(*) FROM looks WHERE id = 'l-gone-unused'",
		"SELECT count(*) FROM fixture_values WHERE id = 'fv1'",
		"SELECT count(*) FROM look_board_buttons WHERE id = 'bb1'",
		"SELECT count(*) FROM cues WHERE id = 'c1'",
	} {
		assert.Equal(t, int64(1), queryCount(t, db, q), q)
	}
}

// Taint passes from one purged project to another only through a kept
// project: q is used by a live cue, and q's own cue uses r's look, so r is
// kept too. s's cue uses t's look, but s is not tainted and is deleted, so
// t is not tainted and both are cleaned.
func TestEnforceForeignKeys_TaintSpreadsOnlyThroughKeptProjects(t *testing.T) {
	db, path := openEnforceFileDB(t)
	execAll(t, db,
		"INSERT INTO projects (id, name) VALUES ('p1', 'Live')",
		"INSERT INTO cue_lists (id, name, project_id) VALUES ('cl1', 'CL', 'p1')",
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l-q', 'Q', 'q', 'l-q')",
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('c1', 'Cue', 1, 'cl1', 'l-q')",
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l-r', 'R', 'r', 'l-r')",
		"INSERT INTO cue_lists (id, name, project_id) VALUES ('cl-q', 'CL', 'q')",
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('c-q', 'Cue', 1, 'cl-q', 'l-r')",
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l-t', 'T', 't', 'l-t')",
		"INSERT INTO cue_lists (id, name, project_id) VALUES ('cl-s', 'CL', 's')",
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('c-s', 'Cue', 1, 'cl-s', 'l-t')",
	)
	captureLog(t)

	report, err := EnforceForeignKeys(db, path, enforceOpts())
	require.NoError(t, err)
	assert.False(t, report.Enforce)
	assert.Equal(t, map[string]int64{"q": 3, "r": 1}, report.Tainted)
	assert.Equal(t, map[string]int64{"looks.project_id": 2, "cue_lists.project_id": 1}, report.Unresolved)
	assert.Equal(t, map[string]int64{
		"cue_lists.project_id": 1,
		"cues.cue_list_id":     1,
		"looks.project_id":     1,
	}, report.Deleted)
	assert.Equal(t, int64(2), queryCount(t, db, "SELECT count(*) FROM looks WHERE id IN ('l-q', 'l-r')"))
	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM cues WHERE id = 'c-q'"))
	assert.Zero(t, queryCount(t, db, "SELECT count(*) FROM looks WHERE id = 'l-t'"))
	assert.Zero(t, queryCount(t, db, "SELECT count(*) FROM cues WHERE id = 'c-s'"))
}

// cleanupWhere keeps a tainted project's rows only from Deletes. That is
// complete only while no canonical SetNull relation has its child table in a
// project subtree (a table that a chain of canonical Delete relations ties
// to projects). A SetNull added on such a table must extend the exclusion
// first; this test fails until it does.
func TestCanonicalForeignKeys_NoSetNullInProjectSubtree(t *testing.T) {
	owned := map[string]bool{"projects": true}
	for changed := true; changed; {
		changed = false
		for _, fk := range CanonicalForeignKeys {
			if fk.Cleanup == CleanupDelete && owned[fk.ParentTable] && !owned[fk.Table] {
				owned[fk.Table] = true
				changed = true
			}
		}
	}
	require.True(t, owned["looks"], "the project subtree must include looks")
	require.True(t, owned["instance_channels"], "the project subtree must include instance_channels")
	for _, fk := range CanonicalForeignKeys {
		if fk.Cleanup == CleanupSetNull && fk.Table != "projects" {
			assert.False(t, owned[fk.Table],
				"%s.%s is SetNull on a project-owned table; extend cleanupWhere's tainted-project exclusion to SetNull", fk.Table, fk.Column)
		}
	}
}
