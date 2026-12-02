// Package database provides database connection and management.
package database

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/glebarez/sqlite" // Pure Go SQLite driver (no CGO required)
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// DB is the global database connection.
var DB *gorm.DB

// Config holds database configuration.
type Config struct {
	URL         string
	MaxIdleConn int
	MaxOpenConn int
	Debug       bool
	// ForeignKeys turns on SQLite foreign key enforcement for every pooled
	// connection. The zero value leaves it OFF, which schema migrations and
	// table rebuilds need (see connectionDSN).
	ForeignKeys bool
}

// Connect establishes a connection to the database.
func Connect(cfg Config) (*gorm.DB, error) {
	// Parse the DATABASE_URL (format: "file:./path/to/db" or just path)
	dbPath := strings.TrimPrefix(cfg.URL, "file:")

	// Ensure the directory exists
	dir := filepath.Dir(dbPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, fmt.Errorf("failed to create database directory: %w", err)
		}
	}

	// Configure GORM logger
	var logLevel logger.LogLevel
	if cfg.Debug {
		logLevel = logger.Info
	} else {
		logLevel = logger.Silent
	}

	gormLogger := logger.New(
		log.New(os.Stdout, "\r\n", log.LstdFlags),
		logger.Config{
			SlowThreshold:             time.Second,
			LogLevel:                  logLevel,
			IgnoreRecordNotFoundError: true,
			Colorful:                  true,
		},
	)

	dsn := connectionDSN(dbPath, cfg.ForeignKeys)

	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger:                 gormLogger,
		SkipDefaultTransaction: true, // Better performance for reads
	})
	if err != nil {
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}

	// Get underlying sql.DB to configure connection pool
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("failed to get sql.DB: %w", err)
	}

	// SQLite doesn't really use connection pooling, but set reasonable values
	sqlDB.SetMaxIdleConns(cfg.MaxIdleConn)
	sqlDB.SetMaxOpenConns(cfg.MaxOpenConn)
	sqlDB.SetConnMaxLifetime(time.Hour)

	// Store global reference
	DB = db

	log.Printf("Database connected: %s", dbPath)
	if timeFormatSkipsTxLock(dbPath) {
		log.Printf("WARNING: DATABASE_URL sets _time_format, so the SQLite driver ignores _txlock=immediate; " +
			"transactions use a deferred BEGIN and one that reads before it writes can fail with SQLITE_BUSY (go#136)")
	}
	return db, nil
}

// timeFormatSkipsTxLock reports whether dbPath's query sets `_time_format`.
// The driver (glebarez/go-sqlite v1.21.2, applyQueryParams) returns right
// after it applies `_time_format`, before it reads `_txlock`, so such a URL
// silently loses the `_txlock=immediate` that connectionDSN appends. No
// platform sets `_time_format`; Connect only warns, because the same URL
// booted before `_txlock` was added.
func timeFormatSkipsTxLock(dbPath string) bool {
	i := strings.Index(dbPath, "?")
	if i < 0 {
		return false
	}
	q, err := url.ParseQuery(dbPath[i+1:])
	if err != nil {
		// The driver parses the same query and fails to open, so Connect
		// never reaches the check with this URL.
		return false
	}
	return q.Get("_time_format") != ""
}

// Close closes the database connection.
func Close() error {
	if DB != nil {
		sqlDB, err := DB.DB()
		if err != nil {
			return err
		}
		return sqlDB.Close()
	}
	return nil
}

// buildDSN returns the SQLite DSN for dbPath with the connection pragmas.
//
// glebarez/go-sqlite only applies pragmas given as `_pragma=name(value)`
// query params; mattn-style params such as `_journal_mode=WAL` or
// `_synchronous=NORMAL` are silently ignored, so they must not be used.
// The driver runs each `_pragma` on every new connection.
//
// WAL journal mode with synchronous FULL is the user's choice (2026-11-30):
// concurrent readers during writes, with every commit durable on power loss.
// busy_timeout(5000) waits up to 5s on a locked database instead of failing.
// Foreign key enforcement and the transaction lock mode are NOT set here;
// Connect adds them through connectionDSN.
//
// A DATABASE_URL that already has query params (for example
// `file:./x.db?cache=shared`) keeps them: the pragmas are appended with `&`
// instead of starting a second, malformed `?` query.
func buildDSN(dbPath string) string {
	sep := "?"
	if strings.Contains(dbPath, "?") {
		sep = "&"
	}
	return dbPath + sep + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"
}

// connectionDSN returns the DSN Connect opens: buildDSN's pragmas plus
// `_txlock=immediate` and, when foreignKeys is true,
// `_pragma=foreign_keys(1)`.
//
// `_txlock=immediate` makes every read-write transaction start with
// BEGIN IMMEDIATE, taking the write lock up front (go#136). With the default
// deferred BEGIN, a WAL transaction that reads before it writes holds a read
// snapshot; if another connection commits in between, the transaction's first
// write fails with SQLITE_BUSY (BUSY_SNAPSHOT), which busy_timeout cannot
// retry. With IMMEDIATE the other writer waits on busy_timeout instead.
// Transactions opened with sql.TxOptions{ReadOnly: true} still use a plain
// deferred BEGIN.
//
// Foreign keys stay off by default: table rebuilds and DROP TABLE during
// schema migration must run with them off, because with them on DROP TABLE
// runs an implicit DELETE that fires ON DELETE actions. A DATABASE_URL may
// set the foreign_keys pragma itself (for example
// `file:./x.db?_pragma=foreign_keys(1)`). The driver runs `_pragma` values
// in order, so when foreignKeys is false and the URL mentions foreign_keys,
// a trailing `_pragma=foreign_keys(0)` overrides it. Otherwise the FK-off
// startup phase would get an FK-on connection and refuse to migrate.
//
// `_txlock` is different: the driver reads only its first value, so a
// DATABASE_URL that sets `_txlock` itself keeps that mode. That is an
// explicit operator choice and is left alone; no platform sets it.
//
// `_time_format` also disables `_txlock`, but silently: see
// timeFormatSkipsTxLock. Connect logs a WARNING for such a URL.
func connectionDSN(dbPath string, foreignKeys bool) string {
	dsn := buildDSN(dbPath) + "&_txlock=immediate"
	if foreignKeys {
		dsn += "&_pragma=foreign_keys(1)"
	} else if mentionsForeignKeys(dbPath) {
		dsn += "&_pragma=foreign_keys(0)"
	}
	return dsn
}

// mentionsForeignKeys reports whether dbPath may set the foreign_keys pragma.
// The driver decodes the query with url.ParseQuery before it runs each
// `_pragma`, so a percent-encoded name such as `_pragma=foreign%5Fkeys(1)`
// or `%5Fpragma=foreign_keys(1)` turns foreign keys on too. Both the raw
// text and the decoded `_pragma` values are checked.
func mentionsForeignKeys(dbPath string) bool {
	if strings.Contains(strings.ToLower(dbPath), "foreign_keys") {
		return true
	}
	i := strings.Index(dbPath, "?")
	if i < 0 {
		return false
	}
	// A bad escape makes url.ParseQuery return an error; the driver parses
	// the same query and refuses to open, so the pairs it skipped never run.
	q, _ := url.ParseQuery(dbPath[i+1:])
	for _, v := range q["_pragma"] {
		if strings.Contains(strings.ToLower(v), "foreign_keys") {
			return true
		}
	}
	return false
}

// PathFromURL returns the database file path in a DATABASE_URL: it strips a
// leading `file:` and everything from the first `?`.
func PathFromURL(rawURL string) string {
	path := strings.TrimPrefix(rawURL, "file:")
	if i := strings.Index(path, "?"); i >= 0 {
		path = path[:i]
	}
	return path
}
