# Review: ADR 0011, ordering and pagination on the module Store (round 1)

- Branch: `feat/tenant-customization` (feature branch, unpushed)
- Range: `f15e83c..a1170cf` (`a1170cf`, the ADR, docs only), plus `43f78f8` (the storage
  follow-up from the gap 3 round-3 review, committed just before `f15e83c`)
- Report: `docs/reviews/pending/adr-0011-store-pagination.md`
- Verdict: **CHANGES**

## What I verified myself

- `go build ./...` passes.
- `go test ./... -count=1` on SQLite: all packages pass. (One earlier cached run reported a
  FAIL that I could not reproduce in two uncached full runs. This is consistent with the
  known WASM 50 ms flake under load, which is already carried forward.)
- `go test ./... -count=1 -p 1` on local PostgreSQL 18 (DSN from the human), with
  `SANNAD_TEST_POSTGRES_REQUIRED=1` and `TZ=Africa/Cairo`: every package passes except
  `internal/kernel/conformance`. There, `TestPolicyConformance_ConcurrentTenantsDoNotBleed`
  failed with `FATAL: sorry, too many clients already (SQLSTATE 53300)`. When I re-ran the
  package on its own, it passed. The failure is environmental (connection exhaustion), and
  the code it exercises is outside this range. It is not blocking. One note for later: when
  a beta call fails with a connection error, the test reports "escaped the veto". The test
  should print the error it actually got, because that message reads like a tenant bleed.
- The claims in the ADR match the code. `Store` (`pkg/modulekit/storage.go`) has
  `Find`/`First`/`Count`/`Create`/`Update`/`Delete`/`Transact` and no ordering.
  `validateFieldName` accepts bare identifiers only, and `ErrUnsupportedOperator` exists.
  Webhook delivery history sorts in Go (`internal/platform/webhooks/endpoints.go:175`).
  `Transact` hands `fn` a `*GormStore`, so the transactional handle can implement `Pager`.
  No kernel decorator wraps the `Store`, so none would hide `Pager`.

## `43f78f8`: accepted

`columnKeys` collects every key that GORM would write to the extensions column, and
`checkOneExtensionsKey` refuses more than one before `normalizeExtensionsKey` runs.
`TestUpdateWithTwoKeysForTheColumnIsRefused` passes on both engines.

**Negative control, run by me:** I disabled the `checkOneExtensionsKey` call in `gorm.go`.
On SQLite the test then fails 3 out of 3 times with
`two keys for one column: want ErrExtensionValue, got <nil>`. On PostgreSQL it still
passes, because PostgreSQL has its own refusal for the same column (round-3 probe), so the
control proves the mechanism on SQLite only. That is acceptable. I restored the file with
`git checkout`.

## ADR 0011: the direction is right

These parts hold up well:

- **An optional `Pager` with a refusing helper.** `Store` stays compatible, and there is
  no silent unbounded fallback.
- **Keyset only, and `Limit` is required.** No default is applied. This is "declared, not
  defaulted" done properly.
- **Primary key as the tie-break.** The order is total.
- **No total in the page, and no `ExtField` sorting.** This is consistent with ADR 0010 §7.
- **Expanded-OR predicate.** It handles mixed directions on both engines.
- **The kernel does not create indexes on module tables.** This respects ADR 0004
  ownership.

The ADR extends ADR 0006's query surface additively. It overrides no earlier ADR: ADR 0010
§7 explicitly deferred ordering to this ADR.

The anchor design has four consequences that the text either does not state or states
wrongly. Two of them are correctness problems that would ship silently.

## Required changes

**C1. NULL sort keys are silently skipped, not refused.** §4 refuses a NULL "in the anchor
or any returned row". But the predicate `a > a0` never matches a NULL row, so after the
first page the predicate excludes NULL rows instead of returning them. The reader never
sees them and the error never fires. Whether page 1 even shows the NULLs depends on engine
and direction (PostgreSQL ASC sorts NULLs last, SQLite ASC sorts them first). On
PostgreSQL ASC, a NULL row is lost silently unless the whole list fits on one page.
Required: the adapter must establish that each sort column is non-nullable before it runs
the page, and refuse with `ErrNullSortKey` otherwise. Two ways to do that: check the
engine catalog once per (table, column) and cache the result (`PRAGMA table_info` /
`information_schema.columns`), or use an equivalent check that does not depend on which
rows happen to be returned. Add a failure-mode row, and a test plan item that inserts a
NULL row on both engines, in both directions.

**C2. A moved anchor repeats or skips rows. The guarantee in §2 is false as written.**
"Keyset never repeats a row whose sort values did not change" holds for values-in-cursor
pagination. It does not hold here, because the anchor's sort values are re-read when the
next page is requested. Example: `OrderBy updated_at DESC`. A user edits the last row of
page 1. That row is now the newest, so page 2 starts from the top again and repeats every
unchanged row. A move in the other direction skips rows. Required: correct the §2 bullet;
add a Failure modes row ("anchor's sort values changed between pages: the next page starts
from the anchor's new position, so rows may repeat or be skipped"); and add a §5/module
guide rule: paged lists should sort on keys that do not change after insert (codes,
creation time, sequence numbers), and a mutable sort key carries this risk. Extend
decision-to-revisit 2 to cover it, since sealed values fix both problems.

**C3. A forged cursor is an ordering oracle inside the tenant.** The cursor is unsigned,
and its fingerprint covers only `OrderBy`, which anyone can compute. Any caller can
therefore build a cursor naming any primary key in the tenant. Conditions are not applied
to the anchor read, so a caller whose list is restricted by conditions (for example "my
advisees", or one org unit) can name a row outside that restriction. The page that comes
back then shows where that hidden row's sort value (a grade, a date of birth) falls
relative to the rows the caller can see. It also shows whether that primary key exists in
the tenant at all. The claim that "the cursor addresses nothing the caller cannot already
read" holds only at tenant granularity. Required: resolve the anchor under the same
conditions as the page. An anchor that no longer matches them is `ErrCursorStale`. Then
replace the "conditions are not fingerprinted ... the new filter's rows after the anchor"
paragraph. A changed filter still works, unless the anchor falls outside the new filter,
in which case it is stale. State the cost: a queue whose processed rows leave the filter
restarts more often. State also that sealing (decision-to-revisit 2) would remove the need.

**C4. A cross-tenant cursor and a deleted anchor must look identical.** §3 and the failure
table give `ErrInvalidCursor` for "naming a row the tenant cannot read" and
`ErrCursorStale` for "anchor row deleted". Inside the isolation predicate these two cases
cannot be told apart. The only way to tell them apart is a lookup outside the tenant, and
that lookup would be a cross-tenant existence oracle. Required: both cases (and, after C3,
an anchor outside the conditions) return `ErrCursorStale`. State that the anchor read never
uses system context unless the caller is already in system context. `ErrInvalidCursor`
stays for a malformed cursor, a wrong version, a wrong fingerprint, and C5.

**C5. Bind the cursor to the table, and define the primary-key shape.** The fingerprint
covers `OrderBy` only. A cursor from one list, presented to a different model with the
same `OrderBy`, resolves its key in the wrong table. Required: the fingerprint includes the
table name. Primary keys also need a rule. The ADR assumes one column, but composite keys
exist in the tree (`internal/platform/auth/rbac.go:63-64`, `(name, tenant_id)`), and a
module can declare one. Required: `FindPage` refuses a model whose primary key is not
exactly one column, with a named error. Alternatively, define the composite encoding, and
in that case `tenant_id` must never be encoded in a cursor.

**C6. State the remaining validation rules.** Three rules are missing from the text:
- A sort field must be a column of the model, not just a bare identifier. On an
  `Extensible` model, sorting by the extensions column itself is refused (a JSON blob
  orders differently on each engine, which is the same reason ADR 0010 §7 gives).
- The adapter does not append the primary key a second time when `OrderBy` already ends
  with it.
- An empty `OrderBy` is either refused or means primary-key order. Choose one and state
  it.

**C7. Give the portable types JSON names.** `PageRequest`, `Sort` and `PageInfo` cross
the gateway and WASM, so their field names are a wire contract. Required: add JSON tags in
§2 (for example `order_by`, `limit`, `after`, `field`, `desc`, `next`) and say in §7 that
these types pass `AssertPortable`.

**C8. Times on SQLite are text.** On SQLite, GORM stores `time.Time` as text. A local
offset (`TZ=Africa/Cairo`, which has DST) makes text order differ from time order, so
"tests assert ordering on non-text keys" is not enough. Required: one sentence in §4.
Time sort keys must be written in UTC so that SQLite text order equals time order, and
tests that order by time use UTC values.

**C9. ADR index.** Add 0011 to `docs/architecture/adr/README.md` with status Proposed.

## Open decisions

1. **Cursor content: primary-key anchor, kept** (with C2 to C4). Reason: no personal data
   goes into URLs or logs, and sealed values need a kernel key that the secrets ADR has not
   provided yet. Revisit 2 records the upgrade path.
2. **Collation: as written.** The module declares an ICU collation in its own migration.
   Reason: the kernel creates no DDL on module tables (ADR 0004). Keyset pages stay
   correct under any collation, because the predicate and `ORDER BY` share it. Revisit 3
   records the SDK route.
3. **Sequencing: not mine to decide.** The decisions log says starting Phase 1 is a human
   decision. Whether ADR 0011 is implemented before Phase 1 or as its first task belongs to
   that decision. The blueprint also makes Phase 0's exit "gap 3 merged", and merging is
   the human's. I have filed the question in `docs/reviews/escalations.md` now, so the
   human can answer while C1 to C9 are made. The ADR revisions may proceed. No ADR 0011
   implementation and no Phase 1 work starts before the human answers.

## Not blocking

- The `ConcurrentTenantsDoNotBleed` failure message (see above).
- The `43f78f8` negative control proves the mechanism on SQLite only (see above).
