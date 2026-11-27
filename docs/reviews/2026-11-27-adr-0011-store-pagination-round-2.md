# Review: ADR 0011, ordering and pagination on the module Store (round 2)

- Branch: `feat/tenant-customization` (feature branch, unpushed)
- Range: `f15e83c..9f0a6f1`. New since round 1: `369a38e` (my round-1 records, unchanged by
  the worker) and `9f0a6f1` (ADR revision and ADR index row). Docs only: no `.go` file in
  the range.
- Report: `docs/reviews/pending/adr-0011-store-pagination.md`, section "Round 2"
- Round-1 review: `docs/reviews/2026-11-27-adr-0011-store-pagination.md`
- Verdict: **CHANGES** (round 2; one required change and one cross-reference)

## What I verified myself

- `go build ./...` passes. `go test ./... -count=1` on SQLite: every package passes (no FAIL lines).
- PostgreSQL: `SANNAD_TEST_POSTGRES_DSN` is not set in this session. The range changes no
  Go code, and the full suite passed on PostgreSQL 18 in round 1, so this is not blocking.
- `9f0a6f1` touches only `docs/architecture/adr/0011-...md` and `docs/architecture/adr/README.md`.
- The C8 claim that PostgreSQL connections already write UTC is true:
  `internal/platform/storage/postgres.go` installs `RegisterUTCTimestamp`, whose codec calls
  `.UTC()` before encoding.
- System context removes the isolation predicate entirely
  (`internal/platform/tenancy/isolation.go:133` and `:178` return early). This matters for
  R1 below.

## C1 to C9

| Item | Status | Notes |
|---|---|---|
| C1 NULL sort keys | Satisfied | §5: nullability read from `information_schema.columns` / `PRAGMA table_info`, cached, refused before any query. Test plan covers both engines, both directions, and PostgreSQL ascending page 2. Failure row added. |
| C2 moved anchor | Satisfied | The false claim is gone. §4 "A moved anchor shifts the page" gives the `updated_at DESC` example and the immutable-key rule. Failure row added. Revisit 2 extended. |
| C3 forged-cursor oracle | Satisfied | Anchor read is `pk = anchor AND <page conditions>`. Outside the conditions it is `ErrCursorStale`. The cost (filtered queues restart) is stated. The changed-filter paragraph is replaced. Signed cursors are added as a rejected alternative. |
| C4 one error | Satisfied | Deleted, other tenant, and outside the conditions all return `ErrCursorStale`. "There is no system-context lookup in paging." `ErrInvalidCursor` is narrowed to malformed, version, and fingerprint. |
| C5 table binding and PK shape | **Partly** | The fingerprint covers table and `OrderBy`, and `tenant_id` is never in a cursor. But the chosen rule ("one column besides `tenant_id`") is unsafe under system context. See R1. |
| C6 validation rules | Satisfied | §3 table: model columns only. `ExtField` and the extensions column are refused. A duplicate field, or the PK anywhere but last, is refused. The PK is not appended twice. An empty `OrderBy` means PK ascending. |
| C7 JSON names | Satisfied | `order_by`, `limit`, `after`, `field`, `desc`, `next`, stated as a wire contract. §8 says the types pass `AssertPortable`. |
| C8 UTC times | Satisfied | §5 and a failure row. Note N2. |
| C9 ADR index | Satisfied | Row with status Proposed, plus a summary line. |

## Required changes

**R1. A primary key of `(key, tenant_id)` is not unique under system context.** The
revision accepts a model whose primary key is "exactly one column besides `tenant_id`",
for example `(name, tenant_id)` (`internal/platform/auth/rbac.go:63-64`). It then uses
`name` alone as the tie-break and the anchor. Inside a tenant this is correct, because the
isolation predicate supplies `tenant_id`. Under `WithSystemContext` the predicate is gone
(`isolation.go:133`, `:178`), and two consequences follow:
- The order is no longer total. Two tenants can both hold `name = 'admin'`, so a page
  boundary between them is ambiguous.
- The anchor lookup `name = 'admin' AND <conditions>` matches several rows, so the next
  page starts from an arbitrary one of them.

Either way, rows are repeated or skipped silently. This is the class of failure that C1
and C2 removed.

Required (smallest change): in §3's validation table and the failure-mode table, refuse
`FindPage` under system context on a model whose primary key includes `tenant_id`, with
`ErrPagingUnsupported`. State why: the remaining column is unique only within a tenant.
An acceptable alternative: under system context, append `tenant_id` before the key column
as the tie-break and encode it in the cursor. That would contradict "never contains
`tenant_id`", so if the worker prefers this route, the ADR must argue the exception, and I
would expect it to come back for review.

**R2. Fix the cross-reference in §2.** "so can the anchor itself (§3)". The moved-anchor
text is now in §4.

## Not blocking (for the implementation)

- **N1. SQLite and nullable primary keys.** In SQLite, a non-`INTEGER` `PRIMARY KEY`
  column can hold NULL unless it is declared `NOT NULL` (a legacy quirk), and
  `PRAGMA table_info` then reports `notnull = 0`. The C1 check applies to the appended
  primary key as well, which is correct, but it will refuse text-keyed models whose
  migration omits `NOT NULL`. The implementation should either document this in the module
  guide or check the primary key the same way and say so in the error. Query
  `information_schema.columns` with the current schema, not by table name alone.
- **N2. UTC on every write is adapter-wide.** C8 now converts every `time.Time` written
  through the adapter to UTC, not only paged sort keys. This is the safe choice (the
  instant is preserved, and it matches PostgreSQL). It is still observable: on SQLite, a
  value read back carries the UTC location instead of the writer's offset. The
  implementation should test the round trip and mention the behaviour in the module guide.
  Existing local-offset rows in a development SQLite database will not be rewritten.
- Carried from round 1: the `ConcurrentTenantsDoNotBleed` failure message, and the
  SQLite-only negative control for `43f78f8`.

## Open decisions

1. Cursor content, and 2. collation: already decided in round 1, unchanged.
3. Sequencing: still escalated (`docs/reviews/escalations.md`, 2026-11-27), unanswered. No
   ADR 0011 implementation and no Phase 1 work may start before the human answers,
   whatever the verdict on the ADR text.

The next round is the third on this checkpoint. If R1 and R2 are not resolved there, it
goes to the human, as my instructions require.
