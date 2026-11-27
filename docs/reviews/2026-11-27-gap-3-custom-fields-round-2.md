# Review: gap 3, custom fields implementation (ADR 0010), round 2

- Date: 2026-11-27
- Branch: `feat/tenant-customization`, range `3c2b273..54a39d0` (new since round 1:
  `5afa16c`, `01ab8d8`, `6c5e9b5`, `54a39d0`)
- Report: `docs/reviews/pending/gap-3-custom-fields.md`, section "Round 2"
- Round 1: `docs/reviews/2026-11-27-gap-3-custom-fields.md`
- Verdict: **CHANGES** (round 2 of this checkpoint; a third CHANGES round escalates)

## What I verified myself

- `go build ./...` passes. `go vet ./...` shows only the existing `telemetry` copylocks
  warning.
- `go test ./... -count=1` passes on SQLite, with no failures in any package.
- **PostgreSQL:** `go test ./... -count=1 -p 1` on local PostgreSQL 18 (DSN from the human),
  with `SANNAD_TEST_POSTGRES_REQUIRED=1` and `TZ=Africa/Cairo`. Every package passes,
  including the root package (the WASM 50 ms flake did not appear).
- **`FOR UPDATE` negative control (mine, PostgreSQL):** I removed the
  `clause.Locking{Strength: "UPDATE"}` clause in `lockedRows`. Both
  `TestCustomFieldMergeCannotUndoErasure` (`round 0: the merge carried an erased value
  forward`) and `TestCustomFieldMergeCannotResurrectPurgedValues` (`round 0: purged value
  back in the row`) fail. After the restore both pass. Note 7 is accurate.
- **C1 negative control (mine, SQLite):** with `quarantine()` returning 0,
  `TestStaleProcessCannotResurrectAPurgedValue` fails (`first purge: {Rows:1 Freed:true}`).
  The quarantine starts at `UpdatedAt`, which `mutate` sets from the injectable `now`
  when the field enters `purging`. A later purge pass does not reset it.
- **C2 negative control (mine, SQLite):** with the adapter binding's `ErasePersonal` back
  on `b.defs(ctx)` (the cached read), `TestErasureIgnoresAStaleCache` fails (`left a
  personal value: map[cohort:"a" phone:"0100"]`).
- The C1 to C4 tests pass on PostgreSQL. `TestFilteringByCustomField` now has t2 holding
  `"abc"` under t1's int key, so the C4 guard is exercised.
- I restored every file with `git checkout`. `git status` shows only `docs/reviews/`.

## Status of C1 to C6

| | Status |
|---|---|
| C1 quarantine | Satisfied. Two processes, injectable clock, no sleeps; the residual window is stated in note 8 and the `dropPurged` comment; note 7 is corrected. |
| C2 uncached erasure | Satisfied. Both erasure paths use `Service.fresh` on the statement handle, and unowned keys are removed. |
| C3 table-keyed protection | **Not fully satisfied**. See the finding below. |
| C4 guarded cast | Satisfied, and run on PostgreSQL. |
| C5 PostgreSQL | Satisfied. The worker ran it and so did I, including the lock control. |
| C6 docs | Satisfied. The §5 bullet and the failure-mode row follow note 1; notes 8 to 12 are present. |

## Finding: an Update can name the extensions column by its Go field name

`checkForeignUpdate` and `normalizeExtensionsKey` match each `changes` key only against
the column name (`strings.EqualFold(k, extColumn)`). GORM's `Updates(map)` resolves a key
through `Schema.LookUpField`, which accepts **either the column name or the Go field
name**. When the Go field name differs from the column name, the key passes the check, and
GORM still writes the column.

**Probe (mine, reproduced on SQLite, in a temporary test file, since deleted):** I used the
branch's own `PersonRaw` fixture (`Blob string \`gorm:"column:extensions"\``). It holds a
hidden personal value `old_id: "secret"` (the field is deleted, not purged). The call
`w.store.Update(ctx, &PersonRaw{}, map[string]any{"Blob": `{"undefined":"x"}`},
Where("id","p1"))` returns `nil`. The raw row then holds `map[undefined:"x"]`. That is
probe 3 of round 1 again: an undefined key is written and the hidden value is destroyed,
so restore cannot recover it. C3 required refusing "an Update touching that table's
extensions column through any model type other than the registered model".

**Same root cause, from reading the code (not probed):** on the *registered* model, an
`Extensions` field whose column tag differs from its Go name has the same problem. For
example, `Custom modulekit.Extensions \`gorm:"column:ext"\`` updated with `{"Custom": ...}`
is not normalised to `ext`. It skips `updateExtensible` entirely: no validation, no merge,
no lock. `parseExtModel` accepts such a model today.

## Required change

**C7. Resolve `changes` keys the way GORM does.** In both `checkForeignUpdate` and
`normalizeExtensionsKey`, a key touches the extensions column when any of these holds:
- `Schema.LookUpField(k)` on the model's parsed schema returns the field whose `DBName`
  is the extensions column. This covers the column name and the Go field name.
- The key matches the column name case-insensitively (keep today's check for keys the
  schema does not know, which GORM passes through as raw column names).

`tableShape` already holds the parsed fields. Keep a by-name index beside `columns`, or
keep the `*schema.Schema`. Then:
- refuse the foreign case with `ErrInvalidExtensible`;
- rewrite the registered model's key to the column, so `updateExtensible` handles it.

Tests:
- Extend `TestSecondStructOverTheTableIsHeldToTheRules` with
  `Update(&PersonRaw{}, {"Blob": ...})`, which must return `ErrInvalidExtensible`. The
  hidden value must still survive.
- Add a registered `Extensible` fixture whose `Extensions` field has a column tag
  different from its Go name. An update keyed by the Go name must be validated (an
  undefined key is refused with `ErrExtensionValue`) and must carry hidden values forward.

Run both on SQLite and PostgreSQL. State the negative control: with the `LookUpField`
branch removed, both tests fail.

## Not blocking (record in the next report)

- The quarantine is `2 × s.ttl` of the purging process. A process configured with a
  longer definitions TTL than the purging one is outside the bound. Note 8 should say that
  the bound assumes one TTL across processes (or the longest one configured).
- The C1 negative control fails at the `Freed` assertion, before the outcome check. That
  is acceptable, because `Freed` is the mechanism. A control that ignored `Freed` and
  checked only the reused key's value would be stronger.
- Note 10's map-read gap is accepted as stated. The `modulekit.Store` read API takes model
  structs.

## Decisions on the open questions

1. **Can gap 3 be approved and the Store ordering/pagination ADR start?** Not yet. C7 is
   small and local to `extensions.go` and its tests. Once it lands with its tests on both
   engines, this checkpoint can be approved, and the ordering ADR follows as the decisions
   log's "Sequencing" entry says.
2. Round-1 decisions stand: the dispatch-time hook check and transformer refusal remain
   accepted.
