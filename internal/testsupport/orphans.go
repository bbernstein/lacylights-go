package testsupport

import (
	"fmt"

	"gorm.io/gorm"
)

// orphanRelation is one child-column → parent-table reference. The parent
// is always matched on its id column.
type orphanRelation struct {
	child, column, parent string
}

// orphanRelations lists every reference OrphanCounts checks, in a fixed
// order. SQLite foreign keys are off, so nothing in the database enforces
// these; tests use OrphanCounts to prove delete paths leave no dangling rows.
var orphanRelations = []orphanRelation{
	{"instance_channels", "fixture_id", "fixture_instances"},
	{"fixture_values", "look_id", "looks"},
	{"fixture_values", "fixture_id", "fixture_instances"},
	{"cues", "cue_list_id", "cue_lists"},
	{"cues", "look_id", "looks"},
	{"cue_effects", "cue_id", "cues"},
	{"cue_effects", "effect_id", "effects"},
	{"effect_fixtures", "effect_id", "effects"},
	{"effect_fixtures", "fixture_id", "fixture_instances"},
	{"effect_channels", "effect_fixture_id", "effect_fixtures"},
	{"look_board_buttons", "look_board_id", "look_boards"},
	{"look_board_buttons", "look_id", "looks"},
	{"fixture_group_members", "group_id", "fixture_groups"},
	{"fixture_group_members", "fixture_id", "fixture_instances"},
	{"fixture_instances", "project_id", "projects"},
	{"looks", "project_id", "projects"},
	{"cue_lists", "project_id", "projects"},
	{"look_boards", "project_id", "projects"},
	{"effects", "project_id", "projects"},
	{"fixture_groups", "project_id", "projects"},
	{"operations", "project_id", "projects"},
	{"operation_pointers", "project_id", "projects"},
	{"preview_sessions", "project_id", "projects"},
	{"project_users", "project_id", "projects"},
}

// OrphanCounts returns, for each checked relation, the number of child rows
// whose non-empty reference column points at no existing parent row. Keys
// are "<child_table>.<column>". It returns the first query error, for
// example when one of the tables does not exist.
func OrphanCounts(db *gorm.DB) (map[string]int64, error) {
	counts := make(map[string]int64, len(orphanRelations))
	for _, rel := range orphanRelations {
		query := fmt.Sprintf(
			"SELECT COUNT(*) FROM %[1]s c WHERE c.%[2]s IS NOT NULL AND c.%[2]s <> '' "+
				"AND NOT EXISTS (SELECT 1 FROM %[3]s p WHERE p.id = c.%[2]s)",
			rel.child, rel.column, rel.parent)
		var n int64
		if err := db.Raw(query).Scan(&n).Error; err != nil {
			return nil, fmt.Errorf("count orphans in %s.%s: %w", rel.child, rel.column, err)
		}
		counts[rel.child+"."+rel.column] = n
	}
	return counts, nil
}
