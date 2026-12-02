package repositories

import (
	"context"
	"testing"
	"time"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/testsupport"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// These tests pin the undo restore helpers for the child rows that FK1's
// delete cascades remove: effect memberships of a fixture and cue_effects of
// a cue. A child row is restored with its original ID only when its parents
// exist, its ID is absent and its parent pair is not already linked.

func restoreFloat(f float64) *float64 { return &f }

// seedRestoreGraph creates fixtures fa and fb, effects e and e2, cue list L1
// with cues c1 and c2 (look lk). No effect memberships or cue_effects.
func seedRestoreGraph(t *testing.T, db *gorm.DB) {
	t.Helper()
	seedCascadeProject(t, db)
	mustCreate(t, db,
		&models.FixtureInstance{ID: "fa", Name: "A", DefinitionID: "d1", ProjectID: "p1", RefID: "fa"},
		&models.FixtureInstance{ID: "fb", Name: "B", DefinitionID: "d1", ProjectID: "p1", RefID: "fb"},
		&models.Effect{ID: "e", Name: "E", ProjectID: "p1"},
		&models.Effect{ID: "e2", Name: "E2", ProjectID: "p1"},
		&models.Look{ID: "lk", Name: "Look", ProjectID: "p1", RefID: "lk"},
		&models.CueList{ID: "L1", Name: "L1", ProjectID: "p1"},
		&models.Cue{ID: "c1", Name: "1", CueNumber: 1, CueListID: "L1", LookID: "lk"},
		&models.Cue{ID: "c2", Name: "2", CueNumber: 2, CueListID: "L1", LookID: "lk"},
	)
}

func TestEffectRepository_RestoreEffectMemberships_SkipsMissingParentsAndExistingIDs(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedRestoreGraph(t, db)
	// ef3 already exists (links e2 to fb) and must stay untouched.
	mustCreate(t, db, &models.EffectFixture{ID: "ef3", EffectID: "e2", FixtureID: "fb", PhaseOffset: restoreFloat(10)})

	fixtures := []models.EffectFixture{
		{ID: "ef1", EffectID: "e", FixtureID: "fa", PhaseOffset: restoreFloat(45)},
		{ID: "ef2", EffectID: "missing-effect", FixtureID: "fa"},
		{ID: "ef3", EffectID: "e", FixtureID: "fb", PhaseOffset: restoreFloat(99)},
	}
	channels := []models.EffectChannel{
		{ID: "ec1", EffectFixtureID: "ef1", AmplitudeScale: restoreFloat(0.5)},
		{ID: "ec2", EffectFixtureID: "ef1"},
		{ID: "ec3", EffectFixtureID: "ef2"},
	}

	if err := NewEffectRepository(db).RestoreEffectMemberships(ctx, fixtures, channels); err != nil {
		t.Fatalf("RestoreEffectMemberships: %v", err)
	}

	var ef1 models.EffectFixture
	if err := db.First(&ef1, "id = ?", "ef1").Error; err != nil {
		t.Fatalf("ef1 not restored: %v", err)
	}
	if ef1.EffectID != "e" || ef1.FixtureID != "fa" || ef1.PhaseOffset == nil || *ef1.PhaseOffset != 45 {
		t.Errorf("ef1 = %+v, want effect e, fixture fa, PhaseOffset 45", ef1)
	}
	if n := countWhere(t, db, "effect_channels", "id IN ? AND effect_fixture_id = ?", []string{"ec1", "ec2"}, "ef1"); n != 2 {
		t.Errorf("ef1 channels: got %d, want 2", n)
	}
	var ec1 models.EffectChannel
	if err := db.First(&ec1, "id = ?", "ec1").Error; err != nil {
		t.Fatalf("ec1 not restored: %v", err)
	}
	if ec1.AmplitudeScale == nil || *ec1.AmplitudeScale != 0.5 {
		t.Errorf("ec1.AmplitudeScale = %v, want 0.5", ec1.AmplitudeScale)
	}
	if n := countWhere(t, db, "effect_fixtures", "id = ?", "ef2"); n != 0 {
		t.Errorf("ef2 (effect missing) restored: got %d rows, want 0", n)
	}
	if n := countWhere(t, db, "effect_channels", "id = ?", "ec3"); n != 0 {
		t.Errorf("ec3 (parent ef2 skipped) restored: got %d rows, want 0", n)
	}
	var ef3 []models.EffectFixture
	if err := db.Find(&ef3, "id = ?", "ef3").Error; err != nil {
		t.Fatalf("find ef3: %v", err)
	}
	if len(ef3) != 1 || ef3[0].EffectID != "e2" || ef3[0].PhaseOffset == nil || *ef3[0].PhaseOffset != 10 {
		t.Errorf("ef3 = %+v, want the one original row (effect e2, PhaseOffset 10)", ef3)
	}
	assertNoOrphans(t, db)
}

func TestEffectRepository_RestoreEffectMemberships_SkipsMissingFixtureAndExistingChannelID(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedRestoreGraph(t, db)
	mustCreate(t, db,
		&models.EffectFixture{ID: "efx", EffectID: "e2", FixtureID: "fa"},
		&models.EffectChannel{ID: "ec-taken", EffectFixtureID: "efx", AmplitudeScale: restoreFloat(7)},
	)

	fixtures := []models.EffectFixture{
		{ID: "ef1", EffectID: "e", FixtureID: "fa"},
		{ID: "ef2", EffectID: "e", FixtureID: "missing-fixture"},
	}
	channels := []models.EffectChannel{
		{ID: "ec-taken", EffectFixtureID: "ef1", AmplitudeScale: restoreFloat(1)},
		{ID: "ec-new", EffectFixtureID: "ef1"},
	}

	if err := NewEffectRepository(db).RestoreEffectMemberships(ctx, fixtures, channels); err != nil {
		t.Fatalf("RestoreEffectMemberships: %v", err)
	}

	if n := countWhere(t, db, "effect_fixtures", "id = ?", "ef1"); n != 1 {
		t.Errorf("ef1: got %d rows, want 1", n)
	}
	if n := countWhere(t, db, "effect_fixtures", "id = ?", "ef2"); n != 0 {
		t.Errorf("ef2 (fixture missing) restored: got %d rows, want 0", n)
	}
	if n := countWhere(t, db, "effect_channels", "id = ? AND effect_fixture_id = ?", "ec-new", "ef1"); n != 1 {
		t.Errorf("ec-new: got %d rows, want 1", n)
	}
	var taken models.EffectChannel
	if err := db.First(&taken, "id = ?", "ec-taken").Error; err != nil {
		t.Fatalf("ec-taken: %v", err)
	}
	if taken.EffectFixtureID != "efx" || taken.AmplitudeScale == nil || *taken.AmplitudeScale != 7 {
		t.Errorf("ec-taken = %+v, want the original row (efx, AmplitudeScale 7)", taken)
	}
	assertNoOrphans(t, db)
}

func TestEffectRepository_RestoreCueEffects_SkipsMissingParents(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedRestoreGraph(t, db)

	onChange := "restart"
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cueEffects := []models.CueEffect{
		{ID: "ce1", CueID: "c1", EffectID: "e", Intensity: 55, Speed: 2, OnCueChange: &onChange, CreatedAt: created},
		{ID: "ce2", CueID: "missing-cue", EffectID: "e", Intensity: 10, Speed: 1},
		{ID: "ce3", CueID: "c2", EffectID: "missing-effect", Intensity: 10, Speed: 1},
	}

	if err := NewEffectRepository(db).RestoreCueEffects(ctx, cueEffects); err != nil {
		t.Fatalf("RestoreCueEffects: %v", err)
	}

	var ce1 models.CueEffect
	if err := db.First(&ce1, "id = ?", "ce1").Error; err != nil {
		t.Fatalf("ce1 not restored: %v", err)
	}
	if ce1.CueID != "c1" || ce1.EffectID != "e" || ce1.Intensity != 55 || ce1.Speed != 2 {
		t.Errorf("ce1 = %+v, want cue c1, effect e, Intensity 55, Speed 2", ce1)
	}
	if ce1.OnCueChange == nil || *ce1.OnCueChange != "restart" {
		t.Errorf("ce1.OnCueChange = %v, want restart", ce1.OnCueChange)
	}
	if !ce1.CreatedAt.Equal(created) {
		t.Errorf("ce1.CreatedAt = %v, want %v", ce1.CreatedAt, created)
	}
	if n := countWhere(t, db, "cue_effects", "id IN ?", []string{"ce2", "ce3"}); n != 0 {
		t.Errorf("cue_effects with a missing parent restored: got %d, want 0", n)
	}
	assertNoOrphans(t, db)
}

func TestEffectRepository_RestoreCueEffects_SkipsExistingID(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedRestoreGraph(t, db)
	mustCreate(t, db, &models.CueEffect{ID: "ce1", CueID: "c2", EffectID: "e2", Intensity: 30, Speed: 1})

	if err := NewEffectRepository(db).RestoreCueEffects(ctx, []models.CueEffect{
		{ID: "ce1", CueID: "c1", EffectID: "e", Intensity: 55, Speed: 2},
	}); err != nil {
		t.Fatalf("RestoreCueEffects: %v", err)
	}

	var rows []models.CueEffect
	if err := db.Find(&rows, "id = ?", "ce1").Error; err != nil {
		t.Fatalf("find ce1: %v", err)
	}
	if len(rows) != 1 || rows[0].CueID != "c2" || rows[0].Intensity != 30 {
		t.Errorf("ce1 rows = %+v, want the one original row (cue c2, Intensity 30)", rows)
	}
}

func TestEffectRepository_RestoreCueEffects_PreservesZeroIntensity(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedRestoreGraph(t, db)

	if err := NewEffectRepository(db).RestoreCueEffects(ctx, []models.CueEffect{
		{ID: "ce0", CueID: "c1", EffectID: "e", Intensity: 0, Speed: 0.5},
	}); err != nil {
		t.Fatalf("RestoreCueEffects: %v", err)
	}

	var got models.CueEffect
	if err := db.First(&got, "id = ?", "ce0").Error; err != nil {
		t.Fatalf("ce0 not restored: %v", err)
	}
	if got.Intensity != 0 {
		t.Errorf("Intensity = %v, want 0 (a default: tag must not replace it)", got.Intensity)
	}
	if got.Speed != 0.5 {
		t.Errorf("Speed = %v, want 0.5", got.Speed)
	}
}

// GORM's autoCreateTime does not run for a map Create, so a captured cue
// effect with no CreatedAt must get the restore time explicitly, not NULL.
func TestEffectRepository_RestoreCueEffects_ZeroCreatedAtGetsRestoreTime(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedRestoreGraph(t, db)

	before := time.Now().Add(-time.Second)
	if err := NewEffectRepository(db).RestoreCueEffects(ctx, []models.CueEffect{
		{ID: "ce0", CueID: "c1", EffectID: "e", Intensity: 50, Speed: 1},
	}); err != nil {
		t.Fatalf("RestoreCueEffects: %v", err)
	}

	var nullCount int64
	if err := db.Model(&models.CueEffect{}).Where("id = ? AND created_at IS NULL", "ce0").
		Count(&nullCount).Error; err != nil {
		t.Fatalf("count NULL created_at: %v", err)
	}
	if nullCount != 0 {
		t.Fatalf("ce0 created_at is NULL; want the restore time")
	}
	var got models.CueEffect
	if err := db.First(&got, "id = ?", "ce0").Error; err != nil {
		t.Fatalf("ce0 not restored: %v", err)
	}
	if got.CreatedAt.Before(before) {
		t.Errorf("CreatedAt = %v, want the restore time (after %v)", got.CreatedAt, before)
	}
}

func TestEffectRepository_Restore_SkipsExistingParentPair(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedRestoreGraph(t, db)
	// Rows with OTHER ids already link the same parent pairs.
	mustCreate(t, db,
		&models.EffectFixture{ID: "ef-other", EffectID: "e", FixtureID: "fa"},
		&models.CueEffect{ID: "ce-other", CueID: "c1", EffectID: "e", Intensity: 20, Speed: 1},
	)
	repo := NewEffectRepository(db)

	if err := repo.RestoreEffectMemberships(ctx,
		[]models.EffectFixture{{ID: "ef1", EffectID: "e", FixtureID: "fa"}},
		[]models.EffectChannel{{ID: "ec1", EffectFixtureID: "ef1"}},
	); err != nil {
		t.Fatalf("RestoreEffectMemberships: %v", err)
	}
	if n := countWhere(t, db, "effect_fixtures", "effect_id = ? AND fixture_id = ?", "e", "fa"); n != 1 {
		t.Errorf("effect_fixtures for (e, fa): got %d, want 1", n)
	}
	if n := countWhere(t, db, "effect_channels", "id = ?", "ec1"); n != 0 {
		t.Errorf("ec1 (parent pair skipped) restored: got %d, want 0", n)
	}

	if err := repo.RestoreCueEffects(ctx, []models.CueEffect{
		{ID: "ce1", CueID: "c1", EffectID: "e", Intensity: 55, Speed: 2},
	}); err != nil {
		t.Fatalf("RestoreCueEffects: %v", err)
	}
	if n := countWhere(t, db, "cue_effects", "cue_id = ? AND effect_id = ?", "c1", "e"); n != 1 {
		t.Errorf("cue_effects for (c1, e): got %d, want 1", n)
	}
	assertNoOrphans(t, db)
}

// The add APIs allow several rows for one parent pair. A restore of two
// captured rows that share a pair must put both back: the pair check only
// looks at rows that existed before the restore began.
func TestEffectRepository_Restore_CapturedRowsSharingAPairAreAllRestored(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedRestoreGraph(t, db)
	repo := NewEffectRepository(db)

	if err := repo.RestoreEffectMemberships(ctx,
		[]models.EffectFixture{
			{ID: "ef1", EffectID: "e", FixtureID: "fa"},
			{ID: "ef2", EffectID: "e", FixtureID: "fa"},
		},
		[]models.EffectChannel{
			{ID: "ec1", EffectFixtureID: "ef1"},
			{ID: "ec2", EffectFixtureID: "ef2"},
		},
	); err != nil {
		t.Fatalf("RestoreEffectMemberships: %v", err)
	}
	if n := countWhere(t, db, "effect_fixtures", "id IN ?", []string{"ef1", "ef2"}); n != 2 {
		t.Errorf("effect_fixtures ef1+ef2 sharing (e, fa): got %d, want 2", n)
	}
	if n := countWhere(t, db, "effect_channels", "id IN ?", []string{"ec1", "ec2"}); n != 2 {
		t.Errorf("effect_channels ec1+ec2: got %d, want 2", n)
	}

	if err := repo.RestoreCueEffects(ctx, []models.CueEffect{
		{ID: "ce1", CueID: "c1", EffectID: "e", Intensity: 40, Speed: 1},
		{ID: "ce2", CueID: "c1", EffectID: "e", Intensity: 80, Speed: 2},
	}); err != nil {
		t.Fatalf("RestoreCueEffects: %v", err)
	}
	var got []models.CueEffect
	if err := db.Where("cue_id = ? AND effect_id = ?", "c1", "e").Order("id").Find(&got).Error; err != nil {
		t.Fatalf("load cue_effects: %v", err)
	}
	if len(got) != 2 || got[0].ID != "ce1" || got[0].Intensity != 40 || got[1].ID != "ce2" || got[1].Intensity != 80 {
		t.Errorf("cue_effects for (c1, e) = %+v, want ce1 (40) and ce2 (80)", got)
	}
	assertNoOrphans(t, db)
}

// A captured membership whose ID now belongs to a row for a different
// (effect, fixture) is skipped, and so are its captured channels: they must
// not be attached to the unrelated row.
func TestEffectRepository_RestoreEffectMemberships_ChannelsOfCollidingMembershipAreSkipped(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedRestoreGraph(t, db)
	// ef1 already exists, but links e2 to fb, not the captured (e, fa).
	mustCreate(t, db, &models.EffectFixture{ID: "ef1", EffectID: "e2", FixtureID: "fb"})

	if err := NewEffectRepository(db).RestoreEffectMemberships(ctx,
		[]models.EffectFixture{{ID: "ef1", EffectID: "e", FixtureID: "fa"}},
		[]models.EffectChannel{{ID: "ec1", EffectFixtureID: "ef1", AmplitudeScale: restoreFloat(0.5)}},
	); err != nil {
		t.Fatalf("RestoreEffectMemberships: %v", err)
	}
	if n := countWhere(t, db, "effect_fixtures", "effect_id = ? AND fixture_id = ?", "e", "fa"); n != 0 {
		t.Errorf("effect_fixtures for (e, fa): got %d, want 0 (captured ID taken)", n)
	}
	if n := countWhere(t, db, "effect_channels", "id = ?", "ec1"); n != 0 {
		t.Errorf("ec1 attached to the unrelated membership ef1: got %d rows, want 0", n)
	}
	assertNoOrphans(t, db)
}

func TestEffectRepository_Restore_EmptyInputIsNoOp(t *testing.T) {
	// A database with NO tables: any query would fail with "no such table",
	// so a nil error proves the empty-input path never touches the DB.
	db := testsupport.OpenMemoryDBWithFK(t, sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	ctx := context.Background()
	repo := NewEffectRepository(db)

	if err := repo.RestoreEffectMemberships(ctx, nil, nil); err != nil {
		t.Errorf("RestoreEffectMemberships(nil, nil) = %v, want nil", err)
	}
	if err := repo.RestoreEffectMemberships(ctx, []models.EffectFixture{}, []models.EffectChannel{}); err != nil {
		t.Errorf("RestoreEffectMemberships(empty, empty) = %v, want nil", err)
	}
	if err := repo.RestoreCueEffects(ctx, nil); err != nil {
		t.Errorf("RestoreCueEffects(nil) = %v, want nil", err)
	}
	if err := repo.RestoreCueEffects(ctx, []models.CueEffect{}); err != nil {
		t.Errorf("RestoreCueEffects(empty) = %v, want nil", err)
	}
	cueEffects, err := repo.FindCueEffectsByCueIDs(ctx, nil)
	if err != nil || cueEffects != nil {
		t.Errorf("FindCueEffectsByCueIDs(nil) = %v, %v; want nil, nil", cueEffects, err)
	}
}

func TestEffectRepository_Restore_ErrorsRollBack(t *testing.T) {
	// effect_channels is missing, so the channel step fails after the
	// effect_fixture insert; the transaction must roll that insert back.
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedRestoreGraph(t, db)
	if err := db.Migrator().DropTable(&models.EffectChannel{}); err != nil {
		t.Fatalf("drop effect_channels: %v", err)
	}
	repo := NewEffectRepository(db)

	err := repo.RestoreEffectMemberships(ctx,
		[]models.EffectFixture{{ID: "ef1", EffectID: "e", FixtureID: "fa"}},
		[]models.EffectChannel{{ID: "ec1", EffectFixtureID: "ef1"}},
	)
	if err == nil {
		t.Fatal("RestoreEffectMemberships with no effect_channels table: want error, got nil")
	}
	if n := countWhere(t, db, "effect_fixtures", "id = ?", "ef1"); n != 0 {
		t.Errorf("ef1 after failed restore: got %d rows, want 0 (rolled back)", n)
	}

	if err := db.Migrator().DropTable(&models.Effect{}); err != nil {
		t.Fatalf("drop effects: %v", err)
	}
	if err := repo.RestoreCueEffects(ctx, []models.CueEffect{{ID: "ce1", CueID: "c1", EffectID: "e"}}); err == nil {
		t.Error("RestoreCueEffects with no effects table: want error, got nil")
	}
	if err := repo.RestoreEffectMemberships(ctx, []models.EffectFixture{{ID: "ef1", EffectID: "e", FixtureID: "fa"}}, nil); err == nil {
		t.Error("RestoreEffectMemberships with no effects table: want error, got nil")
	}
}

func TestEffectRepository_FindHelpers(t *testing.T) {
	db := newCascadeTestDB(t)
	ctx := context.Background()
	seedRestoreGraph(t, db)
	mustCreate(t, db,
		&models.EffectFixture{ID: "ef1", EffectID: "e", FixtureID: "fa"},
		&models.EffectFixture{ID: "ef2", EffectID: "e2", FixtureID: "fa"},
		&models.EffectFixture{ID: "efb", EffectID: "e", FixtureID: "fb"},
		&models.EffectChannel{ID: "ec1a", EffectFixtureID: "ef1"},
		&models.EffectChannel{ID: "ec1b", EffectFixtureID: "ef1"},
		&models.EffectChannel{ID: "ec2a", EffectFixtureID: "ef2"},
		&models.EffectChannel{ID: "ecb", EffectFixtureID: "efb"},
		&models.CueEffect{ID: "ce1a", CueID: "c1", EffectID: "e"},
		&models.CueEffect{ID: "ce1b", CueID: "c1", EffectID: "e2"},
		&models.CueEffect{ID: "ce2", CueID: "c2", EffectID: "e"},
	)
	repo := NewEffectRepository(db)

	efs, ecs, err := repo.FindEffectMembershipsByFixtureID(ctx, "fa")
	if err != nil {
		t.Fatalf("FindEffectMembershipsByFixtureID: %v", err)
	}
	var efIDs, ecIDs []string
	for _, ef := range efs {
		efIDs = append(efIDs, ef.ID)
		if ef.Fixture != nil || ef.Channels != nil {
			t.Errorf("effect fixture %s has preloaded associations: %+v", ef.ID, ef)
		}
	}
	for _, ec := range ecs {
		ecIDs = append(ecIDs, ec.ID)
	}
	if want := []string{"ef1", "ef2"}; !equalStrings(efIDs, want) {
		t.Errorf("effect fixture IDs = %v, want %v", efIDs, want)
	}
	if want := []string{"ec1a", "ec1b", "ec2a"}; !equalStrings(ecIDs, want) {
		t.Errorf("effect channel IDs = %v, want %v", ecIDs, want)
	}

	efs, ecs, err = repo.FindEffectMembershipsByFixtureID(ctx, "no-such-fixture")
	if err != nil || len(efs) != 0 || len(ecs) != 0 {
		t.Errorf("unknown fixture: got %v, %v, %v; want no rows, nil", efs, ecs, err)
	}

	got, err := repo.FindCueEffectsByCueIDs(ctx, nil)
	if err != nil || got != nil {
		t.Errorf("FindCueEffectsByCueIDs(nil) = %v, %v; want nil, nil", got, err)
	}
	got, err = repo.FindCueEffectsByCueIDs(ctx, []string{"c1", "c2"})
	if err != nil {
		t.Fatalf("FindCueEffectsByCueIDs: %v", err)
	}
	var ceIDs []string
	for _, ce := range got {
		ceIDs = append(ceIDs, ce.ID)
		if ce.Effect != nil || ce.Cue != nil {
			t.Errorf("cue effect %s has preloaded associations", ce.ID)
		}
	}
	if want := []string{"ce1a", "ce1b", "ce2"}; !equalStrings(ceIDs, want) {
		t.Errorf("cue effect IDs = %v, want %v", ceIDs, want)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
