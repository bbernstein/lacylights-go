package database

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestConnect_InMemory(t *testing.T) {
	// Reset global DB
	DB = nil

	cfg := Config{
		URL:         ":memory:",
		MaxIdleConn: 1,
		MaxOpenConn: 1,
		Debug:       false,
	}

	db, err := Connect(cfg)
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	if db == nil {
		t.Fatal("Expected non-nil db")
	}
	if DB == nil {
		t.Error("Expected global DB to be set")
	}

	// Verify we can query
	var result int
	if err := db.Raw("SELECT 1").Scan(&result).Error; err != nil {
		t.Errorf("Failed to query database: %v", err)
	}
	if result != 1 {
		t.Errorf("Expected 1, got %d", result)
	}

	// Cleanup
	err = Close()
	if err != nil {
		t.Errorf("Close failed: %v", err)
	}
}

func TestConnect_WithFilePrefix(t *testing.T) {
	// Reset global DB
	DB = nil

	// Create temp directory
	tmpDir, err := os.MkdirTemp("", "lacylights-db-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	dbPath := filepath.Join(tmpDir, "test.db")
	cfg := Config{
		URL:         "file:" + dbPath,
		MaxIdleConn: 1,
		MaxOpenConn: 1,
		Debug:       false,
	}

	db, err := Connect(cfg)
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	if db == nil {
		t.Fatal("Expected non-nil db")
	}

	// Verify file was created
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		t.Error("Expected database file to be created")
	}

	// Cleanup
	_ = Close()
}

func TestConnect_CreatesDirectory(t *testing.T) {
	// Reset global DB
	DB = nil

	// Create temp directory and add a nested path
	tmpDir, err := os.MkdirTemp("", "lacylights-db-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	nestedPath := filepath.Join(tmpDir, "nested", "dir", "test.db")
	cfg := Config{
		URL:         nestedPath,
		MaxIdleConn: 1,
		MaxOpenConn: 1,
		Debug:       false,
	}

	db, err := Connect(cfg)
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	if db == nil {
		t.Fatal("Expected non-nil db")
	}

	// Verify nested directory was created
	nestedDir := filepath.Dir(nestedPath)
	if _, err := os.Stat(nestedDir); os.IsNotExist(err) {
		t.Error("Expected nested directory to be created")
	}

	// Cleanup
	_ = Close()
}

func TestConnect_DebugMode(t *testing.T) {
	// Reset global DB
	DB = nil

	cfg := Config{
		URL:         ":memory:",
		MaxIdleConn: 1,
		MaxOpenConn: 1,
		Debug:       true, // Enable debug logging
	}

	db, err := Connect(cfg)
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	if db == nil {
		t.Fatal("Expected non-nil db")
	}

	// Cleanup
	_ = Close()
}

func TestClose_NilDB(t *testing.T) {
	// Reset global DB
	DB = nil

	// Close should not error when DB is nil
	err := Close()
	if err != nil {
		t.Errorf("Close with nil DB should not error: %v", err)
	}
}

func TestClose_AfterConnect(t *testing.T) {
	// Reset global DB
	DB = nil

	cfg := Config{
		URL:         ":memory:",
		MaxIdleConn: 1,
		MaxOpenConn: 1,
		Debug:       false,
	}

	_, err := Connect(cfg)
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}

	err = Close()
	if err != nil {
		t.Errorf("Close failed: %v", err)
	}
}

func TestConfig_Fields(t *testing.T) {
	cfg := Config{
		URL:         "test.db",
		MaxIdleConn: 5,
		MaxOpenConn: 10,
		Debug:       true,
	}

	if cfg.URL != "test.db" {
		t.Errorf("URL mismatch: got %s", cfg.URL)
	}
	if cfg.MaxIdleConn != 5 {
		t.Errorf("MaxIdleConn mismatch: got %d", cfg.MaxIdleConn)
	}
	if cfg.MaxOpenConn != 10 {
		t.Errorf("MaxOpenConn mismatch: got %d", cfg.MaxOpenConn)
	}
	if !cfg.Debug {
		t.Error("Debug should be true")
	}
}

func TestBuildDSN_UsesPragmaSyntax(t *testing.T) {
	got := buildDSN("/data/lacylights.db")
	want := "/data/lacylights.db?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"
	if got != want {
		t.Fatalf("buildDSN = %q, want %q", got, want)
	}
	for _, dead := range []string{"_journal_mode=", "_synchronous=", "_busy_timeout=", "foreign_keys"} {
		if strings.Contains(got, dead) {
			t.Errorf("DSN must not contain %q: %s", dead, got)
		}
	}
}

func TestBuildDSN_ExistingQueryParamsKept(t *testing.T) {
	got := buildDSN("./x.db?cache=shared")
	want := "./x.db?cache=shared&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"
	if got != want {
		t.Fatalf("buildDSN = %q, want %q", got, want)
	}
	if strings.Count(got, "?") != 1 {
		t.Errorf("DSN must have exactly one '?': %s", got)
	}
}

// TestConnect_FileDB_AppliesPragmas opens a real file database and reads the
// pragmas back. Only journal_mode distinguishes the new DSN from the old
// (ignored) mattn-style params: synchronous=2 and busy_timeout=5000 are what
// glebarez/sqlite reports even without DSN params, so those assertions are
// regression guards and TestBuildDSN_UsesPragmaSyntax pins the DSN itself.
func TestConnect_FileDB_AppliesPragmas(t *testing.T) {
	DB = nil
	path := filepath.Join(t.TempDir(), "pragmas.db")
	db, err := Connect(Config{URL: "file:" + path, MaxIdleConn: 1, MaxOpenConn: 1})
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	t.Cleanup(func() { _ = Close() })

	var journalMode string
	if err := db.Raw("PRAGMA journal_mode").Scan(&journalMode).Error; err != nil {
		t.Fatalf("PRAGMA journal_mode failed: %v", err)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want %q", journalMode, "wal")
	}

	var synchronous int
	if err := db.Raw("PRAGMA synchronous").Scan(&synchronous).Error; err != nil {
		t.Fatalf("PRAGMA synchronous failed: %v", err)
	}
	if synchronous != 2 {
		t.Errorf("synchronous = %d, want 2 (FULL)", synchronous)
	}

	var busyTimeout int
	if err := db.Raw("PRAGMA busy_timeout").Scan(&busyTimeout).Error; err != nil {
		t.Fatalf("PRAGMA busy_timeout failed: %v", err)
	}
	if busyTimeout != 5000 {
		t.Errorf("busy_timeout = %d, want 5000", busyTimeout)
	}

	var foreignKeys int
	if err := db.Raw("PRAGMA foreign_keys").Scan(&foreignKeys).Error; err != nil {
		t.Fatalf("PRAGMA foreign_keys failed: %v", err)
	}
	if foreignKeys != 0 {
		t.Errorf("foreign_keys = %d, want 0 (FK enforcement is not enabled in FK1)", foreignKeys)
	}
}

func TestConnectionDSN_ForeignKeysOff(t *testing.T) {
	got := connectionDSN("/d/x.db", false)
	want := buildDSN("/d/x.db") + "&_txlock=immediate"
	if got != want {
		t.Fatalf("connectionDSN(false) = %q, want %q", got, want)
	}
}

func TestConnectionDSN_ForeignKeysOn(t *testing.T) {
	got := connectionDSN("/d/x.db", true)
	want := buildDSN("/d/x.db") + "&_txlock=immediate&_pragma=foreign_keys(1)"
	if got != want {
		t.Fatalf("connectionDSN(true) = %q, want %q", got, want)
	}
	withQuery := connectionDSN("./x.db?cache=shared", true)
	if strings.Count(withQuery, "?") != 1 {
		t.Errorf("DSN must have exactly one '?': %s", withQuery)
	}
}

func TestConnectionDSN_URLForeignKeysPragmaOverriddenWhenOff(t *testing.T) {
	for _, url := range []string{
		"./x.db?_pragma=foreign_keys(1)",
		"./x.db?_pragma=FOREIGN_KEYS(1)",
	} {
		got := connectionDSN(url, false)
		if !strings.HasSuffix(got, "&_pragma=foreign_keys(0)") {
			t.Errorf("connectionDSN(%q, false) = %q, want a trailing _pragma=foreign_keys(0)", url, got)
		}
	}
	got := connectionDSN("./x.db?_pragma=foreign_keys(0)", true)
	if !strings.HasSuffix(got, "&_pragma=foreign_keys(1)") {
		t.Errorf("connectionDSN(true) = %q, want a trailing _pragma=foreign_keys(1)", got)
	}
}

func TestConnect_URLTurnsForeignKeysOn_ConnectionStaysOff(t *testing.T) {
	DB = nil
	path := filepath.Join(t.TempDir(), "fk-url.db")
	db, err := Connect(Config{URL: "file:" + path + "?_pragma=foreign_keys(1)", MaxIdleConn: 1, MaxOpenConn: 1})
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	t.Cleanup(func() { _ = Close() })

	if v := foreignKeysPragma(t, db); v != 0 {
		t.Fatalf("foreign_keys = %d, want 0 (Config.ForeignKeys is false)", v)
	}
}

func TestMentionsForeignKeys_DecodesQuery(t *testing.T) {
	cases := map[string]bool{
		"./x.db":                                   false,
		"./x.db?cache=shared":                      false,
		"./x.db?_pragma=busy_timeout(1)":           false,
		"./x.db?_pragma=foreign_keys(1)":           true,
		"./x.db?_pragma=foreign%5Fkeys(1)":         true,
		"./x.db?_pragma=%66oreign_keys(1)":         true,
		"./x.db?%5Fpragma=%66oreign%5Fkeys(1)":     true,
		"./x.db?_pragma=FOREIGN%5FKEYS(1)":         true,
		"./x.db?_pragma=%66oreign_keys(1)&bad=%zz": true,  // ParseQuery keeps the good pairs
		"./x.db?_pragma=busy_timeout(1)&bad=%zz":   false, // bad escape: the driver refuses the URL
	}
	for dbPath, want := range cases {
		if got := mentionsForeignKeys(dbPath); got != want {
			t.Errorf("mentionsForeignKeys(%q) = %v, want %v", dbPath, got, want)
		}
	}
}

func TestConnectionDSN_EncodedForeignKeysPragmaOverriddenWhenOff(t *testing.T) {
	for _, url := range []string{
		"./x.db?_pragma=foreign%5Fkeys(1)",
		"./x.db?_pragma=%66oreign_keys(1)",
		"./x.db?%5Fpragma=%66oreign%5Fkeys(1)",
	} {
		got := connectionDSN(url, false)
		if !strings.HasSuffix(got, "&_pragma=foreign_keys(0)") {
			t.Errorf("connectionDSN(%q, false) = %q, want a trailing _pragma=foreign_keys(0)", url, got)
		}
	}
}

func TestConnect_EncodedURLTurnsForeignKeysOn_ConnectionStaysOff(t *testing.T) {
	DB = nil
	path := filepath.Join(t.TempDir(), "fk-encoded-url.db")
	db, err := Connect(Config{URL: "file:" + path + "?_pragma=%66oreign%5Fkeys(1)", MaxIdleConn: 1, MaxOpenConn: 1})
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	t.Cleanup(func() { _ = Close() })
	if v := foreignKeysPragma(t, db); v != 0 {
		t.Fatalf("foreign_keys = %d, want 0 (Config.ForeignKeys is false; the URL's encoded pragma must be overridden)", v)
	}
}

func TestTimeFormatSkipsTxLock(t *testing.T) {
	cases := map[string]bool{
		"./x.db":                                      false,
		"./x.db?_pragma=foreign_keys(1)":              false,
		"./x.db?_time_format=sqlite":                  true,
		"./x.db?_txlock=deferred&_time_format=sqlite": true,
		"./x.db?_time_format=":                        false,
		"./x.db?_time_format=%zz":                     false, // bad escape: the driver refuses the URL
	}
	for dbPath, want := range cases {
		if got := timeFormatSkipsTxLock(dbPath); got != want {
			t.Errorf("timeFormatSkipsTxLock(%q) = %v, want %v", dbPath, got, want)
		}
	}
}

func TestConnect_TimeFormatURL_LogsTxLockWarning(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	connect := func(query string) string {
		t.Helper()
		buf.Reset()
		DB = nil
		path := filepath.Join(t.TempDir(), "tf.db")
		if _, err := Connect(Config{URL: "file:" + path + query, MaxIdleConn: 1, MaxOpenConn: 1}); err != nil {
			t.Fatalf("Connect(%q) failed: %v", query, err)
		}
		_ = Close()
		return buf.String()
	}

	if out := connect("?_time_format=sqlite"); !strings.Contains(out, "WARNING: DATABASE_URL sets _time_format") {
		t.Errorf("log = %q, want the _time_format WARNING", out)
	}
	if out := connect(""); strings.Contains(out, "WARNING") {
		t.Errorf("log = %q, want no WARNING for a plain URL", out)
	}
}

// insertOrphanChild creates a parent/child pair of tables with a declared
// foreign key and inserts a child row whose parent does not exist.
func insertOrphanChild(t *testing.T, db *gorm.DB) error {
	t.Helper()
	if err := db.Exec("CREATE TABLE p (id TEXT PRIMARY KEY)").Error; err != nil {
		t.Fatalf("create p: %v", err)
	}
	if err := db.Exec("CREATE TABLE c (id TEXT PRIMARY KEY, p_id TEXT REFERENCES p(id))").Error; err != nil {
		t.Fatalf("create c: %v", err)
	}
	return db.Exec("INSERT INTO c VALUES('c1','missing')").Error
}

func foreignKeysPragma(t *testing.T, db *gorm.DB) int {
	t.Helper()
	var v int
	if err := db.Raw("PRAGMA foreign_keys").Scan(&v).Error; err != nil {
		t.Fatalf("PRAGMA foreign_keys failed: %v", err)
	}
	return v
}

func TestConnect_ForeignKeysEnabled_PragmaIsOn(t *testing.T) {
	DB = nil
	path := filepath.Join(t.TempDir(), "fk-on.db")
	db, err := Connect(Config{URL: "file:" + path, MaxIdleConn: 1, MaxOpenConn: 1, ForeignKeys: true})
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	t.Cleanup(func() { _ = Close() })

	if v := foreignKeysPragma(t, db); v != 1 {
		t.Fatalf("foreign_keys = %d, want 1", v)
	}
	err = insertOrphanChild(t, db)
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Fatalf("orphan insert error = %v, want FOREIGN KEY constraint failed", err)
	}
}

func TestConnect_ForeignKeysDefaultOff(t *testing.T) {
	DB = nil
	path := filepath.Join(t.TempDir(), "fk-off.db")
	db, err := Connect(Config{URL: "file:" + path, MaxIdleConn: 1, MaxOpenConn: 1})
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	t.Cleanup(func() { _ = Close() })

	if v := foreignKeysPragma(t, db); v != 0 {
		t.Fatalf("foreign_keys = %d, want 0", v)
	}
	if err := insertOrphanChild(t, db); err != nil {
		t.Fatalf("orphan insert with FKs off failed: %v", err)
	}
}

// TestConnect_TxLockImmediate_NoBusySnapshot reproduces go#136. In WAL mode a
// deferred transaction that reads first holds a read snapshot; if another
// connection commits a write before the transaction's own first write, that
// write fails with SQLITE_BUSY (BUSY_SNAPSHOT) and busy_timeout cannot help.
// With _txlock=immediate the transaction takes the write lock at BEGIN, so the
// other writer waits (busy_timeout) instead, and both writes succeed.
func TestConnect_TxLockImmediate_NoBusySnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "txlock.db")
	open := func() *gorm.DB {
		db, err := gorm.Open(sqlite.Open(connectionDSN(path, false)), &gorm.Config{})
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatalf("sql.DB: %v", err)
		}
		t.Cleanup(func() { _ = sqlDB.Close() })
		return db
	}
	a := open()
	b := open()
	if err := a.Exec("CREATE TABLE t (x INTEGER)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}

	txA := a.Begin()
	if txA.Error != nil {
		t.Fatalf("begin: %v", txA.Error)
	}
	committed := false
	t.Cleanup(func() {
		if !committed {
			txA.Rollback()
		}
	})
	var n int64
	// Scan is required: Raw alone never runs the query, so the deferred
	// transaction would never take its read snapshot.
	if err := txA.Raw("SELECT COUNT(*) FROM t").Scan(&n).Error; err != nil {
		t.Fatalf("txA read: %v", err)
	}

	bDone := make(chan error, 1)
	go func() { bDone <- b.Exec("INSERT INTO t VALUES (1)").Error }()

	select {
	case err := <-bDone:
		t.Fatalf("B's insert finished while txA was open (err=%v); want it blocked by txA's immediate lock", err)
	case <-time.After(300 * time.Millisecond):
	}

	if err := txA.Exec("INSERT INTO t VALUES (2)").Error; err != nil {
		t.Fatalf("txA insert: %v", err)
	}
	if err := txA.Commit().Error; err != nil {
		t.Fatalf("txA commit: %v", err)
	}
	committed = true

	select {
	case err := <-bDone:
		if err != nil {
			t.Fatalf("B insert: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("B's insert did not finish after txA committed")
	}

	if err := a.Raw("SELECT COUNT(*) FROM t").Scan(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 2 {
		t.Fatalf("COUNT(*) = %d, want 2", n)
	}
}

func TestPathFromURL(t *testing.T) {
	cases := map[string]string{
		"file:./lacylights.db":    "./lacylights.db",
		"file:/a/b.db?_pragma=x":  "/a/b.db",
		"/data/x.db?cache=shared": "/data/x.db",
		":memory:":                ":memory:",
	}
	for in, want := range cases {
		if got := PathFromURL(in); got != want {
			t.Errorf("PathFromURL(%q) = %q, want %q", in, got, want)
		}
	}
}
