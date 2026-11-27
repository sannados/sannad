package storage

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type sqliteLike struct{ code int }

func (e sqliteLike) Error() string { return fmt.Sprintf("sqlite error %d", e.code) }
func (e sqliteLike) Code() int     { return e.code }

func TestIsConflictRecognisesBothEngines(t *testing.T) {
	cases := map[string]struct {
		err  error
		want bool
	}{
		"pg serialization":     {&pgconn.PgError{Code: "40001"}, true},
		"pg deadlock":          {fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: "40P01"}), true},
		"pg lock unavailable":  {&pgconn.PgError{Code: "55P03"}, true},
		"pg unique violation":  {&pgconn.PgError{Code: "23505"}, false},
		"pg syntax":            {&pgconn.PgError{Code: "42601"}, false},
		"sqlite busy":          {sqliteLike{5}, true},
		"sqlite busy_snapshot": {sqliteLike{517}, true},
		"sqlite locked":        {sqliteLike{6}, true},
		"sqlite constraint":    {sqliteLike{19}, false},
		"sqlite message only":  {errors.New("database is locked (5) (SQLITE_BUSY)"), true},
		"plain":                {errors.New("disk full"), false},
		"cancelled":            {context.Canceled, false},
	}
	for name, c := range cases {
		if got := IsConflict(c.err); got != c.want {
			t.Errorf("%s: IsConflict = %v, want %v", name, got, c.want)
		}
	}
}

func TestRetryStopsOnNonConflict(t *testing.T) {
	calls := 0
	boom := errors.New("boom")
	err := Retry(context.Background(), DefaultRetry, func() error { calls++; return boom }, nil)
	if !errors.Is(err, boom) || calls != 1 {
		t.Fatalf("non-conflict retried: calls=%d err=%v", calls, err)
	}
}

func TestRetryRetriesConflictsAndCallerSentinels(t *testing.T) {
	sentinel := errors.New("revision taken")
	calls := 0
	err := Retry(context.Background(), DefaultRetry, func() error {
		calls++
		switch calls {
		case 1:
			return &pgconn.PgError{Code: "40001"}
		case 2:
			return fmt.Errorf("attempt: %w", sentinel)
		}
		return nil
	}, nil, sentinel)
	if err != nil || calls != 3 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

// TestRetryIsBoundedByElapsedTime: an op that always conflicts returns within
// the policy's bound, however many attempts that allows.
func TestRetryIsBoundedByElapsedTime(t *testing.T) {
	policy := RetryPolicy{MaxElapsed: 150 * time.Millisecond, BaseDelay: time.Millisecond, MaxDelay: 20 * time.Millisecond}
	start := time.Now()
	calls := 0
	err := Retry(context.Background(), policy, func() error { calls++; return sqliteLike{5} }, nil)
	elapsed := time.Since(start)
	if !IsConflict(err) {
		t.Fatalf("want the last conflict, got %v", err)
	}
	if elapsed > policy.MaxElapsed+50*time.Millisecond {
		t.Fatalf("ran %s, bound %s", elapsed, policy.MaxElapsed)
	}
	if calls < 3 {
		t.Fatalf("only %d attempts inside %s", calls, policy.MaxElapsed)
	}
}

func TestRetryHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := Retry(ctx, DefaultRetry, func() error { calls++; cancel(); return sqliteLike{5} }, nil)
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
