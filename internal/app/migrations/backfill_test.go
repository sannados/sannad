package migrations

import (
	"database/sql"
	"fmt"
	"testing"

	_ "github.com/glebarez/go-sqlite"
	"github.com/pressly/goose/v3"

	"github.com/sannados/sannad/internal/testsupport/pgtest"
)

// TestAdminModulesReadBackfill: a tenant seeded before ADR 0008 gets
// modules:read (00015), the settings grants (00019) and the custom fields
// grants (00021) on an unmodified admin
// role; a customised admin is untouched by both; modules:write is granted to
// nobody.
func TestAdminModulesReadBackfill(t *testing.T) {
	dsn := pgtest.DSN(t, "backfill.db")
	driver := "sqlite"
	if pgtest.Enabled() {
		driver = "pgx"
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// Placeholders differ: SQLite takes ?, PostgreSQL $n.
	arg := func(n int) string {
		if driver == "sqlite" {
			return "?"
		}
		return fmt.Sprintf("$%d", n)
	}

	goose.SetBaseFS(migrationFiles)
	if err := goose.SetDialect(detectDialect(dsn)); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", 14); err != nil {
		t.Fatalf("migrate to 14: %v", err)
	}
	old := `["webhooks:*","service_accounts:*","roles:*"]`
	custom := `["webhooks:*","roles:*"]`
	for _, row := range [][2]string{{"old-tenant", old}, {"custom-tenant", custom}} {
		if _, err := db.Exec(`INSERT INTO role_definitions (name, tenant_id, permissions, inherits, description)
			VALUES ('admin', `+arg(1)+`, `+arg(2)+`, 'null', 'x')`, row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := goose.Up(db, "."); err != nil {
		t.Fatalf("migrate up: %v", err)
	}

	read := func(tenantID string) string {
		var perms string
		if err := db.QueryRow(`SELECT permissions FROM role_definitions WHERE name='admin' AND tenant_id=`+arg(1), tenantID).Scan(&perms); err != nil {
			t.Fatal(err)
		}
		return perms
	}
	// 00015, 00019 and 00021 all apply to an admin role still equal to each
	// previous catalog entry.
	if got := read("old-tenant"); got != `["webhooks:*","service_accounts:*","roles:*","modules:read","settings:read","settings:write:*","customfields:read","customfields:write:*"]` {
		t.Fatalf("old tenant admin = %s", got)
	}
	if got := read("custom-tenant"); got != custom {
		t.Fatalf("customised admin was changed: %s", got)
	}
}
