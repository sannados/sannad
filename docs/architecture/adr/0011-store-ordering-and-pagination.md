# ADR 0011: Ordering and Pagination on the Module Store

- Status: Accepted
- Date: 2026-11-27

## Context

`modulekit.Store.Find` returns every matching row, in engine order. That was a deliberate
limit: ADR 0006 kept the query surface small so it stays implementable on more than one
engine. It is now the limit the product runs into first.

- **Lists.** The university blueprint is mostly lists: section rosters, applicant queues,
  waitlists, student search results, audit trails. A list needs a stable order and pages.
  Today a module either loads a tenant's whole table into memory and sorts it in Go (as
  webhook delivery history already does, `roadmap.md`, "modules own their data"), or
  escapes to its own storage.
- **Registration day.** Every student at once (`university-blueprint.md`, load profile).
  An unbounded `Find` per request on a large table is the shape that falls over first.
- **Capabilities.** Batch readers (`edu.enrollment.students-reader@v1`) cross tiers. A
  paged contract needs a transport-neutral cursor, not an engine offset.
- **ADR 0010 §7** left sorting out, and named this ADR as where ordering is decided.

Constraints carried in:

1. **ADR 0006.** No engine types in the SDK. The contract must be implementable by a
   second adapter. `pkg/modulekit` is public; community modules and adapters compile
   against it.
2. **ADR 0005.** Tenant isolation is the callback's. A page must never span tenants, and a
   cursor must not become a way to address another tenant's rows.
3. **ADR 0004.** No joins. Ordering is over one module's table, and the kernel creates no
   tables or indexes on a module's data.
4. **Privacy.** A list can be ordered by a person's name, grade or birth date. Whatever
   leaves the process as a cursor travels in URLs, logs and browser history, and a caller
   whose view is narrowed by conditions must not learn about rows outside it.
5. **Both engines.** SQLite in development and tests, PostgreSQL in production.

## Decision

### 1. A new optional interface, not a change to `Store`

```go
// Pager is implemented by a Store that supports ordered, paged reads.
type Pager interface {
    FindPage(ctx context.Context, dest any, page PageRequest, conditions ...Condition) (PageInfo, error)
}

// FindPage pages through store, or returns ErrPagingUnsupported.
func FindPage(ctx context.Context, store Store, dest any, page PageRequest, conditions ...Condition) (PageInfo, error)
```

Adding a method to `Store` would break every adapter and test double written against it,
an incompatible change to the public SDK. An optional interface, discovered by the
`FindPage` helper, is additive. The kernel's adapter implements it, transactional handles
included. An adapter that does not is refused with `ErrPagingUnsupported` rather than
silently falling back to an unbounded `Find`.

`Find` is unchanged: unordered and unbounded, as today.

### 2. Keyset pagination only; no offsets

```go
type PageRequest struct {
    OrderBy []Sort `json:"order_by"` // empty means primary key ascending
    Limit   int    `json:"limit"`    // required, 1..MaxPageSize
    After   Cursor `json:"after"`    // empty for the first page
}

type Sort struct {
    Field string `json:"field"` // a column of the model
    Desc  bool   `json:"desc"`
}

type PageInfo struct {
    Next Cursor `json:"next"` // empty when this was the last page
}

type Cursor string

const MaxPageSize = 500
```

The JSON names are the wire contract for capabilities and the gateway; they are versioned
with the SDK like any contract type.

- **Keyset, not offset.** Page *n* costs the same as page 1, and a row inserted before the
  reader's position does not shift every later page by one (the classic offset duplicate
  or skip). On registration day both matter.
- **Deterministic.** The order is made total by the primary key: appended as the final
  key, ascending, or descending when the last sort field is descending.
- **`Limit` is required.** Zero or above `MaxPageSize` is refused (`ErrInvalidPage`), not
  defaulted: a page size is a decision about the caller's latency and memory.
- **No total count in the page.** A total is a second, often full, scan. A caller that
  needs one calls `Count`, which exists.
- **Not a snapshot.** Pages are read at different times. A row whose sort values change
  between pages can move past the reader or behind it; so can the anchor itself (§4).

### 3. Validation of a page request

The adapter refuses, before running any query:

| Rule | Error |
|---|---|
| A sort field that is not a column of the model (a bare identifier the model's schema maps) | `ErrUnsupportedOperator` |
| A custom field (`ExtField`), or the model's extensions column itself | `ErrUnsupportedOperator` (ADR 0010 §7: unindexed JSON whose order differs by engine) |
| The same field twice | `ErrInvalidPage` |
| The primary key anywhere but last (fields after a unique key cannot change the order) | `ErrInvalidPage` |
| A sort column the database reports as nullable (§5) | `ErrNullSortKey`, naming the field |
| A model whose primary key is not exactly one column besides `tenant_id` | `ErrPagingUnsupported` for that model |
| Under system context, a model whose primary key includes `tenant_id` (the remaining column is unique only within a tenant, so neither the tie-break nor the anchor is unique once the tenant filter is lifted) | `ErrPagingUnsupported` |

When the primary key is the last sort field, it is not appended again. An empty `OrderBy`
pages by primary key ascending.

### 4. The cursor carries the last row's primary key, never its values

A conventional keyset cursor encodes the last row's sort values. Sorted by name, that puts
a person's name in a URL. Instead:

- `Cursor` is an opaque string: a version, the last row's primary key, and a fingerprint of
  the model's table and the `OrderBy` it was issued for. Base64url, so it is safe in a URL.
  It never contains `tenant_id` or any other column.
- **The anchor is resolved under the page's own conditions.** The adapter reads the
  anchor's sort values with `primary key = anchor AND <the page's conditions>`, through the
  ordinary tenant-scoped query, in the same transaction as the page read when the handle is
  transactional. One primary-key lookup per page.
- **A forged cursor learns nothing.** The cursor is not signed, so a caller can write one
  naming any key. Because the anchor must satisfy the page's conditions, a caller whose
  view is narrowed by conditions cannot use a hidden row as an anchor to learn where its
  grade or birth date falls, or whether its key exists: it gets the same error as for a key
  that does not exist.
- **One error for every unresolvable anchor.** An anchor that was deleted, belongs to
  another tenant, or no longer satisfies the page's conditions is refused with
  `ErrCursorStale`, and the caller restarts from the first page. The cases are deliberately
  indistinguishable: telling "another tenant's row" from "deleted" would need a
  cross-tenant lookup, which would itself disclose whether a key exists elsewhere. There is
  no system-context lookup in paging.
- **`ErrInvalidCursor`** is only for a cursor that is malformed, of an unknown version, or
  fingerprinted for another table or `OrderBy`. Conditions are not fingerprinted: a caller
  that changes its filters between pages continues after the anchor if it still matches,
  and restarts otherwise.
- **A moved anchor shifts the page.** The anchor's sort values are re-read, so if they
  changed since the previous page, the next page starts from the anchor's new position:
  rows can repeat (it moved back) or be skipped (it moved forward). Sorted by
  `updated_at DESC`, editing the last row of page 1 restarts page 2 from the top. This is
  not detected. **Sort lists that are paged by keys that do not change after insert**
  (`created_at`, a sequence, an enrolment number, the primary key); a list sorted by a
  mutable key such as a status or a name is correct only page by page. Decision to
  revisit 2.
- **Cost of resolving under conditions.** A queue filtered by status, whose last row
  changes status between pages, restarts. That is the price of not disclosing hidden rows.
- A primary key is an identifier the caller already received in the previous page, so the
  cursor discloses nothing new. It is still not a stable public ID.

### 5. NULLs, text collation, and time

- **Sort columns must be `NOT NULL`, checked from the database.** A keyset predicate such
  as `a > a0` never matches a NULL, so NULL rows would silently drop out after the first
  page; there is no error to raise afterwards. The adapter therefore reads each sort
  column's nullability from the engine's own metadata (PostgreSQL
  `information_schema.columns`, SQLite `PRAGMA table_info`), caches it per table and
  column, and refuses a page on a nullable column (`ErrNullSortKey`) before querying. Tests
  cover both engines and both directions, including the PostgreSQL ascending case where a
  NULL row would be lost on page 2.
  Two notes for implementers: SQLite reports a non-`INTEGER` primary key column as
  nullable unless its migration declares it `NOT NULL`, so a text-keyed model must declare
  it (the error names the column and says so); and the PostgreSQL lookup filters
  `information_schema.columns` by the current schema as well as the table name.
- **Text order is the column's collation.** PostgreSQL uses the database or column
  collation; SQLite compares bytes. Arabic and English names therefore order differently
  between a development SQLite database and production PostgreSQL. Correct Arabic order is
  a deployment and migration concern: a module that sorts by a text column a person reads
  declares the collation on that column in its PostgreSQL migration (an ICU collation such
  as `"ar-x-icu"`); the kernel does not choose one. Keyset pages remain correct under any
  collation, because the predicate and the `ORDER BY` use the same one. Tests assert
  ordering on non-text keys or ASCII text. Decision to revisit 3.
- **Time sort keys are stored in UTC.** SQLite stores times as text with their offset and
  compares the text, so values written with different offsets (Cairo's daylight saving
  change is one) order wrongly. PostgreSQL connections already write UTC
  (`storage.OpenPostgres`). The adapter converts time values to UTC on every write and on
  the anchor and condition values it compares, on both engines; a module writing around
  the adapter must do the same. This applies to every write through the adapter, not only
  paged lists, so on SQLite a time reads back in UTC rather than in the offset it was
  written with; the implementation tests that round trip and the module guide says so.

### 6. Indexes are the module's, and the kernel says so

A keyset page is fast only with an index on `(tenant_id, sort fields…, primary key)`. The
module declares it in its own migration. `FindPage` documents the index it needs, and the
module-authoring guide gains the rule. The kernel does not inspect the query plan: that is
engine-specific and belongs in a module's own load test, which the blueprint already
requires for registration.

### 7. The adapter renders the page per engine

For `OrderBy a ASC, b DESC` plus primary key `id`, after anchor values `(a0, b0, id0)`:

```sql
WHERE <conditions> AND <isolation>
  AND (a > a0 OR (a = a0 AND (b < b0 OR (b = b0 AND id < id0))))
ORDER BY a ASC, b DESC, id DESC
LIMIT limit + 1
```

The expanded `OR` form, not a row-value comparison `(a, b, id) > (…)`, because mixed
directions cannot use a row value, and the expanded form is identical on both engines. One
extra row tells the adapter whether a next page exists; it is not returned.

Custom fields (ADR 0010) apply unchanged: rows of an `Extensible` model are filtered on
read, and `ExtField` conditions work in a page's conditions.

### 8. Transport-neutral contracts

`PageRequest`, `Sort`, `PageInfo` and `Cursor` are plain, portable types
(`AssertPortable`). A capability that returns a list takes `PageRequest` and returns
`PageInfo` beside its items:

```go
type StudentsPage struct {
    Students []Student         `json:"students"`
    Page     modulekit.PageInfo `json:"page"`
}
```

A WASM guest or an external caller passes the cursor back as a string. The gateway passes
it in a query parameter (`?after=`), which is acceptable because it holds no row values
(§4).

### 9. Tier coverage

| Tier | Paging |
|---|---|
| Embedded, `Storage: kernel` | `modulekit.FindPage` over the kernel adapter |
| Embedded, `Storage: own` | the module's own; it should use the same contract types for its capabilities |
| WASM | no store; consumes paged capabilities through `PageRequest` / `PageInfo` |
| External app | paged capabilities and gateway routes, cursor as a string |

## Consequences

- Modules can serve large ordered lists in bounded memory and constant time per page.
- `Store` and every existing adapter are unchanged; paging is opt-in per adapter.
- Cursors carry no row values, cannot address another tenant's rows, and cannot be used to
  probe rows outside the caller's conditions.
- Lists that page well sort by keys that do not change after insert. A deleted or moved
  anchor costs the caller a restart or a repeated/skipped row, never an error-free leak.
- Modules own the indexes that make paging fast, the `NOT NULL` constraints it requires,
  and the collation that makes Arabic order correct.
- Webhook delivery history, the custom fields missing-entity listing, and every future
  list move to `FindPage` instead of sorting in Go.

## Failure modes

| Failure | Behaviour |
|---|---|
| Adapter without `Pager` | `ErrPagingUnsupported`; never an unbounded fallback |
| Model without a one-column primary key besides `tenant_id` | `ErrPagingUnsupported` |
| System-context page on a model whose primary key includes `tenant_id` | `ErrPagingUnsupported`; page per tenant instead |
| `Limit` zero, negative, or above `MaxPageSize` | `ErrInvalidPage` |
| Sort field not a column of the model, a custom field, or the extensions column | `ErrUnsupportedOperator` |
| Duplicate sort field, or the primary key not last | `ErrInvalidPage` |
| Sort column nullable in the database | `ErrNullSortKey`, naming the field, before any query |
| Cursor malformed, of an unknown version, or issued for another table or `OrderBy` | `ErrInvalidCursor` |
| Anchor deleted, in another tenant, or outside the page's conditions | `ErrCursorStale`, all three alike; restart from the first page |
| Anchor's sort values changed since the previous page | page continues from the anchor's new position; rows may repeat or be skipped; not detected |
| Time values written with a non-UTC offset around the adapter (SQLite) | ordering wrong for those rows; the adapter itself always writes UTC |
| No tenant and no system context | refused by the isolation callback, as every query |

## Alternatives considered

- **Add `FindPage` (or ordering arguments) to `Store` itself.** Simplest for callers.
  Rejected: an incompatible change to a public SDK interface; every adapter and test double
  breaks.
- **Offset and limit.** Familiar, and supports "jump to page 7". Rejected: cost grows with
  the offset, and concurrent inserts duplicate or skip rows between pages, which is exactly
  registration day.
- **Values in the cursor (conventional keyset).** Survives a deleted or moved anchor and
  needs no lookup. Rejected for now: sort values such as names would travel in URLs and
  logs. Sealing them needs a kernel key, which waits for the secrets ADR. Decision to
  revisit 2.
- **Signed cursors.** Would stop forged anchors without resolving them under conditions.
  Rejected for now: needs a kernel key (secrets ADR), and resolving under conditions gives
  the same protection without one.
- **Ordering and limit as special `Condition`s.** No new type. Rejected: it overloads a
  predicate with presentation, the same objection ADR 0010 raised against special Find
  variants, and makes a page's shape implicit.
- **Kernel-created indexes or constraints.** Rejected: DDL on a module's table from the
  kernel crosses ownership (ADR 0004), and the right index depends on the module's queries.

## Decisions to revisit

1. **Sorting by custom fields.** Out, for the reasons in ADR 0010 §7. If list views need
   it, a projection with real columns is the route.
2. **Stale and moved anchors.** If restarts on deleted anchors, or repeats and skips on
   moved ones, prove disruptive (fast-moving waitlists, lists sorted by a mutable key), add
   sealed sort values to the cursor once the secrets ADR provides a key: they survive
   deletion and fix the anchor's position as it was when the page was served.
3. **Collation.** If deployments keep getting Arabic order wrong, a module could declare a
   sort field's collation in the SDK and the adapter apply `COLLATE` per engine.

## Sequencing

The decisions log ("Sequencing") says that after this ADR, kernel gaps pause and the
university vertical slice (Phase 1) starts, which is a human decision. When this ADR is
implemented (SDK types and helper, the adapter on both engines, webhook delivery history
and the custom fields missing-entity listing as first users) is part of that decision,
escalated in `docs/reviews/escalations.md` (2026-11-27).

## Implementation notes (2026-11-27)

1. **The anchor lookup requires exactly one row** (it reads up to two). Besides the
   system-context refusal (§3), this means a non-unique anchor is refused with
   `ErrCursorStale` rather than producing a silently wrong page.
2. **Condition values are converted to UTC too**, not only the anchor's values: once
   writes are UTC, a time filter written in a local offset would compare wrongly on
   SQLite (found by `TestDeliveryNotYetDueIsSkipped`).
3. **SQLite `INTEGER PRIMARY KEY`** is treated as NOT NULL although `PRAGMA table_info`
   reports it nullable: it is the rowid and cannot be NULL.
4. **First users:** webhook delivery history (migration 00022 adds its index). The custom
   fields missing-entity listing keeps the platform-internal `ScanExtensions`, which is
   already keyset by primary key.
5. **GORM's own timestamps are UTC too.** GORM fills `CreatedAt` and `UpdatedAt` after
   the adapter's conversion, in local time by default; `storage.GormConfig()` sets
   `NowFunc` to UTC (`TestAutoTimestampsAreUTC`, which sets a non-UTC local zone so it
   means something on a UTC runner; removing `NowFunc` fails it). Found in review.
6. **`In` over times** converts each element to UTC, like a single time value.
