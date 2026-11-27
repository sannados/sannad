# Checkpoint: ADR 0010 updated with recorded decisions, and RevokeRole retry

Branch `feat/tenant-customization`. Range `794ec70..418c708` (794ec70 itself only adds
the review-loop files).

## What shipped

- `da85f44` fix(auth): `RevokeRole` runs its transaction under `storage.Retry` (human
  decision 1). Test seam `Service.onRevokeRetry` (nil in production).
  `TestConcurrentOwnersCannotRemoveEachOther` now requires exactly one success and one
  `ErrLastOwner` per round; previously it tolerated an engine lock error. CHANGELOG
  security entry extended.
- `acf4863` docs(roadmap): the "Shared write retry" note no longer says RevokeRole is
  outside the retry.
- `418c708` docs(adr): ADR 0010, status Proposed, updated with every decision recorded in
  `docs/reviews/decisions.md` under "Custom fields (ADR 0010)" (human decision 2).

## What testing found

- `go build ./...`, `go vet ./internal/platform/auth/`, `go test ./...`: pass, SQLite.
- Negative control run: replacing `storage.Retry` in `RevokeRole` with a single attempt
  makes the race test fail at once:
  `losing revoke surfaced auth: revoke role "owner" from b: database is locked (5) (SQLITE_BUSY), want ErrLastOwner`.
  Restored; test passes at `-count=3`.
- **PostgreSQL not run locally**: `SANNAD_TEST_POSTGRES_DSN` is unset and Docker is not
  running on this machine. CI's `postgres` job covers it. On PostgreSQL the loser
  already waits on the `FOR UPDATE` lock and then sees one owner, so the retry is
  expected to be a no-op there; `55P03` only arises with `NOWAIT`, which is not used.

## Where each recorded decision lands in the ADR

| Decision | ADR 0010 |
|---|---|
| Hidden values covered by erasure, export, admin purge | §4 (hide, restore, purge), §5 (export via `IncludeHiddenFields`, erasure via `ErasePersonalFields`), §8 purge route |
| No resurrection under a reused key | §4: creating a key held by a deleted, unpurged field is refused (`ErrFieldKeyPending`); a reused key always starts empty |
| Required on create and on clearing; missing entities listable; optional backfill | §3 checks, §6, §8 `missing` route (IDs only, keyset by primary key) |
| Decimal ranges excluded, scaled integers documented | §7 |
| Localized labels | §3 (`label`/`description` as BCP 47 maps; language choice left to UI and `locale-*` modules) |
| `customfields:write:<module>` with admin backfill | §8 (routes renamed `/api/v1/custom-fields`, permissions `customfields:*`) |
| Personal-data flag | §3 (required, not defaulted), §5 |
| Event opt-out | §3 `in_events`, §5 publisher and hook-dispatch filter |

## Deviations and additions beyond the recorded decisions

Each is a design choice the decisions implied but did not spell out:

1. **Restore** of a deleted, unpurged field (§4). Keeps the mis-click recovery the
   earlier draft had, without key reuse. It restores the same definition, so it is not
   resurrection under a reused key.
2. **Key reuse is refused until purge**, rather than allowing reuse and filtering old
   values by an incarnation number. Simpler, and the refusal names both ways forward.
3. **Per-row read-modify-write on `Update` of `extensions`** (§3), needed both to check
   "required on clearing" against the stored row and to keep hidden values when a module
   rewrites an entity it loaded (stripped of them).
4. **`Storage: own` modules must implement `CustomFieldPurger`** to declare a type (§2),
   declared-not-defaulted: the platform cannot purge rows it does not store.
5. **Event filtering at the publisher and hook dispatcher** by walking payloads for
   `modulekit.Extensions` values, with a per-type cache. Capability responses are not
   filtered by `in_events`. Publish is refused if definitions cannot be read.
6. **Values never in logs, errors or audit**; a personal field's `backfill` is audited as
   present, not by value (§5).
7. `MaxFields` counts unpurged deleted fields; the 16 KiB limit counts hidden values.
8. Backfill not offered under `Storage: own` (Decisions to revisit 3).

## Carried forward

- ADR README entry for 0010 is added when the ADR is Accepted.
- Implementation is gap 3, next after APPROVE.

## Open decisions

1. **Restore (addition 1).** Options: keep it; drop it (delete then hide, only purge
   after). Recommendation: keep. Cost of keeping: one route and one audit event.
2. **Key reuse (addition 2).** Options: refuse until purged; allow reuse with
   incarnation-tagged values. Recommendation: refuse until purged; incarnation tags would
   change the stored JSON shape and every engine predicate.
3. **`in_events` default.** The decision says "event opt-out", so default `true`. Option:
   default `false` for `personal_data` fields. Recommendation: keep `true` as recorded;
   a tenant marking a field personal can opt it out explicitly.

## Round 2: response to CHANGES (review `2026-11-27-adr-0010-custom-fields.md`)

Range now `794ec70..b0f01f3`. New commits: `1be149c` (nit: unused `onRevokeRetry` seam
removed; the race test observes the outcome, not the retries), `9d7ef91` (ADR changes),
`b0f01f3` (round-1 review record committed as written).

- **C1** §3 "The read locks the row": `FOR UPDATE` on PostgreSQL for the extensions
  read-modify-write; purge, backfill and `ErasePersonalFields` use the same path. SQLite:
  engine write lock and `SQLITE_BUSY_SNAPSHOT`, surfacing as a conflict. Purge counts
  remaining rows holding the key in the transaction that frees it (§4). Tests named:
  `TestCustomFieldMergeCannotResurrectPurgedValues`, `TestCustomFieldMergeCannotUndoErasure`,
  with a seam forcing the interleaving. Failure-mode rows added. **Stated limit:** the
  negative control (remove `FOR UPDATE`) fails on PostgreSQL only; on SQLite the
  guarantee is the engine's and there is no adapter mechanism to remove. I chose the lock
  over compare-and-swap because CAS adds nothing on SQLite either and a lock keeps one
  path for all four writers.
- **C2** §5 resolution rule (directly containing struct implements `Extensible`, type
  declared by the stamped publishing module); unresolvable values stripped to `{}`, publish
  proceeds; hook-point value types that would always strip refused at registration; WASM
  raw-JSON payloads explicitly not filtered, `in_events` is not a confidentiality control.
  §9 WASM row corrected.
- **C3** §4 states `live`/`deleted`/`purging` with a transition table; restore from
  `purging` 409; purge resumes only from `purging`; purge of `live` 409.
- **C4** `personal_data` false to true allowed, true to false refused
  (`ErrPersonalDataDowngrade`).
- Advisories taken: `/stats` route split from the type GET; `LocalizedText` named; §5
  paragraph that cross-module export/erasure coordination is not provided by the kernel.

Tests: no code change since round 1 beyond the seam removal; `go build ./...` and
`go test ./internal/platform/auth/` pass (SQLite).
