# Checkpoint: `Store.Transact` retries contention; `modulekit.ErrBusy`

Branch `feat/transact-retry`, commit `811f7ae`, base `main` `d2a6ec9`.

Autonomy: since 2026-12-08 the worker merges and pushes after APPROVE ("push and go as u
think ... dont bother me unless it is very critical decision").

## Why

The commons parties review (C8) asked for a concurrency test: N concurrent contact point
writes (last writer wins) must all succeed. On SQLite six of eight failed at once with
`SQLITE_BUSY`: a read-then-write transaction loses its lock upgrade immediately, whatever
the busy timeout. PostgreSQL has the same class (deadlock 40P01, serialization 40001,
lock timeout 55P03), which the review's N5 also raised for merge. Every module would
otherwise hand-roll retries, and the bridge answered these as 500.

## What changed

- `internal/platform/storage/gorm.go`: `GormStore.inTx`; the outermost `Transact` wraps
  the transaction in the existing `storage.Retry(DefaultRetry)` (backoff with jitter, up
  to 3 s, `IsConflict` classification). Nested `Transact` (and the custom-fields inner
  handle in `extensions.go`) joins without retrying. Contention past the budget returns
  `fmt.Errorf("%w: %w", modulekit.ErrBusy, translated)`.
- `pkg/modulekit/errors.go`: `ErrBusy`; precedence sentence lists `busy`.
- `pkg/modulekit/storage.go`: `Transact` doc says `fn` may run more than once; keep it to
  reads and writes through `tx`; publish and call other modules after.
- Bridge refusal table: `ErrBusy` 503 / `Unavailable`, code `busy`.
- Docs: CHANGELOG Added; ADR 0013 §6 second table.

## Audit of existing transactions for side effects a retry would repeat

`customfields` (already inside its own `storage.Retry`), `modulepolicy`, `settings`
(three; `afterLoad` is a test hook), `Idempotent`, `Project`, `beginSaga`: database work
only, except that `Idempotent` runs the module's `handle(tx)`, which may call out; a
retried attempt already rolled back its claim, so this is at-least-once, as event
delivery already is. Settings and custom fields wrap Transact in their own Retry, so
their worst case wait doubles (two 3 s budgets); acceptable, noted.

## Verification

- `go vet` on storage, bridge, modulekit.
- `go test -count=1 ./internal/platform/storage/ ./internal/kernel/bridge/ ./pkg/modulekit/`
  green. New: `TestTransactRetriesContention` (8 concurrent read-then-write
  transactions all commit), `TestTransactBusyAndNesting` (endless contention is
  `ErrBusy`; inner fn runs exactly once per outer attempt; a refusal is returned after
  one run), refusal table row.
- Negative control: calling `run()` without `Retry` fails
  `TestTransactRetriesContention` with `SQLITE_BUSY`; restored.
- Commons parties `TestConcurrentWrites` passes against this branch.
- PostgreSQL not run: no DSN in this environment.
