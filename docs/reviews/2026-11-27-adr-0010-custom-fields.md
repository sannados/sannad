# Review: ADR 0010 custom fields (updated) and RevokeRole retry

- Date: 2026-11-27
- Branch: `feat/tenant-customization`, range `794ec70..418c708`
- Report: `docs/reviews/pending/adr-0010-custom-fields.md`
- Round: 1
- Verdict: **CHANGES**

## What I verified

- `go build ./...`, `go vet ./internal/platform/auth/`, `go test ./...`: pass on SQLite.
  `SANNAD_TEST_POSTGRES_DSN` is unset here as well, so PostgreSQL was **not** run by me.
  The auth tests use `pgtest.Dialector`, so CI's `postgres` job runs the race test there.
- `TestConcurrentOwnersCannotRemoveEachOther -count=5`: pass.
- **Negative control, run myself:** `storage.Retry` in `RevokeRole` replaced by a single
  attempt. The test fails in round 1:
  `losing revoke surfaced auth: revoke role "owner" from a: database is locked (5) (SQLITE_BUSY), want ErrLastOwner`.
  Restored with `git checkout`; tree clean apart from `docs/reviews/`.
- Every recorded human decision under "Custom fields (ADR 0010)" in `decisions.md` is
  present in the ADR at the section the report names. I checked each row of the report's
  table against the ADR text.
- Factual claims checked against the code: setting types (`pkg/modulekit/settings.go`),
  `Store` shape (`Update` takes a `changes` map, `Condition` has a string `Field`),
  `StorageKernel/Own/None`, migrations 00015 and 00019, ADR 0009 §2 credential-key list.
  All accurate.

## RevokeRole change (da85f44): acceptable

The whole transaction is retried, it re-reads the owner count, and `ErrLastOwner` is not
a conflict, so it is returned at once. On PostgreSQL the `FOR UPDATE` wait makes the
retry a no-op, as the report says. The test is now strict (one success, one
`ErrLastOwner`). CHANGELOG and roadmap updated. One nit, not required: the
`onRevokeRetry` seam is set by no test, so it is dead code. Either use it (assert that
the SQLite loser was retried at least once in some round) or remove it.

## ADR 0010: required changes

The decisions are all reflected, and the design is sound in shape: option (a), the
adapter callback as the enforcement point, deletion that hides, explicit purge, key
reuse refused until purge. Four gaps remain. The first two break a guarantee the ADR
itself claims; the others are needed to make it implementable without guessing.

### C1. Concurrent read-modify-write can resurrect purged or erased values

§3 makes an `Update` of `extensions` a per-row read-modify-write that carries the stored
hidden values forward. §4 purge and §5 erasure remove keys from the same rows in their
own transactions. Nothing in the ADR orders the two:

1. A module's `Update` reads row R, which still holds hidden key `k`.
2. A purge batch removes `k` from R and commits; the last batch drops the definition and
   frees `k`.
3. The `Update` writes its merged blob, which still contains `k`.
4. An admin creates a new field `k`. It "starts empty" except on row R.

That is resurrection under a reused key, which the decisions log forbids. The same race
lets an edit undo `ErasePersonalFields` on a person's row. On PostgreSQL at READ
COMMITTED an unlocked read does not prevent it. (On SQLite the write lock likely
serialises it, but that is an engine accident, not a design.)

**Required:** state the mechanism in §3 and §4. Smallest options, choose one:
- the adapter's read in the read-modify-write locks the matched rows (`FOR UPDATE` on
  PostgreSQL; on SQLite the transaction already holds the write lock), and purge and
  erasure write through the same locked path; or
- the write is conditional on the blob read (compare-and-swap), retried under
  `storage.Retry` on mismatch.

Also: before the definition is dropped and the key freed, purge verifies that no row in
the tenant still holds the key (a final count through the same `ExtField` path), and
re-runs batches if one does. Add both cases (update racing purge; update racing erasure)
to the Failure modes table, and name the concurrency test that must fail when the
mechanism is removed, on both engines.

### C2. The event filter cannot tell which definitions apply

Definitions are keyed by (module, entity type). A `modulekit.Extensions` value is a bare
string and carries neither. In an event payload it usually sits in a payload struct
(`StudentCreatedPayload{ID, Extensions}`), not in the model, so there is no
`EntityType()` to read, and the publishing module may be relaying another module's
entity obtained by capability. §5 says the filter checks values "against the tenant's
definitions" without saying which.

**Required:** specify the resolution rule and its failure behaviour, declared not
defaulted. One acceptable rule: the struct directly containing the `Extensions` field
must implement `Extensible`, and its type is resolved against the declared types of the
publishing module (or, if entity type names are made unique across modules at
registration, against the owning module). A value that cannot be resolved is either
stripped entirely or the publish is refused; pick one, and say which. Add it to
Failure modes.

Correct §9 in the same edit: WASM payloads arrive as raw JSON (`json.RawMessage` through
`v2EventPublish`), and the reflection walk finds no `Extensions` in them. The same holds
for any module that copies values into a plain map. State that `in_events: false` and
hidden-value filtering apply to `Extensions`-typed values only, and that a guest or
module relaying values it got from a capability response (which `in_events` does not
filter) is outside that guarantee. A stated limit is acceptable; an implied guarantee
that the code cannot keep is not.

### C3. Restore and purge need a defined state machine

§4 allows restore of a "deleted, unpurged" field, and purge runs in resumable batches.
A restore during a partly finished purge would bring back a field with some values gone.
**Required:** a field has states `live`, `deleted`, `purging`; starting a purge moves it
to `purging` (revision-guarded), restore is refused from `purging` with a 409, and a
resumed purge continues only from `purging`. One line in §4 and one row in Failure
modes.

### C4. Say whether `personal_data` may change

Type is permanent; `personal_data` is not addressed. Changing it from `true` to `false`
silently shrinks the erasure set, which is the failure the required flag exists to
prevent. **Required:** state the rule. Recommended: `false` to `true` allowed;
`true` to `false` refused (delete and recreate the field instead). If the worker prefers
to allow it, it must at least be audited with before/after and stated.

## Advisory (not required for approval)

- §8 `GET /custom-fields/{module}/{type}` computes per-field missing and violating counts.
  With 50 fields on a student table that is up to 50 scans per admin page load. Consider
  moving counts to their own route or computing them on request, so the definitions list
  stays cheap on registration day.
- The blueprint names a `LocalizedText` contract type (map of language to string). §3's
  `label`/`description` maps should use or reference it so the shapes do not diverge.
- Module-owned data export and erasure are not yet coordinated by the kernel (roadmap,
  "Account deletion and data export", "Not this milestone"). ADR 0010 gives modules the
  tools (`IncludeHiddenFields`, `ErasePersonalFields`), which is consistent with that
  state; the blueprint assigns coordination to `parties`. Worth one sentence in §5 so a
  reader does not assume the kernel calls these paths.

## Decisions on the worker's open questions

1. **Restore: keep.** It returns the same definition, so it is not resurrection under a
   reused key, and it preserves mis-click recovery. Subject to C3.
2. **Key reuse: refused until purged.** It satisfies the recorded decision with no change
   to the stored shape or the engine predicates; incarnation tags would touch both.
3. **`in_events` default `true`: keep as recorded.** The human decision says "event
   opt-out". Personal fields already flow in capability responses; a tenant can opt a
   field out. Changing it would contradict the decisions log.

## Architecture checks

- Kernel stays domain-free: the ADR's examples (`Contact`) are illustrative only.
- SDK additions (`Extensions`, `Extensible`, `ExtensibleType`, `ExtField`,
  `CustomFieldPurger`, `IncludeHiddenFields`, `ErasePersonalFields`, `CustomFieldsFrom`)
  are additive; no existing `pkg/modulekit` API changes. No engine types or tags.
- Data ownership (ADR 0004/0006): values in the owner's row, one transaction, no shared
  entity table. Platform purge/backfill/counts run under the tenant context through the
  kernel store, not system context.
- Declared, not defaulted: `MaxFields`, `personal_data`, `CustomFieldPurger` under `own`
  are required. `in_events` default is the recorded human decision.
- Tier coverage stated (§9), subject to the C2 correction.
