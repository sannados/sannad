# ADR 0011: Ordering and Pagination on the Module Store

- Status: Proposed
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
3. **ADR 0004.** No joins. Ordering is over one module's table.
4. **Privacy.** A list can be ordered by a person's name. Whatever leaves the process as a
   cursor travels in URLs, logs and browser history.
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
    OrderBy []Sort  // the order; the primary key is appended as the final tie-break
    Limit   int     // required, 1..MaxPageSize
    After   Cursor  // empty for the first page
}

type Sort struct {
    Field string    // a column of the model
    Desc  bool
}

type PageInfo struct {
    Next Cursor     // empty when this was the last page
}

const MaxPageSize = 500
```

- **Keyset, not offset.** Page *n* costs the same as page 1, and a row inserted before the
  reader's position does not shift every later page by one (the classic offset duplicate
  or skip). On registration day both matter.
- **Deterministic.** The adapter appends the primary key (ascending, or descending when the
  last sort field is descending) so the order is total. Equal sort values never make a
  page boundary ambiguous.
- **`Limit` is required.** Zero or above `MaxPageSize` is refused (`ErrInvalidPage`), not
  defaulted: a page size is a decision about the caller's latency and memory.
- **No total count in the page.** A total is a second, often full, scan. A caller that
  needs one calls `Count`, which exists.
- **Sort fields are columns.** Validated like `Condition` fields (bare identifiers).
  Sorting by a custom field (`ExtField`) is not offered: it is an unindexed JSON
  extraction whose ordering differs by engine, the reasons ADR 0010 §7 gave. Decision to
  revisit 1.
- **Not a snapshot.** Pages are read at different times. A row whose sort value changes
  between pages can move past the reader or behind it. Keyset never repeats a row whose
  sort values did not change.

### 3. The cursor carries the last row's primary key, never its values

A conventional keyset cursor encodes the last row's sort values. Sorted by name, that puts
a person's name in a URL. Instead:

- `Cursor` is an opaque string: a version, the primary key of the last row returned, and a
  fingerprint of the `OrderBy` it was issued for. Base64url, so it is safe in a URL.
- The adapter resolves the anchor: it reads that row's sort values by primary key, through
  the ordinary tenant-scoped query. That is one primary-key lookup per page.
- **Tenant binding comes free.** A cursor presented in another tenant names a row the
  isolation predicate does not return, and is refused (`ErrInvalidCursor`). No signature
  is needed to stop cross-tenant use: the cursor addresses nothing the caller cannot
  already read.
- **Query binding.** A cursor used with a different `OrderBy` is refused
  (`ErrInvalidCursor`). Conditions are not fingerprinted: a caller that changes its
  filters between pages gets the new filter's rows after the anchor, which is what an
  interactive list wants.
- **A deleted anchor** cannot be resolved; the page is refused with `ErrCursorStale`, and
  the caller restarts from the first page. Decision to revisit 2.
- A primary key is an identifier the caller already received in the previous page, so the
  cursor discloses nothing new. It is still not to be treated as a stable public ID.

### 4. NULLs and text collation

- **Sort fields must not be NULL.** Keyset comparison over NULLs differs by engine
  (PostgreSQL sorts NULLs last ascending, SQLite first) and needs a three-branch
  predicate. A page whose anchor or any returned row has a NULL in a sort field is refused
  (`ErrNullSortKey`). Modules sort by `NOT NULL` columns; the error says which field.
- **Text order is the column's collation.** PostgreSQL uses the database or column
  collation; SQLite compares bytes. Arabic and English names therefore order differently
  between a development SQLite database and production PostgreSQL. Correct Arabic order is
  a deployment and migration concern: a module that sorts by a text column a person reads
  declares the collation on that column in its PostgreSQL migration (an ICU collation such
  as `"ar-x-icu"`), and the kernel does not choose one. Keyset pages remain correct on both
  engines, because the predicate and the `ORDER BY` use the same collation. Tests assert
  ordering on non-text keys or ASCII text. Decision to revisit 3.

### 5. Indexes are the module's, and the kernel says so

A keyset page is fast only with an index on `(tenant_id, sort fields…, primary key)`. The
module declares it in its own migration; the kernel cannot create DDL for a module's
table. `FindPage` documents the index it needs, and the module-authoring guide gains the
rule. The kernel does not inspect the query plan: that is engine-specific and belongs in a
module's own load test, which the blueprint already requires for registration.

### 6. The adapter renders the page per engine

For `OrderBy a ASC, b DESC` plus primary key `id`, after anchor values `(a0, b0, id0)`:

```sql
WHERE <conditions> AND <isolation>
  AND (a > a0 OR (a = a0 AND (b < b0 OR (b = b0 AND id < id0))))
ORDER BY a ASC, b DESC, id DESC
LIMIT limit + 1
```

The expanded `OR` form, not a row-value comparison `(a, b, id) > (…)`, because mixed
directions cannot use a row value, and the expanded form is identical on both engines. One
extra row tells the adapter whether a next page exists; it is not returned. The anchor read
and the page read run in one transaction when the caller's handle is transactional, and
separately otherwise.

Custom fields (ADR 0010) apply unchanged: rows of an `Extensible` model are filtered on
read, and `ExtField` conditions work in a page's conditions.

### 7. Transport-neutral contracts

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
(§3).

### 8. Tier coverage

| Tier | Paging |
|---|---|
| Embedded, `Storage: kernel` | `modulekit.FindPage` over the kernel adapter |
| Embedded, `Storage: own` | the module's own; it should use the same contract types for its capabilities |
| WASM | no store; consumes paged capabilities through `PageRequest` / `PageInfo` |
| External app | paged capabilities and gateway routes, cursor as a string |

## Consequences

- Modules can serve large ordered lists in bounded memory and constant time per page.
- `Store` and every existing adapter are unchanged; paging is opt-in per adapter.
- Cursors carry no personal data and cannot address another tenant's rows.
- Modules own the indexes that make paging fast, and the collation that makes Arabic
  order correct. The kernel documents both and enforces neither.
- A deleted anchor costs the caller a restart from the first page.
- Webhook delivery history, the custom fields missing-entity listing, and every future
  list move to `FindPage` instead of sorting in Go.

## Failure modes

| Failure | Behaviour |
|---|---|
| Adapter without `Pager` | `ErrPagingUnsupported`; never an unbounded fallback |
| `Limit` zero, negative, or above `MaxPageSize` | `ErrInvalidPage` |
| Sort field not a column identifier, or a custom field | `ErrUnsupportedOperator` |
| Cursor malformed, issued for another `OrderBy`, or naming a row the tenant cannot read | `ErrInvalidCursor` |
| Anchor row deleted | `ErrCursorStale`; restart from the first page |
| NULL in a sort field of the anchor or a returned row | `ErrNullSortKey`, naming the field |
| No tenant and no system context | refused by the isolation callback, as every query |

## Alternatives considered

- **Add `FindPage` (or ordering arguments) to `Store` itself.** Simplest for callers.
  Rejected: an incompatible change to a public SDK interface; every adapter and test double
  breaks.
- **Offset and limit.** Familiar, and supports "jump to page 7". Rejected: cost grows with
  the offset, and concurrent inserts duplicate or skip rows between pages, which is exactly
  registration day.
- **Values in the cursor (conventional keyset).** Survives a deleted anchor and needs no
  lookup. Rejected for now: sort values such as names would travel in URLs and logs.
  Sealing them needs a kernel key, which waits for the secrets ADR. Decision to revisit 2.
- **Ordering and limit as special `Condition`s.** No new type. Rejected: it overloads a
  predicate with presentation, the same objection ADR 0010 raised against special Find
  variants, and makes a page's shape implicit.
- **Kernel-created indexes.** Rejected: DDL on a module's table from the kernel crosses
  ownership (ADR 0004), and the right index depends on the module's queries.

## Decisions to revisit

1. **Sorting by custom fields.** Out, for the reasons in ADR 0010 §7. If list views need
   it, a projection with real columns is the route.
2. **Stale anchors.** If restarts on deleted anchors prove disruptive (fast-moving
   waitlists), add sealed sort values to the cursor once the secrets ADR provides a key.
3. **Collation.** If deployments keep getting Arabic order wrong, a module could declare a
   sort field's collation in the SDK and the adapter apply `COLLATE` per engine.

## Sequencing

The decisions log ("Sequencing") says that after this ADR, kernel gaps pause and the
university vertical slice (Phase 1) starts, which is a human decision. Whether this ADR's
implementation (SDK types and helper, the adapter on both engines, webhook delivery
history and the custom fields missing-entity listing as first users) lands before
Phase 1 or as its first task is part of that decision.
