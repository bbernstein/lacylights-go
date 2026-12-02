package migrations

import (
	"errors"
	"fmt"

	"gorm.io/gorm"
)

// EnsureForeignKeyIndexes creates an index on every canonical foreign key's
// child column that is not already the first column of an index, and returns
// the names of the indexes it created.
//
// With foreign keys enforced, SQLite looks up the child rows of every parent
// row it deletes. Without an index whose first column is the child column,
// each lookup scans the whole child table. Prisma-era databases keep their
// tables (startup AutoMigrates a canonical child table only when a key column
// is missing), and Prisma created no index on mode_channels.channel_id or
// channel_definitions.definition_id, so an OFL or GDTF update in place would
// scan mode_channels once for every channel definition it deletes.
//
// Each new index is named idx_<table>_<column>, the name GORM gives a
// column's `index` tag, so a later AutoMigrate finds it (HasIndex) and does
// not add a second one. Tables and columns that do not exist are skipped.
// Creating an index changes no rows and does not depend on PRAGMA
// foreign_keys.
//
// A failure on one table or column does not stop the others: the function
// goes on with the next canonical foreign key and returns every error,
// joined, together with the indexes it did create. Only a failure to list
// the tables stops it before it starts.
func EnsureForeignKeyIndexes(db *gorm.DB) ([]string, error) {
	tables, err := userTables(db)
	if err != nil {
		return nil, err
	}
	exists := make(map[string]bool, len(tables))
	for _, t := range tables {
		exists[t] = true
	}

	columnsOf := map[string]map[string]bool{}
	leadingOf := map[string]map[string]bool{}
	created := []string{}
	var errs []error
	for _, fk := range CanonicalForeignKeys {
		if !exists[fk.Table] {
			continue
		}
		cols, ok := columnsOf[fk.Table]
		if !ok {
			list, err := tableColumns(db, fk.Table)
			if err != nil {
				// Record the table as unreadable (empty column set) so its
				// other foreign keys are skipped without repeating the error.
				columnsOf[fk.Table] = map[string]bool{}
				errs = append(errs, err)
				continue
			}
			cols = make(map[string]bool, len(list))
			for _, c := range list {
				cols[c] = true
			}
			columnsOf[fk.Table] = cols
		}
		if !cols[fk.Column] {
			continue
		}
		leading, ok := leadingOf[fk.Table]
		if !ok {
			leading, err = leadingIndexColumns(db, fk.Table)
			if err != nil {
				// Same as above: skip this table's other foreign keys.
				columnsOf[fk.Table] = map[string]bool{}
				errs = append(errs, err)
				continue
			}
			leadingOf[fk.Table] = leading
		}
		if leading[fk.Column] {
			continue
		}
		name := "idx_" + fk.Table + "_" + fk.Column
		if err := db.Exec(fmt.Sprintf("CREATE INDEX %s ON %s(%s)",
			quoteIdent(name), quoteIdent(fk.Table), quoteIdent(fk.Column))).Error; err != nil {
			errs = append(errs, fmt.Errorf("create index %s: %w", name, err))
			continue
		}
		leading[fk.Column] = true
		created = append(created, name)
	}
	return created, errors.Join(errs...)
}

// leadingIndexColumns returns the columns that are the first column of some
// full index on table, including the automatic indexes of PRIMARY KEY and
// UNIQUE constraints. A partial index (WHERE ...) is not counted, because it
// cannot serve the lookup of every child row. An index that starts with an
// expression has no column name there and is not counted either.
func leadingIndexColumns(db *gorm.DB, table string) (map[string]bool, error) {
	var cols []string
	if err := db.Raw(
		"SELECT ii.name FROM pragma_index_list(?) AS il JOIN pragma_index_info(il.name) AS ii "+
			"WHERE ii.seqno = 0 AND il.partial = 0 AND ii.name IS NOT NULL",
		table,
	).Scan(&cols).Error; err != nil {
		return nil, fmt.Errorf("read indexes of %s: %w", table, err)
	}
	out := make(map[string]bool, len(cols))
	for _, c := range cols {
		out[c] = true
	}
	return out, nil
}
