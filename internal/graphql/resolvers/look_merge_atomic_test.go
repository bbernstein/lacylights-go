package resolvers

import (
	"testing"

	"github.com/99designs/gqlgen/client"
	"gorm.io/gorm"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/services/pubsub"
)

// Merge paths (updateLookPartial with mergeFixtures=true, addFixturesToLook and
// bulkUpdateLooksPartial) on a DB with the canonical foreign keys enforced: a
// fixture ID that does not exist must leave the look's row and values as they
// were, with no undo operation and no LOOK_NAME_CHANGED notification.

const updateLookPartialMergeMutation = `mutation($lookId: ID!, $name: String, $description: String, $fixtureValues: [FixtureValueInput!]) {
	updateLookPartial(lookId: $lookId, name: $name, description: $description, fixtureValues: $fixtureValues, mergeFixtures: true) { id name }
}`

const addFixturesToLookMutation = `mutation($lookId: ID!, $fixtureValues: [FixtureValueInput!]!) {
	addFixturesToLook(lookId: $lookId, fixtureValues: $fixtureValues, overwriteExisting: true) { id name }
}`

const bulkUpdateLooksPartialMutation = `mutation($input: BulkLookPartialUpdateInput!) {
	bulkUpdateLooksPartial(input: $input) { id name }
}`

// seedLookInCueList puts the seeded look in a cue of a new cue list, so a
// rename publishes LOOK_NAME_CHANGED, and subscribes to those events.
func seedLookInCueList(t *testing.T, resolver *Resolver, s atomicLookSeed) *pubsub.Subscriber {
	t.Helper()
	for _, v := range []any{
		&models.CueList{ID: "cl-atomic", Name: "Main", ProjectID: s.projectID},
		&models.Cue{ID: "cue-atomic", Name: "1", CueNumber: 1, CueListID: "cl-atomic", LookID: s.look.ID},
	} {
		if err := resolver.db.Create(v).Error; err != nil {
			t.Fatalf("seed %T: %v", v, err)
		}
	}
	sub := resolver.PubSub.Subscribe(pubsub.TopicCueListDataChanged, "", 16)
	t.Cleanup(func() { resolver.PubSub.Unsubscribe(sub) })
	return sub
}

func countEvents(sub *pubsub.Subscriber) int {
	n := 0
	for {
		select {
		case <-sub.Channel:
			n++
		default:
			return n
		}
	}
}

func requireDescriptionUnchanged(t *testing.T, db *gorm.DB, s atomicLookSeed) {
	t.Helper()
	var look models.Look
	if err := db.First(&look, "id = ?", s.look.ID).Error; err != nil {
		t.Fatalf("read look: %v", err)
	}
	if look.Description != nil {
		t.Errorf("look description = %q, want it unchanged (nil)", *look.Description)
	}
}

// requireLookMerged checks that the original value on f1 got new channels
// (same row ID and lookOrder 0) and that a new value on f2 with lookOrder 1
// was added.
func requireLookMerged(t *testing.T, db *gorm.DB, s atomicLookSeed) {
	t.Helper()
	var values []models.FixtureValue
	if err := db.Where("look_id = ?", s.look.ID).Order("look_order").Find(&values).Error; err != nil {
		t.Fatalf("read values: %v", err)
	}
	if len(values) != 2 {
		t.Fatalf("fixture values = %+v, want 2 (f1 updated, f2 added)", values)
	}
	if v := values[0]; v.ID != s.value.ID || v.FixtureID != s.f1 || v.Channels == s.value.Channels || v.LookOrder == nil || *v.LookOrder != 0 {
		t.Errorf("first value = %+v, want %s on %s with new channels and lookOrder 0", v, s.value.ID, s.f1)
	}
	if v := values[1]; v.FixtureID != s.f2 || v.LookOrder == nil || *v.LookOrder != 1 {
		t.Errorf("second value = %+v, want a new value on %s with lookOrder 1", v, s.f2)
	}
}

func TestUpdateLookPartial_MergeFixtureValues_ValidMergeWorks(t *testing.T) {
	c, resolver, cleanup := testSetupCanonicalFK(t)
	defer cleanup()
	s := seedAtomicLook(t, resolver.db)
	sub := seedLookInCueList(t, resolver, s)
	opsBefore := countOperations(t, resolver.db)

	var resp map[string]any
	err := c.Post(updateLookPartialMergeMutation, &resp,
		client.Var("lookId", s.look.ID), client.Var("name", "Renamed"),
		client.Var("fixtureValues", fixtureValueVars(s.f1, s.f2)))
	if err != nil {
		t.Fatalf("updateLookPartial: %v", err)
	}
	var look models.Look
	if err := resolver.db.First(&look, "id = ?", s.look.ID).Error; err != nil {
		t.Fatalf("read look: %v", err)
	}
	if look.Name != "Renamed" {
		t.Errorf("look name = %q, want Renamed", look.Name)
	}
	requireLookMerged(t, resolver.db, s)
	if got := countOperations(t, resolver.db); got != opsBefore+1 {
		t.Errorf("operations = %d, want %d (one undo operation recorded)", got, opsBefore+1)
	}
	if got := countEvents(sub); got != 1 {
		t.Errorf("LOOK_NAME_CHANGED events = %d, want 1", got)
	}
}

func TestUpdateLookPartial_MergeWithMissingFixture_LeavesLookUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		vars []client.Option
	}{
		{"with a name and description change", []client.Option{client.Var("name", "Renamed"), client.Var("description", "New description")}},
		{"values only", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, resolver, cleanup := testSetupCanonicalFK(t)
			defer cleanup()
			s := seedAtomicLook(t, resolver.db)
			sub := seedLookInCueList(t, resolver, s)
			opsBefore := countOperations(t, resolver.db)

			// f1 is an update, f2 an insert, and the missing fixture fails
			// last, so both earlier writes must roll back.
			opts := append([]client.Option{
				client.Var("lookId", s.look.ID),
				client.Var("fixtureValues", fixtureValueVars(s.f1, s.f2, "fixture-that-does-not-exist")),
			}, tc.vars...)
			var resp map[string]any
			err := c.Post(updateLookPartialMergeMutation, &resp, opts...)
			requireForeignKeyGraphQLError(t, err)
			requireLookUnchanged(t, resolver.db, s)
			requireDescriptionUnchanged(t, resolver.db, s)
			if got := countOperations(t, resolver.db); got != opsBefore {
				t.Errorf("operations = %d, want %d (no undo operation for a failed update)", got, opsBefore)
			}
			if got := countEvents(sub); got != 0 {
				t.Errorf("LOOK_NAME_CHANGED events = %d, want 0 for a failed update", got)
			}
		})
	}
}

func TestAddFixturesToLook_ValidMergeWorks(t *testing.T) {
	c, resolver, cleanup := testSetupCanonicalFK(t)
	defer cleanup()
	s := seedAtomicLook(t, resolver.db)
	opsBefore := countOperations(t, resolver.db)

	var resp map[string]any
	err := c.Post(addFixturesToLookMutation, &resp,
		client.Var("lookId", s.look.ID), client.Var("fixtureValues", fixtureValueVars(s.f1, s.f2)))
	if err != nil {
		t.Fatalf("addFixturesToLook: %v", err)
	}
	requireLookMerged(t, resolver.db, s)
	if got := countOperations(t, resolver.db); got != opsBefore+1 {
		t.Errorf("operations = %d, want %d (one undo operation recorded)", got, opsBefore+1)
	}
}

func TestAddFixturesToLook_MissingFixture_LeavesLookUnchanged(t *testing.T) {
	c, resolver, cleanup := testSetupCanonicalFK(t)
	defer cleanup()
	s := seedAtomicLook(t, resolver.db)
	opsBefore := countOperations(t, resolver.db)

	var resp map[string]any
	err := c.Post(addFixturesToLookMutation, &resp,
		client.Var("lookId", s.look.ID),
		client.Var("fixtureValues", fixtureValueVars(s.f1, s.f2, "fixture-that-does-not-exist")))
	requireForeignKeyGraphQLError(t, err)
	requireLookUnchanged(t, resolver.db, s)
	if got := countOperations(t, resolver.db); got != opsBefore {
		t.Errorf("operations = %d, want %d (no undo operation for a failed add)", got, opsBefore)
	}
}

func TestBulkUpdateLooksPartial_MergeWithMissingFixture_LeavesFailingLookUnchanged(t *testing.T) {
	c, resolver, cleanup := testSetupCanonicalFK(t)
	defer cleanup()
	s := seedAtomicLook(t, resolver.db)
	sub := seedLookInCueList(t, resolver, s)
	other := models.Look{ID: "look-atomic-other", RefID: "look-atomic-other", Name: "Other", ProjectID: s.projectID}
	if err := resolver.db.Create(&other).Error; err != nil {
		t.Fatalf("seed other look: %v", err)
	}

	var resp map[string]any
	err := c.Post(bulkUpdateLooksPartialMutation, &resp, client.Var("input", map[string]any{
		"looks": []map[string]any{
			{"lookId": other.ID, "fixtureValues": fixtureValueVars(s.f2)},
			{"lookId": s.look.ID, "name": "Renamed", "description": "New description", "mergeFixtures": true,
				"fixtureValues": fixtureValueVars(s.f1, s.f2, "fixture-that-does-not-exist")},
		},
	}))
	requireForeignKeyGraphQLError(t, err)
	requireLookUnchanged(t, resolver.db, s)
	requireDescriptionUnchanged(t, resolver.db, s)
	if got := countEvents(sub); got != 0 {
		t.Errorf("LOOK_NAME_CHANGED events = %d, want 0 for the failed look", got)
	}
}
