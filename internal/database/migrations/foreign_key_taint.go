package migrations

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"
)

// taintKeepTable is the temporary table (in the temp schema of the cleanup
// transaction's connection) that lists the rows cleanup must keep because
// they belong to a tainted purged project.
const taintKeepTable = "fk_cleanup_kept"

// projectTaint is the result of computeProjectTaint.
//
// A project's subtree is every row that a chain of Delete relations ties to
// it: rows whose project_id names it (looks, fixture_instances, cue_lists,
// look_boards, effects, ...) and, transitively, the rows that cleanup would
// delete with them (fixture_values, instance_channels, cues, buttons,
// effect_fixtures, ...). A row can be in several subtrees: a fixture value
// is in its look's project and in its fixture's project.
//
// A purged project (one whose projects row is missing) is TAINTED when a row
// of another project's subtree uses a row of its subtree through a relation
// that cleanup only reports (cues.look_id, an unknown relation, or a
// multi-column one). The other project is a live one, or a purged one that
// is itself tainted, so its rows are kept. Deleting the tainted subtree
// would break that row, so cleanup keeps ALL of the tainted project's rows;
// they stay violations, are reported, and the boot stays FK-off. References
// through Delete relations (a live look's fixture_values or a live board's
// buttons that point at a purged fixture or look) do not taint: cleanup
// deletes them with the purged rows, as before. A row that belongs to no
// project (for example a row of an unknown table) does not taint either.
type projectTaint struct {
	// tainted maps each tainted purged project id to the number of rows
	// of its subtree, which cleanup keeps. Rows of other projects that a
	// Delete relation ties to the subtree count too, and a row in two
	// tainted subtrees counts in each (see ForeignKeyReport.Tainted).
	tainted map[string]int64
	// keepTables names the tables that have kept rows. Those rows are
	// listed (table name, rowid) in temp.fk_cleanup_kept.
	keepTables map[string]bool
	created    bool
}

// drop removes the temporary table. A failure is ignored: the table lives
// only as long as the connection, and the next computeProjectTaint drops it
// first.
func (pt projectTaint) drop(tx *gorm.DB) {
	if pt.created {
		_ = tx.Exec("DROP TABLE IF EXISTS temp." + taintKeepTable).Error
	}
}

// fkEdge is one foreign key of the current schema with its cleanup action.
type fkEdge struct {
	child, parent string
	from, to      []string
	action        CleanupAction
}

// foreignKeyEdges reads every foreign key of every table.
func foreignKeyEdges(tx *gorm.DB) ([]fkEdge, error) {
	type fkColumn struct {
		Child  string
		Fkid   int
		Parent string
		From   string
		To     sql.NullString
	}
	var cols []fkColumn
	if err := tx.Raw(`SELECT m.name AS child, f.id AS fkid, f."table" AS parent, f."from" AS "from", f."to" AS "to"
		FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f
		WHERE m.type = 'table'
		ORDER BY m.name, f.id, f.seq`).Scan(&cols).Error; err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	var edges []fkEdge
	for i := 0; i < len(cols); {
		e := fkEdge{child: cols[i].Child, parent: cols[i].Parent}
		j := i
		for ; j < len(cols) && cols[j].Child == cols[i].Child && cols[j].Fkid == cols[i].Fkid; j++ {
			to := cols[j].To.String
			if to == "" {
				to = "id" // every canonical parent key is id
			}
			e.from = append(e.from, cols[j].From)
			e.to = append(e.to, to)
		}
		action, err := relationAction(tx, e.child, e.from, e.parent)
		if err != nil {
			return nil, err
		}
		e.action = action
		edges = append(edges, e)
		i = j
	}
	return edges, nil
}

// computeProjectTaint finds the tainted purged projects (see projectTaint)
// and lists their rows in temp.fk_cleanup_kept. It must run inside the
// cleanup transaction, after normalization (a table rebuild renumbers
// rowids), and the caller must call drop when the cleanup is done.
func computeProjectTaint(tx *gorm.DB) (projectTaint, error) {
	none := projectTaint{}
	edges, err := foreignKeyEdges(tx)
	if err != nil {
		return none, err
	}

	// Tables whose rows can be in a project subtree, and the relations
	// that put them there.
	owned := map[string]bool{"projects": true}
	var seeds, expand []fkEdge
	for changed := true; changed; {
		changed = false
		for _, e := range edges {
			if e.action != CleanupDelete || !owned[e.parent] || owned[e.child] {
				continue
			}
			owned[e.child] = true
			changed = true
		}
	}
	for _, e := range edges {
		if e.action != CleanupDelete || !owned[e.child] || !owned[e.parent] {
			continue
		}
		if e.parent == "projects" {
			seeds = append(seeds, e)
		} else {
			expand = append(expand, e)
		}
	}
	var taintEdges []fkEdge
	for _, e := range edges {
		if e.action == CleanupReport && e.parent != "projects" && owned[e.child] && owned[e.parent] {
			taintEdges = append(taintEdges, e)
		}
	}
	if len(seeds) == 0 || len(taintEdges) == 0 {
		return none, nil
	}

	// Nothing to do unless some row names a missing project.
	purged := false
	for _, e := range seeds {
		c, col := quoteIdent(e.child), quoteIdent(e.from[0])
		if err := tx.Raw(fmt.Sprintf(
			"SELECT EXISTS (SELECT 1 FROM %s WHERE %s.%s IS NOT NULL AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.%s = %s.%s))",
			c, c, col, quoteIdent(e.to[0]), c, col)).Scan(&purged).Error; err != nil {
			return none, fmt.Errorf("check %s.%s: %w", e.child, e.from[0], err)
		}
		if purged {
			break
		}
	}
	if !purged {
		return none, nil
	}

	pt := projectTaint{created: true}
	if err := tx.Exec("DROP TABLE IF EXISTS temp." + taintKeepTable).Error; err != nil {
		return none, fmt.Errorf("drop %s: %w", taintKeepTable, err)
	}
	if err := tx.Exec("CREATE TEMP TABLE " + taintKeepTable +
		" (tbl TEXT NOT NULL, rid INTEGER NOT NULL, project TEXT NOT NULL, PRIMARY KEY (tbl, rid, project)) WITHOUT ROWID").Error; err != nil {
		return none, fmt.Errorf("create %s: %w", taintKeepTable, err)
	}
	discard := func(err error) (projectTaint, error) {
		pt.drop(tx)
		return none, err
	}

	// Every subtree, live and purged: the rows that name a project, then
	// the rows that a Delete relation ties to a row already listed, until
	// nothing is added. CROSS JOIN keeps SQLite's join order, so each pass
	// scans the child table once and looks parents up by key.
	for _, e := range seeds {
		c, col := quoteIdent(e.child), quoteIdent(e.from[0])
		if err := tx.Exec(fmt.Sprintf(
			"INSERT OR IGNORE INTO temp.%s (tbl, rid, project) SELECT ?, %s.rowid, %s.%s FROM %s WHERE %s.%s IS NOT NULL",
			taintKeepTable, c, c, col, c, c, col), e.child).Error; err != nil {
			return discard(fmt.Errorf("list rows of %s: %w", e.child, err))
		}
	}
	for {
		var added int64
		for _, e := range expand {
			res := tx.Exec(fmt.Sprintf(
				"INSERT OR IGNORE INTO temp.%s (tbl, rid, project) SELECT ?, c.rowid, o.project FROM %s c CROSS JOIN %s p CROSS JOIN temp.%s o WHERE p.%s = c.%s AND o.tbl = ? AND o.rid = p.rowid",
				taintKeepTable, quoteIdent(e.child), quoteIdent(e.parent), taintKeepTable,
				quoteIdent(e.to[0]), quoteIdent(e.from[0])), e.child, e.parent)
			if res.Error != nil {
				return discard(fmt.Errorf("list rows of %s: %w", e.child, res.Error))
			}
			added += res.RowsAffected
		}
		if added == 0 {
			break
		}
	}

	var missing []string
	if err := tx.Raw(fmt.Sprintf(
		"SELECT DISTINCT project FROM temp.%s WHERE project NOT IN (SELECT id FROM projects) ORDER BY project",
		taintKeepTable)).Scan(&missing).Error; err != nil {
		return discard(fmt.Errorf("list purged projects: %w", err))
	}
	isMissing := map[string]bool{}
	for _, id := range missing {
		isMissing[id] = true
	}

	// uses[p] lists the projects whose rows use a row of purged project p
	// through a relation cleanup only reports.
	uses := map[string][]string{}
	for _, e := range taintEdges {
		match := make([]string, len(e.from))
		for i := range e.from {
			match[i] = fmt.Sprintf("y.%s = x.%s", quoteIdent(e.to[i]), quoteIdent(e.from[i]))
		}
		type pair struct{ Used, UsedBy string }
		var pairs []pair
		if err := tx.Raw(fmt.Sprintf(
			"SELECT DISTINCT oy.project AS used, ox.project AS used_by FROM %s x CROSS JOIN %s y CROSS JOIN temp.%s oy CROSS JOIN temp.%s ox "+
				"WHERE %s AND oy.tbl = ? AND oy.rid = y.rowid AND ox.tbl = ? AND ox.rid = x.rowid AND ox.project <> oy.project",
			quoteIdent(e.child), quoteIdent(e.parent), taintKeepTable, taintKeepTable,
			strings.Join(match, " AND ")), e.parent, e.child).Scan(&pairs).Error; err != nil {
			return discard(fmt.Errorf("check %s.%s: %w", e.child, strings.Join(e.from, ","), err))
		}
		for _, p := range pairs {
			if isMissing[p.Used] {
				uses[p.Used] = append(uses[p.Used], p.UsedBy)
			}
		}
	}

	// A purged project is tainted when a live project, or a tainted purged
	// one, uses it. A purged project that is not tainted is deleted, so its
	// rows do not count.
	tainted := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for _, p := range missing {
			if tainted[p] {
				continue
			}
			for _, q := range uses[p] {
				if !isMissing[q] || tainted[q] {
					tainted[p] = true
					changed = true
					break
				}
			}
		}
	}
	if len(tainted) == 0 {
		return discard(nil)
	}

	ids := make([]string, 0, len(tainted))
	for _, id := range missing {
		if tainted[id] {
			ids = append(ids, id)
		}
	}
	if err := tx.Exec("DELETE FROM temp."+taintKeepTable+" WHERE project NOT IN ?", ids).Error; err != nil {
		return discard(fmt.Errorf("keep tainted projects: %w", err))
	}
	type count struct {
		Project string
		N       int64
	}
	var counts []count
	if err := tx.Raw("SELECT project, count(*) AS n FROM temp." + taintKeepTable + " GROUP BY project").
		Scan(&counts).Error; err != nil {
		return discard(fmt.Errorf("count kept rows: %w", err))
	}
	pt.tainted = map[string]int64{}
	for _, c := range counts {
		pt.tainted[c.Project] = c.N
	}
	var tables []string
	if err := tx.Raw("SELECT DISTINCT tbl FROM temp." + taintKeepTable).Scan(&tables).Error; err != nil {
		return discard(fmt.Errorf("list kept tables: %w", err))
	}
	pt.keepTables = map[string]bool{}
	for _, t := range tables {
		pt.keepTables[t] = true
	}
	return pt, nil
}

// sqlString quotes s as an SQL string literal.
func sqlString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// sortedKeys returns m's keys in order.
func sortedKeys(m map[string]int64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
