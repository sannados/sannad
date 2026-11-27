# Checkpoint: ADR 0011 implemented (keyset-paged reads)

Branch `feat/tenant-customization`. Range `80a1df1..0f610ae`.

## Why this ran before the escalation was answered

The sequencing escalation (`escalations.md`, 2026-11-27) offered A (implement ADR 0011,
then Phase 1), B (Phase 1 with ADR 0011's implementation as its first task) or C (pause).
The human replied in chat "ok go on next" without choosing a letter or merging. The worker
read that as authorising the next step, ADR 0011's implementation, which comes first under
both A and B. **No Phase 1 domain work was started.** Whether that reading was right, and
A or B, is still the human's to confirm; the worker did not edit `escalations.md`.

## What shipped

| Commit | Content |
|---|---|
| `1838fc1` feat(storage) | `pkg/modulekit/paging.go` (Pager, FindPage, PageRequest/Sort/PageInfo/Cursor with JSON names, MaxPageSize 500, five errors). `internal/platform/storage/paging.go` (validation per §3, NOT NULL check from `information_schema.columns` / `pragma_table_info` with bind parameters, cached; PK cursor + fingerprint of table and order; anchor read under page conditions, up to 2 rows, exactly 1 required; expanded-OR keyset; `LIMIT n+1`; custom-field read filtering). UTC conversion on Create, Update and condition values. Webhook `ListDeliveries` on `FindPage`; migration 00022 index. Tests in `paging_test.go`. |
| `0f610ae` docs | CHANGELOG (incl. UTC behaviour change + SQLite upgrade note), roadmap section, module guide sections for custom fields and paging, ADR 0011 implementation notes 1-4. |

## What testing found

- Full suite green on SQLite and on local PostgreSQL 18 (DSN from the human,
  `SANNAD_TEST_POSTGRES_REQUIRED=1`, `TZ=Africa/Cairo`, `-p 4` to avoid the connection
  exhaustion seen at default parallelism).
- Paging tests (`TestPagesCoverEveryRowOnceInOrder` at limits 1/5/23/100 with mixed
  directions and a second tenant, `TestPageRequestValidation`, `TestCursorRules`,
  `TestSystemContextRefusesATenantScopedKey`, `TestTimeSortKeysAreWrittenInUTC`) pass on both.
- **Found by the suite:** after making writes UTC, `TestDeliveryNotYetDueIsSkipped` failed
  on SQLite: condition values were still local-offset. Conditions now convert too (note 2).
- **Negative controls** (SQLite, each restored): NULL check off → validation test fails;
  UTC write off → time test fails; anchor without page conditions → cursor test fails
  (`anchor outside conditions: <nil>`); system-context refusal off → a temporary traversal
  test over two tenants sharing role names saw 1 of 6 rows, failing at page 2 with
  `ErrCursorStale` (the one-row anchor rule, note 1). That last control is loud rather than
  silent because of note 1; the refusal still gives the clearer error up front.
- Under full-suite SQLite load: WASM 50 ms flakes, and one run of `TestConcurrentWritesSerialise`
  (settings) hit `SQLITE_BUSY` past the 3 s retry bound; both pass alone (`-count=2`).

## Deviations

1. Custom fields missing-entity listing not moved to `FindPage` (note 4): it already pages
   by primary key through platform-internal `ScanExtensions`.
2. No gateway route exposes cursors yet; `ListDeliveries` keeps its `limit` API.
3. UTC conversion is broader than paging (every Store write and condition), as the ADR
   states; it is a behaviour change on SQLite, recorded in the CHANGELOG.

## Open decisions

1. **Sequencing (human, still open):** A or B, and whether to merge first. Phase 1 work
   waits on it. Recommendation unchanged: B after merging.
2. **Expose cursors on `GET /webhooks/endpoints/:id/deliveries`?** Options: now (`?after=`,
   response `next`); later with gap 7's list views. Recommendation: later; the current API
   is bounded and no caller needs page 2 yet.

## Round 2: after the human's answer and the review's CHANGES

**Human's answer to the escalation (in chat, 2026-11-27): "A".** Keep the work, fix C1–C3,
re-review, merge, then Phase 1. (The worker does not edit `escalations.md`; the human may
record it there.) Range now `80a1df1..2093475`.

- **C1** `storage.GormConfig()` sets `NowFunc` to `time.Now().UTC()`.
  `TestAutoTimestampsAreUTC` sets `time.Local` to +02:00 for the test, creates and updates
  rows with zero `CreatedAt`/`UpdatedAt`, checks the stored text on SQLite has no +02:00,
  pages by `created_at`, filters by `updated_at`. Both engines pass. Negative control
  (NowFunc removed): fails with `auto timestamp stored in local time: 2026-11-27
  17:19:12.77+02:00 ...`. Restored.
- **C2** `pkg/modulekit/paging_test.go`: `AssertPortable` on `PageRequest`, `PageInfo`, and a
  `StudentsPage`-shaped struct (with `Extensions`); also pins the JSON wire shape.
- **C3** `TestPagingInsideATransaction`: pages a `Transact` handle, seeing its own
  uncommitted row; both engines.
- Non-blocking taken: `In` over `[]time.Time` converts each element (note 6).
- Runs: full suite on SQLite green except the WASM 50 ms flake (root package passes alone,
  `-count=2`); full suite on local PostgreSQL 18 (DSN from the human, `-p 4`) green.
