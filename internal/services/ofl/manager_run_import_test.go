package ofl

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

// zipRoundTripper serves a fixed OFL zipball for every request, so runImport
// takes its download path without touching the network.
type zipRoundTripper struct{ body []byte }

func (z zipRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader(z.body)),
		Header:     make(http.Header),
		Request:    req,
	}, nil
}

func buildOFLZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

// TestRunImport_OutcomeCounters checks that each importFixtureFile outcome
// feeds the matching ImportStats counter and status tracker counter.
func TestRunImport_OutcomeCounters(t *testing.T) {
	m := newImportFileManager(t)
	ctx := context.Background()

	unchanged := strings.Replace(minimalOFLFixture, `"Test Fixture"`, `"Unchanged Fixture"`, 1)
	created := strings.Replace(minimalOFLFixture, `"Test Fixture"`, `"New Fixture"`, 1)

	// "Test Fixture" is seeded with the old hash, so the changed file updates it.
	seedWithHash(t, m)
	// "Unchanged Fixture" is seeded with the file's own hash, so it is skipped.
	if _, err := m.service.ImportFixtureWithHash(ctx, "Generic", unchanged, ComputeFixtureHash(unchanged), "v1", false); err != nil {
		t.Fatalf("seed unchanged fixture: %v", err)
	}

	m.httpClient = &http.Client{Transport: zipRoundTripper{body: buildOFLZip(t, map[string]string{
		"ofl-master/fixtures/manufacturers.json":          `{"$schema": "x", "generic": {"name": "Generic"}}`,
		"ofl-master/fixtures/generic/test-fixture.json":   changedOFLFixture,
		"ofl-master/fixtures/generic/unchanged.json":      unchanged,
		"ofl-master/fixtures/generic/new-fixture.json":    created,
		"ofl-master/fixtures/generic/broken-fixture.json": "{not json",
	})}}

	res, err := m.runImport(ctx, &ImportOptions{})
	if err != nil {
		t.Fatalf("runImport: %v", err)
	}
	got := res.Stats
	if got.TotalProcessed != 4 || got.SuccessfulImports != 2 || got.UpdatedFixtures != 1 ||
		got.SkippedDuplicates != 1 || got.FailedImports != 1 {
		t.Errorf("stats = %+v, want TotalProcessed=4 SuccessfulImports=2 UpdatedFixtures=1 SkippedDuplicates=1 FailedImports=1", got)
	}
	status := m.statusTracker.GetStatus()
	if status.ImportedCount != 2 || status.SkippedCount != 1 || status.FailedCount != 1 {
		t.Errorf("status counts imported/skipped/failed = %d/%d/%d, want 2/1/1",
			status.ImportedCount, status.SkippedCount, status.FailedCount)
	}
}
