// Package testsupport holds helpers shared by tests across the module.
package testsupport

import (
	"fmt"
	"testing"

	"gorm.io/gorm"
)

// OpenMemoryDB opens an in-memory SQLite database restricted to a single
// pooled connection and closes it when the test finishes.
//
// Every connection to ":memory:" gets its own private, empty database, so a
// second pooled connection (for example one taken by a background goroutine)
// would see no tables. Limiting the pool to one connection makes all users
// share the same database. The dialector is supplied by the caller because
// tests use both the glebarez and gorm.io SQLite drivers.
func OpenMemoryDB(t testing.TB, dialector gorm.Dialector, cfg *gorm.Config) *gorm.DB {
	t.Helper()
	if cfg == nil {
		cfg = &gorm.Config{}
	}
	db, err := gorm.Open(dialector, cfg)
	if err != nil {
		t.Fatalf("failed to open in-memory database: %v", err)
		return nil
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("failed to get sql.DB: %v", err)
		return nil
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// OpenMemoryDBWithFK is OpenMemoryDB with SQLite foreign key enforcement
// turned on. The schema is whatever the test creates, normally plain GORM
// AutoMigrate. That enforces only the foreign keys GORM derives from model
// associations, with the ON DELETE action their tags set (none for most;
// CASCADE on Effect.Fixtures, EffectFixture.Channels and
// FixtureGroup.Members, where the database deletes the children itself).
// So a missing application-level child delete on the other relations still
// fails the test.
// The canonical FKs that have no association (for example
// fixture_values.fixture_id) are not created, so tests do not check them;
// see lacylights-go#139.
func OpenMemoryDBWithFK(t testing.TB, dialector gorm.Dialector, cfg *gorm.Config) *gorm.DB {
	t.Helper()
	db := OpenMemoryDB(t, dialector, cfg)
	if err := enableForeignKeys(db); err != nil {
		t.Fatalf("failed to enable foreign keys: %v", err)
		return nil
	}
	return db
}

// enableForeignKeys turns on foreign key enforcement and reads it back. The
// pragma is silently a no-op inside a transaction, so the read-back is what
// proves it took effect.
func enableForeignKeys(db *gorm.DB) error {
	if err := db.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
		return fmt.Errorf("PRAGMA foreign_keys = ON: %w", err)
	}
	var v int
	if err := db.Raw("PRAGMA foreign_keys").Scan(&v).Error; err != nil || v != 1 {
		return fmt.Errorf("PRAGMA foreign_keys = %d after enabling (read error: %v)", v, err)
	}
	return nil
}
