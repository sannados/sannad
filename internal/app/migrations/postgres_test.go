package migrations

import (
	"database/sql"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/sannados/sannad/internal/testsupport/pgtest"
)

// TestKernelMigrationsApplyOnPostgres runs the whole kernel migration set on
// the production engine. Written after finding that 00011 (SQLite-only
// AUTOINCREMENT) and 00013 (an integer default on a BOOLEAN column) both
// failed there: every test ran on SQLite, so no fresh PostgreSQL database
// could be created past version 10 and nothing noticed.
func TestKernelMigrationsApplyOnPostgres(t *testing.T) {
	dsn := pgtest.Schema(t)
	if dsn == "" {
		t.Skip(pgtest.EnvDSN + " not set")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := RunMigrations(db, dsn); err != nil {
		t.Fatalf("kernel migrations on PostgreSQL: %v", err)
	}
	// 00016's identity default is what lets an insert omit the id.
	if _, err := db.Exec(`INSERT INTO role_assignments (tenant_id, identity_id, role, created_at)
		VALUES ('t', 'i', 'owner', now())`); err != nil {
		t.Fatalf("role_assignments insert without id: %v", err)
	}
}
