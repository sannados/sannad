package storage

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// OpenPostgres opens a PostgreSQL connection whose TIMESTAMP (without time
// zone) parameters are always written as UTC.
//
// pgx encodes a time.Time bound to a TIMESTAMP column by keeping its wall
// clock and discarding its zone, and reads it back as UTC. A process whose
// local zone is not UTC therefore stores every time.Now() shifted by its UTC
// offset. Found on a UTC+2 host: an OIDC state that had expired a minute
// earlier was accepted, because its expiry read back two hours late. The same
// shift moves session-revocation pruning, webhook retry schedules, and saga
// timestamps. CI runners are UTC, so no CI run would ever see it.
//
// Kernel and module tables declare TIMESTAMP because SQLite mishandles
// TIMESTAMPTZ, and fixing that per column would have to be repeated for every
// table a module ever ships. Fixing the encoding here covers every table,
// kernel or module, written through this connection.
func OpenPostgres(dsn string, cfg *gorm.Config) (*gorm.DB, error) {
	connConfig, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("storage: parse PostgreSQL DSN: %w", err)
	}
	sqlDB := stdlib.OpenDB(*connConfig, stdlib.OptionAfterConnect(RegisterUTCTimestamp))
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), cfg)
	if err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return db, nil
}

// RegisterUTCTimestamp installs the UTC TIMESTAMP codec on a pgx connection.
// Exported for test helpers that build their own pool; use OpenPostgres.
func RegisterUTCTimestamp(_ context.Context, conn *pgx.Conn) error {
	conn.TypeMap().RegisterType(&pgtype.Type{
		Name:  "timestamp",
		OID:   pgtype.TimestampOID,
		Codec: utcTimestampCodec{&pgtype.TimestampCodec{ScanLocation: time.UTC}},
	})
	return nil
}

// utcTimestampCodec is pgx's TimestampCodec, except that a time.Time is
// converted to UTC before its wall clock is taken.
type utcTimestampCodec struct{ *pgtype.TimestampCodec }

func (c utcTimestampCodec) PlanEncode(m *pgtype.Map, oid uint32, format int16, value any) pgtype.EncodePlan {
	switch value.(type) {
	case time.Time:
		if next := c.TimestampCodec.PlanEncode(m, oid, format, pgtype.Timestamp{}); next != nil {
			return utcTimeEncodePlan{next: next}
		}
		return nil
	case *time.Time:
		if next := c.TimestampCodec.PlanEncode(m, oid, format, pgtype.Timestamp{}); next != nil {
			return utcTimePtrEncodePlan{next: next}
		}
		return nil
	}
	return c.TimestampCodec.PlanEncode(m, oid, format, value)
}

type utcTimeEncodePlan struct{ next pgtype.EncodePlan }

func (p utcTimeEncodePlan) Encode(value any, buf []byte) ([]byte, error) {
	return p.next.Encode(pgtype.Timestamp{Time: value.(time.Time).UTC(), Valid: true}, buf)
}

type utcTimePtrEncodePlan struct{ next pgtype.EncodePlan }

func (p utcTimePtrEncodePlan) Encode(value any, buf []byte) ([]byte, error) {
	t := value.(*time.Time)
	if t == nil {
		return nil, nil
	}
	return p.next.Encode(pgtype.Timestamp{Time: t.UTC(), Valid: true}, buf)
}
