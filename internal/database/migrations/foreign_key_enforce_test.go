package migrations

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/bbernstein/lacylights-go/internal/database"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// enforceNow is the fixed clock every EnforceForeignKeys test uses.
var enforceNow = time.Date(2026, 12, 1, 9, 5, 7, 0, time.UTC)

const enforceBackupSuffix = ".pre-fk-20261201T090507Z.bak"

// captureLog sends the standard logger to a buffer until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

// openEnforceFileDB opens a file DB the way the server does (FKs off, one
// connection), with the full GORM schema and ref_id indexes. It returns
// the DB and its path.
func openEnforceFileDB(t *testing.T) (*gorm.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lacylights.db")
	db, err := database.Connect(database.Config{URL: path, MaxIdleConn: 1, MaxOpenConn: 1})
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	autoMigrateLikeServer(t, db)
	require.NoError(t, CreateRefIDIndexes(db))
	return db, path
}

// openEnforceMemoryDB opens an in-memory DB with the full GORM schema.
func openEnforceMemoryDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := openTestDB(t)
	autoMigrateLikeServer(t, db)
	require.NoError(t, CreateRefIDIndexes(db))
	return db
}

func execAll(t *testing.T, db *gorm.DB, stmts ...string) {
	t.Helper()
	for _, q := range stmts {
		require.NoError(t, db.Exec(q).Error, q)
	}
}

// seedDirty writes valid rows plus orphans left by old delete bugs, the
// project purge, and dangling user/group references.
func seedDirty(t *testing.T, db *gorm.DB) {
	t.Helper()
	execAll(t, db,
		"INSERT INTO projects (id, name) VALUES ('p1', 'Project')",
		"INSERT INTO fixture_definitions (id, manufacturer, model, ref_id) VALUES ('d1', 'M', 'X', 'd1')",
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l1', 'Look', 'p1', 'l1')",
		// Fixture of a purged project, with channels and a value in l1.
		"INSERT INTO fixture_instances (id, name, definition_id, project_id, ref_id) VALUES ('f-orphan', 'F', 'd1', 'gone', 'f-orphan')",
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('ic1', 'f-orphan', 0, 'Dimmer')",
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('ic2', 'f-orphan', 1, 'Red')",
		"INSERT INTO fixture_values (id, look_id, fixture_id) VALUES ('fv1', 'l1', 'f-orphan')",
		// Look of a purged project with one value.
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l-orphan', 'Gone', 'gone', 'l-orphan')",
		"INSERT INTO fixture_values (id, look_id, fixture_id) VALUES ('fv2', 'l-orphan', 'f-orphan')",
		// Cue list of a purged project; its cue uses l1 and an orphan effect.
		"INSERT INTO cue_lists (id, name, project_id) VALUES ('cl-orphan', 'CL', 'gone')",
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('c1', 'Cue', 1, 'cl-orphan', 'l1')",
		"INSERT INTO effects (id, name, project_id) VALUES ('e-orphan', 'E', 'gone')",
		"INSERT INTO cue_effects (id, cue_id, effect_id) VALUES ('ce1', 'c1', 'e-orphan')",
		"INSERT INTO effect_fixtures (id, effect_id, fixture_id) VALUES ('ef1', 'e-orphan', 'f-orphan')",
		"INSERT INTO effect_channels (id, effect_fixture_id) VALUES ('ec1', 'ef1')",
		// Look board of a purged project with one button on l1.
		"INSERT INTO look_boards (id, name, project_id, ref_id) VALUES ('b-orphan', 'B', 'gone', 'b-orphan')",
		"INSERT INTO look_board_buttons (id, look_board_id, look_id, layout_x, layout_y) VALUES ('bb1', 'b-orphan', 'l1', 0, 0)",
		// Channel of a fixture that never existed.
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('ic3', 'no-such-fixture', 0, 'Dimmer')",
		// Dangling SET NULL references.
		"INSERT INTO projects (id, name, group_id) VALUES ('p2', 'Unassigned', 'unassigned')",
		"INSERT INTO user_groups (id, name, owner_id) VALUES ('g1', 'Group', 'ghost')",
		"INSERT INTO devices (id, name, fingerprint, approved_by) VALUES ('dv1', 'Device', 'fp1', 'ghost')",
	)
}

func queryCount(t *testing.T, db *gorm.DB, query string, args ...interface{}) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Raw(query, args...).Scan(&n).Error, query)
	return n
}

func violationCount(t *testing.T, db *gorm.DB) int {
	t.Helper()
	rows, err := db.Raw("PRAGMA foreign_key_check").Rows()
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		n++
	}
	require.NoError(t, rows.Err())
	return n
}

func flagRows(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	return queryCount(t, db, "SELECT count(*) FROM settings WHERE key = ? AND value = 'done'", ForeignKeyEnforcementSettingKey)
}

func preFKFiles(t *testing.T, dbPath string) []string {
	t.Helper()
	files, err := filepath.Glob(dbPath + ".pre-fk-*")
	require.NoError(t, err)
	return files
}

func enforceOpts() EnforceOptions {
	return EnforceOptions{Now: func() time.Time { return enforceNow }}
}

func openReadOnlyCopy(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func TestEnforceForeignKeys_DirtyDB_BackupCleanedAndEnforced(t *testing.T) {
	db, path := openEnforceFileDB(t)
	seedDirty(t, db)
	logs := captureLog(t)

	report, err := EnforceForeignKeys(db, path, enforceOpts())
	require.NoError(t, err)
	assert.True(t, report.Enforce)

	assert.Equal(t, path+enforceBackupSuffix, report.BackupPath)
	require.FileExists(t, report.BackupPath)
	backup := openReadOnlyCopy(t, report.BackupPath)
	assert.Equal(t, int64(1), queryCount(t, backup, "SELECT count(*) FROM fixture_instances"))

	assert.Zero(t, violationCount(t, db))
	assert.NotEmpty(t, report.RebuiltTables)

	assert.Equal(t, int64(1), report.Deleted["fixture_instances.project_id"])
	assert.Equal(t, int64(3), report.Deleted["instance_channels.fixture_id"])
	assert.Equal(t, int64(1), report.Deleted["cues.cue_list_id"])
	assert.Equal(t, int64(1), report.Deleted["cue_effects.cue_id"]+report.Deleted["cue_effects.effect_id"])
	assert.Equal(t, int64(1), report.Deleted["effect_channels.effect_fixture_id"])
	assert.Equal(t, int64(1), report.Nulled["projects.group_id"])
	assert.Equal(t, int64(1), report.Nulled["user_groups.owner_id"])
	assert.Equal(t, int64(1), report.Nulled["devices.approved_by"])
	assert.Empty(t, report.Unresolved)

	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM projects WHERE id = 'p1'"))
	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM looks WHERE id = 'l1'"))
	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM fixture_definitions WHERE id = 'd1'"))
	assert.Zero(t, queryCount(t, db, "SELECT count(*) FROM fixture_values WHERE look_id = 'l1' AND fixture_id = 'f-orphan'"))
	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM projects WHERE id = 'p2' AND group_id IS NULL"))

	var value string
	require.NoError(t, db.Raw("SELECT value FROM settings WHERE key = ?", ForeignKeyEnforcementSettingKey).Scan(&value).Error)
	assert.Equal(t, "done", value)

	out := logs.String()
	assert.Contains(t, out, "Foreign keys: backup written to "+path+enforceBackupSuffix)
	assert.Contains(t, out, "Foreign keys: deleted 1 row(s) from fixture_instances (fixture_instances.project_id -> projects)")
	assert.Contains(t, out, "Foreign keys: set projects.group_id to NULL in 1 row(s) (missing user_groups)")
}

func TestEnforceForeignKeys_SecondRunIsNoOp(t *testing.T) {
	db, path := openEnforceFileDB(t)
	seedDirty(t, db)
	_, err := EnforceForeignKeys(db, path, enforceOpts())
	require.NoError(t, err)

	logs := captureLog(t)
	opts := enforceOpts()
	opts.Now = func() time.Time { return enforceNow.Add(time.Hour) }
	report, err := EnforceForeignKeys(db, path, opts)
	require.NoError(t, err)
	assert.True(t, report.Enforce)
	assert.Equal(t, "", report.BackupPath)
	assert.Empty(t, report.RebuiltTables)
	assert.Empty(t, report.Deleted)
	assert.Empty(t, report.Nulled)

	assert.Len(t, preFKFiles(t, path), 1)
	assert.Equal(t, int64(1), flagRows(t, db))
	// A boot with nothing to do does not even look for a backup.
	assert.NotContains(t, logs.String(), "backup")

	// Nor does it take one when the earlier backup has been removed.
	for _, f := range preFKFiles(t, path) {
		require.NoError(t, os.Remove(f))
	}
	opts.Backup = func(*gorm.DB, string) error {
		t.Fatal("backup must not run when there is nothing to do")
		return nil
	}
	report, err = EnforceForeignKeys(db, path, opts)
	require.NoError(t, err)
	assert.True(t, report.Enforce)
	assert.Equal(t, "", report.BackupPath)
	assert.Empty(t, preFKFiles(t, path))
	assert.Equal(t, int64(1), flagRows(t, db))
}

func TestEnforceForeignKeys_FreshDB_RebuildsWithBackupAndEnforces(t *testing.T) {
	db, path := openEnforceFileDB(t)
	captureLog(t)

	report, err := EnforceForeignKeys(db, path, enforceOpts())
	require.NoError(t, err)
	assert.True(t, report.Enforce)
	assert.NotEmpty(t, report.RebuiltTables)
	assert.Equal(t, path+enforceBackupSuffix, report.BackupPath)
	assert.FileExists(t, report.BackupPath)

	fks, err := ListForeignKeys(db)
	require.NoError(t, err)
	assert.Equal(t, expectedCanonicalRows(), fks)
	assert.Equal(t, int64(1), flagRows(t, db))
}

func TestEnforceForeignKeys_ExistingBackupKept(t *testing.T) {
	db, path := openEnforceFileDB(t)
	seedDirty(t, db)
	existing := path + ".pre-fk-20200101T000000Z.bak"
	require.NoError(t, os.WriteFile(existing, []byte("old"), 0o600))
	logs := captureLog(t)

	report, err := EnforceForeignKeys(db, path, enforceOpts())
	require.NoError(t, err)
	assert.True(t, report.Enforce)
	assert.Equal(t, "", report.BackupPath)
	assert.Equal(t, []string{existing}, preFKFiles(t, path))
	assert.Equal(t, int64(1), report.Deleted["fixture_instances.project_id"])
	assert.Zero(t, violationCount(t, db))
	assert.Contains(t, logs.String(), "Foreign keys: existing backup "+existing+" kept; no new backup taken")
}

func TestEnforceForeignKeys_BackupFailure_NoChangesForeignKeysOff(t *testing.T) {
	db, path := openEnforceFileDB(t)
	seedDirty(t, db)
	needBefore, err := TablesNeedingForeignKeyRebuild(db)
	require.NoError(t, err)
	require.NotEmpty(t, needBefore)
	captureLog(t)

	opts := enforceOpts()
	opts.Backup = func(_ *gorm.DB, dest string) error {
		require.NoError(t, os.WriteFile(dest, []byte("abc"), 0o600))
		return errors.New("disk full")
	}
	report, err := EnforceForeignKeys(db, path, opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "foreign-key backup failed")
	assert.False(t, report.Enforce)

	assert.NoFileExists(t, path+enforceBackupSuffix)
	assert.NoFileExists(t, path+enforceBackupSuffix+".partial")
	assert.Empty(t, preFKFiles(t, path))

	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM fixture_instances WHERE id = 'f-orphan'"))
	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM instance_channels WHERE id = 'ic3'"))
	needAfter, err := TablesNeedingForeignKeyRebuild(db)
	require.NoError(t, err)
	assert.Equal(t, needBefore, needAfter)
	assert.Zero(t, queryCount(t, db, "SELECT count(*) FROM settings WHERE key = ?", ForeignKeyEnforcementSettingKey))
}

func TestEnforceForeignKeys_Unfixable_ReportedRowsKept(t *testing.T) {
	db, path := openEnforceFileDB(t)
	execAll(t, db,
		"INSERT INTO projects (id, name) VALUES ('p1', 'Project')",
		"INSERT INTO cue_lists (id, name, project_id) VALUES ('cl1', 'CL', 'p1')",
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('c-bad', 'Cue', 1, 'cl1', 'missing-look')",
		"INSERT INTO fixture_instances (id, name, definition_id, project_id, ref_id) VALUES ('f-bad', 'F', 'missing-def', 'p1', 'f-bad')",
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('ic-orphan', 'no-such-fixture', 0, 'Dimmer')",
	)
	captureLog(t)

	report, err := EnforceForeignKeys(db, path, enforceOpts())
	require.NoError(t, err)
	assert.False(t, report.Enforce)
	assert.Equal(t, map[string]int64{"cues.look_id": 1, "fixture_instances.definition_id": 1}, report.Unresolved)

	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM cues WHERE id = 'c-bad'"))
	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM fixture_instances WHERE id = 'f-bad'"))
	assert.Zero(t, queryCount(t, db, "SELECT count(*) FROM instance_channels WHERE id = 'ic-orphan'"))
	assert.Zero(t, queryCount(t, db, "SELECT count(*) FROM settings WHERE key = ?", ForeignKeyEnforcementSettingKey))
}

func TestEnforceForeignKeys_StalePartialBackupIgnored(t *testing.T) {
	db, path := openEnforceFileDB(t)
	seedDirty(t, db)
	stale := path + ".pre-fk-20200101T000000Z.bak.partial"
	require.NoError(t, os.WriteFile(stale, []byte("abc"), 0o600))
	captureLog(t)

	report, err := EnforceForeignKeys(db, path, enforceOpts())
	require.NoError(t, err)
	assert.True(t, report.Enforce)
	assert.Equal(t, path+enforceBackupSuffix, report.BackupPath)
	backup := openReadOnlyCopy(t, report.BackupPath)
	assert.Equal(t, int64(1), queryCount(t, backup, "SELECT count(*) FROM fixture_instances"))

	assert.NoFileExists(t, stale)
	assert.Equal(t, []string{path + enforceBackupSuffix}, preFKFiles(t, path))
}

func TestEnforceForeignKeys_InMemory_SkipsBackup(t *testing.T) {
	db := openEnforceMemoryDB(t)
	seedDirty(t, db)
	captureLog(t)

	opts := enforceOpts()
	opts.Backup = func(*gorm.DB, string) error {
		t.Fatal("backup must not run for an in-memory database")
		return nil
	}
	report, err := EnforceForeignKeys(db, ":memory:", opts)
	require.NoError(t, err)
	assert.True(t, report.Enforce)
	assert.Equal(t, "", report.BackupPath)
	assert.Zero(t, violationCount(t, db))
}

func TestEnforceForeignKeys_InMemoryConnectionWithFileLikePath_SkipsBackup(t *testing.T) {
	db := openEnforceMemoryDB(t)
	seedDirty(t, db)
	captureLog(t)

	// PathFromURL("file:<dir>/x.db?mode=memory") returns <dir>/x.db.
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "x.db")
	opts := enforceOpts()
	opts.Backup = func(*gorm.DB, string) error {
		t.Fatal("backup must not run for an in-memory database")
		return nil
	}
	report, err := EnforceForeignKeys(db, dbPath, opts)
	require.NoError(t, err)
	assert.True(t, report.Enforce)
	assert.Equal(t, "", report.BackupPath)
	assert.Empty(t, preFKFiles(t, dbPath))
}

func TestEnforceForeignKeys_RefusesWhenForeignKeysOn(t *testing.T) {
	db := openFKTestDBWithFK(t)
	report, err := EnforceForeignKeys(db, ":memory:", enforceOpts())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "foreign keys must be OFF")
	assert.False(t, report.Enforce)
}

func TestEnforceForeignKeys_SQLErrorRollsBack(t *testing.T) {
	db, path := openEnforceFileDB(t)
	execAll(t, db,
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('ic-orphan', 'no-such-fixture', 0, 'Dimmer')",
		"CREATE TRIGGER block_ic BEFORE DELETE ON instance_channels BEGIN SELECT RAISE(ABORT,'blocked'); END",
	)
	needBefore, err := TablesNeedingForeignKeyRebuild(db)
	require.NoError(t, err)
	require.NotEmpty(t, needBefore)
	captureLog(t)

	report, err := EnforceForeignKeys(db, path, enforceOpts())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "blocked")
	assert.False(t, report.Enforce)

	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM instance_channels WHERE id = 'ic-orphan'"))
	needAfter, err := TablesNeedingForeignKeyRebuild(db)
	require.NoError(t, err)
	assert.Equal(t, needBefore, needAfter)
	assert.Zero(t, queryCount(t, db, "SELECT count(*) FROM settings WHERE key = ?", ForeignKeyEnforcementSettingKey))
}

func cleanupInTx(t *testing.T, db *gorm.DB) (deleted, nulled, unresolved map[string]int64) {
	t.Helper()
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		var err error
		deleted, nulled, unresolved, err = CleanupForeignKeyViolations(tx)
		return err
	}))
	return deleted, nulled, unresolved
}

func TestCleanupForeignKeyViolations_UnknownRelationReported(t *testing.T) {
	db := openTestDB(t)
	execAll(t, db,
		"CREATE TABLE projects (id TEXT PRIMARY KEY)",
		"CREATE TABLE legacy_things (id TEXT PRIMARY KEY, project_id TEXT REFERENCES projects(id))",
		"INSERT INTO legacy_things (id, project_id) VALUES ('t1', 'gone')",
	)
	deleted, nulled, unresolved := cleanupInTx(t, db)
	assert.Empty(t, deleted)
	assert.Empty(t, nulled)
	assert.Equal(t, map[string]int64{"legacy_things.project_id": 1}, unresolved)
	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM legacy_things"))
}

func TestCleanupForeignKeyViolations_SetNullOnNotNullColumnIsReported(t *testing.T) {
	db := openTestDB(t)
	execAll(t, db,
		"CREATE TABLE users (id TEXT PRIMARY KEY)",
		"CREATE TABLE devices (id TEXT PRIMARY KEY, approved_by TEXT NOT NULL REFERENCES users(id))",
		"INSERT INTO devices (id, approved_by) VALUES ('dv1', 'ghost')",
	)
	deleted, nulled, unresolved := cleanupInTx(t, db)
	assert.Empty(t, deleted)
	assert.Empty(t, nulled)
	assert.Equal(t, map[string]int64{"devices.approved_by": 1}, unresolved)
	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM devices WHERE approved_by = 'ghost'"))
}

func TestCleanupForeignKeyViolations_MultiColumnForeignKeyReported(t *testing.T) {
	db := openTestDB(t)
	execAll(t, db,
		"CREATE TABLE projects (id TEXT, ref_id TEXT, PRIMARY KEY (id, ref_id))",
		"CREATE TABLE looks (id TEXT PRIMARY KEY, project_id TEXT, ref_id TEXT, "+
			"FOREIGN KEY (project_id, ref_id) REFERENCES projects(id, ref_id))",
		"INSERT INTO looks (id, project_id, ref_id) VALUES ('l1', 'gone', 'r')",
	)
	deleted, _, unresolved := cleanupInTx(t, db)
	assert.Empty(t, deleted)
	assert.Equal(t, map[string]int64{"looks.project_id,ref_id": 1}, unresolved)
	assert.Equal(t, int64(1), queryCount(t, db, "SELECT count(*) FROM looks"))
}

func TestBackupPath(t *testing.T) {
	got := BackupPath("/d/lacylights.db", time.Date(2026, 12, 1, 4, 5, 7, 0, time.FixedZone("EST", -5*3600)))
	assert.Equal(t, "/d/lacylights.db.pre-fk-20261201T090507Z.bak", got)
}

func TestVacuumInto_WritesReadableCopy(t *testing.T) {
	db, path := openEnforceFileDB(t)
	execAll(t, db, "INSERT INTO projects (id, name) VALUES ('p1', 'Project')")
	dest := path + ".copy"
	require.NoError(t, VacuumInto(db, dest))

	copyDB := openReadOnlyCopy(t, dest)
	assert.Equal(t, int64(1), queryCount(t, copyDB, "SELECT count(*) FROM projects WHERE id = 'p1'"))
}

func TestVacuumInto_ExistingDestinationIsError(t *testing.T) {
	db, path := openEnforceFileDB(t)
	dest := path + ".copy"
	require.NoError(t, VacuumInto(db, dest))
	err := VacuumInto(db, dest)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "output file already exists")
}

func TestEnforceForeignKeys_NoSettingsTable_EnforcesWithoutFlag(t *testing.T) {
	db := openTestDB(t)
	execAll(t, db,
		"CREATE TABLE users (id TEXT PRIMARY KEY)",
		"CREATE TABLE user_oauth (id TEXT PRIMARY KEY, user_id TEXT)",
		"INSERT INTO user_oauth (id, user_id) VALUES ('o1', 'ghost')",
	)
	captureLog(t)

	report, err := EnforceForeignKeys(db, ":memory:", enforceOpts())
	require.NoError(t, err)
	assert.True(t, report.Enforce)
	assert.Equal(t, []string{"user_oauth"}, report.RebuiltTables)
	assert.Equal(t, map[string]int64{"user_oauth.user_id": 1}, report.Deleted)

	// A clean re-run (nothing to do) also succeeds without a settings table.
	report, err = EnforceForeignKeys(db, ":memory:", enforceOpts())
	require.NoError(t, err)
	assert.True(t, report.Enforce)
	assert.Empty(t, report.RebuiltTables)
}

// The backup holds password hashes and OAuth tokens, so it is owner-only
// (0600) even when the process umask would make new files world-readable.
func TestEnforceForeignKeys_BackupIsOwnerOnly(t *testing.T) {
	prev := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(prev) })

	db, path := openEnforceFileDB(t)
	seedDirty(t, db)
	captureLog(t)

	report, err := EnforceForeignKeys(db, path, enforceOpts())
	require.NoError(t, err)
	require.FileExists(t, report.BackupPath)
	info, err := os.Stat(report.BackupPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

// A destination that cannot be created (here: its directory is gone) fails
// the backup before VACUUM INTO runs, and nothing is changed.
func TestWriteBackup_CreateFailure(t *testing.T) {
	db := openTestDB(t)
	dir := filepath.Join(t.TempDir(), "missing")
	called := false
	err := writeBackup(db, filepath.Join(dir, "x.bak.partial"), filepath.Join(dir, "x.bak"), func(*gorm.DB, string) error {
		called = true
		return nil
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create backup:")
	assert.False(t, called, "the backup must not run when its file cannot be created")
}
