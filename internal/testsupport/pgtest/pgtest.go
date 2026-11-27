// Package pgtest gives tests an isolated PostgreSQL schema when one is
// configured, so engine-sensitive tests run against the production engine as
// well as SQLite.
//
// Set SANNAD_TEST_POSTGRES_DSN to a database the tests may create schemas in,
// for example postgres://postgres@localhost:5432/sannad_test?sslmode=disable.
// Unset, Schema returns "" and the caller falls back to SQLite. CI runs a job
// with it set (.github/workflows/test.yml).
//
// Only for tests. It lives outside _test files so several packages can share it.
package pgtest

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/sannados/sannad/internal/platform/storage"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// EnvDSN names the environment variable holding the PostgreSQL test DSN.
const EnvDSN = "SANNAD_TEST_POSTGRES_DSN"

// Enabled reports whether a PostgreSQL test database is configured.
func Enabled() bool { return os.Getenv(EnvDSN) != "" }

// Required fails the test when SANNAD_TEST_POSTGRES_REQUIRED is set but no DSN
// is, so a CI job meant to run on PostgreSQL cannot silently fall back.
func Required(tb testing.TB) {
	tb.Helper()
	if os.Getenv("SANNAD_TEST_POSTGRES_REQUIRED") != "" && !Enabled() {
		tb.Fatalf("SANNAD_TEST_POSTGRES_REQUIRED is set but %s is empty", EnvDSN)
	}
}

// Schema creates a fresh schema and returns a DSN whose search_path points at
// it, so migrations, goose's version table, and every query stay inside it. The
// schema is dropped when the test ends. Returns "" when not Enabled.
func Schema(tb testing.TB) string {
	tb.Helper()
	Required(tb)
	base := os.Getenv(EnvDSN)
	if base == "" {
		return ""
	}
	name := "t_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]

	admin, err := sql.Open("pgx", base)
	if err != nil {
		tb.Fatalf("pgtest: open: %v", err)
	}
	if _, err := admin.Exec(`CREATE SCHEMA ` + name); err != nil {
		_ = admin.Close()
		tb.Fatalf("pgtest: create schema: %v", err)
	}
	tb.Cleanup(func() {
		// Connections from the test's own pool may still be closing.
		for range 5 {
			if _, err := admin.Exec(`DROP SCHEMA ` + name + ` CASCADE`); err == nil {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		_ = admin.Close()
	})

	u, err := url.Parse(base)
	if err != nil {
		tb.Fatalf("pgtest: %s must be a URL DSN: %v", EnvDSN, err)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	return fmt.Sprint(u)
}

// DSN returns a database DSN for a test: a fresh PostgreSQL schema when
// SANNAD_TEST_POSTGRES_DSN is set, otherwise a SQLite file named sqliteName in
// the test's temp directory. For tests that hand a DSN to the application
// (config.Config.DatabaseDSN) and let it pick the driver.
func DSN(tb testing.TB, sqliteName string) string {
	tb.Helper()
	if dsn := Schema(tb); dsn != "" {
		return dsn
	}
	return filepath.Join(tb.TempDir(), sqliteName)
}

// Dialector returns a GORM dialector and the DSN it opens, on the same engine
// choice as DSN. SQLite gets the busy timeout a concurrent test needs; a test
// that opens SQLite without it reports lock contention as a defect.
//
// The PostgreSQL dialector is built on the same connection bootstrap uses
// (UTC TIMESTAMP encoding, see storage.OpenPostgres), so a test never runs a
// configuration production does not.
func Dialector(tb testing.TB, sqliteName string) (gorm.Dialector, string) {
	tb.Helper()
	if dsn := Schema(tb); dsn != "" {
		connConfig, err := pgx.ParseConfig(dsn)
		if err != nil {
			tb.Fatalf("pgtest: %v", err)
		}
		sqlDB := stdlib.OpenDB(*connConfig, stdlib.OptionAfterConnect(storage.RegisterUTCTimestamp))
		tb.Cleanup(func() { _ = sqlDB.Close() })
		return postgres.New(postgres.Config{Conn: sqlDB}), dsn
	}
	path := filepath.Join(tb.TempDir(), sqliteName)
	return sqlite.Open(path + "?_pragma=busy_timeout(5000)"), path
}

// Engine names the engine tests run on, for log lines and skips.
func Engine() string {
	if Enabled() {
		return "postgres"
	}
	return "sqlite"
}
