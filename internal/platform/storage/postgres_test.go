package storage_test

import (
	"database/sql"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/sannados/sannad/internal/platform/storage"
	"github.com/sannados/sannad/internal/testsupport/pgtest"
)

type stamped struct {
	ID string `gorm:"primaryKey"`
	At time.Time
}

func (stamped) TableName() string { return "stamped" }

// roundTrip writes an instant expressed in a non-UTC zone to a TIMESTAMP
// column and reports how far the value read back is from it.
func roundTrip(t *testing.T, db *gorm.DB) time.Duration {
	t.Helper()
	if err := db.Exec(`CREATE TABLE stamped (id TEXT PRIMARY KEY, at TIMESTAMP NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	instant := time.Date(2026, 11, 27, 12, 0, 0, 0, time.FixedZone("UTC+5", 5*3600))
	if err := db.Create(&stamped{ID: "a", At: instant}).Error; err != nil {
		t.Fatal(err)
	}
	// The comparison a store issues: "expires before now".
	var count int64
	if err := db.Model(&stamped{}).Where("at <= ?", instant).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("a row stored at the instant was not found by a <= comparison against it")
	}
	var got stamped
	if err := db.First(&got, "id = ?", "a").Error; err != nil {
		t.Fatal(err)
	}
	return got.At.Sub(instant)
}

// TestPostgresTimestampsAreStoredAsUTC: a time.Time in any zone reads back as
// the same instant through storage.OpenPostgres.
func TestPostgresTimestampsAreStoredAsUTC(t *testing.T) {
	dsn := pgtest.Schema(t)
	if dsn == "" {
		t.Skip(pgtest.EnvDSN + " not set: SQLite has no TIMESTAMP encoding to get wrong")
	}
	db, err := storage.OpenPostgres(dsn, storage.GormConfig())
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if drift := roundTrip(t, db); drift != 0 {
		t.Fatalf("instant drifted by %s through a TIMESTAMP column", drift)
	}
}

// TestPlainPostgresDriverShiftsTimestamps is the negative control: the stock
// driver keeps the wall clock and drops the zone, so the same instant reads
// back shifted by the writer's UTC offset. If this ever stops drifting, pgx
// changed and OpenPostgres's codec may no longer be needed.
func TestPlainPostgresDriverShiftsTimestamps(t *testing.T) {
	dsn := pgtest.Schema(t)
	if dsn == "" {
		t.Skip(pgtest.EnvDSN + " not set")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := gorm.Open(postgresFromSQL(sqlDB), storage.GormConfig())
	if err != nil {
		t.Fatal(err)
	}
	if drift := roundTrip(t, db); drift != 5*time.Hour {
		t.Fatalf("stock driver drift = %s, want 5h", drift)
	}
}

func postgresFromSQL(db *sql.DB) gorm.Dialector {
	return postgres.New(postgres.Config{Conn: db})
}
