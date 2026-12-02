package migrations

import (
	"regexp"
	"sort"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/testsupport"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// serverNonFKModels and serverFKModels mirror the two AutoMigrate groups in
// cmd/server/main.go: the first group is migrated on every boot, the second
// only when the table (or one of its key columns) is missing.
func serverNonFKModels() []interface{} {
	return []interface{}{
		&models.User{},
		&models.Project{},
		&models.ProjectUser{},
		&models.PreviewSession{},
		&models.Setting{},
		&models.OFLImportMeta{},
		&models.Operation{},
		&models.OperationPointer{},
		&models.UserGroup{},
		&models.AuthSetting{},
	}
}

func serverFKModels() []struct {
	table string
	model interface{}
} {
	return []struct {
		table string
		model interface{}
	}{
		{"fixture_definitions", &models.FixtureDefinition{}},
		{"channel_definitions", &models.ChannelDefinition{}},
		{"fixture_modes", &models.FixtureMode{}},
		{"mode_channels", &models.ModeChannel{}},
		{"fixture_instances", &models.FixtureInstance{}},
		{"instance_channels", &models.InstanceChannel{}},
		{"fixture_groups", &models.FixtureGroup{}},
		{"fixture_group_members", &models.FixtureGroupMember{}},
		{"looks", &models.Look{}},
		{"cue_lists", &models.CueList{}},
		{"cues", &models.Cue{}},
		{"look_boards", &models.LookBoard{}},
		{"look_board_buttons", &models.LookBoardButton{}},
		{"fixture_values", &models.FixtureValue{}},
		{"effects", &models.Effect{}},
		{"effect_fixtures", &models.EffectFixture{}},
		{"effect_channels", &models.EffectChannel{}},
		{"cue_effects", &models.CueEffect{}},
		{"user_credentials", &models.UserCredential{}},
		{"user_oauth", &models.UserOAuth{}},
		{"devices", &models.Device{}},
		{"sessions", &models.Session{}},
		{"verification_tokens", &models.VerificationToken{}},
		{"user_group_members", &models.UserGroupMember{}},
		{"device_group_members", &models.DeviceGroupMember{}},
		{"group_invitations", &models.GroupInvitation{}},
	}
}

// autoMigrateLikeServer runs AutoMigrate the way cmd/server/main.go does on
// boot: the non-FK group always, each FK-table model only when its table is
// missing. (On a DB this test created, every key column main.go checks
// exists once the table exists, so HasTable is the whole gate here.)
func autoMigrateLikeServer(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(serverNonFKModels()...))
	for _, m := range serverFKModels() {
		if db.Migrator().HasTable(m.table) {
			continue
		}
		require.NoError(t, db.AutoMigrate(m.model), "automigrate %s", m.table)
	}
}

// autoMigrateEverything runs AutoMigrate on every model unconditionally.
func autoMigrateEverything(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(serverNonFKModels()...))
	for _, m := range serverFKModels() {
		require.NoError(t, db.AutoMigrate(m.model), "automigrate %s", m.table)
	}
}

func openFKTestDBWithFK(t *testing.T) *gorm.DB {
	t.Helper()
	return testsupport.OpenMemoryDBWithFK(t, sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
}

func normalizeInTx(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var rebuilt []string
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		var err error
		rebuilt, err = NormalizeForeignKeys(tx)
		return err
	}))
	return rebuilt
}

type masterRow struct {
	Type string
	Name string
	SQL  string
}

func schemaSQL(t *testing.T, db *gorm.DB) map[string]string {
	t.Helper()
	var rows []masterRow
	require.NoError(t, db.Raw(
		"SELECT type, name, sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY name",
	).Scan(&rows).Error)
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.Type+":"+r.Name] = r.SQL
	}
	return out
}

func tableSQL(t *testing.T, db *gorm.DB, table string) string {
	t.Helper()
	var s string
	require.NoError(t, db.Raw(
		"SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?", table,
	).Scan(&s).Error)
	return s
}

func indexNames(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var names []string
	require.NoError(t, db.Raw(
		"SELECT name FROM sqlite_master WHERE type = 'index' ORDER BY name",
	).Scan(&names).Error)
	return names
}

func tableRowCounts(t *testing.T, db *gorm.DB) map[string]int64 {
	t.Helper()
	var tables []string
	require.NoError(t, db.Raw(
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name",
	).Scan(&tables).Error)
	out := make(map[string]int64, len(tables))
	for _, tbl := range tables {
		var n int64
		require.NoError(t, db.Raw("SELECT count(*) FROM `"+tbl+"`").Scan(&n).Error)
		out[tbl] = n
	}
	return out
}

func expectedCanonicalRows() []ForeignKeyRow {
	rows := make([]ForeignKeyRow, 0, len(CanonicalForeignKeys))
	for _, fk := range CanonicalForeignKeys {
		rows = append(rows, ForeignKeyRow{
			Table:    fk.Table,
			From:     fk.Column,
			Parent:   fk.ParentTable,
			To:       "id",
			OnUpdate: "NO ACTION",
			OnDelete: fk.OnDelete,
		})
	}
	sort.Slice(rows, func(i, j int) bool {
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

func TestCanonicalForeignKeys_Policies(t *testing.T) {
	type row struct {
		Table, Column, ParentTable, Name, OnDelete string
		Cleanup                                    CleanupAction
	}
	want := []row{
		{"user_groups", "owner_id", "users", "fk_user_groups_owner", "SET NULL", CleanupSetNull},
		{"projects", "group_id", "user_groups", "fk_projects_group", "RESTRICT", CleanupSetNull},
		{"channel_definitions", "definition_id", "fixture_definitions", "fk_fixture_definitions_channels", "CASCADE", CleanupDelete},
		{"fixture_modes", "definition_id", "fixture_definitions", "fk_fixture_definitions_modes", "CASCADE", CleanupDelete},
		{"mode_channels", "mode_id", "fixture_modes", "fk_fixture_modes_mode_channels", "CASCADE", CleanupDelete},
		{"mode_channels", "channel_id", "channel_definitions", "fk_mode_channels_channel_id", "CASCADE", CleanupDelete},
		{"fixture_instances", "definition_id", "fixture_definitions", "fk_fixture_instances_definition", "RESTRICT", CleanupReport},
		{"fixture_instances", "project_id", "projects", "fk_projects_fixtures", "CASCADE", CleanupDelete},
		{"instance_channels", "fixture_id", "fixture_instances", "fk_fixture_instances_channels", "CASCADE", CleanupDelete},
		{"fixture_groups", "project_id", "projects", "fk_fixture_groups_project_id", "CASCADE", CleanupDelete},
		{"fixture_group_members", "group_id", "fixture_groups", "fk_fixture_groups_members", "CASCADE", CleanupDelete},
		{"fixture_group_members", "fixture_id", "fixture_instances", "fk_fixture_group_members_fixture_id", "CASCADE", CleanupDelete},
		{"looks", "project_id", "projects", "fk_projects_looks", "CASCADE", CleanupDelete},
		{"fixture_values", "look_id", "looks", "fk_looks_fixture_values", "CASCADE", CleanupDelete},
		{"fixture_values", "fixture_id", "fixture_instances", "fk_fixture_values_fixture_id", "CASCADE", CleanupDelete},
		{"cue_lists", "project_id", "projects", "fk_projects_cue_lists", "CASCADE", CleanupDelete},
		{"cues", "cue_list_id", "cue_lists", "fk_cue_lists_cues", "CASCADE", CleanupDelete},
		{"cues", "look_id", "looks", "fk_cues_look", "RESTRICT", CleanupReport},
		{"look_boards", "project_id", "projects", "fk_projects_look_boards", "CASCADE", CleanupDelete},
		{"look_board_buttons", "look_board_id", "look_boards", "fk_look_boards_buttons", "CASCADE", CleanupDelete},
		{"look_board_buttons", "look_id", "looks", "fk_look_board_buttons_look", "RESTRICT", CleanupDelete},
		{"effects", "project_id", "projects", "fk_projects_effects", "CASCADE", CleanupDelete},
		{"effect_fixtures", "effect_id", "effects", "fk_effects_fixtures", "CASCADE", CleanupDelete},
		{"effect_fixtures", "fixture_id", "fixture_instances", "fk_effect_fixtures_fixture", "CASCADE", CleanupDelete},
		{"effect_channels", "effect_fixture_id", "effect_fixtures", "fk_effect_fixtures_channels", "CASCADE", CleanupDelete},
		{"cue_effects", "cue_id", "cues", "fk_cues_effects", "CASCADE", CleanupDelete},
		{"cue_effects", "effect_id", "effects", "fk_cue_effects_effect", "CASCADE", CleanupDelete},
		{"operations", "project_id", "projects", "fk_operations_project_id", "CASCADE", CleanupDelete},
		{"operation_pointers", "project_id", "projects", "fk_operation_pointers_project_id", "CASCADE", CleanupDelete},
		{"preview_sessions", "project_id", "projects", "fk_preview_sessions_project_id", "CASCADE", CleanupDelete},
		{"project_users", "project_id", "projects", "fk_project_users_project_id", "CASCADE", CleanupDelete},
		{"project_users", "user_id", "users", "fk_project_users_user_id", "CASCADE", CleanupDelete},
		{"user_credentials", "user_id", "users", "fk_user_credentials_user", "CASCADE", CleanupDelete},
		{"user_oauth", "user_id", "users", "fk_user_oauth_user", "CASCADE", CleanupDelete},
		{"sessions", "user_id", "users", "fk_sessions_user", "CASCADE", CleanupDelete},
		{"sessions", "device_id", "devices", "fk_sessions_device", "NO ACTION", CleanupSetNull},
		{"verification_tokens", "user_id", "users", "fk_verification_tokens_user", "CASCADE", CleanupDelete},
		{"devices", "default_user_id", "users", "fk_devices_default_user", "SET NULL", CleanupSetNull},
		{"devices", "approved_by", "users", "fk_devices_approved_by", "SET NULL", CleanupSetNull},
		{"user_group_members", "user_id", "users", "fk_user_group_members_user", "CASCADE", CleanupDelete},
		{"user_group_members", "group_id", "user_groups", "fk_user_groups_members", "CASCADE", CleanupDelete},
		{"device_group_members", "device_id", "devices", "fk_device_group_members_device", "NO ACTION", CleanupDelete},
		{"device_group_members", "group_id", "user_groups", "fk_device_group_members_group", "CASCADE", CleanupDelete},
		{"group_invitations", "group_id", "user_groups", "fk_group_invitations_group", "CASCADE", CleanupDelete},
	}
	require.Len(t, want, 44)

	got := make([]row, 0, len(CanonicalForeignKeys))
	for _, fk := range CanonicalForeignKeys {
		got = append(got, row(fk))
	}
	assert.Equal(t, want, got)

	for _, fk := range CanonicalForeignKeys {
		assert.False(t, fk.Table == "group_invitations" && fk.Column == "invited_by_id",
			"group_invitations.invited_by_id must have no FK (auth-off invites write \"system\")")
		assert.False(t, fk.Table == "preview_sessions" && fk.Column == "user_id",
			"preview_sessions.user_id must have no FK (startPreviewSession writes \"\")")
	}
}

var gormConstraintRe = regexp.MustCompile("CONSTRAINT `([^`]+)` FOREIGN KEY \\(`([^`]+)`\\)")

func TestCanonicalForeignKeys_MatchGORMConstraintNames(t *testing.T) {
	db := openTestDB(t)
	autoMigrateLikeServer(t, db)

	byColumn := make(map[string]string, len(CanonicalForeignKeys))
	for _, fk := range CanonicalForeignKeys {
		byColumn[fk.Table+"."+fk.Column] = fk.Name
	}

	var tables []struct {
		Name string
		SQL  string
	}
	require.NoError(t, db.Raw(
		"SELECT name, sql FROM sqlite_master WHERE type = 'table' AND sql IS NOT NULL",
	).Scan(&tables).Error)

	parsed := 0
	for _, tbl := range tables {
		for _, m := range gormConstraintRe.FindAllStringSubmatch(tbl.SQL, -1) {
			parsed++
			key := tbl.Name + "." + m[2]
			name, ok := byColumn[key]
			if assert.True(t, ok, "GORM declares FK %s on %s but it has no canonical entry", m[1], key) {
				assert.Equal(t, name, m[1], "constraint name for %s", key)
			}
		}
		if tbl.Name == "group_invitations" {
			assert.NotContains(t, tbl.SQL, "FOREIGN KEY (`invited_by_id`)",
				"the -:migration tag must stop GORM declaring an FK on invited_by_id")
		}
	}
	assert.Greater(t, parsed, 30, "expected GORM to declare most canonical FKs")
}

func TestRewriteCreateTableFKs_GormDDL(t *testing.T) {
	in := "CREATE TABLE `effect_fixtures` (`id` text,`effect_id` text,`fixture_id` text,`phase_offset` real," +
		"`amplitude_scale` real,`effect_order` integer,`created_at` datetime,PRIMARY KEY (`id`)," +
		"CONSTRAINT `fk_effect_fixtures_fixture` FOREIGN KEY (`fixture_id`) REFERENCES `fixture_instances`(`id`)," +
		"CONSTRAINT `fk_effects_fixtures` FOREIGN KEY (`effect_id`) REFERENCES `effects`(`id`) ON DELETE CASCADE)"
	fks := []ForeignKeySpec{CanonicalForeignKeys[23], CanonicalForeignKeys[22]} // rows 24, 23
	got, err := rewriteCreateTableFKs(in, "effect_fixtures__fk_new", fks)
	require.NoError(t, err)
	want := "CREATE TABLE `effect_fixtures__fk_new` (`id` text,`effect_id` text,`fixture_id` text,`phase_offset` real," +
		"`amplitude_scale` real,`effect_order` integer,`created_at` datetime,PRIMARY KEY (`id`)," +
		"CONSTRAINT `fk_effects_fixtures` FOREIGN KEY (`effect_id`) REFERENCES `effects`(`id`) ON DELETE CASCADE," +
		"CONSTRAINT `fk_effect_fixtures_fixture` FOREIGN KEY (`fixture_id`) REFERENCES `fixture_instances`(`id`) ON DELETE CASCADE)"
	assert.Equal(t, want, got)
}

// prismaModeChannelsDDL is the mode_channels DDL of a Prisma-era install,
// copied verbatim from a real one.
const prismaModeChannelsDDL = `CREATE TABLE "mode_channels" (
    "id" TEXT NOT NULL PRIMARY KEY,
    "mode_id" TEXT NOT NULL,
    "channel_id" TEXT NOT NULL,
    "offset" INTEGER NOT NULL,
    CONSTRAINT "mode_channels_mode_id_fkey" FOREIGN KEY ("mode_id") REFERENCES "fixture_modes" ("id") ON DELETE CASCADE ON UPDATE CASCADE,
    CONSTRAINT "mode_channels_channel_id_fkey" FOREIGN KEY ("channel_id") REFERENCES "channel_definitions" ("id") ON DELETE RESTRICT ON UPDATE CASCADE
)`

func TestRewriteCreateTableFKs_PrismaDDL(t *testing.T) {
	fks := []ForeignKeySpec{CanonicalForeignKeys[4], CanonicalForeignKeys[5]} // rows 5, 6
	got, err := rewriteCreateTableFKs(prismaModeChannelsDDL, "mode_channels__fk_new", fks)
	require.NoError(t, err)
	want := "CREATE TABLE `mode_channels__fk_new` (\n" +
		"    \"id\" TEXT NOT NULL PRIMARY KEY,\n" +
		"    \"mode_id\" TEXT NOT NULL,\n" +
		"    \"channel_id\" TEXT NOT NULL,\n" +
		"    \"offset\" INTEGER NOT NULL," +
		"CONSTRAINT `fk_mode_channels_channel_id` FOREIGN KEY (`channel_id`) REFERENCES `channel_definitions`(`id`) ON DELETE CASCADE," +
		"CONSTRAINT `fk_fixture_modes_mode_channels` FOREIGN KEY (`mode_id`) REFERENCES `fixture_modes`(`id`) ON DELETE CASCADE)"
	assert.Equal(t, want, got)
}

func TestRewriteCreateTableFKs_QuotedCommasAndOptions(t *testing.T) {
	in := "CREATE TABLE \"t\" (\"id\" TEXT NOT NULL PRIMARY KEY, \"label\" TEXT DEFAULT '(a,b)', \"x,y\" INTEGER, " +
		"[odd)col] TEXT DEFAULT 'it''s', `note` TEXT, " +
		"FOREIGN KEY (\"label\") REFERENCES \"other\" (\"id\"), " +
		"CONSTRAINT \"quoted name\" FOREIGN KEY (\"x,y\") REFERENCES \"other\" (\"id\")) WITHOUT ROWID"
	spec := ForeignKeySpec{Table: "t", Column: "owner_id", ParentTable: "users", Name: "fk_t_owner", OnDelete: "NO ACTION"}
	got, err := rewriteCreateTableFKs(in, "t__fk_new", []ForeignKeySpec{spec})
	require.NoError(t, err)
	want := "CREATE TABLE `t__fk_new` (\"id\" TEXT NOT NULL PRIMARY KEY, \"label\" TEXT DEFAULT '(a,b)', \"x,y\" INTEGER, " +
		"[odd)col] TEXT DEFAULT 'it''s', `note` TEXT," +
		"CONSTRAINT `fk_t_owner` FOREIGN KEY (`owner_id`) REFERENCES `users`(`id`)) WITHOUT ROWID"
	assert.Equal(t, want, got)
}

func TestRewriteCreateTableFKs_InlineReferencesIsError(t *testing.T) {
	in := "CREATE TABLE `cues` (`id` text,`look_id` text REFERENCES `looks`(`id`),PRIMARY KEY (`id`))"
	_, err := rewriteCreateTableFKs(in, "cues__fk_new", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "inline REFERENCES")

	// The word inside a quoted default is not an inline reference.
	ok := "CREATE TABLE `t` (`id` text,`note` text DEFAULT 'REFERENCES x')"
	_, err = rewriteCreateTableFKs(ok, "t__fk_new", nil)
	assert.NoError(t, err)
}

func TestRewriteCreateTableFKs_MalformedIsError(t *testing.T) {
	for _, in := range []string{
		"CREATE TABLE t",
		"CREATE TABLE t (id text",
	} {
		_, err := rewriteCreateTableFKs(in, "t__fk_new", nil)
		assert.Error(t, err, in)
	}
}

// seedFreshGormDB writes one row into the main project/fixture/look chain.
func seedFreshGormDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, q := range []string{
		"INSERT INTO projects (id, name) VALUES ('p1', 'Project')",
		"INSERT INTO fixture_definitions (id, manufacturer, model, ref_id) VALUES ('d1', 'M', 'X', 'd1')",
		"INSERT INTO channel_definitions (id, name, definition_id) VALUES ('c1', 'Dimmer', 'd1')",
		"INSERT INTO fixture_modes (id, name, definition_id) VALUES ('m1', 'Basic', 'd1')",
		"INSERT INTO mode_channels (id, mode_id, channel_id, `offset`) VALUES ('mc1', 'm1', 'c1', 0)",
		"INSERT INTO fixture_instances (id, name, definition_id, project_id, ref_id) VALUES ('f1', 'F', 'd1', 'p1', 'f1')",
		"INSERT INTO instance_channels (id, fixture_id, `offset`, name) VALUES ('ic1', 'f1', 0, 'Dimmer')",
		"INSERT INTO looks (id, name, project_id, ref_id) VALUES ('l1', 'Look', 'p1', 'l1')",
		"INSERT INTO fixture_values (id, look_id, fixture_id) VALUES ('fv1', 'l1', 'f1')",
	} {
		require.NoError(t, db.Exec(q).Error, q)
	}
}

func openFreshGormDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := openTestDB(t)
	autoMigrateLikeServer(t, db)
	require.NoError(t, CreateRefIDIndexes(db))
	seedFreshGormDB(t, db)
	return db
}

func TestNormalizeForeignKeys_FreshGormDB(t *testing.T) {
	db := openFreshGormDB(t)
	countsBefore := tableRowCounts(t, db)
	indexesBefore := indexNames(t, db)
	require.Contains(t, indexesBefore, "idx_fixture_instances_project_refid")

	rebuilt := normalizeInTx(t, db)
	assert.NotEmpty(t, rebuilt)

	fks, err := ListForeignKeys(db)
	require.NoError(t, err)
	assert.Equal(t, expectedCanonicalRows(), fks)

	assert.Equal(t, countsBefore, tableRowCounts(t, db))
	assert.Equal(t, indexesBefore, indexNames(t, db))

	need, err := TablesNeedingForeignKeyRebuild(db)
	require.NoError(t, err)
	assert.Empty(t, need)

	var leftovers int64
	require.NoError(t, db.Raw("SELECT count(*) FROM sqlite_master WHERE name LIKE '%__fk_new%'").Scan(&leftovers).Error)
	assert.Zero(t, leftovers)
}

func TestNormalizeForeignKeys_Idempotent(t *testing.T) {
	db := openFreshGormDB(t)
	normalizeInTx(t, db)
	before := schemaSQL(t, db)

	again := normalizeInTx(t, db)
	assert.Empty(t, again)
	assert.Equal(t, before, schemaSQL(t, db))
}

func TestNormalizeForeignKeys_AutoMigrateAfterwardIsNoOp(t *testing.T) {
	db := openFreshGormDB(t)
	normalizeInTx(t, db)
	before := schemaSQL(t, db)

	// A server boot after normalizing: byte-identical schema.
	autoMigrateLikeServer(t, db)
	assert.Equal(t, before, schemaSQL(t, db))
	need, err := TablesNeedingForeignKeyRebuild(db)
	require.NoError(t, err)
	assert.Empty(t, need)

	// Even AutoMigrate on every model (which the server never does for an
	// existing FK table) must not drop, duplicate or re-add any canonical
	// constraint. glebarez re-creates a few tables on every such call for
	// reasons unrelated to FKs (float default values), so only the FK set
	// is compared here.
	autoMigrateEverything(t, db)
	fks, err := ListForeignKeys(db)
	require.NoError(t, err)
	assert.Equal(t, expectedCanonicalRows(), fks)
	need, err = TablesNeedingForeignKeyRebuild(db)
	require.NoError(t, err)
	assert.Empty(t, need)
}

func TestNormalizeForeignKeys_PreservesTriggers(t *testing.T) {
	db := openFreshGormDB(t)
	trigger := "CREATE TRIGGER trg_ic_touch AFTER INSERT ON instance_channels BEGIN SELECT 1; END"
	require.NoError(t, db.Exec(trigger).Error)

	rebuilt := normalizeInTx(t, db)
	require.Contains(t, rebuilt, "instance_channels")

	var got string
	require.NoError(t, db.Raw(
		"SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = 'trg_ic_touch'",
	).Scan(&got).Error)
	assert.Equal(t, trigger, got)
}

func TestNormalizeForeignKeys_SkipsMissingColumnOrParent(t *testing.T) {
	db := openTestDB(t)
	// operations exists but projects does not: its FK is skipped.
	require.NoError(t, db.Exec("CREATE TABLE `operations` (`id` text,`project_id` text,PRIMARY KEY (`id`))").Error)
	// sessions lacks device_id: only the user_id entry applies.
	for _, q := range []string{
		"CREATE TABLE `users` (`id` text,PRIMARY KEY (`id`))",
		"CREATE TABLE `devices` (`id` text,PRIMARY KEY (`id`))",
		"CREATE TABLE `sessions` (`id` text,`user_id` text,PRIMARY KEY (`id`)," +
			"CONSTRAINT `fk_sessions_user` FOREIGN KEY (`user_id`) REFERENCES `users`(`id`))",
		"INSERT INTO users (id) VALUES ('u1')",
		"INSERT INTO sessions (id, user_id) VALUES ('s1', 'u1')",
	} {
		require.NoError(t, db.Exec(q).Error, q)
	}

	rebuilt := normalizeInTx(t, db)
	assert.Equal(t, []string{"sessions"}, rebuilt)

	fks, err := ListForeignKeys(db)
	require.NoError(t, err)
	assert.Equal(t, []ForeignKeyRow{
		{Table: "sessions", From: "user_id", Parent: "users", To: "id", OnUpdate: "NO ACTION", OnDelete: "CASCADE"},
	}, fks)

	var n int64
	require.NoError(t, db.Raw("SELECT count(*) FROM sessions").Scan(&n).Error)
	assert.Equal(t, int64(1), n)
}

func TestNormalizeForeignKeys_DropsNonCanonicalForeignKeys(t *testing.T) {
	db := openTestDB(t)
	for _, q := range []string{
		"CREATE TABLE `users` (`id` text,PRIMARY KEY (`id`))",
		"CREATE TABLE `user_groups` (`id` text,PRIMARY KEY (`id`))",
		"CREATE TABLE `group_invitations` (`id` text,`group_id` text,`invited_by_id` text,PRIMARY KEY (`id`)," +
			"CONSTRAINT `fk_group_invitations_group` FOREIGN KEY (`group_id`) REFERENCES `user_groups`(`id`) ON DELETE CASCADE," +
			"CONSTRAINT `fk_group_invitations_invited_by` FOREIGN KEY (`invited_by_id`) REFERENCES `users`(`id`))",
	} {
		require.NoError(t, db.Exec(q).Error, q)
	}
	rebuilt := normalizeInTx(t, db)
	assert.Equal(t, []string{"group_invitations"}, rebuilt)

	fks, err := ListForeignKeys(db)
	require.NoError(t, err)
	assert.Equal(t, []ForeignKeyRow{
		{Table: "group_invitations", From: "group_id", Parent: "user_groups", To: "id", OnUpdate: "NO ACTION", OnDelete: "CASCADE"},
	}, fks)
}

func TestNormalizeForeignKeys_RefusesWhenForeignKeysOn(t *testing.T) {
	db := openFKTestDBWithFK(t)
	err := db.Transaction(func(tx *gorm.DB) error {
		_, err := NormalizeForeignKeys(tx)
		return err
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "foreign keys must be OFF")
}

func TestNormalizeForeignKeys_ErrorRollsBackWholeTransaction(t *testing.T) {
	db := openTestDB(t)
	for _, q := range []string{
		"CREATE TABLE `projects` (`id` text,PRIMARY KEY (`id`))",
		"CREATE TABLE `looks` (`id` text,`project_id` text,PRIMARY KEY (`id`))",
		// Needs a rebuild (no ON DELETE CASCADE) and sorts first.
		"CREATE TABLE `cue_lists` (`id` text,`project_id` text,PRIMARY KEY (`id`)," +
			"CONSTRAINT `fk_projects_cue_lists` FOREIGN KEY (`project_id`) REFERENCES `projects`(`id`))",
		// Needs a rebuild but cannot be rewritten (inline REFERENCES).
		"CREATE TABLE `cues` (`id` text,`cue_list_id` text,`look_id` text REFERENCES `looks`(`id`),PRIMARY KEY (`id`))",
		"INSERT INTO projects (id) VALUES ('p1')",
		"INSERT INTO cue_lists (id, project_id) VALUES ('cl1', 'p1')",
	} {
		require.NoError(t, db.Exec(q).Error, q)
	}
	cueListsBefore := tableSQL(t, db, "cue_lists")
	schemaBefore := schemaSQL(t, db)

	err := db.Transaction(func(tx *gorm.DB) error {
		_, err := NormalizeForeignKeys(tx)
		return err
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "inline REFERENCES")
	assert.Equal(t, cueListsBefore, tableSQL(t, db, "cue_lists"))
	assert.Equal(t, schemaBefore, schemaSQL(t, db))

	var n int64
	require.NoError(t, db.Raw("SELECT count(*) FROM cue_lists").Scan(&n).Error)
	assert.Equal(t, int64(1), n)
}

func TestForeignKeysEnabled(t *testing.T) {
	on, err := foreignKeysEnabled(openTestDB(t))
	require.NoError(t, err)
	assert.False(t, on)

	on, err = foreignKeysEnabled(openFKTestDBWithFK(t))
	require.NoError(t, err)
	assert.True(t, on)
}
