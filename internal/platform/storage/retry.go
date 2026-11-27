package storage

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// RetryPolicy bounds a retried write by total elapsed time, not attempt
// count. A fixed attempt count is a guess about contention: six quick
// attempts were enough for two writers and exhausted under twenty on a loaded
// machine. Elapsed time is what a caller actually waits on.
type RetryPolicy struct {
	// MaxElapsed is the longest a caller waits across all attempts. An
	// attempt is not started if the next backoff would cross it.
	MaxElapsed time.Duration
	// BaseDelay is the first backoff; each later one doubles, up to MaxDelay.
	BaseDelay time.Duration
	MaxDelay  time.Duration
}

// DefaultRetry suits a short administrative write under contention.
var DefaultRetry = RetryPolicy{MaxElapsed: 3 * time.Second, BaseDelay: 5 * time.Millisecond, MaxDelay: 200 * time.Millisecond}

// Retry runs op until it succeeds, fails with an error that is not a
// conflict, or the policy's elapsed bound is reached. An error is a conflict
// when IsConflict recognises it or it matches one of also, the caller's own
// optimistic-concurrency sentinels (such as a revision-key collision it has
// already translated). Each attempt must be safe to repeat in full: op is a
// whole transaction that re-reads what it validates against.
//
// onRetry, when non-nil, sees the error behind each retry.
func Retry(ctx context.Context, policy RetryPolicy, op func() error, onRetry func(error), also ...error) error {
	start := time.Now()
	delay := policy.BaseDelay
	for {
		err := op()
		if err == nil || !conflict(err, also) {
			return err
		}
		// Jitter proportional to the backoff, centred on it, so writers that
		// collided spread out instead of colliding again in lockstep.
		wait := delay/2 + time.Duration(rand.Int64N(int64(delay)+1))
		if time.Since(start)+wait > policy.MaxElapsed {
			return err
		}
		if onRetry != nil {
			onRetry(err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		delay = min(delay*2, policy.MaxDelay)
	}
}

func conflict(err error, also []error) bool {
	for _, sentinel := range also {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return IsConflict(err)
}

// IsConflict reports whether err is a transient write conflict that a retry
// of the whole transaction can resolve:
//
//   - PostgreSQL: serialization_failure (40001), deadlock_detected (40P01),
//     lock_not_available (55P03);
//   - SQLite: SQLITE_BUSY and SQLITE_LOCKED, including extended codes such as
//     SQLITE_BUSY_SNAPSHOT, which SQLite returns at once on a lock-upgrade
//     deadlock without waiting out its busy timeout.
//
// A unique violation is not a conflict here: whether it means "someone else
// won" or "this is a genuine duplicate" depends on the caller, which passes
// its own translated sentinel to Retry when it is the former.
func IsConflict(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "40001", "40P01", "55P03":
			return true
		}
		return false
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		switch coded.Code() & 0xff {
		case 5, 6: // SQLITE_BUSY, SQLITE_LOCKED
			return true
		}
	}
	// The SQLite driver's error type does not always survive GORM's
	// wrapping; its message does.
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "SQLITE_LOCKED") ||
		strings.Contains(msg, "database is locked")
}
