package main

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"

	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/config"
	"github.com/bbernstein/lacylights-go/internal/database"
	"github.com/bbernstein/lacylights-go/internal/database/migrations"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/services/ofl"
)

// connectDatabase opens the database. It is a variable so that a test can
// make the foreign-key-on reconnect fail.
var connectDatabase = database.Connect

// oflLoaderFactory builds the OFL first-run loader for db. A nil factory
// means OFL import is disabled.
type oflLoaderFactory func(db *gorm.DB) oflFirstRunLoader

// prepareDatabase connects to the database, migrates and repairs it with
// foreign keys OFF, brings it to the canonical foreign-key set without
// violations, and then reconnects with foreign_keys(1).
//
// Startup order:
//  1. Connect with foreign keys off.
//  2. runSchemaMigrations.
//  3. loadOFLThenRepairOrphans.
//  4. migrations.EnforceForeignKeys (backup, normalization, cleanup).
//  5. If the database is clean and on disk, close it and Connect with
//     ForeignKeys on. An in-memory database keeps its FK-off connection,
//     because closing it would destroy it.
//
// Every AutoMigrate / table rebuild / DROP TABLE must run on the FK-off
// connection, before the FK-on reconnect (with foreign keys on, DROP TABLE
// would fire ON DELETE CASCADE). There are two such places:
// runSchemaMigrations (AutoMigrate and schema migrations) and
// migrations.NormalizeForeignKeys inside EnforceForeignKeys (the 12-step
// foreign-key rebuild). Both refuse to run with foreign keys on.
//
// The foreign-key step itself never fails startup. A backup failure, an SQL
// error, unresolved violations, an in-memory database or a failed FK-on
// reconnect is logged as a WARNING and an FK-off connection is returned.
// When cleanup kept the rows of purged projects that other projects still
// use (report.Tainted), a second WARNING names those projects and counts.
// prepareDatabase returns an error only when a Connect with foreign keys OFF
// fails (the first one, or the fallback after a failed FK-on reconnect) or
// runSchemaMigrations fails; those are the same failures that stopped
// startup before foreign keys were enforced.
func prepareDatabase(cfg *config.Config, newLoader oflLoaderFactory) (*gorm.DB, error) {
	dbCfg := database.Config{
		URL:         cfg.DatabaseURL,
		MaxIdleConn: 5,
		MaxOpenConn: 10,
		Debug:       cfg.IsDevelopment(),
	}
	db, err := connectDatabase(dbCfg)
	if err != nil {
		return nil, fmt.Errorf("Failed to connect to database: %w", err) //nolint:staticcheck // ST1005: the exact text main logged with log.Fatalf
	}

	if err := runSchemaMigrations(db); err != nil {
		return nil, err
	}

	// Load Open Fixture Library if enabled and database is empty, then
	// repair fixture instances whose definition row is missing.
	var oflLoader oflFirstRunLoader
	if newLoader != nil {
		oflLoader = newLoader(db)
	}
	loadOFLThenRepairOrphans(context.Background(), db, oflLoader)

	report, err := migrations.EnforceForeignKeys(db, database.PathFromURL(cfg.DatabaseURL), migrations.EnforceOptions{})
	if err != nil {
		log.Printf("WARNING: foreign-key migration failed: %v; starting with foreign-key enforcement OFF", err)
		return db, nil
	}
	if !report.Enforce {
		total, summary := summarizeUnresolved(report.Unresolved)
		log.Printf("WARNING: %d foreign-key violation(s) could not be repaired (%s); starting with foreign-key enforcement OFF", total, summary)
		if len(report.Tainted) > 0 {
			kept, projects := summarizeUnresolved(report.Tainted)
			log.Printf("WARNING: kept all %d orphan row(s) of %d purged project(s) (%s), because rows of other projects still use them", kept, len(report.Tainted), projects)
		}
		return db, nil
	}

	// Closing an in-memory database destroys it, and the FK-on reconnect
	// would open a new, empty one. Keep the migrated FK-off connection.
	inMemory, err := migrations.IsInMemory(db)
	if err != nil {
		log.Printf("WARNING: foreign-key migration failed: %v; starting with foreign-key enforcement OFF", err)
		return db, nil
	}
	if inMemory {
		log.Printf("WARNING: foreign-key migration failed: in-memory database: a reconnect would open a new, empty database; starting with foreign-key enforcement OFF")
		return db, nil
	}

	if err := database.Close(); err != nil {
		log.Printf("Warning: closing the database before the foreign-key reconnect failed: %v", err)
	}
	fkCfg := dbCfg
	fkCfg.ForeignKeys = true
	fkDB, reconnectErr := connectDatabase(fkCfg)
	if reconnectErr == nil {
		var v int
		if err := fkDB.Raw("PRAGMA foreign_keys").Scan(&v).Error; err != nil {
			reconnectErr = fmt.Errorf("read PRAGMA foreign_keys after reconnect: %w", err)
		} else if v != 1 {
			reconnectErr = fmt.Errorf("foreign_keys=%d after reconnect", v)
		}
	}
	if reconnectErr != nil {
		log.Printf("WARNING: foreign-key migration failed: %v; starting with foreign-key enforcement OFF", reconnectErr)
		if fkDB != nil {
			closeGormDB(fkDB)
		}
		offDB, err := connectDatabase(dbCfg)
		if err != nil {
			return nil, fmt.Errorf("Failed to connect to database: %w", err) //nolint:staticcheck // ST1005: the exact text main logged with log.Fatalf
		}
		return offDB, nil
	}

	log.Printf("Foreign key enforcement ON")
	return fkDB, nil
}

// closeGormDB closes db's connection pool, ignoring errors.
func closeGormDB(db *gorm.DB) {
	if sqlDB, err := db.DB(); err == nil {
		_ = sqlDB.Close()
	}
}

// summarizeUnresolved returns the total violation count and the sorted
// "table.column=n" list joined with ", ".
func summarizeUnresolved(unresolved map[string]int64) (int64, string) {
	keys := make([]string, 0, len(unresolved))
	var total int64
	for k, n := range unresolved {
		keys = append(keys, k)
		total += n
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, unresolved[k]))
	}
	return total, strings.Join(parts, ", ")
}

// runSchemaMigrations creates and upgrades the schema and runs the data
// migrations that must precede the foreign-key step. It must run with
// foreign keys OFF: AutoMigrate rebuilds tables, and with enforcement on
// DROP TABLE runs an implicit DELETE that fires ON DELETE CASCADE.
func runSchemaMigrations(db *gorm.DB) error {
	var foreignKeys int
	if err := db.Raw("PRAGMA foreign_keys").Scan(&foreignKeys).Error; err != nil {
		return fmt.Errorf("read PRAGMA foreign_keys: %w", err)
	}
	if foreignKeys == 1 {
		return fmt.Errorf("run schema migrations: foreign keys must be OFF")
	}

	// Auto-migrate database schema
	log.Println("Running database migrations...")

	// These tables are AutoMigrated on every boot. Some of them (projects,
	// project_users, preview_sessions, operations, operation_pointers,
	// user_groups) carry canonical foreign keys once EnforceForeignKeys has
	// rebuilt them. Those are written as named CONSTRAINT clauses, which the
	// migrator parses correctly (see
	// TestNormalizeForeignKeys_AutoMigrateAfterwardIsNoOp); the parse bug
	// below is about the unnamed FOREIGN KEY clauses of the older schema.
	if err := db.AutoMigrate(
		&models.User{},
		&models.Project{},
		&models.ProjectUser{},
		&models.PreviewSession{},
		&models.Setting{},
		&models.OFLImportMeta{},
		&models.Operation{},
		&models.OperationPointer{},
		// Auth tables without FK constraints
		&models.UserGroup{},
		&models.AuthSetting{},
	); err != nil {
		return fmt.Errorf("Failed to migrate database: %w", err) //nolint:staticcheck // ST1005: the exact text main logged with log.Fatalf
	}

	// GORM SQLite migrator bug workaround:
	// When a table has FOREIGN KEY constraints in its schema, the migrator incorrectly
	// parses "FOREIGN" as a column name, causing migration failures.
	// For tables with FK constraints, we skip AutoMigrate if the table already exists
	// with the required columns.
	//
	// IMPORTANT: when adding a new column to any model below, also add that
	// column name to the table's keyColumns. Otherwise legacy databases that
	// already have the table (with the old schema) will skip AutoMigrate and
	// the new column will never be added — causing later migration steps that
	// reference the column to fail at startup.
	tablesWithFK := []struct {
		table      string
		model      interface{}
		keyColumns []string // columns that must exist for schema to be considered complete
	}{
		{"fixture_definitions", &models.FixtureDefinition{}, []string{"id", "ref_id", "source", "source_id", "source_version", "source_hash", "source_payload"}},
		{"channel_definitions", &models.ChannelDefinition{}, []string{"id", "definition_id"}},
		{"fixture_modes", &models.FixtureMode{}, []string{"id", "definition_id"}},
		{"mode_channels", &models.ModeChannel{}, []string{"id", "mode_id", "channel_id"}},
		{"fixture_instances", &models.FixtureInstance{}, []string{"id", "project_id", "ref_id"}},
		{"instance_channels", &models.InstanceChannel{}, []string{"id", "fixture_id"}},
		{"fixture_groups", &models.FixtureGroup{}, []string{"id", "project_id", "ref_id"}},
		{"fixture_group_members", &models.FixtureGroupMember{}, []string{"group_id", "fixture_id"}},
		{"looks", &models.Look{}, []string{"id", "project_id", "ref_id"}},
		{"cue_lists", &models.CueList{}, []string{"id", "project_id"}},
		{"cues", &models.Cue{}, []string{"id", "look_id", "cue_list_id"}},
		{"look_boards", &models.LookBoard{}, []string{"id", "project_id", "ref_id"}},
		{"look_board_buttons", &models.LookBoardButton{}, []string{"id", "look_board_id", "look_id"}},
		{"fixture_values", &models.FixtureValue{}, []string{"id", "look_id", "fixture_id"}},
		{"effects", &models.Effect{}, []string{"id", "project_id"}},
		{"effect_fixtures", &models.EffectFixture{}, []string{"id", "effect_id", "fixture_id"}},
		{"effect_channels", &models.EffectChannel{}, []string{"id", "effect_fixture_id"}},
		{"cue_effects", &models.CueEffect{}, []string{"id", "cue_id", "effect_id"}},
		// Auth tables with FK constraints
		{"user_credentials", &models.UserCredential{}, []string{"id", "user_id"}},
		{"user_oauth", &models.UserOAuth{}, []string{"id", "user_id", "provider"}},
		{"devices", &models.Device{}, []string{"id", "fingerprint"}},
		{"sessions", &models.Session{}, []string{"id", "user_id", "token_hash"}},
		{"verification_tokens", &models.VerificationToken{}, []string{"id", "token_hash"}},
		{"user_group_members", &models.UserGroupMember{}, []string{"id", "user_id", "group_id", "role"}},
		{"device_group_members", &models.DeviceGroupMember{}, []string{"id", "device_id", "group_id"}},
		{"group_invitations", &models.GroupInvitation{}, []string{"id", "group_id", "email", "role"}},
	}

	for _, t := range tablesWithFK {
		needsMigration := false
		if !db.Migrator().HasTable(t.table) {
			needsMigration = true
		} else {
			// Check if all key columns exist
			for _, col := range t.keyColumns {
				if !db.Migrator().HasColumn(t.table, col) {
					needsMigration = true
					break
				}
			}
		}

		if needsMigration {
			if err := db.AutoMigrate(t.model); err != nil {
				return fmt.Errorf("Failed to migrate %s: %w", t.table, err) //nolint:staticcheck // ST1005: the exact text main logged with log.Fatalf
			}
		}
	}

	log.Println("Database migrations complete")

	// Migrate scene terminology to look terminology FIRST. This legacy
	// migration inserts rows into looks/look_boards without setting
	// ref_id (it relies on the column default '') — we must run it
	// before CreateRefIDIndexes so those rows exist before BackfillRefIDs
	// populates them, otherwise the unique index would reject them.
	if err := migrateSceneToLook(db); err != nil {
		log.Printf("Warning: scene to look migration failed: %v", err)
	}

	// Migrate old channelValues to sparse Channels format
	if err := migrateChannelValuesToSparse(db); err != nil {
		log.Printf("Warning: sparse channel migration failed: %v", err)
	}

	// Backfill ref_id columns then create unique indexes. Order matters:
	// backfill must populate empty ref_ids (including those just inserted
	// by migrateSceneToLook above) before the unique index goes up,
	// otherwise duplicate empty strings would violate the constraint.
	// Both functions are idempotent.
	if err := migrations.BackfillRefIDs(db); err != nil {
		return fmt.Errorf("Failed to backfill ref_ids: %w", err) //nolint:staticcheck // ST1005: the exact text main logged with log.Fatalf
	}
	if err := migrations.CreateRefIDIndexes(db); err != nil {
		return fmt.Errorf("Failed to create ref_id indexes: %w", err) //nolint:staticcheck // ST1005: the exact text main logged with log.Fatalf
	}

	// Classify fixture definitions created before the source column existed.
	if err := migrations.BackfillFixtureSources(db); err != nil {
		return fmt.Errorf("Failed to backfill fixture sources: %w", err) //nolint:staticcheck // ST1005: the exact text main logged with log.Fatalf
	}
	// Definitions from the original OFL startup loader carry no OFL hash;
	// match them against the embedded OFL bundle to restore their source.
	if _, err := ofl.ReclassifyLegacyImportsFromBundle(context.Background(), db); err != nil {
		log.Printf("Warning: legacy OFL source backfill failed: %v", err)
	}

	// Backfill default layout canvas dimensions for existing projects
	if err := backfillLayoutCanvasDimensions(db); err != nil {
		log.Printf("Warning: layout canvas backfill failed: %v", err)
	}

	// Add min_value and max_value columns to effect_channels table
	if err := migrateEffectChannelMinMax(db); err != nil {
		log.Printf("Warning: effect channel min/max migration failed: %v", err)
	}

	// With foreign keys enforced, deleting a parent row looks up its child
	// rows. Index every canonical child column that has no index, so the
	// lookup does not scan the child table (Prisma-era tables lack some).
	// Runs last, once every table and column above exists. Indexes only
	// affect speed, so a failure is logged and startup continues.
	// It goes on past a failed index, so it can create some and fail others.
	created, err := migrations.EnsureForeignKeyIndexes(db)
	if len(created) > 0 {
		log.Printf("Created %d foreign-key child index(es): %s", len(created), strings.Join(created, ", "))
	}
	if err != nil {
		log.Printf("Warning: foreign-key child index creation failed: %v", err)
	}

	return nil
}
