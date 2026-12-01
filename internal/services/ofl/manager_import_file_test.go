package ofl

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/services/testutil"
)

// importFileSlug is the bundle file slug used by the importFixtureFile tests.
// It deliberately differs from the fixture JSON name ("Test Fixture"), as
// real OFL file slugs ("test-fixture") do.
const importFileSlug = "test-fixture"

// changedOFLFixture is minimalOFLFixture with an extra channel, i.e. a
// changed library file for the same fixture.
const changedOFLFixture = replacementOFLFixture

func newImportFileManager(t *testing.T) *Manager {
	t.Helper()
	testDB, cleanup := testutil.SetupTestDB(t)
	t.Cleanup(cleanup)
	return NewManager(testDB.DB, testDB.FixtureRepo, nil, t.TempDir())
}

// importFile runs importFixtureFile with fresh hashes and instance counts,
// as runImport does at the start of a bulk import.
func importFile(t *testing.T, m *Manager, summary *ImportSummary, manufacturer, data string, opts *ImportOptions) importOutcome {
	t.Helper()
	ctx := context.Background()
	hashes, err := m.updatesService.GetCurrentFixtureHashes(ctx)
	if err != nil {
		t.Fatalf("GetCurrentFixtureHashes: %v", err)
	}
	counts, err := m.updatesService.GetFixtureInstanceCounts(ctx)
	if err != nil {
		t.Fatalf("GetFixtureInstanceCounts: %v", err)
	}
	return m.importFixtureFile(ctx, summary, manufacturer, importFileSlug, []byte(data), opts, hashes, counts)
}

func sortedChannelIDs(t *testing.T, service *Service, defID string) []string {
	t.Helper()
	ids := channelIDsOf(t, service, defID)
	sort.Strings(ids)
	return ids
}

func assertSameIDs(t *testing.T, label string, got, want []string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s changed: got %v, want %v", label, got, want)
	}
}

func outcomeName(o importOutcome) string {
	switch o {
	case importCreated:
		return "importCreated"
	case importUpdated:
		return "importUpdated"
	case importSkipped:
		return "importSkipped"
	case importFailed:
		return "importFailed"
	}
	return "unknown"
}

func assertOutcome(t *testing.T, got, want importOutcome) {
	t.Helper()
	if got != want {
		t.Fatalf("outcome = %s, want %s", outcomeName(got), outcomeName(want))
	}
}

func seedWithHash(t *testing.T, m *Manager) *models.FixtureDefinition {
	t.Helper()
	def, err := m.service.ImportFixtureWithHash(context.Background(), "Generic", minimalOFLFixture, ComputeFixtureHash(minimalOFLFixture), "v1", false)
	if err != nil {
		t.Fatalf("seed ImportFixtureWithHash: %v", err)
	}
	return def
}

func TestImportFixtureFile_KeysByFixtureNameNotSlug(t *testing.T) {
	m := newImportFileManager(t)
	first := seedWithHash(t, m)
	beforeIDs := sortedChannelIDs(t, m.service, first.ID)

	// Same file again: the hash lookup must find the definition by its JSON
	// name, so the unchanged fixture is skipped without a write.
	got := importFile(t, m, NewImportSummary(), "Generic", minimalOFLFixture, &ImportOptions{})
	assertOutcome(t, got, importSkipped)
	assertSameIDs(t, "channel IDs after unchanged import", sortedChannelIDs(t, m.service, first.ID), beforeIDs)

	// Changed file: updated in place under the same definition ID.
	got = importFile(t, m, NewImportSummary(), "Generic", changedOFLFixture, &ImportOptions{})
	assertOutcome(t, got, importUpdated)
	row := loadDefinitionRow(t, m.service, first.ID)
	if row.SourceHash == nil || *row.SourceHash != ComputeFixtureHash(changedOFLFixture) {
		t.Errorf("source_hash = %v, want %s", row.SourceHash, ComputeFixtureHash(changedOFLFixture))
	}
	if n := scalarCount(t, m.service, `SELECT COUNT(*) FROM fixture_definitions`); n != 1 {
		t.Errorf("fixture definitions = %d, want 1", n)
	}
	if n := len(channelIDsOf(t, m.service, first.ID)); n != 2 {
		t.Errorf("channels after update = %d, want 2", n)
	}
	assertNoDefinitionChildOrphans(t, m.service)
}

func TestImportFixtureFile_InUseGuardUsesName(t *testing.T) {
	m := newImportFileManager(t)
	first := seedWithHash(t, m)
	instanceID := seedInstanceOn(t, m.service, first.ID)
	beforeIDs := sortedChannelIDs(t, m.service, first.ID)

	got := importFile(t, m, NewImportSummary(), "Generic", changedOFLFixture, &ImportOptions{UpdateInUseFixtures: false})
	assertOutcome(t, got, importSkipped)
	assertSameIDs(t, "channel IDs of in-use fixture", sortedChannelIDs(t, m.service, first.ID), beforeIDs)

	got = importFile(t, m, NewImportSummary(), "Generic", changedOFLFixture, &ImportOptions{UpdateInUseFixtures: true})
	assertOutcome(t, got, importUpdated)
	if n := scalarCount(t, m.service, `SELECT COUNT(*) FROM fixture_definitions`); n != 1 {
		t.Errorf("fixture definitions = %d, want 1", n)
	}
	if n := len(channelIDsOf(t, m.service, first.ID)); n != 2 {
		t.Errorf("channels after update = %d, want 2", n)
	}
	assertInstanceLinked(t, m.service, instanceID, first.ID)
	assertNoDefinitionChildOrphans(t, m.service)
}

func seedHashless(t *testing.T, m *Manager) *models.FixtureDefinition {
	t.Helper()
	def, err := m.service.ImportFixture(context.Background(), "Generic", minimalOFLFixture, false)
	if err != nil {
		t.Fatalf("seed ImportFixture: %v", err)
	}
	if def.OFLSourceHash != nil {
		t.Fatalf("seed must be hash-less, got ofl_source_hash %q", *def.OFLSourceHash)
	}
	return def
}

func TestImportFixtureFile_HashlessExistingSkippedWithoutForce(t *testing.T) {
	m := newImportFileManager(t)
	first := seedHashless(t, m)
	beforeRow := loadDefinitionRow(t, m.service, first.ID)
	beforeIDs := sortedChannelIDs(t, m.service, first.ID)

	summary := NewImportSummary()
	got := importFile(t, m, summary, "Generic", changedOFLFixture, &ImportOptions{})
	assertOutcome(t, got, importSkipped)

	afterRow := loadDefinitionRow(t, m.service, first.ID)
	if afterRow.OFLSourceHash != nil || afterRow.SourceHash != nil || afterRow.OFLVersion != nil || afterRow.SourceVersion != nil {
		t.Errorf("hash-less definition gained hash/version columns: %+v", afterRow)
	}
	if !afterRow.UpdatedAt.Equal(beforeRow.UpdatedAt) {
		t.Errorf("updated_at changed: %v -> %v", beforeRow.UpdatedAt, afterRow.UpdatedAt)
	}
	assertSameIDs(t, "channel IDs of hash-less fixture", sortedChannelIDs(t, m.service, first.ID), beforeIDs)
	if _, skipped, _ := summary.Counts(); skipped != 1 {
		t.Errorf("summary skipped = %d, want 1", skipped)
	}
}

func TestImportFixtureFile_ForceReimportUpdatesHashlessDefinition(t *testing.T) {
	m := newImportFileManager(t)
	first := seedHashless(t, m)

	got := importFile(t, m, NewImportSummary(), "Generic", changedOFLFixture, &ImportOptions{ForceReimport: true})
	assertOutcome(t, got, importUpdated)

	row := loadDefinitionRow(t, m.service, first.ID)
	if row.OFLSourceHash == nil || *row.OFLSourceHash != ComputeFixtureHash(changedOFLFixture) {
		t.Errorf("ofl_source_hash = %v, want %s", row.OFLSourceHash, ComputeFixtureHash(changedOFLFixture))
	}
	if n := scalarCount(t, m.service, `SELECT COUNT(*) FROM fixture_definitions`); n != 1 {
		t.Errorf("fixture definitions = %d, want 1", n)
	}
}

func TestImportFixtureFile_NewFixtureCreated(t *testing.T) {
	m := newImportFileManager(t)

	summary := NewImportSummary()
	got := importFile(t, m, summary, "Generic", minimalOFLFixture, &ImportOptions{})
	assertOutcome(t, got, importCreated)
	if n := scalarCount(t, m.service, `SELECT COUNT(*) FROM fixture_definitions WHERE source = ? AND manufacturer = ? AND model = ?`,
		models.FixtureSourceOFL, "Generic", "Test Fixture"); n != 1 {
		t.Errorf("OFL Generic/Test Fixture definitions = %d, want 1", n)
	}
	if imported, _, _ := summary.Counts(); imported != 1 {
		t.Errorf("summary imported = %d, want 1", imported)
	}
}

func TestImportFixtureFile_EmptyNameFallsBackToSlug(t *testing.T) {
	m := newImportFileManager(t)
	noName := strings.Replace(minimalOFLFixture, `"name": "Test Fixture",`, "", 1)
	if strings.Contains(noName, `"name": "Test Fixture"`) {
		t.Fatal("test setup: fixture name not removed")
	}

	summary := NewImportSummary()
	got := importFile(t, m, summary, "Generic", noName, &ImportOptions{})
	assertOutcome(t, got, importFailed)
	examples := summary.Examples(CategoryValidation)
	if len(examples) != 1 || !strings.HasPrefix(examples[0], "Generic/test-fixture: ") {
		t.Errorf("validation examples = %q, want one entry starting with %q", examples, "Generic/test-fixture: ")
	}
}

func TestImportFixtureFile_InvalidJSONFallsBackToSlug(t *testing.T) {
	m := newImportFileManager(t)

	summary := NewImportSummary()
	got := importFile(t, m, summary, "Generic", "{not json", &ImportOptions{})
	assertOutcome(t, got, importFailed)
	examples := summary.Examples(CategoryInvalidJSON)
	if len(examples) != 1 || !strings.HasPrefix(examples[0], "Generic/test-fixture: ") {
		t.Errorf("invalid JSON examples = %q, want one entry starting with %q", examples, "Generic/test-fixture: ")
	}
}

func TestImportFixtureFile_LookupErrorFails(t *testing.T) {
	m := newImportFileManager(t)
	if err := m.db.Exec(`DROP TABLE fixture_definitions`).Error; err != nil {
		t.Fatalf("drop table: %v", err)
	}

	summary := NewImportSummary()
	got := m.importFixtureFile(context.Background(), summary, "Generic", importFileSlug, []byte(minimalOFLFixture), &ImportOptions{}, map[string]string{}, map[string]int{})
	assertOutcome(t, got, importFailed)
	examples := summary.Examples(CategoryDatabase)
	if len(examples) != 1 || !strings.HasPrefix(examples[0], "Generic/Test Fixture: error checking existing fixture: ") {
		t.Errorf("database examples = %q, want one lookup error for Generic/Test Fixture", examples)
	}
}
