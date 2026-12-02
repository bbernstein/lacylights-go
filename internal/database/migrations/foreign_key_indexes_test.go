package migrations

import (
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// leadingIndexes returns, for each index on table, its first column.
func leadingIndexes(t *testing.T, db *gorm.DB, table string) map[string]string {
	t.Helper()
	var rows []struct {
		Index  string
		Column string
	}
	require.NoError(t, db.Raw(
		"SELECT il.name AS \"index\", ii.name AS \"column\" FROM pragma_index_list(?) AS il "+
			"JOIN pragma_index_info(il.name) AS ii WHERE ii.seqno = 0", table,
	).Scan(&rows).Error)
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.Index] = r.Column
	}
	return out
}

func TestEnsureForeignKeyIndexes_CreatesMissingChildIndexes(t *testing.T) {
	db := openTestDB(t)
	execAll(t, db,
		// Prisma-era shapes: no index on channel_definitions.definition_id
		// or mode_channels.channel_id; mode_id leads a composite unique key.
		`CREATE TABLE "fixture_definitions" ("id" TEXT NOT NULL PRIMARY KEY)`,
		`CREATE TABLE "channel_definitions" ("id" TEXT NOT NULL PRIMARY KEY, "definition_id" TEXT NOT NULL)`,
		`CREATE TABLE "fixture_modes" ("id" TEXT NOT NULL PRIMARY KEY, "definition_id" TEXT NOT NULL)`,
		`CREATE INDEX "my_modes_def" ON "fixture_modes"("definition_id")`,
		`CREATE TABLE "mode_channels" ("id" TEXT NOT NULL PRIMARY KEY, "mode_id" TEXT NOT NULL, "channel_id" TEXT NOT NULL, "offset" INTEGER NOT NULL)`,
		`CREATE UNIQUE INDEX "mode_channels_mode_id_offset_key" ON "mode_channels"("mode_id", "offset")`,
		`CREATE INDEX "mode_channels_offset_channel" ON "mode_channels"("offset", "channel_id")`,
		// A canonical child table without its canonical column is skipped.
		`CREATE TABLE "cues" ("id" TEXT NOT NULL PRIMARY KEY, "cue_list_id" TEXT NOT NULL)`,
		`INSERT INTO "fixture_definitions" VALUES ('d1')`,
		`INSERT INTO "channel_definitions" VALUES ('c1', 'd1')`,
	)

	created, err := EnsureForeignKeyIndexes(db)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"idx_channel_definitions_definition_id",
		"idx_mode_channels_channel_id",
		"idx_cues_cue_list_id",
	}, created)

	assert.Equal(t, "definition_id", leadingIndexes(t, db, "channel_definitions")["idx_channel_definitions_definition_id"])
	// channel_id was only a second column before; it now leads its own index.
	assert.Equal(t, "channel_id", leadingIndexes(t, db, "mode_channels")["idx_mode_channels_channel_id"])
	// Columns that already lead an index get no second one.
	assert.NotContains(t, leadingIndexes(t, db, "mode_channels"), "idx_mode_channels_mode_id")
	assert.NotContains(t, leadingIndexes(t, db, "fixture_modes"), "idx_fixture_modes_definition_id")
	assert.NotContains(t, leadingIndexes(t, db, "cues"), "idx_cues_look_id")

	// The rows are untouched, and a second run creates nothing.
	assert.Equal(t, int64(1), tableRowCounts(t, db)["channel_definitions"])
	again, err := EnsureForeignKeyIndexes(db)
	require.NoError(t, err)
	assert.Empty(t, again)
}

func TestEnsureForeignKeyIndexes_FreshGormDB_IndexesEveryCanonicalChildColumn(t *testing.T) {
	db := openFreshGormDB(t)

	_, err := EnsureForeignKeyIndexes(db)
	require.NoError(t, err)

	for _, fk := range CanonicalForeignKeys {
		leads := false
		for _, col := range leadingIndexes(t, db, fk.Table) {
			if col == fk.Column {
				leads = true
			}
		}
		assert.True(t, leads, "%s.%s has no index that starts with it", fk.Table, fk.Column)
	}

	// The names are GORM's, so AutoMigrate afterwards adds no second index
	// on the same columns.
	autoMigrateEverything(t, db)
	var dups []string
	require.NoError(t, db.Raw(`
		WITH cols AS (
			SELECT m.tbl_name AS tbl, il.name AS idx, group_concat(ii.name, ',') AS col_list
			FROM sqlite_master AS m
			JOIN pragma_index_list(m.name) AS il
			JOIN pragma_index_info(il.name) AS ii
			WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%'
			GROUP BY m.tbl_name, il.name
		)
		SELECT tbl || '(' || col_list || ')' FROM cols GROUP BY tbl, col_list HAVING count(*) > 1`,
	).Scan(&dups).Error)
	assert.Empty(t, dups)
}

func TestEnsureForeignKeyIndexes_NameTakenReturnsError(t *testing.T) {
	db := openTestDB(t)
	execAll(t, db,
		`CREATE TABLE "looks" ("id" TEXT NOT NULL PRIMARY KEY, "project_id" TEXT NOT NULL, "name" TEXT)`,
		// An index with the generated name exists but leads with another column.
		`CREATE INDEX "idx_looks_project_id" ON "looks"("name")`,
	)

	_, err := EnsureForeignKeyIndexes(db)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create index idx_looks_project_id")
}

func TestEnsureForeignKeyIndexes_ClosedDBReturnsError(t *testing.T) {
	db := openTestDB(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())

	_, err = EnsureForeignKeyIndexes(db)
	require.Error(t, err)
}

func TestEnsureForeignKeyIndexes_GormNameStopsAutoMigrateDuplicate(t *testing.T) {
	db := openTestDB(t)
	execAll(t, db,
		`CREATE TABLE "channel_definitions" ("id" TEXT NOT NULL PRIMARY KEY, "definition_id" TEXT NOT NULL)`,
	)
	created, err := EnsureForeignKeyIndexes(db)
	require.NoError(t, err)
	assert.Equal(t, []string{"idx_channel_definitions_definition_id"}, created)

	// The model tags definition_id with `index`; AutoMigrate looks the index
	// up by name and must not add a second one.
	require.NoError(t, db.AutoMigrate(&models.ChannelDefinition{}))
	var onColumn []string
	for name, col := range leadingIndexes(t, db, "channel_definitions") {
		if col == "definition_id" {
			onColumn = append(onColumn, name)
		}
	}
	assert.Equal(t, []string{"idx_channel_definitions_definition_id"}, onColumn)
}

func TestEnsureForeignKeyIndexes_FailureDoesNotStopOtherIndexes(t *testing.T) {
	db := openTestDB(t)
	execAll(t, db,
		// The generated name for looks.project_id is taken by an index on
		// another column. Every other missing index must still be created,
		// whatever its place in CanonicalForeignKeys.
		`CREATE TABLE "looks" ("id" TEXT NOT NULL PRIMARY KEY, "project_id" TEXT NOT NULL, "name" TEXT)`,
		`CREATE INDEX "idx_looks_project_id" ON "looks"("name")`,
		`CREATE TABLE "channel_definitions" ("id" TEXT NOT NULL PRIMARY KEY, "definition_id" TEXT NOT NULL)`,
		`CREATE TABLE "cues" ("id" TEXT NOT NULL PRIMARY KEY, "cue_list_id" TEXT NOT NULL)`,
	)

	created, err := EnsureForeignKeyIndexes(db)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create index idx_looks_project_id")
	assert.ElementsMatch(t, []string{
		"idx_channel_definitions_definition_id",
		"idx_cues_cue_list_id",
	}, created)
	assert.Equal(t, "definition_id", leadingIndexes(t, db, "channel_definitions")["idx_channel_definitions_definition_id"])
	assert.Equal(t, "cue_list_id", leadingIndexes(t, db, "cues")["idx_cues_cue_list_id"])
}

func TestEnsureForeignKeyIndexes_PartialAndExpressionIndexesDoNotCount(t *testing.T) {
	db := openTestDB(t)
	execAll(t, db,
		`CREATE TABLE "channel_definitions" ("id" TEXT NOT NULL PRIMARY KEY, "definition_id" TEXT NOT NULL, "name" TEXT)`,
		// A partial index cannot serve the lookup of every child row.
		`CREATE INDEX "partial_def" ON "channel_definitions"("definition_id") WHERE "name" IS NOT NULL`,
		// An index that starts with an expression has no column name.
		`CREATE INDEX "expr_name" ON "channel_definitions"(lower("name"))`,
	)

	created, err := EnsureForeignKeyIndexes(db)
	require.NoError(t, err)
	assert.Equal(t, []string{"idx_channel_definitions_definition_id"}, created)
	assert.Equal(t, "definition_id", leadingIndexes(t, db, "channel_definitions")["idx_channel_definitions_definition_id"])
}
