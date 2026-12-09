# Review: `Store.Transact` retries contention; `modulekit.ErrBusy`

Date: 2026-12-09. Branch `feat/transact-retry`, range `d2a6ec9..f402bc8` (code in
`811f7ae`, report in `f402bc8`). Report: `docs/reviews/pending/transact-retry.md`.

**Verdict: APPROVE.**

## What I verified

- `go build ./...` clean; `go vet` on storage, bridge, modulekit clean.
- `go test -count=1 ./internal/platform/storage/ ./internal/kernel/bridge/ ./pkg/modulekit/`
  green, and `go test -count=1 ./internal/platform/...` green (auth, customfields,
  modulepolicy, settings, storage, tenancy, webhooks).
- PostgreSQL not run: `SANNAD_TEST_POSTGRES_DSN` is unset here too.
- Commits are on a feature branch; the code commit builds on its own.

## Negative controls (both restored, `git status` clean)

1. Dropped `inTx: true` from the transactional handle in `GormStore.Transact`:
   `TestTransactBusyAndNesting` fails with "inner ran 40 times for 2 outer runs: a nested
   Transact retried on its own" (and takes 6.4 s: the nested budgets stack).
2. Replaced the `ErrBusy` wrap with plain `translateError(err)`:
   `TestTransactBusyAndNesting` fails with "err = database is locked ... want ErrBusy".

The worker's own control (no `Retry`) covers `TestTransactRetriesContention`.

## Probes

**Re-running fn: audit of every Transact caller.** Only `GormStore` implements
`Transact` outside tests, and `&GormStore{` is built in three places only
(`NewGormStore`, the tx handle in `Transact`, the custom-fields inner handle in
`extensions.go`); both in-transaction ones set `inTx`. Callers:
- `settings` (schema record, `replaceAll`, `attempt`): DB work only; `change`/`report`
  are reassigned at the top of each attempt, so no state leaks between runs.
  `invalidate` runs after Transact.
- `modulepolicy.attempt`: DB work; `report`, `next` built fresh per attempt;
  `afterLoad` is a test hook.
- `customfields.mutate`: already resets `before, after` per attempt.
- `modulekit.Idempotent`: the claim is inside fn, so a retried attempt re-claims after
  rollback. `handle(tx)` may now run more than once; this is at-least-once, the same
  contract event consumers already live with. Accepted (see N5).
- `modulekit.Project`, `Rebuild`, `beginSaga`: DB work only; values built inside fn.
  `Rebuild` may replay a large projection twice under contention; correct, just costly.
- Scaffold template (`sannad-gen`): runs `ValidateTyped` (synchronous veto hooks) and a
  Create inside fn. Validators are vetoes; re-running them is safe.
- `auth/rbac.go` uses raw GORM under its own `storage.Retry`, not `Transact`: unaffected.
- No example module calls `Transact`.

**Outermost detection.** Correct for every handle the kernel can produce. `StoreFrom`
(custom-fields binding) returns the handle the call was made through, which carries
`inTx` when inside a transaction. A module that escapes the transaction by calling the
outer store inside fn gets a fresh, retrying transaction; that was already documented as
wrong and is unchanged.

**Callers already under `storage.Retry`.** settings, modulepolicy and customfields wrap
`Transact` in their own `Retry`. `ErrBusy` is wrapped with `%w: %w`, so the translated
driver error stays in the chain (`errors.As` to `*pgconn.PgError` works; the SQLite
message survives) and the outer `Retry` still classifies it as a conflict: worst case is
two 3 s budgets, ~6 s. Their own sentinels (`ErrConcurrentChange`, lost revision) are not
conflicts to the inner retry, so they pass straight out to the outer loop as before.

**Context cancellation.** `Retry` selects on `ctx.Done()` during backoff and returns
`ctx.Err()`; no attempt starts after cancellation. The last conflict error is dropped from
that return (N4).

**`%w: %w`.** Go 1.25; multi-wrap is supported by `errors.Is/As`. `translateError` never
puts a table sentinel into a conflict error (duplicate uses `%v`; not-found is not a
conflict), so the bridge answers `busy`, not an earlier table row. The bridge sends a
fixed message, so no driver text leaks to callers; logs get the full chain.

**PostgreSQL 55P03.** Retrying `lock_not_available` is right: it is what `lock_timeout`
raises, and the whole transaction is rolled back and re-read. The only case where it is
not wanted is a deliberate `NOWAIT` fail-fast; the repository has none (grep clean). A
future `NOWAIT` caller must not rely on `Transact` returning 55P03 promptly. 40001 and
40P01 are textbook retry cases. `57014` (statement timeout / cancel) is correctly not
retried.

## Architecture

- No domain code; no `internal/` import in modulekit; no engine type in the SDK
  (`ErrBusy` is a plain sentinel).
- Tenant isolation untouched: retry re-runs fn with the same ctx, so the callback scope
  is the same on every attempt.
- `pkg/modulekit` contract: signature unchanged; `ErrBusy` is additive. The semantic
  change ("fn may run more than once") only affects runs that previously failed with an
  engine error, and any side effect inside fn was already unsafe (it survived the
  rollback). Not an incompatible change; no escalation needed.
- Bridge table, ADR 0013 §6 table, sentinel precedence comment and CHANGELOG updated.

## Decisions

- **Retry at the outermost Transact only, in the store:** one mechanism instead of every
  module hand-rolling it (agent-friendly "one obvious way").
- **503 / `Unavailable`, code `busy`:** the request is valid and nothing was written;
  retrying the same call is the fix, which is what 503/Unavailable say.
- **55P03 stays in the retried set:** transient under `lock_timeout`; no `NOWAIT` user.
- **Stacked budgets in settings/modulepolicy/customfields accepted** for now (N3).

## Notes, not blocking

- N1: ADR 0006 (transaction semantics) should gain one sentence: the outermost
  `Transact` retries transient contention, fn may run more than once, `ErrBusy` past 3 s.
- N2: `TestTransactRetriesContention` does not contend on PostgreSQL (count-then-insert
  of distinct keys at READ COMMITTED never conflicts), so the PG path is covered only by
  the `IsConflict` unit table. Add a PG-meaningful case (two transactions updating the
  same two rows in opposite order, giving 40P01) and run it when a DSN is available.
- N3: settings, modulepolicy and customfields could drop their engine-conflict retry and
  keep only their sentinel retry, removing the ~6 s worst case.
- N4: on cancellation during backoff, return `errors.Join(ctx.Err(), lastErr)` or log
  `lastErr`, so the cause is not lost.
- N5: say on `modulekit.Idempotent` that `handle` may run more than once within one
  delivery (it inherits Transact's rule: no external calls inside `handle`).
- N6: doc tip: build the values written inside fn, not captured from outside: GORM
  writes generated keys back into the struct, and a retry then inserts an explicit key
  (a SQLite rowid freed by the rollback can be taken by another writer).
