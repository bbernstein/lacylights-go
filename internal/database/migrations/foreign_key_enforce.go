package migrations

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

// ForeignKeyEnforcementSettingKey is the settings row written (value
// "done") the first time EnforceForeignKeys leaves the database clean.
const ForeignKeyEnforcementSettingKey = "foreign_key_enforcement"

// maxCleanupPasses bounds the cleanup loop. Each pass removes one level of
// orphans (a deleted parent makes its children violations in the next pass).
const maxCleanupPasses = 10

// EnforceOptions customises EnforceForeignKeys. Zero values mean time.Now
// and VacuumInto.
type EnforceOptions struct {
	Now    func() time.Time
	Backup func(db *gorm.DB, destPath string) error
}

// ForeignKeyReport is what EnforceForeignKeys did. Map keys are
// "table.column". Enforce is true when the database has no remaining
// foreign-key violation, so the server may reconnect with enforcement on.
type ForeignKeyReport struct {
	Enforce       bool
	BackupPath    string
	RebuiltTables []string
	Deleted       map[string]int64
	Nulled        map[string]int64
	Unresolved    map[string]int64
}

// BackupPath names the pre-enforcement backup of dbPath taken at now:
// <dbPath>.pre-fk-<UTC 20060102T150405Z>.bak.
func BackupPath(dbPath string, now time.Time) string {
	return dbPath + ".pre-fk-" + now.UTC().Format("20060102T150405Z") + ".bak"
}

// VacuumInto writes a consistent copy of db to destPath with VACUUM INTO.
// It must not run inside a transaction, and destPath must not exist.
func VacuumInto(db *gorm.DB, destPath string) error {
	if err := db.Exec("VACUUM INTO ?", destPath).Error; err != nil {
		return fmt.Errorf("VACUUM INTO %s: %w", destPath, err)
	}
	return nil
}

// EnforceForeignKeys brings the database to the canonical foreign-key set
// with no violations, so that the caller can reconnect with enforcement on.
// It must run on a connection with foreign keys OFF.
//
// When a table rebuild or a violation cleanup is needed, it first writes a
// VACUUM INTO backup next to the database (unless the database is in memory
// or a backup already exists). Then, in one transaction, it normalizes the
// schema, deletes or NULLs violating rows, and writes the completion flag
// when nothing is left. A backup failure or any SQL error changes nothing
// and is returned with Enforce false. Unrepairable violations are not an
// error: they are returned in Unresolved, with Enforce false. In that case
// the transaction still commits the normalization and the repairs it could
// make (the backup holds the prior state); only the completion flag is not
// written.
func EnforceForeignKeys(db *gorm.DB, dbPath string, opts EnforceOptions) (ForeignKeyReport, error) {
	var report ForeignKeyReport
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Backup == nil {
		opts.Backup = VacuumInto
	}

	on, err := foreignKeysEnabled(db)
	if err != nil {
		return report, err
	}
	if on {
		return report, fmt.Errorf("enforce foreign keys: %w", errForeignKeysOn)
	}

	rebuild, err := TablesNeedingForeignKeyRebuild(db)
	if err != nil {
		return report, err
	}
	violations, err := foreignKeyViolations(db)
	if err != nil {
		return report, err
	}
	if len(rebuild) == 0 && len(violations) == 0 {
		if err := writeEnforcementFlag(db); err != nil {
			return report, err
		}
		report.Enforce = true
		return report, nil
	}

	backupPath, err := backupBeforeEnforcing(db, dbPath, opts)
	if err != nil {
		return report, fmt.Errorf("foreign-key backup failed: %w", err)
	}
	report.BackupPath = backupPath

	var (
		rebuilt                     []string
		deleted, nulled, unresolved map[string]int64
	)
	err = db.Transaction(func(tx *gorm.DB) error {
		var err error
		if rebuilt, err = NormalizeForeignKeys(tx); err != nil {
			return err
		}
		if deleted, nulled, unresolved, err = CleanupForeignKeyViolations(tx); err != nil {
			return err
		}
		if len(unresolved) == 0 {
			return writeEnforcementFlag(tx)
		}
		return nil
	})
	if err != nil {
		return report, err
	}

	report.RebuiltTables = rebuilt
	report.Deleted = deleted
	report.Nulled = nulled
	report.Unresolved = unresolved
	report.Enforce = len(unresolved) == 0
	return report, nil
}

// backupBeforeEnforcing writes the pre-enforcement backup and returns its
// path, or "" when none was taken (in-memory DB, or a backup already
// exists). The copy is written to <dest>.partial, synced, and renamed, so a
// crash never leaves a file that looks like a finished backup.
func backupBeforeEnforcing(db *gorm.DB, dbPath string, opts EnforceOptions) (string, error) {
	inMemory, err := IsInMemory(db)
	if err != nil {
		return "", err
	}
	if inMemory {
		return "", nil
	}

	existing, partials, err := existingBackups(dbPath)
	if err != nil {
		return "", err
	}
	if len(existing) > 0 {
		log.Printf("Foreign keys: existing backup %s kept; no new backup taken", existing[0])
		return "", nil
	}
	for _, p := range partials {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("remove stale partial backup: %w", err)
		}
	}

	dest := BackupPath(dbPath, opts.Now())
	partial := dest + ".partial"
	if err := writeBackup(db, partial, dest, opts.Backup); err != nil {
		_ = os.Remove(partial)
		return "", err
	}
	log.Printf("Foreign keys: backup written to %s", dest)
	return dest, nil
}

func writeBackup(db *gorm.DB, partial, dest string, backup func(*gorm.DB, string) error) error {
	// The backup holds password hashes and OAuth tokens. Create it empty
	// with mode 0600 first (VACUUM INTO accepts an empty destination), so it
	// is never readable by other local users, whatever the umask.
	f, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create backup: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("create backup: %w", err)
	}
	if err := backup(db, partial); err != nil {
		return err
	}
	f, err = os.Open(partial)
	if err != nil {
		return fmt.Errorf("open backup: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync backup: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close backup: %w", err)
	}
	if err := os.Rename(partial, dest); err != nil {
		return fmt.Errorf("rename backup: %w", err)
	}
	syncDir(filepath.Dir(dest))
	return nil
}

// syncDir makes a rename in dir durable. It is best effort: the backup is
// already complete under its final name, so a failure here is ignored.
func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// existingBackups lists, sorted, the finished <dbPath>.pre-fk-*.bak files
// and the leftover <dbPath>.pre-fk-*.bak.partial files.
func existingBackups(dbPath string) (finished, partials []string, err error) {
	dir, base := filepath.Split(dbPath)
	listDir := dir
	if listDir == "" {
		listDir = "."
	}
	entries, err := os.ReadDir(listDir)
	if err != nil {
		return nil, nil, fmt.Errorf("list backups: %w", err)
	}
	prefix := base + ".pre-fk-"
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, prefix) {
			continue
		}
		switch {
		case strings.HasSuffix(name, ".bak"):
			finished = append(finished, dir+name)
		case strings.HasSuffix(name, ".bak.partial"):
			partials = append(partials, dir+name)
		}
	}
	return finished, partials, nil
}

// IsInMemory reports whether db's main schema is an in-memory (or temp)
// database: PRAGMA database_list gives it an empty file name. The
// connection is checked, not the path, because PathFromURL strips
// ?mode=memory.
func IsInMemory(db *gorm.DB) (bool, error) {
	rows, err := db.Raw("PRAGMA database_list").Rows()
	if err != nil {
		return false, fmt.Errorf("read PRAGMA database_list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var seq int
		var name, file sql.NullString
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return false, fmt.Errorf("scan PRAGMA database_list: %w", err)
		}
		if name.String == "main" {
			return file.String == "", nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("read PRAGMA database_list: %w", err)
	}
	return false, errors.New("PRAGMA database_list has no main database")
}

// writeEnforcementFlag inserts the completion flag unless it is already
// there or the settings table does not exist.
func writeEnforcementFlag(db *gorm.DB) error {
	var tables int64
	if err := db.Raw(
		"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'settings'",
	).Scan(&tables).Error; err != nil {
		return fmt.Errorf("check settings table: %w", err)
	}
	if tables == 0 {
		return nil
	}
	var n int64
	if err := db.Raw("SELECT count(*) FROM settings WHERE key = ?", ForeignKeyEnforcementSettingKey).
		Scan(&n).Error; err != nil {
		return fmt.Errorf("read %s flag: %w", ForeignKeyEnforcementSettingKey, err)
	}
	if n > 0 {
		return nil
	}
	flag := models.Setting{ID: cuid.New(), Key: ForeignKeyEnforcementSettingKey, Value: "done"}
	if err := db.Create(&flag).Error; err != nil {
		return fmt.Errorf("write %s flag: %w", ForeignKeyEnforcementSettingKey, err)
	}
	return nil
}

// violationGroup is one (table, fkid) relation with violating rows.
type violationGroup struct {
	table  string
	fkid   int
	parent string
	count  int64
}

// foreignKeyViolations returns PRAGMA foreign_key_check grouped by (table,
// fkid), sorted.
func foreignKeyViolations(db *gorm.DB) ([]violationGroup, error) {
	rows, err := db.Raw("PRAGMA foreign_key_check").Rows()
	if err != nil {
		return nil, fmt.Errorf("PRAGMA foreign_key_check: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type key struct {
		table string
		fkid  int
	}
	groups := map[key]*violationGroup{}
	for rows.Next() {
		var table, parent sql.NullString
		var rowid sql.NullInt64
		var fkid int
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return nil, fmt.Errorf("scan foreign_key_check: %w", err)
		}
		k := key{table.String, fkid}
		g, ok := groups[k]
		if !ok {
			g = &violationGroup{table: table.String, fkid: fkid, parent: parent.String}
			groups[k] = g
		}
		g.count++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("PRAGMA foreign_key_check: %w", err)
	}

	out := make([]violationGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].table != out[j].table {
			return out[i].table < out[j].table
		}
		return out[i].fkid < out[j].fkid
	})
	return out, nil
}

// resolvedRelation is a violation group with its column(s) and the canonical
// cleanup that applies to it.
type resolvedRelation struct {
	table  string
	column string // "a,b" for a multi-column foreign key
	parent string
	action CleanupAction
}

func (r resolvedRelation) key() string { return r.table + "." + r.column }

// resolveRelation looks up g's columns and decides its cleanup action:
// Report unless it is a single-column canonical relation, and Report for
// SetNull on a NOT NULL column.
func resolveRelation(tx *gorm.DB, g violationGroup) (resolvedRelation, error) {
	var cols []string
	if err := tx.Raw(
		`SELECT "from" FROM pragma_foreign_key_list(?) WHERE id = ? ORDER BY seq`, g.table, g.fkid,
	).Scan(&cols).Error; err != nil {
		return resolvedRelation{}, fmt.Errorf("read foreign key %d of %s: %w", g.fkid, g.table, err)
	}
	rel := resolvedRelation{table: g.table, column: strings.Join(cols, ","), parent: g.parent, action: CleanupReport}
	if len(cols) != 1 {
		return rel, nil
	}
	for _, spec := range CanonicalForeignKeys {
		if spec.Table == g.table && spec.Column == cols[0] && spec.ParentTable == g.parent {
			rel.action = spec.Cleanup
			break
		}
	}
	if rel.action == CleanupSetNull {
		var notNull int
		if err := tx.Raw(
			"SELECT \"notnull\" FROM pragma_table_info(?) WHERE name = ?", g.table, cols[0],
		).Scan(&notNull).Error; err != nil {
			return rel, fmt.Errorf("read column %s.%s: %w", g.table, cols[0], err)
		}
		if notNull != 0 {
			rel.action = CleanupReport
		}
	}
	return rel, nil
}

// CleanupForeignKeyViolations deletes or NULLs rows that violate a canonical
// foreign key, per its Cleanup action, and reports what is left. It runs on
// the caller's transaction (tx) and repeats, up to 10 passes, because
// deleting a parent makes its children violations. Every statement is set
// based: it acts on all rows whose parent is missing, never by rowid.
func CleanupForeignKeyViolations(tx *gorm.DB) (deleted, nulled, unresolved map[string]int64, err error) {
	deleted = map[string]int64{}
	nulled = map[string]int64{}

	for pass := 0; pass < maxCleanupPasses; pass++ {
		groups, err := foreignKeyViolations(tx)
		if err != nil {
			return nil, nil, nil, err
		}
		actionable := 0
		var affected int64
		for _, g := range groups {
			rel, err := resolveRelation(tx, g)
			if err != nil {
				return nil, nil, nil, err
			}
			if rel.action == CleanupReport {
				continue
			}
			actionable++
			n, err := applyCleanup(tx, rel)
			if err != nil {
				return nil, nil, nil, err
			}
			affected += n
			if n == 0 {
				continue
			}
			if rel.action == CleanupDelete {
				deleted[rel.key()] += n
				log.Printf("Foreign keys: deleted %d row(s) from %s (%s.%s -> %s)",
					n, rel.table, rel.table, rel.column, rel.parent)
			} else {
				nulled[rel.key()] += n
				log.Printf("Foreign keys: set %s.%s to NULL in %d row(s) (missing %s)",
					rel.table, rel.column, n, rel.parent)
			}
		}
		if actionable == 0 || affected == 0 {
			break
		}
	}

	groups, err := foreignKeyViolations(tx)
	if err != nil {
		return nil, nil, nil, err
	}
	unresolved = map[string]int64{}
	for _, g := range groups {
		rel, err := resolveRelation(tx, g)
		if err != nil {
			return nil, nil, nil, err
		}
		unresolved[rel.key()] += g.count
	}
	return deleted, nulled, unresolved, nil
}

// applyCleanup runs rel's Delete or SetNull statement and returns the
// number of rows it changed.
func applyCleanup(tx *gorm.DB, rel resolvedRelation) (int64, error) {
	child, col, parent := quoteIdent(rel.table), quoteIdent(rel.column), quoteIdent(rel.parent)
	missing := fmt.Sprintf("%s.%s IS NOT NULL AND NOT EXISTS (SELECT 1 FROM %s p WHERE p.`id` = %s.%s)",
		child, col, parent, child, col)
	var stmt string
	if rel.action == CleanupDelete {
		stmt = fmt.Sprintf("DELETE FROM %s WHERE %s", child, missing)
	} else {
		stmt = fmt.Sprintf("UPDATE %s SET %s = NULL WHERE %s", child, col, missing)
	}
	res := tx.Exec(stmt)
	if res.Error != nil {
		return 0, fmt.Errorf("clean up %s: %w", rel.key(), res.Error)
	}
	return res.RowsAffected, nil
}
