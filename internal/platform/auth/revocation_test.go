package auth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/getkayan/kayan/core/tenant"
	"github.com/sannados/sannad/internal/testsupport/pgtest"

	"github.com/sannados/sannad/internal/app/migrations"
	"github.com/sannados/sannad/internal/platform/auth"
	"github.com/sannados/sannad/internal/platform/tenancy"
	"gorm.io/gorm"
)

// The revocation list is what makes logout mean something. Before it, Delete
// returned nil and the token kept working until it expired.

func revocationDB(t *testing.T) *gorm.DB {
	t.Helper()
	dialector, dbPath := pgtest.Dialector(t, "revocation.db")
	db, err := gorm.Open(dialector, &gorm.Config{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sql.DB: %v", err)
	}
	// The real migration, not AutoMigrate: the primary key is what makes a
	// repeated revoke an update rather than a duplicate row.
	if err := migrations.RunMigrations(sqlDB, dbPath); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	// As bootstrap: the revocation table is isolated by the callback.
	if err := tenancy.RegisterIsolation(db); err != nil {
		t.Fatalf("register isolation: %v", err)
	}
	if err := tenancy.RegisterScopedModels(db, auth.ScopedModels()...); err != nil {
		t.Fatalf("register scoped models: %v", err)
	}
	return db
}

func newStrategy(t *testing.T, db *gorm.DB) (*auth.TenantJWTStrategy, *auth.RevocationStore) {
	t.Helper()
	store := auth.NewRevocationStore(db)
	strategy := auth.NewTenantJWTStrategy("test-secret-value", time.Hour, 24*time.Hour).
		WithRevocation(store)
	return strategy, store
}

// TestRevokedTokenStopsValidating is the property the whole feature exists for.
// The token is still correctly signed and unexpired; it must be refused anyway.
func TestRevokedTokenStopsValidating(t *testing.T) {
	db := revocationDB(t)
	strategy, _ := newStrategy(t, db)

	session, err := strategy.CreateForTenant("sess-1", "user-1", "tenant-a")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, _, err := strategy.ValidateWithTenant(session.ID); err != nil {
		t.Fatalf("token should validate before revocation: %v", err)
	}

	if err := strategy.Delete(context.Background(), session.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	_, _, err = strategy.ValidateWithTenant(session.ID)
	if !errors.Is(err, auth.ErrSessionRevoked) {
		t.Fatalf("revoked token still validates: err=%v", err)
	}
}

// TestRevocationKillsTheRefreshChain: Refresh reuses the session ID, so a
// logout that left refresh working would let the client mint a fresh pair and
// undo its own logout.
func TestRevocationKillsTheRefreshChain(t *testing.T) {
	db := revocationDB(t)
	strategy, _ := newStrategy(t, db)

	session, err := strategy.CreateForTenant("sess-2", "user-1", "tenant-a")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	refreshToken := session.RefreshToken
	if refreshToken == "" {
		t.Skip("strategy issues no refresh token")
	}

	if err := strategy.Delete(context.Background(), session.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if _, err := strategy.Refresh(context.Background(), refreshToken); err == nil {
		t.Fatal("a revoked session still refreshed; logout can be undone by the client")
	}
}

// TestUnrelatedSessionsAreUnaffected: revocation must be surgical, or a single
// logout becomes a fleet-wide outage.
func TestUnrelatedSessionsAreUnaffected(t *testing.T) {
	db := revocationDB(t)
	strategy, _ := newStrategy(t, db)

	first, err := strategy.CreateForTenant("sess-a", "user-1", "tenant-a")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	second, err := strategy.CreateForTenant("sess-b", "user-2", "tenant-a")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := strategy.Delete(context.Background(), first.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if _, _, err := strategy.ValidateWithTenant(second.ID); err != nil {
		t.Fatalf("an unrelated session was revoked: %v", err)
	}
}

// TestDeleteWithoutAStoreReportsRatherThanLies. A logout that silently does
// nothing is worse than one that says it cannot: the operator believes they
// have revocation and they do not.
func TestDeleteWithoutAStoreReportsRatherThanLies(t *testing.T) {
	strategy := auth.NewTenantJWTStrategy("test-secret-value", time.Hour, 24*time.Hour)
	session, err := strategy.CreateForTenant("sess-3", "user-1", "tenant-a")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	err = strategy.Delete(context.Background(), session.ID)
	if !errors.Is(err, auth.ErrRevocationUnavailable) {
		t.Fatalf("expected ErrRevocationUnavailable, got %v", err)
	}
}

// TestRepeatedRevokeSucceeds: logout is retried by clients, and a second logout
// is not a failure.
func TestRepeatedRevokeSucceeds(t *testing.T) {
	db := revocationDB(t)
	strategy, _ := newStrategy(t, db)

	session, err := strategy.CreateForTenant("sess-4", "user-1", "tenant-a")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := strategy.Delete(context.Background(), session.ID); err != nil {
		t.Fatalf("first delete: %v", err)
	}
	if err := strategy.Delete(context.Background(), session.ID); err != nil {
		t.Fatalf("second delete should succeed: %v", err)
	}

	var count int64
	if err := db.WithContext(tenant.WithTenantID(context.Background(), "tenant-a")).Model(&auth.RevokedSession{}).
		Where("session_id = ?", "sess-4").Count(&count).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("repeated revoke wrote %d rows, want 1", count)
	}
}

// TestRevocationIsScopedToTheTokensTenant: the row is stamped with the
// verified claim's tenant, invisible from another tenant, and refused with no
// tenant at all.
func TestRevocationIsScopedToTheTokensTenant(t *testing.T) {
	db := revocationDB(t)
	strategy, store := newStrategy(t, db)
	session, err := strategy.CreateForTenant("sess-scope", "user-1", "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := strategy.Delete(context.Background(), session.ID); err != nil {
		t.Fatal(err)
	}
	var rows []auth.RevokedSession
	if err := db.WithContext(tenant.WithTenantID(context.Background(), "tenant-a")).Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].TenantID != "tenant-a" {
		t.Fatalf("tenant-a rows = %+v (%v)", rows, err)
	}
	if err := db.WithContext(tenant.WithTenantID(context.Background(), "tenant-b")).Find(&rows).Error; err != nil || len(rows) != 0 {
		t.Fatalf("tenant-b sees %d revocations", len(rows))
	}
	if revoked, err := store.IsRevoked(context.Background(), "tenant-b", "sess-scope"); err != nil || revoked {
		t.Fatalf("revocation leaked to tenant-b: %v %v", revoked, err)
	}
	if err := db.WithContext(context.Background()).Find(&rows).Error; !errors.Is(err, tenancy.ErrNoTenantContext) {
		t.Fatalf("unscoped read: %v", err)
	}
}

// TestRevocationTablePassesTheAudit is the boot-warning check: with the model
// registered as bootstrap registers it, the tenancy audit has nothing to say
// about auth_revoked_sessions. Remove RevokedSession from ScopedModels and this
// fails.
func TestRevocationTablePassesTheAudit(t *testing.T) {
	findings, err := tenancy.AuditScopedModels(context.Background(), revocationDB(t), "accounts", "service_accounts", "audit_events")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Table == "auth_revoked_sessions" {
			t.Fatal("auth_revoked_sessions is still reported unscoped")
		}
	}
}
