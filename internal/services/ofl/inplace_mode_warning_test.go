package ofl

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
)

// captureLog redirects the standard logger for the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })
	return &buf
}

func TestImportFixture_ReplaceDroppingUsedModeLogsWarning(t *testing.T) {
	service := setupRefIDTestService(t)
	ctx := context.Background()

	first, err := service.ImportFixture(ctx, "Generic", minimalOFLFixture, false)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	seedInstanceOn(t, service, first.ID) // mode "1 Channel"
	seedInstanceOn(t, service, first.ID) // same mode: still one warning

	buf := captureLog(t)
	if _, err := service.ImportFixture(ctx, "Generic", otherModeOFLFixture, true); err != nil {
		t.Fatalf("replace: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"Warning: OFL update of fixture definition " + first.ID, `removed mode "1 Channel"`} {
		if !strings.Contains(out, want) {
			t.Errorf("log output missing %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "removed mode"); n != 1 {
		t.Errorf("logged %d removed-mode warnings, want 1 (one per distinct mode name):\n%s", n, out)
	}
}

func TestImportFixture_ReplaceKeepingUsedModeLogsNoWarning(t *testing.T) {
	service := setupRefIDTestService(t)
	ctx := context.Background()

	first, err := service.ImportFixture(ctx, "Generic", minimalOFLFixture, false)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	seedInstanceOn(t, service, first.ID) // mode "1 Channel"
	seedInstanceOn(t, service, first.ID)

	buf := captureLog(t)
	if _, err := service.ImportFixture(ctx, "Generic", replacementOFLFixture, true); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if out := buf.String(); strings.Contains(out, "removed mode") {
		t.Errorf("unexpected removed-mode warning when the mode survives:\n%s", out)
	}
}
