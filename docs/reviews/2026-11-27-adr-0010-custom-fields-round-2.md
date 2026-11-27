# Review: ADR 0010 custom fields, round 2

- Date: 2026-11-27
- Branch: `feat/tenant-customization`, range `794ec70..b0f01f3` (new since round 1:
  `1be149c`, `9d7ef91`, `b0f01f3`)
- Report: `docs/reviews/pending/adr-0010-custom-fields.md`, section "Round 2"
- Round 1: `docs/reviews/2026-11-27-adr-0010-custom-fields.md`
- Round: 2
- Verdict: **APPROVE**, with three editorial decisions (below) to apply in the commit that
  moves the ADR to Accepted

## What I verified

- `go build ./...`, `go vet ./internal/platform/auth/`, `go test ./...`: pass on SQLite.
  `SANNAD_TEST_POSTGRES_DSN` is unset here, so PostgreSQL was **not** run by me; CI's
  `postgres` job covers the auth race test through `pgtest.Dialector`.
- `1be149c` removes only the `onRevokeRetry` field and passes `nil` to `storage.Retry`.
  `TestConcurrentOwnersCannotRemoveEachOther -count=3`: pass.
- **Negative control, re-run after the seam removal:** `storage.Retry` in `RevokeRole`
  replaced by a single attempt. Fails in round 1 with
  `database is locked (5) (SQLITE_BUSY), want ErrLastOwner`. Restored with
  `git checkout`; `git status` shows only `docs/reviews/` changes.
- `b0f01f3` adds the round-1 review and decisions entry unchanged.
- Read the full ADR diff `418c708..9d7ef91` against C1 to C4.
- Checked the SQLite claim against `internal/platform/storage/retry.go`: `IsConflict`
  classifies `SQLITE_BUSY`, `SQLITE_LOCKED` and their extended codes (including
  `SQLITE_BUSY_SNAPSHOT`) as conflicts, so the ADR's "surfaces as `storage.IsConflict`"
  holds. `FOR UPDATE` already has precedent in `owner_guard.go` (`clause.Locking`).

## C1: satisfied

§3 states the mechanism: one locked read-modify-write path (`FOR UPDATE` on PostgreSQL)
shared by module `Update`, purge, backfill and `ErasePersonalFields`. Under READ
COMMITTED, a `FOR UPDATE` that waited re-reads the latest row version, so a purge batch
that queues behind an `Update` sees and removes the key the `Update` carried forward,
and an `Update` that queues behind a purge reads a row without it. Writes of a deleted
key are refused, so nothing after the final batch can reintroduce it. §4 adds the
no-holder count in the transaction that frees the key. Both tests are named, run on both
engines, and use a seam to force the interleaving instead of relying on scheduling.

The SQLite limit is stated honestly. SQLite transactions are serializable in every
journal mode, so the stale merge cannot commit; the conflict is the engine's. Choosing a
lock over compare-and-swap is reasonable: one path for four writers.

## C2: satisfied

The resolution rule is the one round 1 suggested: the directly containing struct
implements `Extensible`, its type is declared by the **stamped** publishing module, and
the publisher's identity never comes from the payload. Unresolvable values are stripped
to `{}` and the publish proceeds. That is the safe default (no data leaves), so a
default is acceptable here. Hook-point value types that would always strip are refused
at registration. §5 and §9 now state that raw-JSON WASM payloads are not filtered and
that `in_events` is not a confidentiality control. Failure modes updated.

## C3: satisfied

`live`/`deleted`/`purging` with a transition table; every transition revision-guarded
under `storage.Retry`; restore from `purging` is 409; purge resumes only from `purging`;
purge of a `live` field is 409. Failure modes updated.

## C4: satisfied

`false` to `true` allowed; `true` to `false` refused with `ErrPersonalDataDowngrade`.

## Advisories from round 1

All three taken: `/stats` split from the type GET, `LocalizedText` named, and a §5
paragraph saying the kernel does not coordinate module-owned export and erasure.

## Decisions (editorial, apply when moving the ADR to Accepted)

1. **Scope the erasure row in Failure modes to values the adapter carries forward.**
   The lock protects hidden values the merge carries from the stored row. A module that
   loaded an entity before an erasure and writes back its *visible* personal values
   afterwards is an ordinary lost update by the module, the same as for its own
   columns, and the adapter cannot tell it from a legitimate new entry. Reword
   "the purged or erased key never returns" to say the merge never carries a purged or
   erased value forward. Reason: no implied guarantee the code cannot keep.
2. **SQLite wording in §3:** say SQLite transactions are serializable, and a stale merge
   fails as `SQLITE_BUSY` / `SQLITE_BUSY_SNAPSHOT` (journal mode decides which), rather
   than naming only the WAL code. Reason: the DSN is the deployer's, and WAL is not
   forced.
3. **`ErrFieldKeyPending` and `MaxFields` count `purging` as unpurged.** One clause in
   §4. Reason: the state table added a third state the key-reuse sentence predates.

None of these changes the design, a contract or a recorded decision.

## Architecture checks (unchanged from round 1, re-checked on the diff)

- No domain code in the kernel; examples illustrative.
- SDK additions additive; no engine types or tags; the new error sentinel
  (`ErrPersonalDataDowngrade`) is additive.
- Data ownership intact: values on the owner's row, one transaction, no cross-module
  join. Platform purge, backfill and erasure run under tenant context, not system
  context.
- Declared, not defaulted: the only new default (strip unresolvable values) is the safe
  one.
- Starting gap 3 implementation is inside the current plan (decisions log,
  "Sequencing"); it does not move to Phase 1.
