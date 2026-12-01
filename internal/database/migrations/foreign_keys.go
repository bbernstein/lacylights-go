package migrations

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"sync"

	"gorm.io/gorm"
)

// CleanupAction is what startup does to an existing row that violates a
// canonical foreign key.
type CleanupAction int

const (
	// CleanupDelete deletes the violating row.
	CleanupDelete CleanupAction = iota
	// CleanupSetNull sets the violating column to NULL (Report when the
	// column is NOT NULL).
	CleanupSetNull
	// CleanupReport leaves the row alone and reports it; the server then
	// starts with foreign-key enforcement off.
	CleanupReport
)

// ForeignKeySpec is one canonical foreign key. The parent key is always id
// and there is never an ON UPDATE action. OnDelete is one of "CASCADE",
// "RESTRICT", "SET NULL" or "NO ACTION".
type ForeignKeySpec struct {
	Table       string
	Column      string
	ParentTable string
	Name        string
	OnDelete    string
	Cleanup     CleanupAction
}

// CanonicalForeignKeys is the one foreign-key set every database ends with,
// whether its tables were created by Prisma or by GORM AutoMigrate.
//
// Names match the constraint names GORM generates, so a later AutoMigrate
// finds them (HasConstraint) and never rebuilds or duplicates them. ON
// DELETE follows the application-level delete policies of FK1: CASCADE where
// the app deletes the children, RESTRICT where it blocks the delete, SET
// NULL where it nulls the column, NO ACTION where it has no delete path.
//
// Two columns deliberately have no foreign key:
//   - group_invitations.invited_by_id: auth-off inviteToGroup writes "system".
//   - preview_sessions.user_id: startPreviewSession writes "".
var CanonicalForeignKeys = []ForeignKeySpec{
	{"user_groups", "owner_id", "users", "fk_user_groups_owner", "SET NULL", CleanupSetNull},
	{"projects", "group_id", "user_groups", "fk_projects_group", "RESTRICT", CleanupSetNull},
	{"channel_definitions", "definition_id", "fixture_definitions", "fk_fixture_definitions_channels", "CASCADE", CleanupDelete},
	{"fixture_modes", "definition_id", "fixture_definitions", "fk_fixture_definitions_modes", "CASCADE", CleanupDelete},
	{"mode_channels", "mode_id", "fixture_modes", "fk_fixture_modes_mode_channels", "CASCADE", CleanupDelete},
	{"mode_channels", "channel_id", "channel_definitions", "fk_mode_channels_channel_id", "CASCADE", CleanupDelete},
	{"fixture_instances", "definition_id", "fixture_definitions", "fk_fixture_instances_definition", "RESTRICT", CleanupReport},
	{"fixture_instances", "project_id", "projects", "fk_projects_fixtures", "CASCADE", CleanupDelete},
	{"instance_channels", "fixture_id", "fixture_instances", "fk_fixture_instances_channels", "CASCADE", CleanupDelete},
	{"fixture_groups", "project_id", "projects", "fk_fixture_groups_project_id", "CASCADE", CleanupDelete},
	{"fixture_group_members", "group_id", "fixture_groups", "fk_fixture_groups_members", "CASCADE", CleanupDelete},
	{"fixture_group_members", "fixture_id", "fixture_instances", "fk_fixture_group_members_fixture_id", "CASCADE", CleanupDelete},
	{"looks", "project_id", "projects", "fk_projects_looks", "CASCADE", CleanupDelete},
	{"fixture_values", "look_id", "looks", "fk_looks_fixture_values", "CASCADE", CleanupDelete},
	{"fixture_values", "fixture_id", "fixture_instances", "fk_fixture_values_fixture_id", "CASCADE", CleanupDelete},
	{"cue_lists", "project_id", "projects", "fk_projects_cue_lists", "CASCADE", CleanupDelete},
	{"cues", "cue_list_id", "cue_lists", "fk_cue_lists_cues", "CASCADE", CleanupDelete},
	{"cues", "look_id", "looks", "fk_cues_look", "RESTRICT", CleanupReport},
	{"look_boards", "project_id", "projects", "fk_projects_look_boards", "CASCADE", CleanupDelete},
	{"look_board_buttons", "look_board_id", "look_boards", "fk_look_boards_buttons", "CASCADE", CleanupDelete},
	{"look_board_buttons", "look_id", "looks", "fk_look_board_buttons_look", "RESTRICT", CleanupDelete},
	{"effects", "project_id", "projects", "fk_projects_effects", "CASCADE", CleanupDelete},
	{"effect_fixtures", "effect_id", "effects", "fk_effects_fixtures", "CASCADE", CleanupDelete},
	{"effect_fixtures", "fixture_id", "fixture_instances", "fk_effect_fixtures_fixture", "CASCADE", CleanupDelete},
	{"effect_channels", "effect_fixture_id", "effect_fixtures", "fk_effect_fixtures_channels", "CASCADE", CleanupDelete},
	{"cue_effects", "cue_id", "cues", "fk_cues_effects", "CASCADE", CleanupDelete},
	{"cue_effects", "effect_id", "effects", "fk_cue_effects_effect", "CASCADE", CleanupDelete},
	{"operations", "project_id", "projects", "fk_operations_project_id", "CASCADE", CleanupDelete},
	{"operation_pointers", "project_id", "projects", "fk_operation_pointers_project_id", "CASCADE", CleanupDelete},
	{"preview_sessions", "project_id", "projects", "fk_preview_sessions_project_id", "CASCADE", CleanupDelete},
	{"project_users", "project_id", "projects", "fk_project_users_project_id", "CASCADE", CleanupDelete},
	{"project_users", "user_id", "users", "fk_project_users_user_id", "CASCADE", CleanupDelete},
	{"user_credentials", "user_id", "users", "fk_user_credentials_user", "CASCADE", CleanupDelete},
	{"user_oauth", "user_id", "users", "fk_user_oauth_user", "CASCADE", CleanupDelete},
	{"sessions", "user_id", "users", "fk_sessions_user", "CASCADE", CleanupDelete},
	{"sessions", "device_id", "devices", "fk_sessions_device", "NO ACTION", CleanupSetNull},
	{"verification_tokens", "user_id", "users", "fk_verification_tokens_user", "CASCADE", CleanupDelete},
	{"devices", "default_user_id", "users", "fk_devices_default_user", "SET NULL", CleanupSetNull},
	{"devices", "approved_by", "users", "fk_devices_approved_by", "SET NULL", CleanupSetNull},
	{"user_group_members", "user_id", "users", "fk_user_group_members_user", "CASCADE", CleanupDelete},
	{"user_group_members", "group_id", "user_groups", "fk_user_groups_members", "CASCADE", CleanupDelete},
	{"device_group_members", "device_id", "devices", "fk_device_group_members_device", "NO ACTION", CleanupDelete},
	{"device_group_members", "group_id", "user_groups", "fk_device_group_members_group", "CASCADE", CleanupDelete},
	{"group_invitations", "group_id", "user_groups", "fk_group_invitations_group", "CASCADE", CleanupDelete},
}

// ForeignKeyRow is one row of pragma_foreign_key_list for a table.
type ForeignKeyRow struct {
	Table    string
	From     string
	Parent   string
	To       string
	OnUpdate string
	OnDelete string
}

// errForeignKeysOn is returned by steps that rebuild or drop tables, which
// must run with enforcement off: with it on, DROP TABLE runs an implicit
// DELETE that fires ON DELETE CASCADE.
var errForeignKeysOn = errors.New("foreign keys must be OFF")

// foreignKeysEnabled reports whether PRAGMA foreign_keys is 1 on db.
func foreignKeysEnabled(db *gorm.DB) (bool, error) {
	var v int
	if err := db.Raw("PRAGMA foreign_keys").Scan(&v).Error; err != nil {
		return false, fmt.Errorf("read PRAGMA foreign_keys: %w", err)
	}
	return v == 1, nil
}

// ListForeignKeys returns every table's pragma_foreign_key_list, sorted by
// Table, From, Parent.
func ListForeignKeys(db *gorm.DB) ([]ForeignKeyRow, error) {
	tables, err := userTables(db)
	if err != nil {
		return nil, err
	}
	var out []ForeignKeyRow
	for _, table := range tables {
		rows, err := tableForeignKeys(db, table)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		if a.From != b.From {
			return a.From < b.From
		}
		return a.Parent < b.Parent
	})
	return out, nil
}

// TablesNeedingForeignKeyRebuild returns, sorted, the canonical child tables
// whose actual foreign keys differ from the expected canonical set. Tables
// that are not canonical children are never reported.
func TablesNeedingForeignKeyRebuild(db *gorm.DB) ([]string, error) {
	expected, err := expectedForeignKeys(db)
	if err != nil {
		return nil, err
	}
	tables := make([]string, 0, len(expected))
	for table := range expected {
		tables = append(tables, table)
	}
	sort.Strings(tables)

	var out []string
	for _, table := range tables {
		actual, err := tableForeignKeys(db, table)
		if err != nil {
			return nil, err
		}
		if !sameForeignKeys(actual, expected[table]) {
			out = append(out, table)
		}
	}
	return out, nil
}

// NormalizeForeignKeys rebuilds every canonical child table whose foreign
// keys differ from the canonical set, following SQLite's 12-step ALTER TABLE
// procedure, and returns the rebuilt tables. The caller owns the transaction
// (tx) and must have foreign keys OFF.
func NormalizeForeignKeys(tx *gorm.DB) ([]string, error) {
	on, err := foreignKeysEnabled(tx)
	if err != nil {
		return nil, err
	}
	if on {
		return nil, fmt.Errorf("normalize foreign keys: %w", errForeignKeysOn)
	}

	expected, err := expectedForeignKeys(tx)
	if err != nil {
		return nil, err
	}
	need, err := TablesNeedingForeignKeyRebuild(tx)
	if err != nil {
		return nil, err
	}
	rebuilt := []string{}
	for _, table := range need {
		if err := rebuildTableForeignKeys(tx, table, expected[table]); err != nil {
			return nil, fmt.Errorf("rebuild %s: %w", table, err)
		}
		log.Printf("Foreign keys: rebuilt table %s to the canonical foreign-key set", table)
		rebuilt = append(rebuilt, table)
	}
	return rebuilt, nil
}

// rebuildTableForeignKeys replaces table with a copy whose foreign keys are
// exactly fks, keeping its columns, rows, indexes and triggers.
func rebuildTableForeignKeys(tx *gorm.DB, table string, fks []ForeignKeySpec) error {
	var createSQL string
	if err := tx.Raw(
		"SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?", table,
	).Row().Scan(&createSQL); err != nil {
		return fmt.Errorf("read table sql: %w", err)
	}

	var saved []string
	if err := tx.Raw(
		"SELECT sql FROM sqlite_master WHERE type IN ('index', 'trigger') AND tbl_name = ? AND sql IS NOT NULL "+
			"ORDER BY CASE type WHEN 'index' THEN 0 ELSE 1 END, name",
		table,
	).Scan(&saved).Error; err != nil {
		return fmt.Errorf("read indexes and triggers: %w", err)
	}

	columns, err := tableColumns(tx, table)
	if err != nil {
		return err
	}

	newName := table + "__fk_new"
	newSQL, err := rewriteCreateTableFKs(createSQL, newName, fks)
	if err != nil {
		return err
	}

	quoted := make([]string, len(columns))
	for i, c := range columns {
		quoted[i] = quoteIdent(c)
	}
	cols := strings.Join(quoted, ",")

	stmts := []string{
		newSQL,
		fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM %s", quoteIdent(newName), cols, cols, quoteIdent(table)),
		"DROP TABLE " + quoteIdent(table),
		fmt.Sprintf("ALTER TABLE %s RENAME TO %s", quoteIdent(newName), quoteIdent(table)),
	}
	stmts = append(stmts, saved...)
	for _, s := range stmts {
		if err := tx.Exec(s).Error; err != nil {
			return fmt.Errorf("%s: %w", firstLine(s), err)
		}
	}
	return nil
}

// skippedForeignKeys records canonical entries already logged as skipped,
// so each one is logged once per process.
var skippedForeignKeys sync.Map

// expectedForeignKeys maps each existing canonical child table to the
// canonical entries that apply to it: the table has the column and the
// parent table exists. Other entries are skipped (and logged once).
func expectedForeignKeys(db *gorm.DB) (map[string][]ForeignKeySpec, error) {
	tables, err := userTables(db)
	if err != nil {
		return nil, err
	}
	exists := make(map[string]bool, len(tables))
	for _, t := range tables {
		exists[t] = true
	}

	columnsOf := map[string]map[string]bool{}
	out := map[string][]ForeignKeySpec{}
	for _, fk := range CanonicalForeignKeys {
		if !exists[fk.Table] {
			continue
		}
		cols, ok := columnsOf[fk.Table]
		if !ok {
			list, err := tableColumns(db, fk.Table)
			if err != nil {
				return nil, err
			}
			cols = make(map[string]bool, len(list))
			for _, c := range list {
				cols[c] = true
			}
			columnsOf[fk.Table] = cols
		}
		if _, ok := out[fk.Table]; !ok {
			out[fk.Table] = []ForeignKeySpec{}
		}
		if !cols[fk.Column] || !exists[fk.ParentTable] {
			key := fk.Table + "." + fk.Column
			if _, logged := skippedForeignKeys.LoadOrStore(key, true); !logged {
				log.Printf("Foreign keys: skipping %s -> %s (column or parent table missing)", key, fk.ParentTable)
			}
			continue
		}
		out[fk.Table] = append(out[fk.Table], fk)
	}
	return out, nil
}

// sameForeignKeys compares the multiset of (from, table, to, on_update,
// on_delete) of the actual rows against the expected specs.
func sameForeignKeys(actual []ForeignKeyRow, expected []ForeignKeySpec) bool {
	if len(actual) != len(expected) {
		return false
	}
	a := make([]string, len(actual))
	for i, r := range actual {
		a[i] = strings.Join([]string{r.From, r.Parent, r.To, r.OnUpdate, r.OnDelete}, "\x00")
	}
	e := make([]string, len(expected))
	for i, s := range expected {
		e[i] = strings.Join([]string{s.Column, s.ParentTable, "id", "NO ACTION", s.OnDelete}, "\x00")
	}
	sort.Strings(a)
	sort.Strings(e)
	for i := range a {
		if a[i] != e[i] {
			return false
		}
	}
	return true
}

// userTables lists the database's own tables.
func userTables(db *gorm.DB) ([]string, error) {
	var tables []string
	if err := db.Raw(
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name",
	).Scan(&tables).Error; err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	return tables, nil
}

// tableColumns returns table's columns in cid order.
func tableColumns(db *gorm.DB, table string) ([]string, error) {
	var cols []string
	if err := db.Raw("SELECT name FROM pragma_table_info(?) ORDER BY cid", table).Scan(&cols).Error; err != nil {
		return nil, fmt.Errorf("read columns of %s: %w", table, err)
	}
	return cols, nil
}

// tableForeignKeys returns table's pragma_foreign_key_list rows.
func tableForeignKeys(db *gorm.DB, table string) ([]ForeignKeyRow, error) {
	rows, err := db.Raw(
		`SELECT "from", "table", "to", on_update, on_delete FROM pragma_foreign_key_list(?) ORDER BY id, seq`,
		table,
	).Rows()
	if err != nil {
		return nil, fmt.Errorf("read foreign keys of %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()

	var out []ForeignKeyRow
	for rows.Next() {
		var from, parent, to, onUpdate, onDelete sql.NullString
		if err := rows.Scan(&from, &parent, &to, &onUpdate, &onDelete); err != nil {
			return nil, fmt.Errorf("scan foreign keys of %s: %w", table, err)
		}
		out = append(out, ForeignKeyRow{
			Table:    table,
			From:     from.String,
			Parent:   parent.String,
			To:       to.String,
			OnUpdate: onUpdate.String,
			OnDelete: onDelete.String,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read foreign keys of %s: %w", table, err)
	}
	return out, nil
}

// foreignKeyClause renders spec in the exact format GORM emits.
func foreignKeyClause(spec ForeignKeySpec) string {
	clause := fmt.Sprintf("CONSTRAINT `%s` FOREIGN KEY (`%s`) REFERENCES `%s`(`id`)",
		spec.Name, spec.Column, spec.ParentTable)
	if spec.OnDelete != "NO ACTION" {
		clause += " ON DELETE " + spec.OnDelete
	}
	return clause
}

var (
	tableFKItemRe = regexp.MustCompile(
		"(?is)^(FOREIGN\\s+KEY|CONSTRAINT\\s+(\"(?:[^\"]|\"\")*\"|`[^`]*`|\\[[^\\]]*\\]|'(?:[^']|'')*'|\\S+)\\s+FOREIGN\\s+KEY)")
	referencesWordRe = regexp.MustCompile(`(?i)\bREFERENCES\b`)
)

// rewriteCreateTableFKs rewrites a CREATE TABLE statement under newName,
// replacing its table-level foreign keys with fks (sorted by column). Column
// definitions and table options are kept verbatim. A column-level (inline)
// REFERENCES cannot be rewritten safely and is an error.
func rewriteCreateTableFKs(createSQL, newName string, fks []ForeignKeySpec) (string, error) {
	openIdx, closeIdx, err := outerParens(createSQL)
	if err != nil {
		return "", err
	}
	items := splitTopLevel(createSQL[openIdx+1 : closeIdx])

	kept := make([]string, 0, len(items)+len(fks))
	for _, item := range items {
		if tableFKItemRe.MatchString(strings.TrimSpace(item)) {
			continue
		}
		if referencesWordRe.MatchString(blankQuoted(item)) {
			return "", fmt.Errorf("cannot rewrite foreign keys: inline REFERENCES in %q", strings.TrimSpace(item))
		}
		kept = append(kept, item)
	}

	sorted := append([]ForeignKeySpec(nil), fks...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Column < sorted[j].Column })
	for _, fk := range sorted {
		kept = append(kept, foreignKeyClause(fk))
	}

	return "CREATE TABLE `" + newName + "` (" + strings.Join(kept, ",") + ")" + createSQL[closeIdx+1:], nil
}

// scanSQL walks s, calling visit for every character outside a quoted
// span ('…', "…", `…`, […]; a doubled quote is an escape). visit returns
// false to stop. It returns false when s ends inside a quoted span.
func scanSQL(s string, visit func(i int, c byte) bool) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		var endQuote byte
		switch c {
		case '\'', '"', '`':
			endQuote = c
		case '[':
			endQuote = ']'
		default:
			if !visit(i, c) {
				return true
			}
			continue
		}
		closed := false
		for i++; i < len(s); i++ {
			if s[i] != endQuote {
				continue
			}
			if endQuote != ']' && i+1 < len(s) && s[i+1] == endQuote {
				i++ // doubled quote
				continue
			}
			closed = true
			break
		}
		if !closed {
			return false
		}
	}
	return true
}

// outerParens finds the first '(' outside quotes and its matching ')'.
func outerParens(s string) (int, int, error) {
	open, depth, closeAt := -1, 0, -1
	scanSQL(s, func(i int, c byte) bool {
		switch c {
		case '(':
			if open < 0 {
				open = i
			}
			depth++
		case ')':
			if open >= 0 {
				depth--
				if depth == 0 {
					closeAt = i
					return false
				}
			}
		}
		return true
	})
	if open < 0 || closeAt < 0 {
		return 0, 0, fmt.Errorf("cannot rewrite foreign keys: no column list in %q", firstLine(s))
	}
	return open, closeAt, nil
}

// splitTopLevel splits body at commas that are outside quotes and parens.
func splitTopLevel(body string) []string {
	var items []string
	depth, start := 0, 0
	scanSQL(body, func(i int, c byte) bool {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				items = append(items, body[start:i])
				start = i + 1
			}
		}
		return true
	})
	return append(items, body[start:])
}

// blankQuoted returns s with every quoted span replaced by spaces.
func blankQuoted(s string) string {
	b := []byte(strings.Repeat(" ", len(s)))
	scanSQL(s, func(i int, c byte) bool {
		b[i] = c
		return true
	})
	return string(b)
}

func quoteIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
