# Checkpoint: gap 3, custom fields implemented (ADR 0010)

Branch `feat/tenant-customization`. Range `3c2b273..306e012`.

## What shipped

| Commit | Content |
|---|---|
| `450ffdc` feat(modulekit) | `pkg/modulekit/customfields.go`: `Extensions`, `Extensible`, `ExtensibleType`, `Descriptor.Extends`, `ExtField`, `ErasePersonalFields`, `IncludeHiddenFields`, `CustomFields` handle + `CustomFieldsFrom`, `CustomFieldPurger`, validator capability contract, errors. `settingschema`: `CheckKey`, `ValidateFieldConstraints`, `DecodeField` (adds `date`). Additive only. |
| `8463c9d` feat(customfields) | `internal/platform/storage/extensions.go` + `gorm.go`: Create validation, locked per-row RMW on Update of the extensions column (`FOR UPDATE` on PostgreSQL), read filtering, `ExtField` SQL per engine, `ScanExtensions`/`RewriteExtensions` for platform ops. `internal/platform/customfields`: definitions (migration 00020), states, revision guard, restore, purge with holder check in the dropping transaction, backfill, stats, missing listing. Tests incl. two race tests. |
| `a0c43fb` feat(kernel) | Registry: payload filter on module publish and on hook Notify/Validate/Transform (resolved against the point owner). `hooks.Registry.Owner`. `customfields/payload.go`, `wire.go` (module handles, validator capability). |
| `3a67bf2` feat(bootstrap) | Wiring before any module registers; `Register` checks Extends vs ScopedModels; admin routes; `customfields:write:<module>`; default admin grant + migration 00021; HTTP tests. |
| `306e012` docs | CHANGELOG, roadmap section, ADR 0010 "Implementation notes". |

Each commit builds on its own (checked in a detached worktree per commit).

## What testing found

- `go build ./...`, `go vet ./...` (only the pre-existing `telemetry` copylocks warning),
  `go test ./...`: all pass on **SQLite**. **PostgreSQL not run**: no DSN, no Docker on this
  machine. Every new storage-touching test uses `pgtest`, so CI's postgres job runs them.
- One unrelated flake seen once in a full run: `TestPublicAppRegistersWASMWithHostCallGrants`
  hit the 50 ms guest limit under load (`sannad_test.go:146`). Passed on rerun. It is the
  same load-sensitivity the `8a20eba` fix addressed for a different test; not touched here.
- **Found by the race tests:** with definitions read on another pooled connection, a module
  Update in a transaction deadlocked against a concurrent purge on SQLite until the 5 s busy
  timeout. Fixed by reading definitions through the statement's own handle
  (`storage.StoreFrom`); ADR implementation note 3.
- **Negative controls run** (each restored afterwards):
  - remove hidden-value carry-forward in `merge` → `TestDeletedFieldIsHiddenKeptAcrossUpdatesExportedAndRestorable` fails (`hidden value not carried forward`);
  - disable the publish filter → `TestEventsAndHooksAreFilteredAndUnfilterableHooksRefused` fails (`in_events:false field reached the event`);
  - unwired store vs wired store: `TestCreateWithoutPolicyIsNotValidated`.
  - **Not run:** removing `FOR UPDATE` (PostgreSQL only). `TestCustomFieldMergeCannotUndoErasure` is that control; it needs CI or a local PostgreSQL.
- Adversarial probes covered by tests: cross-tenant definitions (`TestDefinitionsAreTenantScoped`, and a t2 row excluded from t1's `ExtField` filter), filter on a deleted field's hidden values refused, resurrection under a reused key (`TestReusedKeyNeverResurrectsValues`, race variant), privilege (member 403 on read and write; narrowed role via the existing per-module pattern), malformed declarations (`TestRegistrationRefusesMismatches`, `TestDefinitionRules`), values never in errors (`TestCreateIsValidatedAndProblemsNeverNameValues`, validator capability test).

## Deviations from ADR 0010 (recorded as "Implementation notes")

1. **Hook value-type check at dispatch, not registration.** ADR §5 says a hook point's value
   type is known statically; `modulekit.HookPoint` declares no value type, so it is not.
   The check refuses the dispatch before any subscriber runs, cached per type. Adding a
   value type to `HookPoint` would be an SDK change I did not make.
2. **Transformer points refuse values carrying custom fields.** The ADR says the hook
   dispatcher filters; filtering a transformer's input would make the flow store a value
   with `in_events: false` fields cleared. Refusing is the safe choice; passing an ID
   through a transformer is the workaround.
3. Definitions read on the statement's own connection (found by tests).
4. Purge-race test is not a negative control for the lock: the holder check and the
   `purging` state already prevent resurrection without it. The erasure race test is the
   lock's control. Stated in note 7.

## Carried forward

- PostgreSQL run and the `FOR UPDATE` control (CI).
- No example module is extensible yet; first real one is the blueprint's `parties`.
- Purge and backfill run synchronously in the admin request (batched, resumable).
- Cross-module export/erasure coordination not provided (ADR §5, unchanged).
- OpenAPI document (`openapi.go`) does not list the new routes; settings routes are
  likewise absent there, so I followed the existing state.

## Open decisions

1. **Deviation 1 (dispatch-time check).** Options: accept as recorded; add an optional
   `HookPoint.Value` type to the SDK (additive) so the check runs at registration.
   Recommendation: accept now; revisit if a hook point with custom fields is added and
   reaches production unseen. Cost of the SDK option: a new public field and a registry
   check.
2. **Deviation 2 (transformers refuse custom fields).** Options: refuse (as built); filter
   input and re-merge filtered keys into the output by path. Recommendation: refuse; the
   re-merge is complex and its failure mode is silent data loss.
3. **Next step.** Per decisions log "Sequencing": the Store ordering/pagination ADR is next.

## Round 2: response to CHANGES (review `2026-11-27-gap-3-custom-fields.md`)

Range now `3c2b273..54a39d0`. New: `5afa16c` (round-1 review record, as written),
`01ab8d8` (fixes), `6c5e9b5` and `54a39d0` (ADR notes).

- **C1** Purged key quarantined for 2×TTL from entering `purging` (`Service.quarantine`).
  Until then Purge removes values, stays `purging`, returns `freed: false, free_after`;
  reuse refused. `TestStaleProcessCannotResurrectAPurgedValue`: two `Service`/store
  processes on one DB, shared injectable clock, no sleeps; B writes the key after A's first
  pass; after the quarantine A's pass removes it and frees the key; new field reads empty.
  Negative control (quarantine 0) fails: `first purge: {Rows:1 Freed:true}`. Residual
  window (transaction open > 2×TTL holding a stale write) stated in note 8 and in the
  `dropPurged` comment. Note 7 corrected.
- **C2** Erasure (adapter binding and `cf.ErasePersonal`) reads definitions uncached via
  `Service.fresh` (statement handle when supplied), and removes keys no definition owns.
  `TestErasureIgnoresAStaleCache` (field cached non-personal in B, made personal in A);
  control with the cached read fails: `left a personal value: map[cohort:"a" phone:"0100"]`.
  `TestErasureRemovesUnownedKeys`. My first version of the stale test did not isolate the
  uncached read (the unowned-key rule masked it); fixed before commit.
- **C3** `RegisterExtensibleModel` (renamed from `ExtensibleModelShape`) records the table.
  Other struct types over it: hidden values filtered when the column is `Extensions`;
  `ErrInvalidExtensible` for any other mapping of the column, for any Create, and for any
  Update naming the column. `TestSecondStructOverTheTableIsHeldToTheRules` covers read,
  plain-string read, two update forms, create, and the hidden value surviving. Control
  (foreign read filter off) fails: `a second struct read a hidden value`. Maps as read
  targets are not covered (note 10).
- **C4** PostgreSQL int filter: `CASE WHEN jsonb_typeof(col::jsonb -> 'k') = 'number' THEN
  (...)::numeric END`. `TestFilteringByCustomField` now has t2 holding `"abc"` under t1's
  int key; passes on PostgreSQL.
- **C5 PostgreSQL 18, local, DSN from the human** (not stored anywhere), with
  `SANNAD_TEST_POSTGRES_REQUIRED=1` and `TZ=Africa/Cairo` as CI does:
  - `go test ./... -count=1`: **all 24 packages pass** except the root package's
    `TestPublicAppRegistersWASMWithHostCallGrants` (`exceeded 50ms`, load), which passes
    on rerun (`go test . -count=2` on PostgreSQL: ok). Same flake seen on SQLite; pre-existing.
  - **`FOR UPDATE` negative control:** lock removed in `lockedRows` →
    `TestCustomFieldMergeCannotUndoErasure` fails (`round 0: the merge carried an erased
    value forward: map[cohort:"b" old_national_id:"2900"]`) **and**
    `TestCustomFieldMergeCannotResurrectPurgedValues` fails (`purged value back in the row`).
    Restored with `git checkout`; both pass. So both are lock controls on PostgreSQL now
    (note 7 updated in `54a39d0`).
- **C6** ADR §5 bullet and failure-mode row point to note 1; notes 8–12 added (quarantine,
  uncached erasure, table-keyed protection, cast guard, backfill size).
- Non-blocking: backfill skips rows it would push over 16 KiB (note 12). Others carried.

Carried forward (unchanged): WASM 50 ms flake under full-suite load (root package);
OpenAPI omission; synchronous purge/backfill; no extensible example module.

## Round 3: response to CHANGES (review `2026-11-27-gap-3-custom-fields-round-2.md`)

Range now `3c2b273..751a7f6`. New: `d1e211a` (round-2 review record, as written),
`fcf74d1` (fix), `751a7f6` (ADR notes).

- **C7** `tableShape` keeps the parsed schema; `tableShape.touches(changes, column)` treats a
  key as the extensions column when it matches the column name case-insensitively or
  `Schema.LookUpField(k)` resolves to it. `checkForeignUpdate` refuses on either;
  `normalizeExtensionsKey` (registered model) rewrites either to the column name, so the
  locked merge and validation run.
- **Tests** (`stale_test.go`, `TestUpdateByGoFieldNameIsGoverned`): registered fixture
  `Tagged` with `Ext modulekit.Extensions \`gorm:"column:extensions"\``: update keyed
  `"Ext"` with an undefined key is refused (`ErrExtensionValue`); a valid one keeps the
  hidden value. Foreign `PersonRaw` update keyed `"Blob"` is refused
  (`ErrInvalidExtensible`) and the hidden personal value survives.
- **Negative control:** `LookUpField` branch disabled → test fails
  (`update by Go field name skipped validation: <nil>`). Restored.
- **Runs:** SQLite `go test ./... -count=1` all pass; local PostgreSQL 18 (DSN from the
  human), `SANNAD_TEST_POSTGRES_REQUIRED=1`, `TZ=Africa/Cairo`, `go test ./... -count=1`
  all pass (WASM flake did not appear in either run).
- **Non-blocking taken:** note 8 states the same-TTL assumption; note 10 states Go-name keys.
- `fcf74d1` also normalizes CRLF line endings that negative-control restores had left in
  `service.go` and `extensions.go` (gofmt -w; no content change beyond C7).
