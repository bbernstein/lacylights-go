package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/migrations"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/services/ofl"
	"gorm.io/gorm"
)

// fakeOFLLoader stands in for ofl.Loader. NeedsImport mirrors the real one
// (true when the definitions table is empty) unless needsErr is set, or
// needsErrAfterLoad is set and LoadAll has run. LoadAll creates the
// definitions in library and then returns loadErr.
type fakeOFLLoader struct {
	db                *gorm.DB
	needsErr          error
	needsErrAfterLoad error
	loadErr           error
	library           []models.FixtureDefinition
	loadAllRuns       int
}

func (f *fakeOFLLoader) NeedsImport(_ context.Context) (bool, error) {
	if f.needsErr != nil {
		return false, f.needsErr
	}
	if f.loadAllRuns > 0 && f.needsErrAfterLoad != nil {
		return false, f.needsErrAfterLoad
	}
	var n int64
	if err := f.db.Model(&models.FixtureDefinition{}).Count(&n).Error; err != nil {
		return false, err
	}
	return n == 0, nil
}

func (f *fakeOFLLoader) LoadAll(_ context.Context) (*ofl.ImportStatus, error) {
	f.loadAllRuns++
	for i := range f.library {
		if err := f.db.Create(&f.library[i]).Error; err != nil {
			return nil, err
		}
	}
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	return &ofl.ImportStatus{SuccessfulImports: len(f.library)}, nil
}

// setupStartupRepairDB returns an in-memory DB holding one project with one
// fixture instance ("fi-1", Acme / Par 7) whose definition "gone-def" does
// not exist, and no fixture definitions at all.
func setupStartupRepairDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupInMemoryDB(t)
	// One connection: each new ":memory:" connection would be a separate,
	// empty database.
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sql db: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&models.Project{}, &models.FixtureDefinition{}, &models.ChannelDefinition{},
		&models.FixtureMode{}, &models.ModeChannel{}, &models.FixtureInstance{}, &models.InstanceChannel{},
		&models.Setting{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := migrations.CreateRefIDIndexes(db); err != nil {
		t.Fatalf("ref_id indexes: %v", err)
	}
	mfr, model := "Acme", "Par 7"
	if err := db.Create(&models.Project{ID: "p1", Name: "p1"}).Error; err != nil {
		t.Fatalf("project: %v", err)
	}
	if err := db.Create(&models.FixtureInstance{
		ID: "fi-1", RefID: "fi-1", Name: "fi-1", DefinitionID: "gone-def", ProjectID: "p1",
		Manufacturer: &mfr, Model: &model, Universe: 1, StartChannel: 1,
	}).Error; err != nil {
		t.Fatalf("instance: %v", err)
	}
	return db
}

func acmeOFLDefinition() models.FixtureDefinition {
	return models.FixtureDefinition{
		ID: "ofl-acme-par7", RefID: "ofl-acme-par7", Manufacturer: "Acme", Model: "Par 7",
		Type: "LED_PAR", Source: models.FixtureSourceOFL,
	}
}

func instanceDefinitionID(t *testing.T, db *gorm.DB) string {
	t.Helper()
	var fi models.FixtureInstance
	if err := db.First(&fi, "id = ?", "fi-1").Error; err != nil {
		t.Fatalf("load instance: %v", err)
	}
	return fi.DefinitionID
}

func countDefinitions(t *testing.T, db *gorm.DB, where string, args ...any) int64 {
	t.Helper()
	var n int64
	q := db.Model(&models.FixtureDefinition{})
	if where != "" {
		q = q.Where(where, args...)
	}
	if err := q.Count(&n).Error; err != nil {
		t.Fatalf("count definitions: %v", err)
	}
	return n
}

// An empty library with orphaned instances is imported first, and the
// orphan is then relinked to the imported OFL row instead of becoming a stub.
func TestLoadOFLThenRepairOrphans_ImportsLibraryBeforeRepair(t *testing.T) {
	db := setupStartupRepairDB(t)
	loader := &fakeOFLLoader{db: db, library: []models.FixtureDefinition{acmeOFLDefinition()}}

	loadOFLThenRepairOrphans(context.Background(), db, loader)

	if loader.loadAllRuns != 1 {
		t.Fatalf("LoadAll runs = %d, want 1 (the first-run import must run before the repair)", loader.loadAllRuns)
	}
	if got := instanceDefinitionID(t, db); got != "ofl-acme-par7" {
		t.Errorf("instance definition_id = %q, want the imported OFL row ofl-acme-par7", got)
	}
	if n := countDefinitions(t, db, "source = ?", models.FixtureSourceSynthesized); n != 0 {
		t.Errorf("SYNTHESIZED stubs = %d, want 0", n)
	}
}

// When the first-run import fails, the repair waits so a later start can
// retry the import while the table is still empty.
func TestLoadOFLThenRepairOrphans_DefersRepairWhenImportFails(t *testing.T) {
	db := setupStartupRepairDB(t)
	loader := &fakeOFLLoader{db: db, loadErr: errors.New("network down")}

	loadOFLThenRepairOrphans(context.Background(), db, loader)

	if got := instanceDefinitionID(t, db); got != "gone-def" {
		t.Errorf("instance definition_id = %q, want gone-def (repair deferred)", got)
	}
	if n := countDefinitions(t, db, ""); n != 0 {
		t.Errorf("definitions = %d, want 0 so the next start retries the import", n)
	}
}

// When the first-run import succeeds but adds no definitions (no fixture
// files it recognises, or every per-fixture import failed), the repair waits
// too: stubs would make the table non-empty and stop the import from ever
// being retried.
func TestLoadOFLThenRepairOrphans_DefersRepairWhenImportAddsNothing(t *testing.T) {
	db := setupStartupRepairDB(t)
	loader := &fakeOFLLoader{db: db}

	loadOFLThenRepairOrphans(context.Background(), db, loader)

	if loader.loadAllRuns != 1 {
		t.Fatalf("LoadAll runs = %d, want 1", loader.loadAllRuns)
	}
	if got := instanceDefinitionID(t, db); got != "gone-def" {
		t.Errorf("instance definition_id = %q, want gone-def (repair deferred)", got)
	}
	if n := countDefinitions(t, db, ""); n != 0 {
		t.Errorf("definitions = %d, want 0 so the next start retries the import", n)
	}
}

// When the table cannot be re-checked after a first-run import, the repair
// waits for a later start.
func TestLoadOFLThenRepairOrphans_DefersRepairWhenRecheckFails(t *testing.T) {
	db := setupStartupRepairDB(t)
	loader := &fakeOFLLoader{db: db, needsErrAfterLoad: errors.New("db locked")}

	loadOFLThenRepairOrphans(context.Background(), db, loader)

	if got := instanceDefinitionID(t, db); got != "gone-def" {
		t.Errorf("instance definition_id = %q, want gone-def (repair deferred)", got)
	}
	if n := countDefinitions(t, db, ""); n != 0 {
		t.Errorf("definitions = %d, want 0 (repair deferred)", n)
	}
}

// When it cannot be checked whether the first-run import is needed, the
// repair waits for a later start too.
func TestLoadOFLThenRepairOrphans_DefersRepairWhenCheckFails(t *testing.T) {
	db := setupStartupRepairDB(t)
	loader := &fakeOFLLoader{db: db, needsErr: errors.New("db locked")}

	loadOFLThenRepairOrphans(context.Background(), db, loader)

	if loader.loadAllRuns != 0 {
		t.Errorf("LoadAll runs = %d, want 0", loader.loadAllRuns)
	}
	if n := countDefinitions(t, db, ""); n != 0 {
		t.Errorf("definitions = %d, want 0 (repair deferred)", n)
	}
}

// A non-empty library skips the import and still runs the repair.
func TestLoadOFLThenRepairOrphans_ExistingLibraryRepairs(t *testing.T) {
	db := setupStartupRepairDB(t)
	def := acmeOFLDefinition()
	if err := db.Create(&def).Error; err != nil {
		t.Fatalf("seed definition: %v", err)
	}
	loader := &fakeOFLLoader{db: db}

	loadOFLThenRepairOrphans(context.Background(), db, loader)

	if loader.loadAllRuns != 0 {
		t.Errorf("LoadAll runs = %d, want 0", loader.loadAllRuns)
	}
	if got := instanceDefinitionID(t, db); got != "ofl-acme-par7" {
		t.Errorf("instance definition_id = %q, want ofl-acme-par7", got)
	}
}

// With OFL import disabled (nil loader) the repair still runs; with no
// candidate it rehydrates a stub under the orphan ID.
func TestLoadOFLThenRepairOrphans_NoLoaderRepairs(t *testing.T) {
	db := setupStartupRepairDB(t)

	loadOFLThenRepairOrphans(context.Background(), db, nil)

	if got := instanceDefinitionID(t, db); got != "gone-def" {
		t.Errorf("instance definition_id = %q, want gone-def", got)
	}
	if n := countDefinitions(t, db, "id = ? AND source = ?", "gone-def", models.FixtureSourceSynthesized); n != 1 {
		t.Errorf("SYNTHESIZED stub gone-def count = %d, want 1", n)
	}
}

// A repair error is logged and does not stop startup.
func TestLoadOFLThenRepairOrphans_RepairErrorIsLogged(t *testing.T) {
	db := setupStartupRepairDB(t)
	// Breaking the precedence setting's table makes the repair's settings
	// read fail inside its transaction.
	if err := db.Exec(`DROP TABLE settings`).Error; err != nil {
		t.Fatalf("drop settings: %v", err)
	}
	if err := db.Exec(`CREATE TABLE settings (id TEXT PRIMARY KEY)`).Error; err != nil {
		t.Fatalf("recreate settings: %v", err)
	}

	loadOFLThenRepairOrphans(context.Background(), db, nil)

	if got := instanceDefinitionID(t, db); got != "gone-def" {
		t.Errorf("instance definition_id = %q, want gone-def (repair rolled back)", got)
	}
	if n := countDefinitions(t, db, ""); n != 0 {
		t.Errorf("definitions = %d, want 0 (repair rolled back)", n)
	}
}

// A repair error is written to the log as a warning.
func TestLoadOFLThenRepairOrphans_RepairErrorLogsWarning(t *testing.T) {
	db := setupStartupRepairDB(t)
	if err := db.Exec(`DROP TABLE settings`).Error; err != nil {
		t.Fatalf("drop settings: %v", err)
	}
	if err := db.Exec(`CREATE TABLE settings (id TEXT PRIMARY KEY)`).Error; err != nil {
		t.Fatalf("recreate settings: %v", err)
	}
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })

	loadOFLThenRepairOrphans(context.Background(), db, nil)

	if !strings.Contains(buf.String(), "Warning: orphan fixture definition repair failed") {
		t.Errorf("log = %q, want the repair-failed warning", buf.String())
	}
}
