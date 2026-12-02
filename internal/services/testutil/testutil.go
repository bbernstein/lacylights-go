// Package testutil provides shared test utilities for integration tests.
package testutil

import (
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/bbernstein/lacylights-go/internal/database/migrations"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/bbernstein/lacylights-go/internal/testsupport"
)

// TestDB holds the test database and repositories.
type TestDB struct {
	DB          *gorm.DB
	ProjectRepo *repositories.ProjectRepository
	FixtureRepo *repositories.FixtureRepository
	LookRepo    *repositories.LookRepository
	CueListRepo *repositories.CueListRepository
	CueRepo     *repositories.CueRepository
}

// SetupTestDB creates an in-memory SQLite database for testing, with foreign
// keys enforced.
// It returns a TestDB with all repositories initialized and a cleanup function.
func SetupTestDB(t *testing.T) (*TestDB, func()) {
	t.Helper()
	return setupTestDB(t, testsupport.OpenMemoryDBWithFK)
}

// SetupTestDBNoFK is SetupTestDB without foreign-key enforcement, for tests
// that deliberately model legacy orphans (rows whose parent is gone).
func SetupTestDBNoFK(t *testing.T) (*TestDB, func()) {
	t.Helper()
	return setupTestDB(t, testsupport.OpenMemoryDB)
}

func setupTestDB(t *testing.T, open func(testing.TB, gorm.Dialector, *gorm.Config) *gorm.DB) (*TestDB, func()) {
	t.Helper()

	// Create in-memory SQLite database
	db := open(t, sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})

	// Auto-migrate all models
	err := db.AutoMigrate(
		&models.Project{},
		&models.FixtureDefinition{},
		&models.ChannelDefinition{},
		&models.FixtureMode{},
		&models.ModeChannel{},
		&models.FixtureInstance{},
		&models.InstanceChannel{},
		&models.Look{},
		&models.FixtureValue{},
		&models.CueList{},
		&models.Cue{},
		&models.LookBoard{},
		&models.LookBoardButton{},
		&models.Setting{},
		&models.Effect{},
		&models.EffectFixture{},
		&models.EffectChannel{},
		&models.CueEffect{},
	)
	if err != nil {
		t.Fatalf("Failed to migrate database: %v", err)
	}

	// Create the production ref_id unique indexes so tests catch create
	// paths that skip RefID (see migrations.CreateRefIDIndexes).
	if err := migrations.CreateRefIDIndexes(db); err != nil {
		t.Fatalf("Failed to create ref_id indexes: %v", err)
	}

	// Create repositories
	testDB := &TestDB{
		DB:          db,
		ProjectRepo: repositories.NewProjectRepository(db),
		FixtureRepo: repositories.NewFixtureRepository(db),
		LookRepo:    repositories.NewLookRepository(db),
		CueListRepo: repositories.NewCueListRepository(db),
		CueRepo:     repositories.NewCueRepository(db),
	}

	// Cleanup function - close the database connection
	cleanup := func() {
		sqlDB, err := db.DB()
		if err == nil {
			_ = sqlDB.Close()
		}
	}

	return testDB, cleanup
}

// UniqueProjectName generates a unique project name for testing.
// This ensures tests don't conflict with each other.
func UniqueProjectName(prefix string) string {
	return prefix + "-" + cuid.New()[:8]
}

// UniqueFixtureName generates a unique fixture name for testing.
func UniqueFixtureName(prefix string) string {
	return prefix + "-" + cuid.New()[:8]
}
