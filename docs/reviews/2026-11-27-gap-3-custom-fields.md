# Review: gap 3, custom fields implementation (ADR 0010), round 1

- Date: 2026-11-27
- Branch: `feat/tenant-customization`, range `3c2b273..306e012` (5 commits)
- Report: `docs/reviews/pending/gap-3-custom-fields.md`
- Verdict: **CHANGES**

## What I verified myself

- `go build ./...` passes. `go vet ./...` shows only the existing `telemetry` copylocks warning.
- `go test ./...` passes on SQLite. I re-ran the touched packages with `-count=1`
  (`customfields`, `storage`, `registry`, `bootstrap`, `modulekit`, `migrations`) and all pass.
- **PostgreSQL not run.** `SANNAD_TEST_POSTGRES_DSN` is unset. Docker Desktop's engine is not
  running. A PostgreSQL 18 server *is* accepting connections on `localhost:5432` on this
  machine, but it needs a password, and I did not guess credentials. The branch has never
  been pushed, so CI's postgres job has never run it either. Nothing PostgreSQL-specific in
  this change has ever executed: `FOR UPDATE`, the `::jsonb ->>` filter SQL, the `bigint`
  cast, the bool parameter text, and migration 00020 on PostgreSQL.
- Each code commit builds on its own. I checked this in a temporary detached worktree,
  since removed.
- **Negative control (mine):** I replaced the `checkCreate` call in `GormStore.Create` with
  a no-op, and `TestCreateIsValidatedAndProblemsNeverNameValues` failed
  (`want ErrExtensionValue, got <nil>`). I restored the file with `git checkout`.
- Architecture: no domain code in the kernel. The SDK additions are additive and pass the
  boundary test. Tenant tables `custom_fields` and `custom_field_revisions` are registered
  as scoped. The admin routes take the tenant from the session. Writes need
  `customfields:write:<module>` from the path. Migration 00021 follows the 00015/00019
  rule. Audit records hold definitions only (`CustomFieldDef` has no backfill), and a
  personal backfill is recorded as "present". There is one publish chokepoint
  (`modulePublisher.Publish`). No other `sink.Publish` call exists.

## Adversarial probes (mine, in a temporary test file, since deleted)

All three probes reproduced on SQLite against the shipped code:

1. **A reused key resurrects a purged value (multi-process).** Process B has a warm
   definitions cache (TTL 5 s, the default) from when `nid` was live. Process A deletes
   and purges `nid`, and the purge completes and frees the key. B then `Create`s a row with
   `nid: "OLD-PERSONAL-VALUE"`, and the write is accepted. A creates a new field `nid` with
   `personal_data: false`. Reading the row returns `{"nid":"OLD-PERSONAL-VALUE"}`.
   This breaks the recorded decision "can never be resurrected under a reused key". The
   value also comes back flagged non-personal, so erasure no longer covers it. ADR 0009
   says "other processes see it within the TTL", so multi-process deployments are
   supported, and the window is real. The `dropPurged` comment ("No write path can add the
   key while the field is purging") and implementation note 7 rest on every writer seeing
   the current state. Under the cache, writers do not.
2. **Erasure misses personal data through a stale cache.** B's cache predates the personal
   field `phone`. A creates `phone` and writes `0100` into a row. B runs
   `Update(..., {"extensions": ErasePersonalFields})`. The row still holds `phone: "0100"`.
   `erasePersonal` deletes only keys whose cached definition says personal, so a key with
   no definition in the cache survives. The same happens for a `false` to `true` upgrade
   that the stale cache has not seen.
3. **A projection struct bypasses the adapter.** A second struct mapped to the same table
   (`TableName() "cf_people"`, with an `Extensions` field, not `Extensible`) does both of
   these:
   - its `First` returns a deleted field's hidden personal value;
   - its `Update` with `{"extensions": {"undefined_key":"x"}}` succeeds, writes an
     undefined key, and silently destroys the hidden value, so restore can no longer
     recover it.

   Bindings are keyed by Go type (`byModel[reflect.Type]`), while tenant isolation is keyed
   by table. Projection structs are ordinary Go practice, so this is the "forgotten call is
   a silent bypass" case ADR 0010 §3 exists to close. It is not a malicious-module case.

## Required changes

**C1. No write may land under a key after its final holder check.** The smallest fix
consistent with ADR 0010 §4 (definitions stay cached):
- `dropPurged` frees the key only once at least the definitions TTL has passed since the
  field left `live`. The `purging` row's `UpdatedAt` is a conservative bound. Before
  that, `Purge` removes values, leaves the field `purging`, and reports it as not yet freed
  (resumable, as now).
- Otherwise run the holder check as today.
- Use the service's injectable `now` in the test, not a sleep.

Test: two `Service` instances on one database, as in probe 1. After the stale process
writes the old key, the new field under the reused key must read empty, or
`ErrFieldKeyPending` must be returned until a later purge pass removes the value. Then
either close or state, in an implementation note, the residual window: on PostgreSQL, a
module transaction that wrote the key before the quarantine ended can still be uncommitted
during the holder scan. Correct the `dropPurged` comment and note 7.

**C2. Erasure must not depend on the cache.**
- `ErasePersonal` (adapter binding and `cf.ErasePersonal`) reads definitions uncached,
  through the statement's handle (`StoreFrom`).
- It also removes keys that have no definition at all. An unowned key is the unsafe guess
  to keep.

Test: probe 2. The erased row must not hold `phone`.

**C3. Resolve extensible tables by table, not only by Go type.**
- A read into any struct whose table is a registered extensible table and which has an
  `Extensions` field either has hidden values filtered or is refused.
- A `Create` or `Update` touching that table's extensions column through any model type
  other than the registered `Extensible` model is refused (`ErrInvalidExtensible`). This
  includes a `changes` map naming the column on a model that has no `Extensions` field.

Test: probe 3, both halves.

**C4. The PostgreSQL `int` filter must not fail on another tenant's row.** PostgreSQL does
not guarantee that the isolation predicate is evaluated before
`(extensions::jsonb ->> 'k')::bigint`. A tenant holding a non-integer under the same key
can make another tenant's filter error. Guard the cast, for example
`CASE WHEN jsonb_typeof(extensions::jsonb -> 'k') = 'number' THEN (...)::numeric END`.
Extend `TestFilteringByCustomField` so `t2` defines the same key as `string` and holds
`"abc"`, and t1's int range filter still answers.

**C5. Run the whole suite on PostgreSQL** and report the result, including the
`FOR UPDATE` negative control (`TestCustomFieldMergeCannotUndoErasure` must fail with the
lock removed). This needs a human action: a DSN for the local PostgreSQL 18 on
`localhost:5432` (it needs a password), a running Docker engine, or permission to open a
PR so CI runs. The next round cannot be approved without it (decisions log, "Storage").

**C6. Docs.**
- Amend the ADR 0010 §5 bullet "Declared hook points are checked at registration" and
  the failure-mode row "Hook point whose value type always strips: registration refused"
  to point at implementation note 1 (first dispatch refused), so the ADR is not
  inaccurate.
- Add implementation notes for C1 to C3.

## Decisions on the open questions

1. **Hook value-type check at dispatch: accepted.** `HookPoint` has no value type, so a
   registration-time check is impossible without an SDK change. Dispatch-time refusal
   before any subscriber runs keeps the guarantee: loud, and before data goes missing. An
   optional `HookPoint.Value` can come later as an additive change. The ADR text must be
   amended (C6).
2. **Transformer points refuse values carrying custom fields: accepted.** It is stricter
   than the ADR and fails loudly. A filter-and-re-merge would fail silently by losing data.
3. **Next step: not yet.** The Store ordering/pagination ADR follows once this checkpoint
   is approved.

## Not blocking (note in the next report)

- Backfill does not apply the 16 KiB blob check. A row pushed over it rejects every later
  module write. Consider applying the check.
- The race tests' 300 ms pause bound affects only how sensitive the PostgreSQL control is
  under load. It never makes the guarded test flake. This is acceptable.
- A failed audit write in the custom fields auditor is only logged, consistent with
  settings.
- OpenAPI omission and synchronous purge/backfill are carried forward as reported.
