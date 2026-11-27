# Review: ADR 0011 implementation (keyset-paged reads)

- Branch: `feat/tenant-customization` (feature branch, unpushed; `main` is still the
  initial commit `fe4b66e`, so gap 3 is not merged)
- Range: `80a1df1..0f610ae` (`1838fc1` feat(storage), `0f610ae` docs)
- Report: `docs/reviews/pending/adr-0011-implementation.md`
- Earlier reviews: `2026-11-27-adr-0011-store-pagination.md`, `-round-2.md`, `-round-3.md`
- Verdict: **ESCALATE**. The sequencing question is still open. On the code itself, if the
  human confirms the work may proceed, it would be **CHANGES** (C1 to C3 below).

## 1. Was proceeding consistent with the human's instruction and the decisions log?

I could not confirm that it was.

- The decisions log (round 1 and round 3 entries) says: "no ADR 0011 implementation and no
  Phase 1 work starts until the human answers the sequencing escalation, which approval
  does not answer."
- `escalations.md` still reads `Answer: _(A / B / C, and whether you merge first)_`. Its
  only record of the human's reply is the worker's own report of a chat message, "ok go on
  next". A message relayed by an agent does not count as the human's answer.
- Even if "go on next" means "proceed", it does not choose between the options. The
  worker says the implementation "comes first under both A and B". That is true of A. It
  is not true of the recommended B, which is "B, after you merge gap 3". Under that
  option the implementation follows the merge. Nothing has been merged, so what the
  worker did is A, or B without merging first. The human has chosen neither.
- In the worker's favour: the reading is plausible, the work is on a feature branch and
  fully reversible, no Phase 1 work started, and the worker left `escalations.md`
  untouched and said openly that it was interpreting. I see no bad faith and no harm. But
  this log gates on the human's answer, and I would be contradicting that gate if I
  ratified the reading myself. So I escalate.

## 2. What I verified myself

- `go build ./...` passes. `go vet` is clean on `pkg/modulekit` and `internal/platform/storage`.
- `go test ./...` on SQLite: every package passes.
- `go test ./... -p 4 -count=1` on local PostgreSQL 18 (DSN from the human): every package passes,
  with `SANNAD_TEST_POSTGRES_REQUIRED=1` and `TZ=Africa/Cairo` (section 5).
- Negative controls I ran myself (SQLite; restored with `git checkout` each time):
  - Resolving the anchor without the page's conditions (`anchorValues` calling
    `s.apply(ctx, t, nil)`) makes `TestCursorRules` fail with
    `anchor outside conditions: <nil>`.
  - Removing the system-context refusal in `pagingKey` makes
    `TestSystemContextRefusesATenantScopedKey` fail with `want ErrPagingUnsupported, got <nil>`.
- Boundary: `pkg/modulekit/paging.go` imports only `context`, `errors` and `fmt`, so it has
  no engine types or tags. `Store` is unchanged and `Pager` is optional. Modules receive
  the `*GormStore` itself (`app.Store()`), and the `Transact` handle is also a
  `*GormStore`, so modules and transactions both get paging.
- Raw SQL: the only `Raw` calls read engine metadata (`information_schema.columns`,
  `pragma_table_info`) with bind parameters. They do not touch a scoped table.
- Matches the ADR: limit validation, model columns only, extensions column and `ExtField`
  refused, duplicate and primary-key-not-last refused, NOT NULL checked from the catalog,
  the primary key appended in the last field's direction, a table-and-order fingerprint,
  `tenant_id` never in the cursor, the anchor read under the page's conditions with an
  exactly-one-row rule, the expanded-OR predicate, `LIMIT n+1`, custom-field read
  filtering, and refusal under system context.
- Webhook `ListDeliveries` now uses `FindPage` ordered by `created_at DESC`, with
  migration 00022 adding the `(tenant_id, endpoint_id, created_at, id)` index. The
  existing ordering test still covers it.

## 3. Findings (required changes if work proceeds)

### C1. Auto-set timestamps are still written in local time on SQLite (correctness)

ADR §5, the CHANGELOG and `modules.md` all say the store writes every time in UTC. It
does not. `utcRecord` runs before GORM's create and update callbacks. Those callbacks then
fill a zero `CreatedAt` and set `UpdatedAt` from GORM's default `NowFunc`, which is
`time.Now().Local()`; `GormConfig()` does not override it. I wrote a temporary probe in
`internal/platform/storage` (now deleted) with `TZ=Africa/Cairo` on SQLite:
`store.Create` of a row with zero `CreatedAt`, then `store.Update`, stored
`2026-11-27 17:00:51.24+02:00 | 2026-11-27 17:00:51.31+02:00`.

What this breaks:

- `created_at`, the key the ADR tells modules to page by, mis-orders on SQLite across
  Cairo's daylight saving change. It also mis-orders whenever some rows were written with
  an explicit (now UTC) time and others were auto-filled.
- Conditions are now converted to UTC, but auto-filled columns are still local. A time
  filter on an auto-filled `created_at` or `updated_at` therefore compares a UTC string
  against a `+02:00` string. This is the same failure `TestDeliveryNotYetDueIsSkipped`
  caught, through a path no test covers yet. It is latent today because webhooks set
  `CreatedAt` explicitly, but the first Phase 1 module that relies on GORM to fill
  `created_at` will hit it.

Smallest fix: set `NowFunc: func() time.Time { return time.Now().UTC() }` in
`storage.GormConfig()`. Then add a test on both engines, with a non-UTC process zone (or a
check of the stored text on SQLite): create a row with zero `CreatedAt`/`UpdatedAt`, update
it, page by `created_at` and filter by `updated_at`. The negative control is to remove
`NowFunc`. Also check that nothing else opens GORM without `GormConfig()` (bootstrap
already uses it for both engines).

### C2. No `AssertPortable` test for the wire types

ADR §8 says `PageRequest`, `Sort`, `PageInfo` and `Cursor` are portable, and this
checklist requires that contracts and payloads pass `AssertPortable`. No test asserts it.
Add one in `pkg/modulekit` that runs `AssertPortable` on `PageRequest{}`, `PageInfo{}`
and a `StudentsPage`-shaped struct that embeds `PageInfo`.

### C3. Paging inside `Transact` is claimed but not tested

ADR §1 and §4 say transactional handles page too, and that the anchor is read in the same
transaction. Add a test that calls `modulekit.FindPage` on the `tx` handle across two pages,
on both engines. This is especially relevant on PostgreSQL, where the metadata query then
runs inside the transaction.

### Not blocking (note for the record)

- N1. `apply` converts `time.Time` and `*time.Time` condition values, but not the elements
  of an `In` slice of times. Either document this or convert slices as well.
- N2. Sort columns are emitted unquoted (`column ASC`). They are validated identifiers
  from the schema, so this is safe, but a column named with a reserved word (`order`,
  `group`) fails. Quote them through the dialector when convenient.
- N3. The load-dependent flakes (WASM 50 ms limit, `SQLITE_BUSY` in two concurrency tests,
  PostgreSQL connection exhaustion at the default `-p`) are pre-existing. The roadmap
  records them, and they remain a follow-up.

## 4. Open decisions in the report

1. Sequencing: the human's, escalated (section 1).
2. Exposing cursors on `GET /webhooks/endpoints/:id/deliveries`: **later** (agree with the
   worker). The current API is bounded at 200, no caller needs page 2, and adding
   `?after=` later is additive.
3. Leaving the custom fields missing-entity listing on `ScanExtensions` (deviation 1):
   **accepted**. It is platform-internal and already keyset by primary key, and the ADR's
   "first users" list was illustrative. The worker recorded this in implementation note 4.

## 5. PostgreSQL run

Exit 0: all 25 packages with tests pass on local PostgreSQL 18 (DSN from the human), `-p 4 -count=1`, `TZ=Africa/Cairo`, PostgreSQL required. C1 does not show on PostgreSQL, because the pgx codec in `storage.OpenPostgres` encodes every time as UTC. It is a SQLite (development and test) defect, and it also breaks the claim that the two engines behave alike.
