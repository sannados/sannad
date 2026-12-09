# Review: SQLite DSN gets a busy timeout

Date: 2026-12-09. Branch `fix/sqlite-busy-timeout`, range `f515ee4..a8035f4`
(`7363582` code, `a8035f4` report). Report: `docs/reviews/pending/sqlite-busy-timeout.md`.

**Verdict: CHANGES.** The premise is wrong: production SQLite already had a 5 s busy
timeout. The change does nothing in the normal case and overrides one explicit setting.

## What I ran

- `go build ./...`: clean. `go vet ./internal/app/bootstrap/`: clean.
- `go test -count=1 -run TestSQLiteDSN ./internal/app/bootstrap/`: pass.
- `go test -count=1 ./internal/app/bootstrap/`: pass (135 s).
- PostgreSQL: not run, because `SANNAD_TEST_POSTGRES_DSN` is not set. The change only
  affects SQLite.

## Finding 1 (blocking): the driver already sets busy_timeout(5000)

`github.com/glebarez/go-sqlite v1.21.2` (`go list -m` confirms this version is in use),
`sqlite.go`, `applyQueryParams`:

```go
// set default BUSY_TIMEOUT, just like mattn/go-sqlite3 does.
_, err = c.exec(context.Background(), `pragma BUSY_TIMEOUT(5000)`, nil)
```

This runs on every new connection before any `_pragma` value is applied. I wrote a
throwaway probe test (deleted afterwards). It opened each DSN with
`gorm.Open(sqlite.Open(dsn))` and read `PRAGMA busy_timeout`:

| DSN | busy_timeout |
|---|---|
| bare path, no `sqliteDSN` (the behaviour on `main`) | **5000** |
| `sqliteDSN(bare path)` | 5000 |
| `:memory:` and `sqliteDSN(":memory:")` | 5000 |
| `sqliteDSN("file::memory:?cache=shared")` | 5000 |
| `sqliteDSN("file:C:/.../c.db?mode=rwc")` | 5000 |
| `sqliteDSN("d.db?_pragma=foreign_keys(1)&_txlock=immediate")` | 5000 |
| `sqliteDSN("e.db?_pragma=BUSY_TIMEOUT(100)")` | **5000 (explicit 100 lost)** |

So:
- The claim "production did not [have a busy timeout], so two concurrent writers on SQLite
  failed the second at once with SQLITE_BUSY" is false. The CHANGELOG "Fixed" entry
  describes a bug that did not exist.
- Appending does not break any DSN form the driver accepts. The driver strips the query
  from a plain path and keeps it on a `file:` URI. SQLite ignores unknown URI parameters,
  and `?` versus `&` is handled correctly. `:memory:` works.
- **Regression:** the guard `strings.Contains(dsn, "busy_timeout")` is case-sensitive.
  `_pragma=BUSY_TIMEOUT(100)` (the casing the driver itself uses) gets a second pragma
  appended, which runs later and wins, so the operator's explicit value is discarded.
- 5 s as a value is fine: it matches the driver and mattn. It is above
  `DefaultRetry.MaxElapsed` (3 s), so a single blocked attempt can outlast the retry
  budget, but that was already true before this change.

## Finding 2: the observed failure has a different cause

I ran the commons parties `TestConcurrentWrites` (8 writers) through `go.work` six times
with this branch (pass, 13 s). I then temporarily restored `main`'s `app.go`, ran it
another six times (pass, 4 s), and restored the branch. I could not reproduce "failed
before with ErrBusy". The fix cannot have changed the outcome, because the effective
busy timeout is identical. The ErrBusy the worker saw was most likely the lock-upgrade
case that `storage/retry.go` already documents. A deferred transaction reads, then tries
to write while another connection holds RESERVED, and SQLite returns SQLITE_BUSY at once
without using the busy handler. Under load this can use up the 3 s retry budget. The
likely real fix is `BEGIN IMMEDIATE` for SQLite write transactions (`_txlock=immediate`
in the driver). That is a behaviour change. It needs its own checkpoint, with a
reproducer that fails first, and is not part of this one.

## Docs

No operations or config doc describes `DatabaseDSN` for SQLite (I grepped `docs/` and
`README.md`). So nothing else became inaccurate apart from the CHANGELOG entry. The
existing comment in `internal/platform/storage/gorm_test.go:40-44` ("without it a
concurrent write fails instantly") is also inaccurate for this driver. It predates this
branch.

## Required changes (pick one)

- **C1 (preferred, smallest): drop the change.** Revert `7363582`: remove `sqliteDSN`,
  its test, and the CHANGELOG "Fixed" bullet. The only effect the change has is the
  regression above.
- **C1 (alternative): keep it as an explicit pin, honestly described.** This is
  acceptable if you want the timeout not to depend on a driver default. All four parts
  are required:
  1. make the guard case-insensitive (`strings.Contains(strings.ToLower(dsn),
     "busy_timeout")`), and add a test case for `BUSY_TIMEOUT(100)`;
  2. reword the CHANGELOG entry and the doc comment: the driver already defaults to 5000
     ms, and Sannad now states it explicitly so that a driver change cannot silently drop
     it. Move it out of "Fixed" unless something was actually fixed;
  3. add a test through `openDatabase` that reads `PRAGMA busy_timeout` and expects 5000,
     plus one that expects an explicit value to be kept;
  4. correct the report's diagnosis.

Either way:
- **C2:** correct the comment at `internal/platform/storage/gorm_test.go:40-44`. The
  driver already sets 5000 ms. The pgtest pragma makes the value explicit, not present.
  This is a one-line doc fix.

## Carried forward (not blocking)

- **N1:** investigate SQLite lock-upgrade SQLITE_BUSY under concurrent `Transact`
  (`_txlock=immediate`, or `BEGIN IMMEDIATE` for writes). Start from a reproducer that
  fails on `main`. This is a separate checkpoint.
- The root package's `TestPublicAppRegistersWASMWithHostCallGrants` flake (50 ms WASM
  limit) was not counted against this change, as instructed.

`git status` after review: only `docs/reviews/` changes. The probe file was deleted.
`app.go` and `sqlite_dsn_test.go` were restored to `HEAD`.
