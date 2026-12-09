package storage_test

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/getkayan/kayan/core/tenant"
	"github.com/sannados/sannad/pkg/modulekit"
)

// Writers that read, then write, in their own transactions collide on SQLite
// (a lock upgrade fails at once) and on PostgreSQL (serialization, deadlock).
// The outermost Transact retries, so every one of them commits.
func TestTransactRetriesContention(t *testing.T) {
	store, _ := newStore(t)
	ctx := tenant.WithTenantID(t.Context(), "acme")
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- store.Transact(ctx, func(tx modulekit.Store) error {
				count, err := tx.Count(ctx, &widget{})
				if err != nil {
					return err
				}
				return tx.Create(ctx, &widget{ID: fmt.Sprintf("w%d", i), Name: "w", Size: int(count)})
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent transaction: %v", err)
		}
	}
	if count, err := store.Count(ctx, &widget{}); err != nil || count != n {
		t.Errorf("committed %d widgets, %v; want %d", count, err, n)
	}
}

// Contention that never clears ends as ErrBusy, and a nested Transact does
// not retry on its own: only the outermost one repeats the whole of fn.
func TestTransactBusyAndNesting(t *testing.T) {
	store, _ := newStore(t)
	ctx := tenant.WithTenantID(t.Context(), "acme")
	var outer, inner atomic.Int32
	err := store.Transact(ctx, func(tx modulekit.Store) error {
		outer.Add(1)
		return tx.Transact(ctx, func(modulekit.Store) error {
			inner.Add(1)
			return errors.New("database is locked (5) (SQLITE_BUSY)")
		})
	})
	if !errors.Is(err, modulekit.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	if outer.Load() < 2 {
		t.Errorf("outer ran %d times, want retries", outer.Load())
	}
	if inner.Load() != outer.Load() {
		t.Errorf("inner ran %d times for %d outer runs: a nested Transact retried on its own", inner.Load(), outer.Load())
	}

	// A refusal is not contention: it is returned at once, not retried.
	var runs atomic.Int32
	err = store.Transact(ctx, func(modulekit.Store) error {
		runs.Add(1)
		return modulekit.ErrVersionConflict
	})
	if !errors.Is(err, modulekit.ErrVersionConflict) || runs.Load() != 1 {
		t.Errorf("refusal: err %v after %d runs, want ErrVersionConflict after 1", err, runs.Load())
	}
}
