package migrations

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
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
	// Tainted maps each purged project whose orphan rows were all kept
	// (see projectTaint) to the number of rows of its subtree that cleanup
	// kept. The count includes rows that are not violations: the rows a
	// kept fixture or look owns (instance channels, values), and rows of
	// another project that a Delete relation ties to it (a live look's
	// value on a kept fixture). A row in the subtrees of two tainted
	// projects counts once for each. Only the violating rows are in
	// Unresolved, so the two totals differ.
	Tainted map[string]int64
}

// BackupDirName is the folder, in the directory that holds the database
// file, where the pre-enforcement backups are written. The folder holds full
// database copies (password hashes, tokens), so it is git-ignored and created
// 0700.
//
// Platform updaters must keep this folder, and the database's -wal, -shm and
// -journal files, when they replace the backend. (A v0.6.0 or older server
// that is killed mid-write can leave a -journal file, which SQLite needs to
// repair the database.)
//
//   - rpi: on a standard Pi the updater keeps all of them, on v0.2.20 too. The
//     backend runs in /opt/lacylights/backend, with the database in
//     backend/prisma, and a backend update deletes only
//     /opt/lacylights/repos/lacylights-go. A lacylights.db directly in that
//     folder is not a standard setup: there, v0.2.20 keeps -wal and -shm but
//     not backups or -journal, and releases after v0.2.20 keep all of them
//     (lacylights-rpi#76).
//   - mac app: v1.4.0 and later keep all of them (lacylights-mac#54).
//     Installed mac apps older than that keep none of them. The mac app does
//     not bundle this server: whatever its own version, it downloads each new
//     go release, so a fixed mac release protects only the users who install
//     it.
//
// The mitigation for mac is to release mac v1.4.0 before go v0.7.0 (the first
// release with this code), and, before the go release after that (the first
// newer release whose install can delete the backups), to have the frontend
// show users of older mac apps an "update the mac app first" banner
// (lacylights-fe#223). The banner does not cover everyone. For example, it
// cannot help a user who switches from v0.7.0 back to an older go version
// before it ships, or who installs that frontend and the next go release in
// one step. It also comes too late for a user whose v0.6.0 or older server was
// force-killed mid-write and who then installs v0.7.0 with a mac app older
// than v1.4.0: that install deletes a leftover -journal file before v0.7.0
// opens the database.
const BackupDirName = "backups"

// KeepBackups is how many pre-enforcement backups of one database are kept.
// After a boot that wrote a new backup commits its changes, older ones beyond
// this count are deleted.
const KeepBackups = 3

// removeOldBackup deletes a backup (one beyond KeepBackups, or the unused
// backup of a boot that rolled back). It is a variable so
// that a test can make the deletion fail.
var removeOldBackup = os.Remove

// BackupDir is the folder that holds dbPath's pre-enforcement backups:
// <dir of dbPath>/backups.
func BackupDir(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), BackupDirName)
}

// BackupPath names the pre-enforcement backup of dbPath taken at now:
// <dir of dbPath>/backups/<base of dbPath>.pre-fk-<UTC 20060102T150405Z>.bak.
func BackupPath(dbPath string, now time.Time) string {
	return filepath.Join(BackupDir(dbPath), filepath.Base(dbPath)+".pre-fk-"+now.UTC().Format("20060102T150405Z")+".bak")
}

// VacuumInto writes a consistent copy of db to destPath with VACUUM INTO.
// It must not run inside a transaction, and destPath must not exist or must
// be an empty file. writeBackup pre-creates an empty destPath with mode 0600
// so that the copy, which holds password hashes and session tokens, is never
// readable by other users; VACUUM INTO writes into that file and keeps the
// mode.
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
// When this run will change data (a table rebuild, or violating rows it can
// delete or NULL), it first writes a new VACUUM INTO backup to the backups
// folder next to the database, even when older backups exist. After the
// transaction commits it keeps only the newest KeepBackups of them; if the
// transaction rolls back, nothing changed, so the new backup is removed and
// older ones are left alone. No backup is taken when the
// database is in memory or when nothing will change (for example, only
// unrepairable violations are left). Then, in one transaction, it
// normalizes the schema, deletes or NULLs violating rows, and writes the
// completion flag when nothing is left. A backup failure or any SQL error
// changes nothing and is returned with Enforce false. Unrepairable violations are not an
// error: they are returned in Unresolved, with Enforce false. They include
// every row of a purged project that another project still uses through a
// relation cleanup only reports; those projects are listed in Tainted (see
// projectTaint). In that case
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

	willChange := len(rebuild) > 0
	if !willChange {
		if willChange, err = anyRepairable(db, violations); err != nil {
			return report, err
		}
	}
	if willChange {
		backupPath, err := backupBeforeEnforcing(db, dbPath, opts)
		if err != nil {
			return report, fmt.Errorf("foreign-key backup failed: %w", err)
		}
		report.BackupPath = backupPath
	}

	var (
		rebuilt []string
		cleaned cleanupResult
	)
	err = db.Transaction(func(tx *gorm.DB) error {
		var err error
		if rebuilt, err = NormalizeForeignKeys(tx); err != nil {
			return err
		}
		if cleaned, err = cleanupForeignKeyViolations(tx); err != nil {
			return err
		}
		if len(cleaned.unresolved) == 0 {
			return writeEnforcementFlag(tx)
		}
		return nil
	})
	if err != nil {
		// The transaction rolled back, so the database still matches the
		// backup just written. Remove that copy, and prune nothing, so a
		// boot that fails the same way every time neither fills the disk
		// nor pushes older backups out of the newest-KeepBackups window.
		discardBackup(report.BackupPath)
		report.BackupPath = ""
		return report, err
	}
	if report.BackupPath != "" {
		pruneBackups(dbPath, report.BackupPath)
	}

	report.RebuiltTables = rebuilt
	report.Deleted = cleaned.deleted
	report.Nulled = cleaned.nulled
	report.Unresolved = cleaned.unresolved
	report.Tainted = cleaned.tainted
	report.Enforce = len(cleaned.unresolved) == 0
	return report, nil
}

// anyRepairable reports whether cleanup would delete or NULL any row of
// violations. It is only asked when no table needs a rebuild, so the schema
// is already canonical and each relation resolves as it will in cleanup.
// It uses cleanup's own condition and the same project taint, so rows that
// cleanup keeps (a parent a Report child still uses, or any row of a tainted
// purged project) do not count. It runs in its own transaction because the
// taint lives in a temporary table, which belongs to one connection. Under
// `_txlock=immediate` that transaction takes the write lock at BEGIN even
// though the check changes no data. This is accepted: it runs once, during
// startup, before anything else uses the database.
func anyRepairable(db *gorm.DB, violations []violationGroup) (bool, error) {
	var found bool
	err := db.Transaction(func(tx *gorm.DB) error {
		taint, err := computeProjectTaint(tx)
		if err != nil {
			return err
		}
		defer taint.drop(tx)
		found, err = anyRepairableRow(tx, violations, taint.keepTables)
		return err
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

func anyRepairableRow(tx *gorm.DB, violations []violationGroup, keep map[string]bool) (bool, error) {
	for _, g := range violations {
		rel, err := resolveRelation(tx, g)
		if err != nil {
			return false, err
		}
		if rel.action == CleanupReport {
			continue
		}
		where, err := cleanupWhere(tx, rel, keep)
		if err != nil {
			return false, err
		}
		var found bool
		if err := tx.Raw(fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM %s WHERE %s)",
			quoteIdent(rel.table), where)).Scan(&found).Error; err != nil {
			return false, fmt.Errorf("check %s: %w", rel.key(), err)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// backupBeforeEnforcing writes a new pre-enforcement backup to
// BackupDir(dbPath) and returns its path, or "" for an in-memory database.
// The copy is written to <dest>.partial, synced, and renamed, so a crash
// never leaves a file that looks like a finished backup. It does not prune:
// EnforceForeignKeys prunes older backups only after its transaction commits.
func backupBeforeEnforcing(db *gorm.DB, dbPath string, opts EnforceOptions) (string, error) {
	inMemory, err := IsInMemory(db)
	if err != nil {
		return "", err
	}
	if inMemory {
		return "", nil
	}

	if err := os.MkdirAll(BackupDir(dbPath), 0o700); err != nil {
		return "", fmt.Errorf("create backup folder: %w", err)
	}
	_, partials, err := existingBackups(dbPath)
	if err != nil {
		return "", err
	}
	for _, p := range partials {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("remove stale partial backup: %w", err)
		}
	}

	// Two backups in the same second get distinct names: the later one
	// moves forward a second, so the name order stays the time order.
	now := opts.Now()
	dest := BackupPath(dbPath, now)
	for {
		// Any Lstat error ends the search: a missing name is free, and
		// another error makes writeBackup fail with its own message.
		if _, err := os.Lstat(dest); err != nil {
			break
		}
		now = now.Add(time.Second)
		dest = BackupPath(dbPath, now)
	}
	partial := dest + ".partial"
	if err := writeBackup(db, partial, dest, opts.Backup); err != nil {
		_ = os.Remove(partial)
		return "", err
	}
	log.Printf("Foreign keys: backup written to %s", dest)
	return dest, nil
}

// discardBackup removes the backup of a boot whose transaction rolled back.
// A failure is only logged: the extra copy is harmless.
func discardBackup(path string) {
	if path == "" {
		return
	}
	if err := removeOldBackup(path); err != nil {
		log.Printf("Foreign keys: could not remove unused backup %s: %v", path, err)
		return
	}
	log.Printf("Foreign keys: removed unused backup %s (nothing was changed)", path)
}

// pruneBackups keeps the backup just written (keep) and the newest
// KeepBackups-1 other finished backups of dbPath, and deletes the rest. It
// touches only files named like a backup of this database. keep is never
// deleted, even when a wrong clock (a Raspberry Pi has no RTC) gives it an
// older name than the backups already there.
func pruneBackups(dbPath, keep string) {
	finished, _, err := existingBackups(dbPath)
	if err != nil {
		log.Printf("Foreign keys: could not list old backups: %v", err)
		return
	}
	others := make([]string, 0, len(finished))
	for _, f := range finished {
		if f != keep {
			others = append(others, f)
		}
	}
	if len(others) < KeepBackups {
		return
	}
	for _, old := range others[:len(others)-(KeepBackups-1)] {
		if err := removeOldBackup(old); err != nil {
			log.Printf("Foreign keys: could not remove old backup %s: %v", old, err)
			continue
		}
		log.Printf("Foreign keys: removed old backup %s (keeping the newest %d)", old, KeepBackups)
	}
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

// existingBackups lists, oldest first, the finished backups of dbPath in
// BackupDir(dbPath) and the leftover .partial files. Only names of the form
// <base>.pre-fk-<UTC 20060102T150405Z>.bak[.partial] count; the UTC stamp
// makes name order the time order. A missing folder means no backups.
func existingBackups(dbPath string) (finished, partials []string, err error) {
	dir := BackupDir(dbPath)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("list backups: %w", err)
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(filepath.Base(dbPath)) +
		`\.pre-fk-[0-9]{8}T[0-9]{6}Z\.bak(\.partial)?$`)
	for _, e := range entries {
		name := e.Name()
		m := re.FindStringSubmatch(name)
		if e.IsDir() || m == nil {
			continue
		}
		if m[1] == "" {
			finished = append(finished, filepath.Join(dir, name))
		} else {
			partials = append(partials, filepath.Join(dir, name))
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

// resolveRelation looks up g's columns and decides its cleanup action (see
// relationAction).
func resolveRelation(tx *gorm.DB, g violationGroup) (resolvedRelation, error) {
	var cols []string
	if err := tx.Raw(
		`SELECT "from" FROM pragma_foreign_key_list(?) WHERE id = ? ORDER BY seq`, g.table, g.fkid,
	).Scan(&cols).Error; err != nil {
		return resolvedRelation{}, fmt.Errorf("read foreign key %d of %s: %w", g.fkid, g.table, err)
	}
	action, err := relationAction(tx, g.table, cols, g.parent)
	if err != nil {
		return resolvedRelation{}, err
	}
	return resolvedRelation{table: g.table, column: strings.Join(cols, ","), parent: g.parent, action: action}, nil
}

// relationAction is the cleanup action for the foreign key of table on cols
// that references parent: Report unless it is a single-column canonical
// relation, and Report for SetNull on a NOT NULL column.
func relationAction(tx *gorm.DB, table string, cols []string, parent string) (CleanupAction, error) {
	if len(cols) != 1 {
		return CleanupReport, nil
	}
	action := CleanupReport
	for _, spec := range CanonicalForeignKeys {
		if spec.Table == table && spec.Column == cols[0] && spec.ParentTable == parent {
			action = spec.Cleanup
			break
		}
	}
	if action == CleanupSetNull {
		var notNull int
		if err := tx.Raw(
			"SELECT \"notnull\" FROM pragma_table_info(?) WHERE name = ?", table, cols[0],
		).Scan(&notNull).Error; err != nil {
			return action, fmt.Errorf("read column %s.%s: %w", table, cols[0], err)
		}
		if notNull != 0 {
			action = CleanupReport
		}
	}
	return action, nil
}

// reportedReferenceGuards returns one SQL condition per foreign key into
// parent whose violations cleanup only reports (for example cues.look_id ->
// looks). Each condition is true when no row of that child table uses the
// parent row, which the outer statement names by its table name.
//
// A CleanupDelete on parent ANDs these in, so cleanup never deletes a row
// that a Report child still uses: deleting it would turn that child into a
// violation cleanup cannot fix. The kept row stays a violation and is
// reported, so the boot stays FK-off. When the Report child belongs to
// another project (a live cue that uses a look of a purged project),
// projectTaint also keeps the rest of the purged project, so the kept look
// keeps its values and fixtures.
func reportedReferenceGuards(tx *gorm.DB, parent string) ([]string, error) {
	type fkColumn struct {
		Child string
		Fkid  int
		From  string
		To    sql.NullString
	}
	var refs []fkColumn
	if err := tx.Raw(`SELECT m.name AS child, f.id AS fkid, f."from" AS "from", f."to" AS "to"
		FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f
		WHERE m.type = 'table' AND f."table" = ?
		ORDER BY m.name, f.id, f.seq`, parent).Scan(&refs).Error; err != nil {
		return nil, fmt.Errorf("read foreign keys into %s: %w", parent, err)
	}

	var guards []string
	for i := 0; i < len(refs); {
		j := i
		var cols, match []string
		for ; j < len(refs) && refs[j].Child == refs[i].Child && refs[j].Fkid == refs[i].Fkid; j++ {
			to := refs[j].To.String
			if to == "" {
				to = "id" // every canonical parent key is id
			}
			cols = append(cols, refs[j].From)
			match = append(match, fmt.Sprintf("r.%s = %s.%s",
				quoteIdent(refs[j].From), quoteIdent(parent), quoteIdent(to)))
		}
		action, err := relationAction(tx, refs[i].Child, cols, parent)
		if err != nil {
			return nil, err
		}
		if action == CleanupReport {
			guards = append(guards, fmt.Sprintf("NOT EXISTS (SELECT 1 FROM %s r WHERE %s)",
				quoteIdent(refs[i].Child), strings.Join(match, " AND ")))
		}
		i = j
	}
	return guards, nil
}

// CleanupForeignKeyViolations deletes or NULLs rows that violate a canonical
// foreign key, per its Cleanup action, and reports what is left. It runs on
// the caller's transaction (tx) and repeats, up to 10 passes, because
// deleting a parent makes its children violations. Every statement is set
// based: it acts on all rows whose parent is missing. A Delete skips rows
// that a Report child still uses, and every row of a tainted purged project
// (see projectTaint); those rows stay and are reported as unresolved.
//
// tx must be a transaction on a connection with foreign keys OFF, as
// EnforceForeignKeys provides: with them on, a Delete would fire ON DELETE
// CASCADE and remove rows the taint rule keeps, so that case is an error.
// The taint list is a temp table, which exists only on the transaction's
// own connection. Tainted projects are logged; only EnforceForeignKeys
// returns their counts (ForeignKeyReport.Tainted).
func CleanupForeignKeyViolations(tx *gorm.DB) (deleted, nulled, unresolved map[string]int64, err error) {
	on, err := foreignKeysEnabled(tx)
	if err != nil {
		return nil, nil, nil, err
	}
	if on {
		return nil, nil, nil, fmt.Errorf("clean up foreign-key violations: %w", errForeignKeysOn)
	}
	res, err := cleanupForeignKeyViolations(tx)
	return res.deleted, res.nulled, res.unresolved, err
}

// cleanupResult is what cleanupForeignKeyViolations did. tainted maps each
// tainted purged project id to the number of rows of its subtree that were
// kept (see ForeignKeyReport.Tainted).
type cleanupResult struct {
	deleted, nulled, unresolved, tainted map[string]int64
}

func cleanupForeignKeyViolations(tx *gorm.DB) (cleanupResult, error) {
	taint, err := computeProjectTaint(tx)
	if err != nil {
		return cleanupResult{}, err
	}
	defer taint.drop(tx)
	for _, id := range sortedKeys(taint.tainted) {
		log.Printf("Foreign keys: kept all %d orphan row(s) of purged project %s: rows of other projects still use them through a relation cleanup only reports",
			taint.tainted[id], id)
	}

	deleted, nulled, unresolved, err := cleanupPasses(tx, taint.keepTables)
	if err != nil {
		return cleanupResult{}, err
	}
	return cleanupResult{deleted: deleted, nulled: nulled, unresolved: unresolved, tainted: taint.tainted}, nil
}

func cleanupPasses(tx *gorm.DB, keep map[string]bool) (deleted, nulled, unresolved map[string]int64, err error) {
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
			n, err := applyCleanup(tx, rel, keep)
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

// cleanupWhere is the condition that selects the rows of rel.table that
// rel's Delete or SetNull statement changes: rows whose parent is missing,
// and for a Delete only rows that no Report child still uses (see
// reportedReferenceGuards) and that belong to no tainted purged project
// (keep names the tables that have such rows; see projectTaint).
//
// The tainted-project exclusion covers Deletes only. That is complete
// because no SetNull relation has its child table in a project subtree:
// the canonical SetNull columns are on user_groups, projects, sessions
// and devices. TestCanonicalForeignKeys_NoSetNullInProjectSubtree pins
// this; a SetNull added on a project-owned table must extend the
// exclusion first.
func cleanupWhere(tx *gorm.DB, rel resolvedRelation, keep map[string]bool) (string, error) {
	child, col, parent := quoteIdent(rel.table), quoteIdent(rel.column), quoteIdent(rel.parent)
	where := fmt.Sprintf("%s.%s IS NOT NULL AND NOT EXISTS (SELECT 1 FROM %s p WHERE p.`id` = %s.%s)",
		child, col, parent, child, col)
	if rel.action != CleanupDelete {
		return where, nil
	}
	guards, err := reportedReferenceGuards(tx, rel.table)
	if err != nil {
		return "", err
	}
	for _, g := range guards {
		where += " AND " + g
	}
	if keep[rel.table] {
		where += fmt.Sprintf(" AND %s.rowid NOT IN (SELECT rid FROM temp.%s WHERE tbl = %s)",
			child, taintKeepTable, sqlString(rel.table))
	}
	return where, nil
}

// applyCleanup runs rel's Delete or SetNull statement and returns the
// number of rows it changed.
func applyCleanup(tx *gorm.DB, rel resolvedRelation, keep map[string]bool) (int64, error) {
	where, err := cleanupWhere(tx, rel, keep)
	if err != nil {
		return 0, err
	}
	child, col := quoteIdent(rel.table), quoteIdent(rel.column)
	var stmt string
	if rel.action == CleanupDelete {
		stmt = fmt.Sprintf("DELETE FROM %s WHERE %s", child, where)
	} else {
		stmt = fmt.Sprintf("UPDATE %s SET %s = NULL WHERE %s", child, col, where)
	}
	res := tx.Exec(stmt)
	if res.Error != nil {
		return 0, fmt.Errorf("clean up %s: %w", rel.key(), res.Error)
	}
	return res.RowsAffected, nil
}
