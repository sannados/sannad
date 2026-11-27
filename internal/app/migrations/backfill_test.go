package migrations

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "github.com/glebarez/go-sqlite"
	"github.com/pressly/goose/v3"
)

// TestAdminModulesReadBackfill: a tenant seeded before ADR 0008 gets
// modules:read on an unmodified admin role; a customised admin is untouched;
// modules:write is granted to nobody.
func TestAdminModulesReadBackfill(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backfill.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	goose.SetBaseFS(migrationFiles)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, ".", 14); err != nil {
		t.Fatalf("migrate to 14: %v", err)
	}
	old := `["webhooks:*","service_accounts:*","roles:*"]`
	custom := `["webhooks:*","roles:*"]`
	for _, row := range [][2]string{{"old-tenant", old}, {"custom-tenant", custom}} {
		if _, err := db.Exec(`INSERT INTO role_definitions (name, tenant_id, permissions, inherits, description)
			VALUES ('admin', ?, ?, 'null', 'x')`, row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := goose.Up(db, "."); err != nil {
		t.Fatalf("migrate up: %v", err)
	}

	read := func(tenantID string) string {
		var perms string
		if err := db.QueryRow(`SELECT permissions FROM role_definitions WHERE name='admin' AND tenant_id=?`, tenantID).Scan(&perms); err != nil {
			t.Fatal(err)
		}
		return perms
	}
	if got := read("old-tenant"); got != `["webhooks:*","service_accounts:*","roles:*","modules:read"]` {
		t.Fatalf("old tenant admin = %s", got)
	}
	if got := read("custom-tenant"); got != custom {
		t.Fatalf("customised admin was changed: %s", got)
	}
}
