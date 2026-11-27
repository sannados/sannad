# Checkpoint: ADR 0011, ordering and pagination on the module Store (proposed)

Branch `feat/tenant-customization`. Range `f15e83c..a1170cf`.

## What shipped

- `43f78f8` fix(storage): refuse an update naming the extensions column twice (the gap 3
  round-3 reviewer's non-blocking follow-up). `TestUpdateWithTwoKeysForTheColumnIsRefused`;
  customfields and storage packages pass on SQLite and local PostgreSQL 18 (DSN from the
  human). (Committed before `f15e83c`, which closed gap 3; listed here because it postdates
  the round-3 review.)
- `a1170cf` docs(adr): ADR 0011, status Proposed. No code.

## What the ADR decides

1. Optional `modulekit.Pager` interface + `modulekit.FindPage` helper; `Store` unchanged
   (an added method would break every adapter and test double).
2. Keyset only, no offset; `Limit` required (1..500), not defaulted; primary key appended as
   tie-break; no total in the page (`Count` exists); sort fields are columns only, no
   `ExtField` sorting; pages are not a snapshot.
3. Cursor = version + last row's primary key + `OrderBy` fingerprint; the adapter re-reads
   the anchor's sort values through the tenant-scoped query. No row values in cursors
   (names in URLs), tenant binding for free, `ErrInvalidCursor` / `ErrCursorStale`.
4. NULL sort keys refused (`ErrNullSortKey`); text order is the column's collation, Arabic
   order a module-migration concern (ICU collation on PostgreSQL); SQLite byte order in dev.
5. Indexes are the module's; documented, not enforced.
6. Expanded-OR keyset predicate (identical on both engines, handles mixed directions),
   `LIMIT n+1`.
7. Portable `PageRequest` / `PageInfo` / `Cursor` for capabilities and the gateway.
8. Tier coverage table.

## Testing

Docs only. `go build ./...` unaffected.

## Carried forward

- Implementation of ADR 0011 (SDK types, adapter on both engines, first users: webhook
  delivery history, custom fields missing listing).
- From gap 3: OpenAPI omission, synchronous purge/backfill, no extensible example module,
  WASM 50 ms flake under full-suite load.

## Open decisions

1. **Cursor content.** Options: primary-key anchor (as written: no personal data, one PK
   lookup per page, deleted anchor forces a restart); conventional values-in-cursor
   (robust to deletes, but sort values such as names travel in URLs); sealed values
   (needs a kernel key, so the secrets ADR first). Recommendation: primary-key anchor now,
   sealed values as decision-to-revisit 2.
2. **Collation.** Options: column collation, module declares ICU collation in its migration
   (as written); SDK-declared collation applied by the adapter. Recommendation: as written;
   revisit if deployments get Arabic order wrong.
3. **Sequencing (human).** The decisions log says kernel gaps pause after this ADR and
   Phase 1 starts, which is the human's decision. Whether ADR 0011's implementation comes
   before Phase 1 or as its first task belongs to that decision. Recommendation: implement
   ADR 0011 as Phase 1's first task, since the vertical slice's lists are its first users.

## Round 2: response to CHANGES (review `2026-11-27-adr-0011-store-pagination.md`)

Range now `f15e83c..9f0a6f1`. New: `369a38e` (round-1 review + escalation record, as
written), `9f0a6f1` (ADR revision + README entry). Docs only.

- **C1** §5: sort columns must be NOT NULL, checked from engine metadata
  (`information_schema.columns` / `PRAGMA table_info`), cached, refused before any query
  (`ErrNullSortKey`); tests named for both engines and directions incl. PG ascending page 2.
  Failure row added.
- **C2** §2 "not a snapshot" and §4 "A moved anchor shifts the page": the false claim
  removed; `updated_at DESC` example; advice to page by keys fixed at insert; failure row;
  revisit 2 extended to moved anchors.
- **C3** §4: anchor resolved with `pk = anchor AND <page conditions>`; outside →
  `ErrCursorStale`; cost (filtered queues restart) stated. Signed cursors added to
  alternatives.
- **C4** §4 "One error for every unresolvable anchor": deleted / other tenant / outside
  conditions all `ErrCursorStale`; no system-context lookup in paging.
  `ErrInvalidCursor` narrowed to malformed / version / fingerprint.
- **C5** Fingerprint covers table + `OrderBy`; one-column primary key besides `tenant_id`
  required, else `ErrPagingUnsupported` (§3 table, failure row); `tenant_id` never in a
  cursor.
- **C6** §3 validation table: column of the model; `ExtField` and the extensions column
  refused; duplicate field and PK-not-last refused (`ErrInvalidPage`); PK not appended
  twice; empty `OrderBy` = PK ascending.
- **C7** JSON names on `PageRequest` (`order_by`, `limit`, `after`), `Sort` (`field`,
  `desc`), `PageInfo` (`next`); stated as wire contract.
- **C8** §5: time sort keys in UTC; adapter converts on write and on compared values, both
  engines; failure row for writes around the adapter.
- **C9** ADR README: index row (Proposed) and summary line.

Open decisions: 1 and 2 decided by the reviewer (kept). 3 (sequencing) is escalated to the
human; no implementation or Phase 1 work started.

## Round 3: response to CHANGES (review `2026-11-27-adr-0011-store-pagination-round-2.md`)

Range now `f15e83c..641c6f7`. New: the round-2 review record (as written) and `641c6f7`. Docs only.

- **R1** Took the smallest fix: §3 validation table and the failure-mode table now refuse,
  under system context, `FindPage` on a model whose primary key includes `tenant_id`
  (`ErrPagingUnsupported`; page per tenant instead). "Never contains `tenant_id`" stands.
- **R2** §2 now points to §4 for the moved anchor.
- **N1** §5: SQLite non-INTEGER primary keys must be declared `NOT NULL` (error names the
  column and says so); PostgreSQL metadata lookup filters by current schema.
- **N2** §5: UTC conversion applies to every adapter write; SQLite reads back in UTC; round
  trip to be tested and noted in the module guide.

Sequencing remains escalated; no implementation or Phase 1 work started.
