package main

import (
	"context"
	"strings"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/bbernstein/lacylights-go/internal/services/modulator"
)

// These tests cover how start-up picks the fade engine's update rate and when
// it saves a default fade_update_rate_hz setting on first boot.

// savedFadeRate returns the stored fade_update_rate_hz row, or nil if there is
// none.
func savedFadeRate(t *testing.T, repo *repositories.SettingRepository) *models.Setting {
	t.Helper()
	setting, err := repo.FindByKey(context.Background(), modulator.FadeUpdateRateSettingKey)
	if err != nil {
		t.Fatalf("read %s: %v", modulator.FadeUpdateRateSettingKey, err)
	}
	return setting
}

// assertSavedFadeRate fails the test unless the stored row exists and holds want.
func assertSavedFadeRate(t *testing.T, repo *repositories.SettingRepository, want string) {
	t.Helper()
	setting := savedFadeRate(t, repo)
	if setting == nil {
		t.Fatalf("%s row missing, want %q", modulator.FadeUpdateRateSettingKey, want)
	}
	if setting.Value != want {
		t.Errorf("%s = %q, want %q", modulator.FadeUpdateRateSettingKey, setting.Value, want)
	}
}

// assertLogContains fails the test unless the captured log contains want.
func assertLogContains(t *testing.T, logs *lockedBuffer, want string) {
	t.Helper()
	if !strings.Contains(logs.String(), want) {
		t.Errorf("log does not contain %q; got:\n%s", want, logs.String())
	}
}

func TestLoadFadeUpdateRate_FirstBootSeedsDefault(t *testing.T) {
	logs := captureArtNetLog(t)
	repo := newSettingRepo(t, nil)

	got := loadFadeUpdateRate(context.Background(), 60, repo)

	if got != 60 {
		t.Errorf("rate = %d, want 60", got)
	}
	assertSavedFadeRate(t, repo, "60")
	assertLogContains(t, logs, "Saved default fade update rate: 60 Hz")
}

func TestLoadFadeUpdateRate_FirstBootSeedsConfiguredRate(t *testing.T) {
	captureArtNetLog(t)
	repo := newSettingRepo(t, nil)

	got := loadFadeUpdateRate(context.Background(), 90, repo)

	if got != 90 {
		t.Errorf("rate = %d, want 90", got)
	}
	assertSavedFadeRate(t, repo, "90")
}

func TestLoadFadeUpdateRate_ZeroConfiguredSeedsEngineDefault(t *testing.T) {
	captureArtNetLog(t)
	repo := newSettingRepo(t, nil)

	got := loadFadeUpdateRate(context.Background(), 0, repo)

	if got != 60 {
		t.Errorf("rate = %d, want 60", got)
	}
	assertSavedFadeRate(t, repo, "60")

	// The seeded number must equal the rate the engine really runs at when
	// it is given the configured value of 0.
	engineRate := modulator.NewEngine(nil, 0).GetUpdateRateHz()
	if engineRate != got {
		t.Errorf("engine runs at %d Hz but seeded %d Hz", engineRate, got)
	}
}

func TestLoadFadeUpdateRate_EmptySavedValueIsSeeded(t *testing.T) {
	captureArtNetLog(t)
	repo := newSettingRepo(t, map[string]string{modulator.FadeUpdateRateSettingKey: ""})

	got := loadFadeUpdateRate(context.Background(), 60, repo)

	if got != 60 {
		t.Errorf("rate = %d, want 60", got)
	}
	assertSavedFadeRate(t, repo, "60")
}

func TestLoadFadeUpdateRate_SavedValueWinsAndIsKept(t *testing.T) {
	captureArtNetLog(t)
	repo := newSettingRepo(t, map[string]string{modulator.FadeUpdateRateSettingKey: "45"})

	got := loadFadeUpdateRate(context.Background(), 60, repo)

	if got != 45 {
		t.Errorf("rate = %d, want 45", got)
	}
	assertSavedFadeRate(t, repo, "45")
}

func TestLoadFadeUpdateRate_InvalidSavedValueIgnoredAndKept(t *testing.T) {
	logs := captureArtNetLog(t)
	repo := newSettingRepo(t, map[string]string{modulator.FadeUpdateRateSettingKey: "abc"})

	got := loadFadeUpdateRate(context.Background(), 60, repo)

	if got != 60 {
		t.Errorf("rate = %d, want 60", got)
	}
	assertSavedFadeRate(t, repo, "abc")
	assertLogContains(t, logs, "invalid saved fade update rate: abc")
}

func TestLoadFadeUpdateRate_LargeSavedValueStillUsed(t *testing.T) {
	captureArtNetLog(t)
	repo := newSettingRepo(t, map[string]string{modulator.FadeUpdateRateSettingKey: "500"})

	got := loadFadeUpdateRate(context.Background(), 60, repo)

	if got != 500 {
		t.Errorf("rate = %d, want 500", got)
	}
	assertSavedFadeRate(t, repo, "500")
}

func TestLoadFadeUpdateRate_OutOfRangeConfiguredNotSeeded(t *testing.T) {
	logs := captureArtNetLog(t)
	repo := newSettingRepo(t, nil)

	got := loadFadeUpdateRate(context.Background(), 500, repo)

	if got != 500 {
		t.Errorf("rate = %d, want 500", got)
	}
	if setting := savedFadeRate(t, repo); setting != nil {
		t.Errorf("%s saved as %q, want no row", modulator.FadeUpdateRateSettingKey, setting.Value)
	}
	assertLogContains(t, logs, "outside 1-240 Hz")
}

func TestLoadFadeUpdateRate_ReadErrorNoSeed(t *testing.T) {
	logs := captureArtNetLog(t)
	// No settings table, so reading the setting fails with a database error.
	repo := repositories.NewSettingRepository(setupInMemoryDB(t))

	got := loadFadeUpdateRate(context.Background(), 60, repo)

	if got != 60 {
		t.Errorf("rate = %d, want 60", got)
	}
	assertLogContains(t, logs, "could not read saved fade update rate")
	// After a read error start-up must not try to save a default at all.
	for _, unwanted := range []string{"could not save default fade update rate", "Saved default fade update rate"} {
		if strings.Contains(logs.String(), unwanted) {
			t.Errorf("log contains %q after a read error; want no save attempt; got:\n%s", unwanted, logs.String())
		}
	}
}

func TestLoadFadeUpdateRate_SaveErrorStillReturnsRate(t *testing.T) {
	logs := captureArtNetLog(t)
	db := setupInMemoryDB(t)
	// Pin the pool to one connection so the table and trigger live on the one
	// :memory: database that every query uses.
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&models.Setting{}); err != nil {
		t.Fatalf("migrate settings: %v", err)
	}
	if err := db.Exec(`CREATE TRIGGER block_settings_insert BEFORE INSERT ON settings BEGIN SELECT RAISE(ABORT, 'blocked'); END;`).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	repo := repositories.NewSettingRepository(db)

	got := loadFadeUpdateRate(context.Background(), 60, repo)

	if got != 60 {
		t.Errorf("rate = %d, want 60", got)
	}
	assertLogContains(t, logs, "could not save default fade update rate")
}

func TestLoadFadeUpdateRate_InvalidSavedValueNotSeededOver(t *testing.T) {
	captureArtNetLog(t)
	repo := newSettingRepo(t, map[string]string{modulator.FadeUpdateRateSettingKey: "0"})

	got := loadFadeUpdateRate(context.Background(), 60, repo)

	if got != 60 {
		t.Errorf("rate = %d, want 60", got)
	}
	assertSavedFadeRate(t, repo, "0")
}

func TestLoadFadeUpdateRate_SavedValueBeatsDifferentEnvWithWarning(t *testing.T) {
	logs := captureArtNetLog(t)
	t.Setenv("FADE_UPDATE_RATE", "120")
	repo := newSettingRepo(t, map[string]string{modulator.FadeUpdateRateSettingKey: "60"})

	got := loadFadeUpdateRate(context.Background(), 120, repo)

	if got != 60 {
		t.Errorf("rate = %d, want 60", got)
	}
	assertLogContains(t, logs, "FADE_UPDATE_RATE=120 is ignored")
	assertSavedFadeRate(t, repo, "60")
}

func TestLoadFadeUpdateRate_NoIgnoredWarningWhenEnvUnsetOrSame(t *testing.T) {
	logs := captureArtNetLog(t)
	repo := newSettingRepo(t, map[string]string{modulator.FadeUpdateRateSettingKey: "45"})

	// Env var not set: the configured 60 is just the default.
	t.Setenv("FADE_UPDATE_RATE", "")
	loadFadeUpdateRate(context.Background(), 60, repo)
	// Env var set to the same value as the saved row.
	t.Setenv("FADE_UPDATE_RATE", "45")
	loadFadeUpdateRate(context.Background(), 45, repo)

	if strings.Contains(logs.String(), "is ignored") {
		t.Errorf("unexpected ignored-env warning; got:\n%s", logs.String())
	}
}
