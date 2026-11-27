# Review: ADR 0011, ordering and pagination on the module Store (round 3)

- Branch: `feat/tenant-customization` (feature branch, unpushed)
- Range: `f15e83c..641c6f7`. New since round 2: `5db920a` (my round-2 records, committed
  unchanged by the worker) and `641c6f7` (ADR revision). `641c6f7` touches only
  `docs/architecture/adr/0011-store-ordering-and-pagination.md`. No `.go` file changes
  anywhere in `f15e83c..641c6f7`.
- Report: `docs/reviews/pending/adr-0011-store-pagination.md`, section "Round 3"
- Earlier rounds: `2026-11-27-adr-0011-store-pagination.md`,
  `2026-11-27-adr-0011-store-pagination-round-2.md`
- Verdict: **APPROVE** (the ADR text, as a decision). Implementation stays blocked on the
  open sequencing escalation.

## What I verified myself

- `go build ./...` passes.
- `go test ./... -count=1` on SQLite: every package passes except
  `internal/kernel/conformance`, where `TestSettingsConformance_ConcurrentTenants` failed
  once under full-suite load with `write alpha: database is locked (5) (SQLITE_BUSY)`
  (`settings_test.go:205`). Re-run alone three times, and the whole package once more:
  all pass. No Go code changed in the range, so this is a pre-existing, load-dependent
  test. It does not block a docs-only checkpoint. Follow-up below.
- PostgreSQL: `SANNAD_TEST_POSTGRES_DSN` is not set in this session. Docs-only range, and
  the full PostgreSQL suite passed in round 1, so not blocking.
- R1 can be implemented as written: the adapter can detect system context
  (`internal/platform/tenancy/isolation.go:78` `IsSystemContext`, and
  `pkg/modulekit/runtime.go:60` exposes the same).

## R1, R2, N1, N2

| Item | Status | Notes |
|---|---|---|
| R1 system context on `(key, tenant_id)` keys | Satisfied | §3 row: under system context, a model whose primary key includes `tenant_id` gets `ErrPagingUnsupported`. The reason is given: the remaining column is unique only within a tenant, so neither the tie-break nor the anchor is unique. The failure-mode table has the same row, with "page per tenant instead". "Never contains `tenant_id`" (§4) stands, so the alternative that would need an argued exception was not taken. With a one-column primary key, system-context paging stays allowed. That is correct, because that key is unique across tenants. |
| R2 cross-reference | Satisfied | §2 now reads "(§4)". |
| N1 SQLite nullable text PK, PG schema filter | Recorded | §5 implementer notes. The error names the column and says that `NOT NULL` is needed. The `information_schema.columns` lookup filters by the current schema. |
| N2 adapter-wide UTC | Recorded | §5: the conversion applies to every write through the adapter. On SQLite a time reads back in UTC. The round trip gets a test and a note in the module guide. |

I checked the whole ADR for consistency after the edit. §4 still says "There is no
system-context lookup in paging" (paging never raises its own privilege), and the new rule
does not contradict it. The Consequences line "cannot address another tenant's rows" still
holds inside a tenant. Under system context, the caller is trusted and cross-tenant by
definition. The ADR keeps `Store` unchanged and adds `Pager` as an optional interface, so
no public SDK contract changes incompatibly. No earlier ADR decision is overturned:
ADR 0006's small query surface is extended additively, which the round-1 review accepted.

## Conditions on this approval

1. The worker sets ADR 0011 `Status: Accepted` and updates the ADR index row and the README
   summary line (it says "(proposed)"). This follows the ADR 0010 precedent.
2. **No ADR 0011 implementation and no Phase 1 work** until the human answers the
   sequencing escalation (`docs/reviews/escalations.md`, 2026-11-27). Approving the ADR
   text does not answer it.

## Not blocking (follow-ups)

- **New:** `TestSettingsConformance_ConcurrentTenants` depends on machine load. Its
  concurrent SQLite writes surface `SQLITE_BUSY` under full-suite parallelism. The testing
  bar says timing-sensitive tests must not depend on machine load. Either retry the
  conflict (`storage.IsConflict`) in the test's writer, or open the test database with a
  busy timeout. Keep the cross-tenant assertion unchanged.
- Carried: the `ConcurrentTenantsDoNotBleed` failure message, the SQLite-only negative
  control for `43f78f8`, and gap 3's OpenAPI omission, synchronous purge/backfill, missing
  extensible example module, and the WASM 50 ms flake.
- For the implementation: the negative controls should include system-context paging on
  `(name, tenant_id)` with the refusal removed. Two tenants that share a key must then show
  a repeated or skipped row. This is the test that proves R1.

## Open decisions

1. Cursor content and 2. collation: decided in round 1, unchanged.
3. Sequencing: escalated to the human, still unanswered.
