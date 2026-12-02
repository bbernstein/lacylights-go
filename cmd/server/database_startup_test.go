package main

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/bbernstein/lacylights-go/internal/config"
	"github.com/bbernstein/lacylights-go/internal/database"
	"github.com/bbernstein/lacylights-go/internal/database/migrations"
)

// startupConfig returns a config whose DATABASE_URL names a new file DB in a
// temporary directory, and that file's path. OFL import is off.
func startupConfig(t *testing.T) (*config.Config, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lacylights.db")
	return &config.Config{DatabaseURL: "file:" + path, Env: "test"}, path
}

// captureStartupLog sends the standard logger to a buffer until the test
// ends.
func captureStartupLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

// bootDatabase runs prepareDatabase with OFL import disabled and closes the
// connection when the test ends.
func bootDatabase(t *testing.T, cfg *config.Config) *gorm.DB {
	t.Helper()
	db, err := prepareDatabase(cfg, nil)
	require.NoError(t, err)
	require.NotNil(t, db)
	t.Cleanup(func() { _ = database.Close() })
	return db
}

// openFKOffSetupDB opens path the way the first startup phase does (FKs off)
// and runs the schema migrations, so that a test can seed rows before boot.
func openFKOffSetupDB(t *testing.T, cfg *config.Config) *gorm.DB {
	t.Helper()
	db, err := database.Connect(database.Config{URL: cfg.DatabaseURL, MaxIdleConn: 1, MaxOpenConn: 1})
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	require.NoError(t, runSchemaMigrations(db))
	return db
}

func execStatements(t *testing.T, db *gorm.DB, stmts ...string) {
	t.Helper()
	for _, q := range stmts {
		require.NoError(t, db.Exec(q).Error, q)
	}
}

func foreignKeysPragma(t *testing.T, db *gorm.DB) int {
	t.Helper()
	var v int
	require.NoError(t, db.Raw("PRAGMA foreign_keys").Scan(&v).Error)
	return v
}

func countWhere(t *testing.T, db *gorm.DB, query string, args ...interface{}) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Raw(query, args...).Scan(&n).Error, query)
	return n
}

func foreignKeyViolationRows(t *testing.T, db *gorm.DB) int {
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

func preFKBackups(t *testing.T, dbPath string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(filepath.Dir(dbPath), "backups", filepath.Base(dbPath)+".pre-fk-*.bak"))
	require.NoError(t, err)
	return files
}

// canonicalForeignKeyRows is migrations.CanonicalForeignKeys as
// migrations.ListForeignKeys reports it.
func canonicalForeignKeyRows() []migrations.ForeignKeyRow {
	rows := make([]migrations.ForeignKeyRow, 0, len(migrations.CanonicalForeignKeys))
	for _, fk := range migrations.CanonicalForeignKeys {
		rows = append(rows, migrations.ForeignKeyRow{
			Table: fk.Table, From: fk.Column, Parent: fk.ParentTable, To: "id",
			OnUpdate: "NO ACTION", OnDelete: fk.OnDelete,
		})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		if a.From != b.From {
			return a.From < b.From
		}
		return a.Parent < b.Parent
	})
	return rows
}

func listForeignKeys(t *testing.T, db *gorm.DB) []migrations.ForeignKeyRow {
	t.Helper()
	rows, err := migrations.ListForeignKeys(db)
	require.NoError(t, err)
	return rows
}

// tableSchemas returns sqlite_master.sql for every table, by name.
func tableSchemas(t *testing.T, db *gorm.DB) map[string]string {
	t.Helper()
	var rows []struct {
		Name string
		SQL  string
	}
	require.NoError(t, db.Raw("SELECT name, sql FROM sqlite_master WHERE type = 'table'").Scan(&rows).Error)
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.Name] = r.SQL
	}
	return out
}

func TestRunSchemaMigrations_RefusesForeignKeysOn(t *testing.T) {
	cfg, _ := startupConfig(t)
	captureStartupLog(t)
	db, err := database.Connect(database.Config{URL: cfg.DatabaseURL, MaxIdleConn: 1, MaxOpenConn: 1, ForeignKeys: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })

	err = runSchemaMigrations(db)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "foreign keys must be OFF")
}

func TestPrepareDatabase_FreshDB_ForeignKeysOn(t *testing.T) {
	cfg, _ := startupConfig(t)
	logs := captureStartupLog(t)

	db := bootDatabase(t, cfg)

	assert.Equal(t, 1, foreignKeysPragma(t, db))
	assert.Equal(t, canonicalForeignKeyRows(), listForeignKeys(t, db))
	assert.Equal(t, int64(1), countWhere(t, db,
		"SELECT count(*) FROM settings WHERE key = ? AND value = 'done'", migrations.ForeignKeyEnforcementSettingKey))
	assert.Contains(t, logs.String(), "Foreign key enforcement ON")

	execStatements(t, db,
		"INSERT INTO fixture_definitions (id, manufacturer, model, ref_id) VALUES ('d1', 'M', 'X', 'd1')")
	err := db.Exec("INSERT INTO fixture_instances (id, name, definition_id, project_id, ref_id) VALUES ('f1', 'F', 'd1', 'nope', 'f1')").Error
	require.Error(t, err)
	assert.Contains(t, err.Error(), "FOREIGN KEY constraint failed")
}

func TestPrepareDatabase_DirtyDB_BackupCleanedForeignKeysOn(t *testing.T) {
	cfg, path := startupConfig(t)
	setup := openFKOffSetupDB(t, cfg)
	execStatements(t, setup,
		"INSERT INTO projects (id, name) VALUES ('p1', 'Project')",
		"INSERT INTO fixture_definitions (id, manufacturer, model, ref_id) VALUES ('d1', 'M', 'X', 'd1')",
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l1', 'Look', 'p1', 'l1')",
		// Fixture subtree of a purged project.
		"INSERT INTO fixture_instances (id, name, definition_id, project_id, ref_id) VALUES ('f-orphan', 'F', 'd1', 'gone', 'f-orphan')",
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('ic1', 'f-orphan', 0, 'Dimmer')",
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('ic2', 'f-orphan', 1, 'Red')",
		// Cue whose cue list is gone.
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('c-orphan', 'Cue', 1, 'no-such-list', 'l1')",
		// Project of a group that does not exist.
		"INSERT INTO projects (id, name, group_id) VALUES ('p2', 'Unassigned', 'unassigned')",
	)
	require.NoError(t, database.Close())
	captureStartupLog(t)

	db := bootDatabase(t, cfg)

	assert.Len(t, preFKBackups(t, path), 1)
	assert.Zero(t, countWhere(t, db, "SELECT count(*) FROM fixture_instances WHERE id = 'f-orphan'"))
	assert.Zero(t, countWhere(t, db, "SELECT count(*) FROM instance_channels WHERE fixture_id = 'f-orphan'"))
	assert.Zero(t, countWhere(t, db, "SELECT count(*) FROM cues WHERE id = 'c-orphan'"))
	assert.Equal(t, int64(1), countWhere(t, db, "SELECT count(*) FROM projects WHERE id = 'p2' AND group_id IS NULL"))
	assert.Equal(t, int64(1), countWhere(t, db, "SELECT count(*) FROM looks WHERE id = 'l1'"))
	assert.Zero(t, foreignKeyViolationRows(t, db))
	assert.Equal(t, 1, foreignKeysPragma(t, db))
}

func TestPrepareDatabase_Unfixable_BootsWithForeignKeysOff(t *testing.T) {
	cfg, _ := startupConfig(t)
	setup := openFKOffSetupDB(t, cfg)
	execStatements(t, setup,
		"INSERT INTO projects (id, name) VALUES ('p1', 'Project')",
		"INSERT INTO cue_lists (id, name, project_id) VALUES ('cl1', 'CL', 'p1')",
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('c1', 'Cue', 1, 'cl1', 'missing-look')",
	)
	require.NoError(t, database.Close())
	logs := captureStartupLog(t)

	db, err := prepareDatabase(cfg, nil)
	require.NoError(t, err)
	require.NotNil(t, db)
	t.Cleanup(func() { _ = database.Close() })

	assert.Equal(t, 0, foreignKeysPragma(t, db))
	assert.Contains(t, logs.String(),
		"WARNING: 1 foreign-key violation(s) could not be repaired (cues.look_id=1); starting with foreign-key enforcement OFF")
	assert.NotContains(t, logs.String(), "Foreign key enforcement ON")
	assert.Equal(t, int64(1), countWhere(t, db, "SELECT count(*) FROM cues WHERE id = 'c1'"))
}

// A purged project whose look a live cue still uses is kept whole, and the
// boot names it in a WARNING and stays FK-off.
func TestPrepareDatabase_TaintedPurgedProject_WarnsAndBootsWithForeignKeysOff(t *testing.T) {
	cfg, _ := startupConfig(t)
	setup := openFKOffSetupDB(t, cfg)
	execStatements(t, setup,
		"INSERT INTO projects (id, name) VALUES ('p1', 'Project')",
		"INSERT INTO cue_lists (id, name, project_id) VALUES ('cl1', 'CL', 'p1')",
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l-gone', 'Look', 'gone', 'l-gone')",
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l-unused', 'Look', 'gone', 'l-unused')",
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('c1', 'Cue', 1, 'cl1', 'l-gone')",
	)
	require.NoError(t, database.Close())
	logs := captureStartupLog(t)

	db := bootDatabase(t, cfg)

	assert.Equal(t, 0, foreignKeysPragma(t, db))
	assert.Contains(t, logs.String(),
		"WARNING: 2 foreign-key violation(s) could not be repaired (looks.project_id=2); starting with foreign-key enforcement OFF")
	assert.Contains(t, logs.String(),
		"WARNING: kept all 2 orphan row(s) of 1 purged project(s) (gone=2), because rows of other projects still use them")
	assert.Equal(t, int64(2), countWhere(t, db, "SELECT count(*) FROM looks WHERE project_id = 'gone'"))
}

func TestPrepareDatabase_FKStepError_BootsWithForeignKeysOff(t *testing.T) {
	cfg, _ := startupConfig(t)
	setup := openFKOffSetupDB(t, cfg)
	execStatements(t, setup,
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('ic-orphan', 'no-such-fixture', 0, 'Dimmer')",
		"CREATE TRIGGER block_ic BEFORE DELETE ON instance_channels BEGIN SELECT RAISE(ABORT,'blocked'); END",
	)
	require.NoError(t, database.Close())
	logs := captureStartupLog(t)

	db, err := prepareDatabase(cfg, nil)
	require.NoError(t, err)
	require.NotNil(t, db)
	t.Cleanup(func() { _ = database.Close() })

	assert.Equal(t, 0, foreignKeysPragma(t, db))
	assert.Contains(t, logs.String(), "WARNING: foreign-key migration failed:")
	assert.Contains(t, logs.String(), "blocked")
	assert.Contains(t, logs.String(), "starting with foreign-key enforcement OFF")
	assert.NotContains(t, logs.String(), "Foreign key enforcement ON")
	assert.Equal(t, int64(1), countWhere(t, db, "SELECT count(*) FROM instance_channels WHERE id = 'ic-orphan'"))
}

func TestPrepareDatabase_SecondBootIsNoOp(t *testing.T) {
	cfg, path := startupConfig(t)
	captureStartupLog(t)
	db := bootDatabase(t, cfg)
	require.Equal(t, 1, foreignKeysPragma(t, db))
	firstSchemas := tableSchemas(t, db)
	require.NoError(t, database.Close())
	require.Len(t, preFKBackups(t, path), 1)

	logs := captureStartupLog(t)
	db = bootDatabase(t, cfg)

	assert.Equal(t, 1, foreignKeysPragma(t, db))
	assert.Len(t, preFKBackups(t, path), 1)
	assert.NotContains(t, logs.String(), "rebuilt table")
	assert.NotContains(t, logs.String(), "backup written")
	assert.Contains(t, logs.String(), "Foreign key enforcement ON")
	assert.Equal(t, firstSchemas, tableSchemas(t, db))
}

// A device that boots with FKs OFF because of an unrepairable violation
// takes no new backup on later boots that change nothing, and a new one on
// the boot that finds new repairable orphans.
func TestPrepareDatabase_FKOffDevice_BacksUpOnlyBootsThatChangeData(t *testing.T) {
	cfg, path := startupConfig(t)
	setup := openFKOffSetupDB(t, cfg)
	execStatements(t, setup,
		"INSERT INTO projects (id, name) VALUES ('p1', 'Project')",
		"INSERT INTO cue_lists (id, name, project_id) VALUES ('cl1', 'CL', 'p1')",
		"INSERT INTO cues (id, name, cue_number, cue_list_id, look_id) VALUES ('c1', 'Cue', 1, 'cl1', 'missing-look')",
	)
	require.NoError(t, database.Close())
	captureStartupLog(t)

	// First boot: the schema is rebuilt, so a backup is taken; FKs stay OFF.
	db := bootDatabase(t, cfg)
	require.Equal(t, 0, foreignKeysPragma(t, db))
	first := preFKBackups(t, path)
	require.Len(t, first, 1)
	assert.Equal(t, filepath.Join(filepath.Dir(path), "backups"), filepath.Dir(first[0]))

	// Second boot: only the unrepairable violation is left; no new backup.
	require.NoError(t, database.Close())
	logs := captureStartupLog(t)
	db = bootDatabase(t, cfg)
	assert.Equal(t, 0, foreignKeysPragma(t, db))
	assert.Equal(t, first, preFKBackups(t, path))
	assert.NotContains(t, logs.String(), "backup written")

	// While FKs are OFF the app writes an orphan; the next boot backs up
	// before deleting it. (Distinct second for the backup name.)
	execStatements(t, db,
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('ic-new', 'no-such-fixture', 0, 'Dimmer')")
	require.NoError(t, database.Close())
	logs = captureStartupLog(t)
	db = bootDatabase(t, cfg)
	assert.Equal(t, 0, foreignKeysPragma(t, db))
	backups := preFKBackups(t, path)
	require.Len(t, backups, 2)
	assert.Contains(t, logs.String(), "Foreign keys: backup written to "+backups[1])
	assert.Zero(t, countWhere(t, db, "SELECT count(*) FROM instance_channels WHERE id = 'ic-new'"))
	saved, err := gorm.Open(sqlite.Open(backups[1]), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	t.Cleanup(func() { closeGormDB(saved) })
	assert.Equal(t, int64(1), countWhere(t, saved, "SELECT count(*) FROM instance_channels WHERE id = 'ic-new'"))
}

func TestPrepareDatabase_ReconnectFailure_BootsWithForeignKeysOff(t *testing.T) {
	cfg, _ := startupConfig(t)
	logs := captureStartupLog(t)
	prev := connectDatabase
	t.Cleanup(func() { connectDatabase = prev })
	connectDatabase = func(c database.Config) (*gorm.DB, error) {
		if c.ForeignKeys {
			return nil, errors.New("simulated FK-on connect failure")
		}
		return prev(c)
	}

	db, err := prepareDatabase(cfg, nil)
	require.NoError(t, err)
	require.NotNil(t, db)
	t.Cleanup(func() { _ = database.Close() })

	assert.Equal(t, 0, foreignKeysPragma(t, db))
	assert.Contains(t, logs.String(), "WARNING: foreign-key migration failed:")
	assert.Contains(t, logs.String(), "simulated FK-on connect failure")
	assert.NotContains(t, logs.String(), "Foreign key enforcement ON")
	// The fallback connection is usable.
	assert.Equal(t, int64(0), countWhere(t, db, "SELECT count(*) FROM projects"))
}

// applyPrismaMigrations creates path with the Prisma-era schema: the five
// lacylights-node migrations in testdata/prisma, applied in order.
func applyPrismaMigrations(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	// One connection: the migrations use BEGIN/COMMIT and connection PRAGMAs.
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	files, err := filepath.Glob(filepath.Join("testdata", "prisma", "*.sql"))
	require.NoError(t, err)
	require.Len(t, files, 5)
	sort.Strings(files)
	for _, f := range files {
		content, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, stmt := range splitSQLStatements(string(content)) {
			require.NoError(t, db.Exec(stmt).Error, "%s: %s", filepath.Base(f), stmt)
		}
	}
	return db
}

// splitSQLStatements splits a migration file on ';' at line ends and drops
// chunks that hold only whitespace or '--' comments.
func splitSQLStatements(content string) []string {
	var out []string
	for _, chunk := range strings.Split(content, ";\n") {
		chunk = strings.TrimSuffix(strings.TrimSpace(chunk), ";")
		hasSQL := false
		for _, line := range strings.Split(chunk, "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "--") {
				hasSQL = true
				break
			}
		}
		if hasSQL {
			out = append(out, chunk)
		}
	}
	return out
}

func TestSplitSQLStatements(t *testing.T) {
	got := splitSQLStatements("-- only a comment\n;\nCREATE TABLE a (x);\n\n-- c\nINSERT INTO a VALUES (1);\nPRAGMA foreign_keys=ON;")
	assert.Equal(t, []string{"CREATE TABLE a (x)", "-- c\nINSERT INTO a VALUES (1)", "PRAGMA foreign_keys=ON"}, got)
}

// seedPrismaDB writes one row per Prisma-era table, all consistent.
func seedPrismaDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	execStatements(t, db,
		`INSERT INTO "users" ("id", "email", "name", "updated_at") VALUES ('u1', 'u1@example.com', 'User', CURRENT_TIMESTAMP)`,
		`INSERT INTO "projects" ("id", "name", "updated_at") VALUES ('p1', 'Project', CURRENT_TIMESTAMP)`,
		`INSERT INTO "fixture_definitions" ("id", "manufacturer", "model", "type", "updated_at") VALUES ('d1', 'Acme', 'Par', 'LED_PAR', CURRENT_TIMESTAMP)`,
		`INSERT INTO "channel_definitions" ("id", "name", "type", "offset", "definition_id") VALUES ('ch1', 'Dimmer', 'INTENSITY', 0, 'd1')`,
		`INSERT INTO "fixture_modes" ("id", "name", "channel_count", "definition_id") VALUES ('m1', '1ch', 1, 'd1')`,
		`INSERT INTO "mode_channels" ("id", "mode_id", "channel_id", "offset") VALUES ('mc1', 'm1', 'ch1', 0)`,
		`INSERT INTO "fixture_instances" ("id", "name", "definition_id", "project_id", "universe", "start_channel", "updated_at") VALUES ('f1', 'Par 1', 'd1', 'p1', 1, 1, CURRENT_TIMESTAMP)`,
		`INSERT INTO "instance_channels" ("id", "fixture_id", "offset", "name", "type") VALUES ('ic1', 'f1', 0, 'Dimmer', 'INTENSITY')`,
		`INSERT INTO "scenes" ("id", "name", "project_id", "updated_at") VALUES ('s1', 'Scene', 'p1', CURRENT_TIMESTAMP)`,
		`INSERT INTO "fixture_values" ("id", "scene_id", "fixture_id", "channelValues") VALUES ('fv1', 's1', 'f1', '[255]')`,
		`INSERT INTO "cue_lists" ("id", "name", "project_id", "updated_at") VALUES ('cl1', 'Main', 'p1', CURRENT_TIMESTAMP)`,
		`INSERT INTO "cues" ("id", "name", "cue_number", "cue_list_id", "scene_id", "updated_at") VALUES ('c1', 'Cue 1', 1, 'cl1', 's1', CURRENT_TIMESTAMP)`,
		`INSERT INTO "scene_boards" ("id", "name", "project_id", "updated_at") VALUES ('sb1', 'Board', 'p1', CURRENT_TIMESTAMP)`,
		`INSERT INTO "scene_board_buttons" ("id", "scene_board_id", "scene_id", "layout_x", "layout_y", "updated_at") VALUES ('sbb1', 'sb1', 's1', 10, 20, CURRENT_TIMESTAMP)`,
		`INSERT INTO "preview_sessions" ("id", "project_id", "user_id", "updated_at") VALUES ('ps1', 'p1', 'u1', CURRENT_TIMESTAMP)`,
	)
}

func TestPrepareDatabase_PrismaAndGormEra_IdenticalForeignKeySets(t *testing.T) {
	// (a) A fresh install: GORM AutoMigrate creates the schema.
	gormCfg, _ := startupConfig(t)
	captureStartupLog(t)
	gormDB := bootDatabase(t, gormCfg)
	fksGorm := listForeignKeys(t, gormDB)
	assert.Equal(t, 1, foreignKeysPragma(t, gormDB))
	require.NoError(t, database.Close())

	// (b) A Prisma-era install (lacylights-node migrations) with data.
	prismaCfg, prismaPath := startupConfig(t)
	prismaSetup := applyPrismaMigrations(t, prismaPath)
	seedPrismaDB(t, prismaSetup)
	setupSQL, err := prismaSetup.DB()
	require.NoError(t, err)
	require.NoError(t, setupSQL.Close())

	captureStartupLog(t)
	prismaDB := bootDatabase(t, prismaCfg)
	fksPrisma := listForeignKeys(t, prismaDB)

	canonical := canonicalForeignKeyRows()
	assert.Equal(t, canonical, fksGorm)
	assert.Equal(t, canonical, fksPrisma)
	assert.Equal(t, 1, foreignKeysPragma(t, prismaDB))

	for table, want := range map[string]int64{
		"looks": 1, "fixture_values": 1, "cues": 1, "look_boards": 1,
		"look_board_buttons": 1, "instance_channels": 1, "mode_channels": 1,
	} {
		assert.Equal(t, want, countWhere(t, prismaDB, "SELECT count(*) FROM `"+table+"`"), table)
	}

	// Starting a preview writes user_id "" (no FK on preview_sessions.user_id).
	require.NoError(t, prismaDB.Exec(
		"INSERT INTO preview_sessions (id, project_id, user_id, is_active, created_at, updated_at) VALUES ('ps2', 'p1', '', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)").Error)

	// Prisma second boot: the per-boot AutoMigrate of users, projects,
	// project_users, preview_sessions and user_groups over Prisma DDL must
	// not undo the normalization.
	require.NoError(t, database.Close())
	logs := captureStartupLog(t)
	prismaDB = bootDatabase(t, prismaCfg)

	assert.NotContains(t, logs.String(), "rebuilt table")
	assert.NotContains(t, logs.String(), "backup written")
	assert.Len(t, preFKBackups(t, prismaPath), 1)
	assert.Equal(t, canonical, listForeignKeys(t, prismaDB))
	assert.Equal(t, 1, foreignKeysPragma(t, prismaDB))
}

func TestSummarizeUnresolved_SortedWithTotal(t *testing.T) {
	total, summary := summarizeUnresolved(map[string]int64{"fixture_instances.definition_id": 2, "cues.look_id": 3})
	assert.Equal(t, int64(5), total)
	assert.Equal(t, "cues.look_id=3, fixture_instances.definition_id=2", summary)
}

// A reconnect that succeeds but does not turn enforcement on (for example a
// driver that ignores the pragma) falls back to an FK-off connection.
func TestPrepareDatabase_ReconnectWithoutForeignKeys_BootsWithForeignKeysOff(t *testing.T) {
	cfg, _ := startupConfig(t)
	logs := captureStartupLog(t)
	prev := connectDatabase
	t.Cleanup(func() { connectDatabase = prev })
	connectDatabase = func(c database.Config) (*gorm.DB, error) {
		c.ForeignKeys = false
		return prev(c)
	}

	db, err := prepareDatabase(cfg, nil)
	require.NoError(t, err)
	require.NotNil(t, db)
	t.Cleanup(func() { _ = database.Close() })

	assert.Equal(t, 0, foreignKeysPragma(t, db))
	assert.Contains(t, logs.String(), "WARNING: foreign-key migration failed: foreign_keys=0 after reconnect; starting with foreign-key enforcement OFF")
	assert.NotContains(t, logs.String(), "Foreign key enforcement ON")
	assert.Equal(t, int64(0), countWhere(t, db, "SELECT count(*) FROM projects"))
}

// Only a failed first connect (or schema migration) is fatal to startup.
func TestPrepareDatabase_FirstConnectFailure_ReturnsError(t *testing.T) {
	cfg, _ := startupConfig(t)
	prev := connectDatabase
	t.Cleanup(func() { connectDatabase = prev })
	connectDatabase = func(database.Config) (*gorm.DB, error) {
		return nil, errors.New("disk unavailable")
	}

	db, err := prepareDatabase(cfg, nil)
	require.Error(t, err)
	assert.Nil(t, db)
	assert.Equal(t, "Failed to connect to database: disk unavailable", err.Error())
}

// A DATABASE_URL that turns foreign keys on itself must still boot: the
// first phase overrides the pragma to run the schema migrations with FKs
// off, and the FK-on reconnect turns enforcement on.
func TestPrepareDatabase_URLWithForeignKeysPragma_Boots(t *testing.T) {
	cfg, _ := startupConfig(t)
	cfg.DatabaseURL += "?_pragma=foreign_keys(1)"
	logs := captureStartupLog(t)

	db := bootDatabase(t, cfg)

	assert.Equal(t, 1, foreignKeysPragma(t, db))
	assert.Equal(t, canonicalForeignKeyRows(), listForeignKeys(t, db))
	assert.Contains(t, logs.String(), "Foreign key enforcement ON")
}

// A shared in-memory DATABASE_URL must keep the schema that the first phase
// migrated. Closing the pool would destroy the shared in-memory database and
// the FK-on reconnect would open a new, empty one, so startup keeps the
// FK-off connection and logs a WARNING instead.
func TestPrepareDatabase_InMemory_KeepsSchemaForeignKeysOff(t *testing.T) {
	cfg := &config.Config{DatabaseURL: "file::memory:?cache=shared", Env: "test"}
	logs := captureStartupLog(t)

	db := bootDatabase(t, cfg)

	assert.Equal(t, 0, foreignKeysPragma(t, db))
	assert.Equal(t, int64(0), countWhere(t, db, "SELECT count(*) FROM projects"))
	assert.Contains(t, logs.String(), "WARNING: foreign-key migration failed: in-memory database: a reconnect would open a new, empty database; starting with foreign-key enforcement OFF")
	assert.NotContains(t, logs.String(), "Foreign key enforcement ON")
}

// leadingIndexColumn reports whether some index on table starts with column.
func leadingIndexColumn(t *testing.T, db *gorm.DB, table, column string) bool {
	t.Helper()
	return countWhere(t, db,
		"SELECT count(*) FROM pragma_index_list(?) AS il JOIN pragma_index_info(il.name) AS ii WHERE ii.seqno = 0 AND ii.name = ?",
		table, column) > 0
}

func TestPrepareDatabase_PrismaEra_IndexesForeignKeyChildColumns(t *testing.T) {
	cfg, path := startupConfig(t)
	setup := applyPrismaMigrations(t, path)
	seedPrismaDB(t, setup)
	require.False(t, leadingIndexColumn(t, setup, "mode_channels", "channel_id"), "fixture precondition")
	require.False(t, leadingIndexColumn(t, setup, "channel_definitions", "definition_id"), "fixture precondition")
	setupSQL, err := setup.DB()
	require.NoError(t, err)
	require.NoError(t, setupSQL.Close())

	logs := captureStartupLog(t)
	db := bootDatabase(t, cfg)

	assert.Equal(t, 1, foreignKeysPragma(t, db))
	for _, fk := range migrations.CanonicalForeignKeys {
		assert.True(t, leadingIndexColumn(t, db, fk.Table, fk.Column), "%s.%s has no index that starts with it", fk.Table, fk.Column)
	}
	assert.Contains(t, logs.String(), "idx_mode_channels_channel_id")
	assert.Contains(t, logs.String(), "idx_channel_definitions_definition_id")
	assert.Equal(t, int64(1), countWhere(t, db, "SELECT count(*) FROM mode_channels"))

	// A second boot creates no index.
	require.NoError(t, database.Close())
	logs = captureStartupLog(t)
	db = bootDatabase(t, cfg)
	assert.NotContains(t, logs.String(), "foreign-key child index")
	assert.Equal(t, 1, foreignKeysPragma(t, db))
}

func TestRunSchemaMigrations_ForeignKeyIndexFailure_LogsAndContinues(t *testing.T) {
	cfg, _ := startupConfig(t)
	db := openFKOffSetupDB(t, cfg)
	// Take the generated name with an index on another column.
	execStatements(t, db,
		"DROP INDEX IF EXISTS idx_fixture_group_members_fixture_id",
		"CREATE INDEX idx_fixture_group_members_fixture_id ON fixture_group_members(group_id, fixture_id)",
	)

	logs := captureStartupLog(t)
	require.NoError(t, runSchemaMigrations(db))
	assert.Contains(t, logs.String(), "Warning: foreign-key child index creation failed")
}

func TestRunSchemaMigrations_ForeignKeyIndexFailure_StillCreatesTheOthers(t *testing.T) {
	cfg, _ := startupConfig(t)
	db := openFKOffSetupDB(t, cfg)
	// fixture_group_members.fixture_id fails (its generated name leads with
	// another column); cues.cue_list_id comes after it in
	// CanonicalForeignKeys and must still get its index.
	execStatements(t, db,
		"DROP INDEX IF EXISTS idx_fixture_group_members_fixture_id",
		"CREATE INDEX idx_fixture_group_members_fixture_id ON fixture_group_members(group_id, fixture_id)",
		"DROP INDEX IF EXISTS idx_cues_cue_list_id",
	)

	logs := captureStartupLog(t)
	require.NoError(t, runSchemaMigrations(db))
	assert.Contains(t, logs.String(), "Warning: foreign-key child index creation failed")
	assert.Contains(t, logs.String(), "Created 1 foreign-key child index(es): idx_cues_cue_list_id")
	assert.True(t, leadingIndexColumn(t, db, "cues", "cue_list_id"))
}
