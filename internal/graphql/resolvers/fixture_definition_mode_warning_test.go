package resolvers

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"

	"github.com/lucsky/cuid"

	"github.com/bbernstein/lacylights-go/internal/database/models"
)

// captureResolverLog redirects the standard logger for the rest of the test.
func captureResolverLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })
	return &buf
}

// seedInstanceInMode creates a fixture instance of definitionID that names
// modeName.
func seedInstanceInMode(t *testing.T, resolver *Resolver, definitionID, modeName string) {
	t.Helper()
	createParentProject(t, resolver.db, "p1") // parent row (foreign keys are enforced)
	id := cuid.New()
	if err := resolver.db.Create(&models.FixtureInstance{
		ID: id, RefID: id, Name: "F-" + id, DefinitionID: definitionID, ModeName: &modeName,
		ProjectID: "p1", Universe: 1, StartChannel: 1,
	}).Error; err != nil {
		t.Fatalf("create instance: %v", err)
	}
}

func TestUpdateFixtureDefinition_ReplacingUsedModeLogsWarning(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	def, _ := seedDefinitionWithMode(t, resolver) // mode "M"
	seedInstanceInMode(t, resolver, def.ID, "M")
	seedInstanceInMode(t, resolver, def.ID, "M") // same mode: still one warning

	buf := captureResolverLog(t)
	if _, err := (&mutationResolver{resolver}).UpdateFixtureDefinition(context.Background(), def.ID,
		defInput("Acme", "Par", []string{"Dimmer", "Red"}, modeInputs(modeInput("N", "Dimmer")))); err != nil {
		t.Fatalf("UpdateFixtureDefinition: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"Warning: update of fixture definition " + def.ID, `removed mode "M"`} {
		if !strings.Contains(out, want) {
			t.Errorf("log output missing %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "removed mode"); n != 1 {
		t.Errorf("logged %d removed-mode warnings, want 1 (one per distinct mode name):\n%s", n, out)
	}
}

func TestUpdateFixtureDefinition_KeepingUsedModeLogsNoWarning(t *testing.T) {
	_, resolver, cleanup := testSetup(t)
	defer cleanup()
	def, _ := seedDefinitionWithMode(t, resolver) // mode "M"
	seedInstanceInMode(t, resolver, def.ID, "M")

	buf := captureResolverLog(t)
	if _, err := (&mutationResolver{resolver}).UpdateFixtureDefinition(context.Background(), def.ID,
		defInput("Acme", "Par", []string{"Dimmer", "Red"}, modeInputs(modeInput("M", "Dimmer"), modeInput("N", "Red")))); err != nil {
		t.Fatalf("UpdateFixtureDefinition: %v", err)
	}
	if out := buf.String(); strings.Contains(out, "removed mode") {
		t.Errorf("unexpected removed-mode warning when the mode survives:\n%s", out)
	}
}
