package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/getkayan/kayan/core/tenant"
	"gorm.io/gorm"

	"github.com/sannados/sannad/pkg/modulekit"
)

// A JWT is valid because it is signed, not because a server remembers it. That
// is the property that makes it cheap — no lookup per request — and it is also
// why logout did nothing: nobody was asking whether the session still existed.
//
// The obvious fix, a server-side session store, gives back revocation by taking
// away the reason JWTs were chosen. Every request would read the session row,
// and the token's signature would stop being the authority.
//
// So this stores the opposite: not which sessions are valid, but which have been
// revoked. The list holds only sessions killed before their natural expiry,
// entries are dropped once the token they revoke has expired anyway, and the
// common path — a token nobody revoked — is answered from memory.
//
// This is a real trade, not a free win. A revocation is visible to other
// processes only after their cache window passes, so this is eventual within
// that window rather than immediate. That is stated on RevocationTTL rather
// than hidden, because an operator responding to a compromised token needs to
// know how long it takes to take effect.

// RevokedSession records a session invalidated before its token expires.
//
// The primary key is (session_id): revocation is per session, and a session
// belongs to exactly one tenant and one identity. TenantID is carried for
// auditing — "which tenant revoked what" is a question operators ask — and not
// as part of the key.
type RevokedSession struct {
	SessionID string `gorm:"primaryKey"`
	TenantID  string `gorm:"index"`
	// ExpiresAt is the moment the revoked token would have expired on its own.
	// After that the entry is redundant: the token fails signature validation
	// regardless, so keeping the row only grows the table forever.
	ExpiresAt time.Time `gorm:"index"`
	RevokedAt time.Time
	// Reason distinguishes an ordinary logout from a security response. An
	// operator investigating an incident needs to tell those apart.
	Reason string
}

func (RevokedSession) TableName() string { return "auth_revoked_sessions" }

// RevokedSession is tenant-scoped by the isolation callback; bootstrap
// registers it through ScopedModels. Reads and writes run with the tenant of
// a verified token in context; only PurgeExpired spans tenants, under a system
// context. Until 2026-11-27 the table was neither scoped nor a declared
// exemption, and the tenancy audit warned about it on every boot.
func (r *RevokedSession) GetTenantID() string   { return r.TenantID }
func (r *RevokedSession) SetTenantID(id string) { r.TenantID = id }

func cacheKey(tenantID, sessionID string) string { return tenantID + "|" + sessionID }

// Revocation reasons. These are values rather than free text so a query can
// count them.
const (
	ReasonLogout     = "logout"
	ReasonCompromise = "compromise"
	ReasonAdmin      = "admin"
)

// ErrSessionRevoked is returned when a token validates cryptographically but its
// session has been revoked. It is deliberately distinct from a signature or
// expiry failure: the token is genuine, and the difference matters to anyone
// reading an auth log.
var ErrSessionRevoked = errors.New("auth: session has been revoked")

// RevocationTTL is how long a negative answer — "this session is not revoked" —
// is trusted without re-reading the database.
//
// This is the knob that trades latency for immediacy. Zero would make every
// request a database read, which is what a session store would have cost. The
// default accepts that a revocation takes effect within this window in a
// process that has already cached the answer, in exchange for the common path
// staying in memory.
//
// A deployment responding to compromise faster than this should lower it and
// pay the read cost knowingly.
var RevocationTTL = 30 * time.Second

// RevocationStore answers whether a session has been revoked.
//
// It is safe for concurrent use: every request path touches it.
type RevocationStore struct {
	db *gorm.DB

	mu    sync.RWMutex
	cache map[string]cachedRevocation
	now   func() time.Time
}

type cachedRevocation struct {
	revoked   bool
	checkedAt time.Time
}

// NewRevocationStore builds a store over db.
func NewRevocationStore(db *gorm.DB) *RevocationStore {
	return &RevocationStore{
		db:    db,
		cache: make(map[string]cachedRevocation),
		now:   time.Now,
	}
}

// Revoke marks a session invalid until its token would have expired.
//
// expiresAt must be the revoked token's own expiry. Passing a later time keeps a
// useless row; passing an earlier one un-revokes the session the moment it
// passes, which is the failure worth being careful about.
//
// Revoking an already-revoked session succeeds rather than erroring: logout is
// something a client may retry, and a second logout is not a failure.
func (s *RevocationStore) Revoke(ctx context.Context, sessionID, tenantID string, expiresAt time.Time, reason string) error {
	if sessionID == "" {
		return fmt.Errorf("auth: cannot revoke a session with no ID")
	}
	if tenantID == "" {
		return ErrNoTenant
	}

	// tenantID is the verified token's claim (the only caller is
	// TenantJWTStrategy.Delete, after parsing the signed token), placed in
	// context so the isolation callback scopes the lookup and stamps the row.
	// No path revokes without a verified tenant. Not FirstOrCreate: that call
	// shape once produced an RBAC row with no tenant.
	ctx = tenant.WithTenantID(ctx, tenantID)
	db := s.db.WithContext(ctx)
	var existing int64
	if err := db.Model(&RevokedSession{}).Where("session_id = ?", sessionID).Count(&existing).Error; err != nil {
		return fmt.Errorf("auth: revoke session: %w", err)
	}
	var err error
	if existing > 0 {
		err = db.Model(&RevokedSession{}).Where("session_id = ?", sessionID).
			Updates(map[string]any{"expires_at": expiresAt, "revoked_at": s.now(), "reason": reason}).Error
	} else {
		err = db.Create(&RevokedSession{SessionID: sessionID, ExpiresAt: expiresAt, RevokedAt: s.now(), Reason: reason}).Error
	}
	if err != nil {
		return fmt.Errorf("auth: revoke session: %w", err)
	}

	// Update the cache immediately so the process that performed the revocation
	// honours it on the very next request rather than after the TTL. A user who
	// clicks logout and is still logged in has not experienced a logout.
	s.mu.Lock()
	s.cache[cacheKey(tenantID, sessionID)] = cachedRevocation{revoked: true, checkedAt: s.now()}
	s.mu.Unlock()

	return nil
}

// IsRevoked reports whether a session has been revoked.
//
// tenantID is the claim of a token whose signature has already been verified.
// It scopes the lookup, so a session ID can only be found revoked within its
// own tenant.
//
// A database error is reported rather than swallowed, and callers must fail the
// request on it. Treating an unreachable database as "not revoked" would mean a
// database outage silently restores every revoked session, the failure mode
// this whole mechanism exists to prevent.
func (s *RevocationStore) IsRevoked(ctx context.Context, tenantID, sessionID string) (bool, error) {
	if sessionID == "" {
		// A token with no session ID cannot be revoked individually, which is
		// itself a reason to refuse it: it would be unrevokable forever.
		return false, fmt.Errorf("auth: token carries no session ID")
	}
	if tenantID == "" {
		return false, ErrNoTenant
	}
	ctx = tenant.WithTenantID(ctx, tenantID)
	key := cacheKey(tenantID, sessionID)

	s.mu.RLock()
	entry, ok := s.cache[key]
	s.mu.RUnlock()
	if ok && s.now().Sub(entry.checkedAt) < RevocationTTL {
		return entry.revoked, nil
	}

	var count int64
	err := s.db.WithContext(ctx).
		Model(&RevokedSession{}).
		Where("session_id = ?", sessionID).
		Count(&count).Error
	if err != nil {
		return false, fmt.Errorf("auth: check revocation: %w", err)
	}

	revoked := count > 0
	s.mu.Lock()
	s.cache[key] = cachedRevocation{revoked: revoked, checkedAt: s.now()}
	s.mu.Unlock()
	return revoked, nil
}

// PurgeExpired deletes revocation entries whose tokens have expired on their
// own, and drops their cache entries.
//
// The one cross-tenant operation on this table, deliberately, under a system
// context: an entry is useless once the token it revokes would have expired
// anyway, whatever tenant it belongs to. Without it the table grows for the
// lifetime of the deployment. Bootstrap runs it on an interval.
func (s *RevocationStore) PurgeExpired(ctx context.Context) (int64, error) {
	ctx = modulekit.WithSystemContext(ctx)
	cutoff := s.now()

	// Read the IDs first so the cache can be cleared for exactly the rows
	// removed. Clearing the whole cache instead would send every live session
	// back to the database at once.
	var expired []RevokedSession
	if err := s.db.WithContext(ctx).
		Where("expires_at <= ?", cutoff).
		Find(&expired).Error; err != nil {
		return 0, fmt.Errorf("auth: list expired revocations: %w", err)
	}
	if len(expired) == 0 {
		return 0, nil
	}

	result := s.db.WithContext(ctx).
		Where("expires_at <= ?", cutoff).
		Delete(&RevokedSession{})
	if result.Error != nil {
		return 0, fmt.Errorf("auth: purge revocations: %w", result.Error)
	}

	s.mu.Lock()
	for _, row := range expired {
		delete(s.cache, cacheKey(row.TenantID, row.SessionID))
	}
	s.mu.Unlock()

	return result.RowsAffected, nil
}

// RevokeAllForIdentity is deliberately absent.
//
// Killing every session an identity holds requires knowing what those sessions
// are, which is the session store this design avoids. A deployment that needs
// it — a password reset invalidating other devices — should carry a per-identity
// token generation in the claim and compare it, rather than this table growing
// into the store it was written not to be.

// RunPurgeLoop calls PurgeExpired every interval until ctx is cancelled.
// Nothing called PurgeExpired before 2026-11-27, so the table grew for the
// lifetime of a deployment.
func (s *RevocationStore) RunPurgeLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := s.PurgeExpired(ctx); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "auth: revocation sweep failed", "err", err)
			}
		}
	}
}

// RevocationSweepInterval is how often expired revocation entries are removed.
const RevocationSweepInterval = 10 * time.Minute
