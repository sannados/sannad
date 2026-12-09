# Decisions log

Every decision made at a review checkpoint, newest last. The reviewer appends; the
human may overrule any entry by writing below it. Earlier decisions (before this log)
are recorded in the ADRs and the roadmap.

## Decisions made before the automated loop

- **Module policy** is required; `ModulePolicyAllEnabled()` is the explicit one-line
  opt-out. No environment-dependent defaulting.
- **Calls and hook dispatch** with neither a tenant nor a system context are refused.
  System-context calls are audited, and fail if the audit write fails.
- **RBAC:** a role can grant only what it holds; the last owner of a tenant is protected,
  except that a sole account may always erase itself.
- **Settings:** each setting declares `OnInvalid`; type never changes; writes need
  `settings:write:<module>`; no secrets in settings. Org-unit scope and secrets are
  deferred to their own ADRs. A secrets ADR is required before any payment or
  external-integration module.
- **Custom fields (ADR 0010):** JSON column on the owning row; deleted fields' values are
  hidden, covered by erasure and export, purgeable, and can never be resurrected under a
  reused key; required applies on create and on clearing; localized labels; per-module
  `customfields:write:<module>`; personal-data flag; event opt-out.
- **Storage:** retries go through `storage.Retry`, bounded by time. Every
  storage-touching test runs on SQLite and PostgreSQL.
- **Sequencing:** after gap 3, the next item is the Store ordering/pagination ADR. After
  that, kernel gaps pause and the university vertical slice (Phase 1 of the blueprint)
  starts. Starting Phase 1 is a human decision: escalate.

## 2026-11-27: ADR 0010 custom fields and RevokeRole retry (round 1, CHANGES)

RevokeRole under `storage.Retry` is accepted (negative control re-run by the reviewer:
without the retry the SQLite loser surfaces `SQLITE_BUSY`). ADR 0010 reflects every
recorded custom-fields decision but returns for four changes
(`docs/reviews/2026-11-27-adr-0010-custom-fields.md`): C1 a locking or compare-and-swap
rule so a concurrent read-modify-write cannot resurrect purged or erased values, plus a
final no-holder check before a purged key is freed; C2 a stated rule for which
(module, entity type) definitions the event filter applies to, its fail behaviour, and an
honest §9 limit for raw-JSON (WASM) payloads; C3 a `live`/`deleted`/`purging` state with
restore refused while purging; C4 `personal_data` may go false to true but not true to
false. Open questions decided: restore is kept (same definition, not reuse); key reuse is
refused until purge (no shape change); `in_events` defaults to `true` as the human
recorded ("event opt-out").

## 2026-11-27: ADR 0010 custom fields (round 2, APPROVE)

C1 to C4 are satisfied (`docs/reviews/2026-11-27-adr-0010-custom-fields-round-2.md`):
one locked read-modify-write path (`FOR UPDATE` on PostgreSQL, engine serializability on
SQLite, stated as a limit of the negative control) for module updates, purge, backfill
and erasure, with a no-holder count before a key is freed; event filtering resolves
`Extensions` by the directly containing `Extensible` struct and the stamped publisher's
declared types, strips what does not resolve, and states that raw-JSON WASM payloads are
not filtered; `live`/`deleted`/`purging` with restore refused while purging;
`personal_data` may go false to true only. The ADR may move to Accepted and gap 3
implementation may start, with three editorial edits in the acceptance commit: the
erasure failure row says the merge never carries a purged or erased value forward (a
module's stale write of visible values is its own lost update); §3 says SQLite is
serializable in any journal mode rather than naming only `SQLITE_BUSY_SNAPSHOT`; and
`ErrFieldKeyPending` and `MaxFields` count `purging` as unpurged. The `onRevokeRetry`
seam removal is accepted; the retry negative control was re-run and fails as expected.

## 2026-11-27: gap 3 custom fields implementation (round 1, CHANGES)

Build, vet and the SQLite suite pass. The reviewer's own negative control (removing
Create validation) fails as expected. PostgreSQL has never run on this branch: no DSN, the
branch is unpushed, and the local PostgreSQL 18 needs credentials the human must supply.
The review (`docs/reviews/2026-11-27-gap-3-custom-fields.md`) returns six changes:
- C1: a stale definitions cache in a second process let a purged personal value resurrect
  under a reused key, reproduced. The key may be freed only once the cache TTL has passed
  since the field left `live`.
- C2: erasure through a stale cache left personal data, reproduced. Erasure reads
  definitions uncached and removes keys that have no definition.
- C3: a projection struct on the same table read hidden values and overwrote them
  unvalidated, reproduced. Extensible tables are resolved by table.
- C4: guard the PostgreSQL `int` cast against other tenants' rows.
- C5: run the full suite on PostgreSQL, including the `FOR UPDATE` control.
- C6: ADR 0010 text follows implementation note 1.

Open questions decided: the hook value-type check at dispatch is accepted (`HookPoint`
declares no value type). Transformer points refusing custom-field values is accepted (safe,
loud). The Store ordering ADR waits for approval of this checkpoint.

## 2026-11-27: gap 3 custom fields implementation (round 2, CHANGES)

The review is `docs/reviews/2026-11-27-gap-3-custom-fields-round-2.md`. Build, vet and the
full suite pass on SQLite and on local PostgreSQL 18 (DSN from the human). The reviewer
ran the `FOR UPDATE` negative control on PostgreSQL: both race tests fail with the lock
removed. The reviewer also ran the C1 (quarantine 0) and C2 (cached erasure read)
controls, and both fail as expected. C1, C2, C4, C5 and C6 are satisfied. C3 is not fully
satisfied, and one change, C7, is required. The update-key check compares `changes` keys
with the extensions column name only. GORM also resolves a key by its Go field name. So
`Update(&PersonRaw{}, {"Blob": ...})` writes an undefined key and destroys a hidden
personal value, and the reviewer reproduced this. A registered model whose `Extensions`
field has a column tag that differs from its Go name skips validation the same way. C7
resolves keys through `Schema.LookUpField` as well as by column name, in both
`checkForeignUpdate` and `normalizeExtensionsKey`, with tests on both engines. Not
blocking: the quarantine assumes one definitions TTL across processes, and note 8 should
say so. Once C7 lands, the checkpoint can be approved and the Store ordering ADR follows.
A third CHANGES round on this checkpoint escalates.

## 2026-11-27: gap 3 custom fields implementation (round 3, APPROVE)

The review is `docs/reviews/2026-11-27-gap-3-custom-fields-round-3.md`. Build passes, and
the full suite passes on SQLite and on local PostgreSQL 18 (DSN from the human). C7 is
satisfied. `tableShape.touches` resolves an `Update` key the way GORM does: through
`Schema.LookUpField`, or as the column name in any case. `checkForeignUpdate` refuses a
match, and `normalizeExtensionsKey` routes it to the locked, validated merge.
`TestUpdateByGoFieldNameIsGoverned` covers the registered model and the foreign struct. The
reviewer's negative control (the `LookUpField` branch disabled) fails as expected. ADR 0010
notes 8 and 10 record the same-TTL assumption and the Go-name keys. The reviewer also
probed one map carrying two keys for the same column. No undefined value was stored on
either engine, because PostgreSQL refuses and SQLite keeps the merged value. A follow-up,
not blocking: refuse when more than one key resolves to the extensions column, so the
result never depends on map order. Gap 3 is approved, and the Store ordering/pagination
ADR is next.

## 2026-11-27: ADR 0011 Store ordering and pagination (round 1, CHANGES)

The review is `docs/reviews/2026-11-27-adr-0011-store-pagination.md`. Build passes. The
full suite passes on SQLite. On local PostgreSQL 18 (DSN from the human) every package
passes, except one conformance test that hit `too many clients`; that package passed on
re-run. `43f78f8` (refuse two keys for the extensions column) is accepted, and the
reviewer's negative control fails on SQLite as expected. The direction of ADR 0011 is
accepted: an optional `Pager`, keyset pagination only, a required `Limit`, and a
primary-key anchor in the cursor. The ADR returns for nine changes:
- C1: NULL sort keys are silently skipped after page 1. Check non-nullability from the
  catalog instead of from the returned rows.
- C2: a moved anchor repeats or skips rows. Correct the §2 claim, add a failure row, and
  advise immutable sort keys.
- C3: resolve the anchor under the page's conditions, so that a forged cursor cannot reveal
  where a row outside the caller's filter sorts.
- C4: a cross-tenant cursor and a deleted anchor both return `ErrCursorStale`, and no
  system-context lookup is used to tell them apart.
- C5: the fingerprint includes the table, and keys must be one column, or the composite
  encoding is defined without `tenant_id`.
- C6: state the sort-field validation rules: model columns only, never the extensions
  column, no duplicate primary key, and a rule for an empty `OrderBy`.
- C7: JSON names for the wire types.
- C8: time sort keys in UTC, because SQLite compares them as text.
- C9: add ADR 0011 to the ADR index.

Open questions decided: keep the primary-key cursor (no personal data in URLs; sealed
values wait for the secrets ADR). Collation stays the module's own migration concern
(the kernel creates no DDL on module tables). Sequencing is escalated to the human, as
this log requires. The worker may revise the ADR, but no ADR 0011 implementation and no
Phase 1 work starts until the human answers.

## 2026-11-27: ADR 0011 Store ordering and pagination (round 2, CHANGES)

Review: `docs/reviews/2026-11-27-adr-0011-store-pagination-round-2.md`. Docs-only range
`f15e83c..9f0a6f1`. Build passes, and the SQLite suite was re-run. PostgreSQL was not
re-run because the DSN is not set and no Go code changed. C1 to C4 and C6 to C9 are
satisfied. C5 is only partly satisfied. The fingerprint now binds the table and
`tenant_id` stays out of the cursor. But the new rule accepts a primary key of
"one column besides `tenant_id`", and that column is unique only inside a tenant. Under
`WithSystemContext` the isolation predicate is removed, so the order is no longer total
and the anchor can match several rows. Rows would then be repeated or skipped silently.
R1: refuse `FindPage` under system context on such a model (`ErrPagingUnsupported`).
R2: fix the §2 cross-reference (§3 should be §4). Not blocking: SQLite non-INTEGER primary
keys report as nullable unless declared `NOT NULL`. The UTC conversion on write applies to
the whole adapter. Sequencing is still escalated and unanswered: no implementation and no
Phase 1 work start. A third CHANGES round on this checkpoint goes to the human.

## 2026-11-27: ADR 0011 Store ordering and pagination (round 3, APPROVE)

Review: `docs/reviews/2026-11-27-adr-0011-store-pagination-round-3.md`. The range
`f15e83c..641c6f7` is docs only. Build passes. On SQLite every package passes except one
run of `TestSettingsConformance_ConcurrentTenants`, which failed under full-suite load
with `SQLITE_BUSY` and passed four times on re-run. That test is pre-existing and
load-dependent, and fixing it is a follow-up. PostgreSQL was not re-run, because the DSN
is not set and no Go code changed. R1 is satisfied: under system context, `FindPage` on a
model whose primary key includes `tenant_id` is refused with `ErrPagingUnsupported` (§3 and
the failure table, with the reason). `tenant_id` stays out of the cursor. R2 is satisfied.
N1 and N2 are recorded in §5 for implementers. The ADR is approved as a decision, on two
conditions. First, the worker marks it Accepted in the ADR, the index row and the README
summary, as with ADR 0010. Second, no ADR 0011 implementation and no Phase 1 work starts
until the human answers the sequencing escalation, which approval does not answer. For the
implementation, the R1 negative control is system-context paging over two tenants that
share a key, with the refusal removed.

## 2026-11-27: ADR 0011 implementation (ESCALATE)

Review: `docs/reviews/2026-11-27-adr-0011-implementation.md`. Range `80a1df1..0f610ae`.
Build passes. The full suite passes on SQLite, and on local PostgreSQL 18 (DSN from the
human, `-p 4`, `TZ=Africa/Cairo`). Two negative controls I ran myself fail as expected:
the anchor resolved without the page's conditions, and the system-context refusal removed.
I am escalating for two reasons. First, the gate in this log, "no ADR 0011 implementation
until the human answers the sequencing escalation", has no recorded answer:
`escalations.md` is blank. The relayed "ok go on next" does not choose A, B or C. What was
done is A, or B without the recommended merge, and I will not ratify that reading on the
human's behalf. Second, the code needs changes if work continues:
- C1: GORM's default `NowFunc` fills `CreatedAt` and `UpdatedAt` in local time. A probe on
  SQLite under Cairo time stored `+02:00`. This contradicts the "always UTC" claim and
  mis-orders and mis-filters the `created_at` key the ADR recommends. Fix: a UTC `NowFunc`
  in `GormConfig()`, plus a test on both engines.
- C2: an `AssertPortable` test for the paging wire types.
- C3: a test of `FindPage` on a `Transact` handle.

Decided: cursors on the deliveries route wait for list views. The custom fields listing
stays on `ScanExtensions`. Phase 1 must not start without an explicit letter from the human.

## 2026-11-27: ADR 0011 implementation (round 2, APPROVE)

Review: `docs/reviews/2026-11-27-adr-0011-implementation-round-2.md`. Range
`80a1df1..2093475`. Round-2 commits are `cd3ce35` and `2093475`. The human's answer to the
round-1 escalation was relayed in chat as the single letter "A": keep the work, fix C1 to
C3, re-review, merge, then Phase 1. It names one option, which is the explicit letter this
log asked for, so I accept it. The `Answer:` line in `escalations.md` is still the human's
to fill in, and merging confirms the choice. C1 is satisfied. `GormConfig()` sets a UTC
`NowFunc`, and both production open paths use it. With `NowFunc` removed,
`TestAutoTimestampsAreUTC` fails with `+02:00` stored (my own control). C2 is satisfied:
`AssertPortable` and the JSON wire shape are tested for the paging types. C3 is satisfied:
`TestPagingInsideATransaction` pages a `Transact` handle and sees its own uncommitted row,
on both engines. N1 was taken (`In` over times converts to UTC). Build passes. On local
PostgreSQL 18 (DSN from the human, `-p 4`, `TZ=Africa/Cairo`) every package passes. On
SQLite there were two runs. Each had one known load flake (N3): the `SQLITE_BUSY` settings
conformance test in one, the WASM time limit in the other. Both pass alone. The branch is
ready for the human to merge. Phase 1 starts only when the human starts it.

## 2026-12-06: product direction, ADR 0012 and ADR 0013 (round 1, ESCALATE)

Review: `docs/reviews/2026-12-06-product-direction.md`. Range `dc01922..7d2717a`, docs
only. Build passes. The SQLite suite passes except the known load flake
`TestSettingsConformance_ConcurrentTenants` (`SQLITE_BUSY`), which passes when run alone.
PostgreSQL was not run: the DSN is not set and no Go code changed. The owner's goals, as
quoted, are recorded faithfully, and the direction is consistent with ADR 0002, 0004 and
0010, and with "the kernel ships no domain module". The ADR 0013 effect declaration is
correctly "declared, not defaulted", and read-only is a safe default for the tenant agent
policy. I escalate on five grounds. The work reorders the plan before Phase 1. ADR 0013
changes the security model (delegated agent identity, tenant agent policy). ADR 0013 §1
makes registration refuse undocumented exposed capabilities, which is an incompatible
behaviour change in the SDK. ADR 0012 creates new repositories. Worker-authored
guardrails are given binding force in `AGENTS.md`. If the direction is kept, five changes
are required: C1, fold the stale "Two audiences" section into "Three audiences". C2, mark
the blueprint's academic `calendar`, `common/v1` product refs and dotted setting keys as
superseded pending revision. C3, the request idempotency key in ADR 0013 §4 is new work,
not an existing mechanism. C4, the agent policy binds only tokens that identify an agent.
C5, state WASM tier coverage, `AssertPortable` for the new types, and the migration of
existing exposed capabilities. No ADR 0012 or 0013 implementation, blueprint revision or
Phase 1 work starts until the human answers in `escalations.md`.

## 2026-12-06: product direction, ADR 0012 and ADR 0013 (round 2, APPROVE)

Review: `docs/reviews/2026-12-06-product-direction-round-2.md`. Range `dc01922..677ab4c`,
docs only. Build passes, and the SQLite suite passes in full. PostgreSQL was not run: no
DSN is set and no Go code changed. The worker entered the human's answers in
`escalations.md` from chat, "at the human's standing request". Only the `Answer:` line
changed. Each item is explicit, so I accept them on the 2026-11-27 precedent. The answers:
1 A (prep first); 2 the guardrails bind once ADR 0012 is accepted; 3 GitHub,
`sannados/commons` and `sannados/<product>`; 4 accept ADR 0013 §3 with C4's limit;
5 the shared layer is named `commons`; 6 `common/v1` is reviewed by the reviewer agent,
then approved by the human; 7 the load target is deferred. C1 to C5 are satisfied, and
N1 to N3 were taken. C5's list of exposers was not in the ADR, so I recorded it in the
review: every in-repo exposer is a test fixture. None is under `examples/`. Decided: ADR
0012 and ADR 0013 may be marked Accepted as the first commit of the next step. For ADR
0013, §1 is accepted for implementation, and §2 to §6 as the direction for gap 9, with
their own review when designed. The guardrails in `AGENTS.md` bind from that point. The
worker may implement ADR 0013 §1 in the kernel. Its breaking registration rule has the
human's acceptance, so the implementation review checks it on its merits. It does not
re-escalate on that ground alone. Phase 1 still starts only when the human starts it.
Non-blocking: ADR 0013 §3 "never callable by an agent" should read "by an identified
agent". `PROCESS.md` could record the human's standing exception that lets the worker
enter relayed answers.

## 2026-12-06: ADR 0013 §1 implementation, capability docs (round 1, CHANGES)

Review: `docs/reviews/2026-12-06-adr-0013-capability-docs.md`. Range `d703bba..1a3c4eb`
on `feat/capability-docs`. Build passes. The full suite passes on SQLite and on local
PostgreSQL 18 (DSN from the human, `-p 4`, `TZ=Africa/Cairo`). The implementation stays
within ADR 0013 §1. `Effect`, `CapabilityDoc`, `Descriptor.Docs` and `ValidateDocs` were
added. Registration refuses an exposed capability that has no doc, an empty or unknown
effect, or an empty summary. It also refuses a doc for a capability that is not provided,
and a capability documented twice. No effect is defaulted. `AssertPortable` is tested.
Every fixture exposer has docs, and the CHANGELOG has an upgrade note. Nothing from §2–§6
was built. My own negative controls: removing the `ValidateDocs` call fails both refusal
tests, and removing the guest-descriptor `Docs` copy fails the WASM end-to-end test.
Removing the `Docs` copy in the public `sannad.App.RegisterWASM` fails no test. Required:
C1, a public-API test that registers an exposed, documented WASM guest (and refuses an
undocumented one). C2, the WASM authoring guide says that an exposed capability needs
`Docs`. Non-blocking: the ADR implementation note should say that the `Describe()`
field-description interface comes with the gap-9 schema generator.

## 2026-12-06: ADR 0013 §1 implementation, capability docs (round 2, APPROVE)

Review: `docs/reviews/2026-12-06-adr-0013-capability-docs-round-2.md`. Range
`d703bba..c6d6f1f`; round 2 is `c6d6f1f`, which changes tests and docs only. C1 is met.
`TestPublicAppWASMExposureNeedsDocs` registers a documented exposed guest through
`sannad.App.RegisterWASM`, and refuses the same guest without `Docs`. My negative control
removed the `Docs` copy at `sannad.go:167`, and the success case failed. C2 is met: the
WASM authoring guide states the `Docs` requirement. N1 is met: the ADR note defers
`Describe()` to the gap 9 schema generator. The build passes. The full suite passes on
local PostgreSQL 18 (DSN from the human). On SQLite it passes except for one recurrence of
the known load-dependent `TestSettingsConformance_ConcurrentTenants` `SQLITE_BUSY` flake,
in a package this branch does not touch; that package passes when rerun alone. Merging to
`main` remains the human's decision.

## 2026-12-08: refusal sentinels and stable bridge error codes (round 1, ESCALATE)

Review: `docs/reviews/2026-12-08-refusal-codes.md`. Range `5217d59..cb69d3d` on
`feat/refusal-errors`. Build passes. The named packages and the full suite pass on
SQLite. PostgreSQL was not run: no DSN is set, and no storage code changed. My negative
controls show that wrapped detail never reaches either transport (two end-to-end tests
fail when the detail is returned), and that dropping the code fails the `module_disabled`
gateway test. The three-way split (change the request / change the state, maybe through
a person / re-read and retry) matches ADR 0013 §6. Names, the shared 409 and the gRPC
message prefix are accepted. I escalate because the change edits ADR 0013 §7 to pull §6
forward. This log recorded §6 as gap-9 direction "with their own review when designed".
The change also alters the external bridge's wire behaviour incompatibly. If the work
continues, four changes are required:
- C1: the early bridge exits (bad ref, unknown capability, unreadable or oversize body,
  encoding failure) carry codes on both transports, with wire tests.
- C2: `ErrCursorStale`, now 500, gets 400 `cursor_stale`.
- C3: `ErrHookRejected`, a validator veto that is now 500, gets 422 / `FailedPrecondition`
  `rejected`, placed after the three refusal rows.
- C4: refusal precedence is documented in `errors.go` and pinned by a test, and the
  CHANGELOG and ADR tables are completed.

Carried to the conformance-kit checkpoint: each "refused when" in the commons contracts
names its sentinel. No further work on this branch until the human answers.

## 2026-12-08: refusal sentinels and stable bridge error codes (round 2, CHANGES)

Review: `docs/reviews/2026-12-08-refusal-codes-round-2.md`. Commit `78f3885` on
`feat/refusal-errors`, after the human answered **A**. The build passes. The named
packages and the full suite pass on SQLite. PostgreSQL was not run: no DSN is set, and no
storage code changed. Inside the bridge, C1 to C3 are met:
- Every early exit goes through the refusal table on both transports.
- `wire_test.go` drives the real HTTP and gRPC handlers. My controls fail it on each
  transport (bad-ref code dropped on HTTP; raw `Internal` on gRPC).
- `cursor_stale` and `rejected` are mapped as specified.

Two small changes remain:
- R1: the `rejected` row's placement after the three refusals is not pinned. My control
  moved it to the top and every test still passed. Add the two-sentinel cases, and state
  the full order in `errors.go`.
- R2: the CHANGELOG and ADR 0013 §6 say every bridge error carries a code, but the
  shared auth front answers 401 and 429 without one on HTTP, and `Unauthenticated` without
  the prefix on gRPC. Narrow the claim (preferred, carry the auth codes to gap 9), or add
  `unauthorized` / `rate_limited` with wire tests.

Another CHANGES round on this checkpoint escalates.

## 2026-12-08: refusal sentinels and stable bridge error codes (round 3, APPROVE)

Review: `docs/reviews/2026-12-08-refusal-codes-round-3.md`. Commit `c6869c4` on
`feat/refusal-errors`. The build passes, and the named packages and the full suite pass
on SQLite. PostgreSQL was not run: no DSN is set, and no storage code changed.
- R1 is met. `TestRejectedRanksAfterRefusals` pins `rejected` after `invalid_request` and
  `precondition_failed`. My control moved the row to the top, and the test failed on both
  cases. The `errors.go` order sentence matches the table row for row.
- R2 is met by the narrowing. The CHANGELOG and ADR 0013 §6 now limit the code guarantee
  to dispatch and the bridge's own refusals. The auth-front 401 and 429 carry no code
  until gap 9.

Carried to gap 9: code the HTTP 401 and 429 (per-tenant and global IP limiters) and the
gRPC `Unauthenticated` from `grpcAuthInterceptor`. A wording nit is left to the worker:
gRPC has no 429. No new decisions. Merging and pushing are the human's.

## 2026-12-09: `App.SetSettings` and the empty-list setting default (APPROVE)

Review: `docs/reviews/2026-12-09-public-settings-write.md`. Commit `6577e6e` on
`feat/public-settings-write`. The build and vet are clean. The bounded tests pass: the
`TestPublicAppSetSettings`, modulekit, settingschema and settings packages. I did not run
the full suite, as instructed. PostgreSQL was not run: no DSN is set, and no storage code
changed.

Decided: `App.SetSettings` may sit on the public App, as `SetModuleEnabled` does.
- The tenant comes only from the argument. Empty and system-context calls are refused
  with `ErrNeedsTenant`.
- The call goes through the same `Service.Write` as the HTTP API: validation, the
  `before_change` hook, audit (actor `system:provisioning`), and the change event.
- Modules never hold `*App`.

The `StringListSetting` fix forces no settings version bump, because a nil or empty list
default could never register before, so no stored definition holds `null`. No other
constructor has the same hole.

My two negative controls both failed as expected:
- putting the old nil default back;
- hardcoding the tenant.

Carried forward, not blocking:
- N1: duration and nil-slice values need a doc line, or encoding through the declaration.
- N2: there is no public-level test of the provisioning audit actor for
  `SetSettings` or `SetModuleEnabled`.
- N3: no check that the tenant exists, the same as `SetModuleEnabled`.

## 2026-12-09: `modulekit.Capability[Req, Resp]` and `Empty` (APPROVE)

Review: `docs/reviews/2026-12-09-typed-capability.md`. Commit `19fe9ec` on
`feat/typed-capability`. The build and vet are clean, and `./pkg/modulekit/` passes. I
did not run PostgreSQL or the full suite: no storage or kernel code changed. The change
is an additive SDK type. `Call` and `Handle` delegate to `CallTyped` and `HandleTyped`,
so they keep `RawPayload` decoding, pointer forms and error wrapping. My control replaced
`Handle`'s body with a plain type assertion, and the encoded-request test failed.

Decided:
- A generic struct, not a function pair, mirroring `TypedSetting`.
- `Empty` lives in modulekit. It encodes as `{}` and is portable. Both bridges already
  send `{}` for an empty body.
- The name `Capability` stands next to `CapabilityRef`, which it holds as `.Ref`.
- `CallTyped` and `HandleTyped` stay as the lower layer for refs with no declared types.
  `Capability` is the one obvious way for a contract.

Notes, not blocking:
- N1: say this in the `CallTyped` and `HandleTyped` doc comments or in product-model.
- N2: move `examples/contracts/directory` to `Capability`.
- N3: optional tests for the pointer and response-`RawPayload` paths through `Call`.

## 2026-12-09: `Store.Transact` retries contention; `modulekit.ErrBusy` (APPROVE)

Review: `docs/reviews/2026-12-09-transact-retry.md`. Commit `811f7ae` on
`feat/transact-retry`. The build is clean, and the storage, bridge, modulekit and full
`./internal/platform/...` suites pass on SQLite. PostgreSQL was not run: there is no DSN.
The outermost `Transact` now wraps the transaction in `storage.Retry(DefaultRetry)`.
Nested handles (marked `inTx`, including the custom-fields inner handle) join without
retrying. Contention that outlasts the retries is `ErrBusy` wrapping the driver error,
which the bridge answers with 503 / `Unavailable`, code `busy`. I audited every
`Transact` caller (settings, modulepolicy, customfields, `Idempotent`, `Project`,
`Rebuild`, `beginSaga`, the scaffold template). All of them do database work only and
rebuild their state on each attempt. The exception is `Idempotent`'s `handle`, which
becomes at-least-once within one delivery, which I accept. My two controls both failed
as expected:
- dropping `inTx` made the nested call retry on its own;
- removing the wrap meant no `ErrBusy`.

Decided:
- Retry in the store, at the outermost level only.
- `busy` maps to 503 / `Unavailable`.
- PostgreSQL 55P03 stays in the retried set: it is transient under `lock_timeout`, and
  nothing uses `NOWAIT`.
- The signature is unchanged and `ErrBusy` is additive, so this is not an incompatible
  modulekit change.
- The stacked retry budgets (about 6 s worst case) in settings, modulepolicy and
  customfields are accepted for now.

Notes, not blocking:
- N1: add a retry sentence to ADR 0006.
- N2: add a PostgreSQL-meaningful contention test (opposite-order updates, 40P01).
- N3: drop the engine-conflict layer of the outer retries.
- N4: keep the last conflict when the context is cancelled.
- N5: say on `Idempotent` that `handle` may re-run.
- N6: tell authors to build the written values inside `fn`.

## 2026-12-09: SQLite DSN busy timeout (CHANGES)

Review: `docs/reviews/2026-12-09-sqlite-busy-timeout.md`. Range `f515ee4..a8035f4` on
`fix/sqlite-busy-timeout`. The build is clean and the bootstrap tests pass. PostgreSQL was
not run: there is no DSN, and the change only affects SQLite. The premise is false. In
`glebarez/go-sqlite v1.21.2`, `applyQueryParams` runs `pragma BUSY_TIMEOUT(5000)` on
every connection, and a probe read 5000 on `main`'s bare-path DSN. So `sqliteDSN` does
nothing in the normal case. Its case-sensitive guard also discards an explicit
`_pragma=BUSY_TIMEOUT(100)`. The parties concurrency test passed 6/6 both with and without
the change, so it did not cause ErrBusy and did not cure it. Decided:
- C1: preferably revert the change and its CHANGELOG "Fixed" bullet. If it is kept as an
  explicit pin, make the guard case-insensitive, describe it honestly (not a fix), and test
  through `openDatabase`.
- C2: correct the misleading comment in `storage/gorm_test.go`.
- The real suspect is the SQLite lock-upgrade SQLITE_BUSY in deferred transactions.
  Investigating `_txlock=immediate` is a separate checkpoint (N1) and needs a reproducer
  that fails first.
