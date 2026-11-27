package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"
)

// Migration 00017 converts three flag columns from INTEGER to BOOLEAN on
// PostgreSQL.
//
// 00008 (webhook_endpoints.active), 00010 (service_accounts.active), and 00012
// (accounts.active) declared INTEGER NOT NULL DEFAULT 1, but the Go models
// read and write them as bool. SQLite stores either in an integer and never
// objected. PostgreSQL's driver refuses outright ("unable to encode true into
// binary format for int4"), so account lock checks, service-account login, and
// webhook endpoint listing all failed there. Nobody noticed because earlier
// migrations failed on PostgreSQL first, and every test ran on SQLite.
//
// PostgreSQL only: SQLite has no column types to convert. A Go migration
// because goose SQL files cannot branch on dialect.
func init() {
	goose.AddNamedMigrationContext("00017_postgres_boolean_flags.go",
		upBooleanFlags, downBooleanFlags)
}

var booleanFlagColumns = []struct{ table, column string }{
	{"accounts", "active"},
	{"service_accounts", "active"},
	{"webhook_endpoints", "active"},
}

func upBooleanFlags(ctx context.Context, tx *sql.Tx) error {
	if !isPostgres(ctx, tx) {
		return nil
	}
	for _, c := range booleanFlagColumns {
		// The default is dropped first: PostgreSQL cannot cast an integer
		// default to boolean as part of the type change.
		stmt := fmt.Sprintf(`
			ALTER TABLE %[1]s ALTER COLUMN %[2]s DROP DEFAULT;
			ALTER TABLE %[1]s ALTER COLUMN %[2]s TYPE BOOLEAN USING (%[2]s <> 0);
			ALTER TABLE %[1]s ALTER COLUMN %[2]s SET DEFAULT TRUE;`, c.table, c.column)
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("convert %s.%s to boolean: %w", c.table, c.column, err)
		}
	}
	return nil
}

func downBooleanFlags(ctx context.Context, tx *sql.Tx) error {
	if !isPostgres(ctx, tx) {
		return nil
	}
	for _, c := range booleanFlagColumns {
		stmt := fmt.Sprintf(`
			ALTER TABLE %[1]s ALTER COLUMN %[2]s DROP DEFAULT;
			ALTER TABLE %[1]s ALTER COLUMN %[2]s TYPE INTEGER USING (CASE WHEN %[2]s THEN 1 ELSE 0 END);
			ALTER TABLE %[1]s ALTER COLUMN %[2]s SET DEFAULT 1;`, c.table, c.column)
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("revert %s.%s to integer: %w", c.table, c.column, err)
		}
	}
	return nil
}
