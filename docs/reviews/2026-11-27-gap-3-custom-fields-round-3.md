# Review: gap 3 custom fields implementation, round 3

- Branch: `feat/tenant-customization` (feature branch, unpushed)
- Range: `3c2b273..751a7f6`. Round-3 change: `fcf74d1` (fix), `751a7f6` (ADR 0010 notes)
- Report: `docs/reviews/pending/gap-3-custom-fields.md`, section "Round 3"
- Earlier rounds: `2026-11-27-gap-3-custom-fields.md`, `2026-11-27-gap-3-custom-fields-round-2.md`
- Verdict: **APPROVE**

## What I verified myself

- `go build ./...` passes. `go vet ./...` reports one finding in
  `internal/platform/telemetry/tracer.go` (copies a lock value). It dates from the initial
  commit and is outside this range, so it does not block.
- `go test ./... -count=1` on SQLite: all packages pass.
- `go test ./... -count=1` on local PostgreSQL 18 (DSN from the human), with
  `SANNAD_TEST_POSTGRES_REQUIRED=1` and `TZ=Africa/Cairo`: all packages pass.
  `TestUpdateByGoFieldNameIsGoverned` runs on PostgreSQL, and I confirmed this with `-v`.
  The WASM 50 ms flake did not appear.

## C7: satisfied

- `tableShape` now keeps the parsed `*schema.Schema`. `tableShape.touches` treats a key as
  the extensions column when the key matches the column name case-insensitively or when
  `Schema.LookUpField(k).DBName` is the column. This is the rule C7 asked for, and it
  matches GORM's own map resolution in `callbacks/update.go`: `LookUpField` first, then the
  raw key as a column name.
- `checkForeignUpdate` refuses any match with `ErrInvalidExtensible`.
- `normalizeExtensionsKey` rewrites a matching key to the column name, so
  `updateExtensible` runs the locked merge and the validation.
- Tests: `TestUpdateByGoFieldNameIsGoverned` covers both halves. The registered model is
  `Tagged`, whose field `Ext` is tagged `column:extensions`: it refuses an undefined key and
  merges a valid value while keeping the hidden one. The foreign half uses `PersonRaw`,
  keyed `"Blob"`: the update is refused and the hidden personal value survives.
- **Negative control, run by me:** I disabled the `LookUpField` branch in `touches`. The
  test then fails with `update by Go field name skipped validation: <nil>`. I restored the
  file with `git checkout`.
- ADR 0010 notes 8 and 10 now state the same-TTL assumption and the Go-name keys. This
  takes up both non-blocking items from round 2.

## Adversarial probe: two keys for the same column (not blocking)

I sent one update to `Tagged` with `{"extensions": <valid>, "Ext": <undefined key>}`. The
probe was a temporary test file, which I have deleted. I ran it 20 times on each engine:
- SQLite: the undefined value was never stored. The outcome varied from run to run.
  `touches` picks a key in map order, so the update either failed validation or stored the
  merged value. In the second case GORM emits both assignments in sorted-key order, and
  SQLite keeps the rightmost one, which is the merged value under the lowercase column name.
- PostgreSQL: the update was always refused, either by validation or by
  `multiple assignments to same column`.

So with the default lowercase column naming, nothing is bypassed. One contrived case could
invert the sort order on SQLite: a column tag containing upper case (for example
`column:Extensions` on a field named `Payload`) combined with a deliberate two-key map.
Accidental code would not produce this. **Follow-up (not blocking, for the next storage
touch):** refuse with `ErrExtensionValue` when more than one key in `changes` resolves to
the extensions column. Then the result no longer depends on map order or SQLite's
rightmost-wins rule.

## Minor note on the report

The report says `fcf74d1` also normalised CRLF line endings in `service.go`. That file is
not in the commit. Git stores LF, so the change was only in the working copy. No action is
needed.

## Decisions on open questions

1. **Can gap 3 be approved and the Store ordering/pagination ADR start?** Yes. C1 to C7 are
   satisfied on both engines, and the negative controls fail as expected. The ordering ADR
   follows, as the decisions log's "Sequencing" entry says.
2. Earlier decisions stand. The dispatch-time hook value-type check and the transformer
   refusal remain accepted.
