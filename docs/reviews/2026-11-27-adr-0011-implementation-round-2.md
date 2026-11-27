# Review: ADR 0011 implementation, round 2 (keyset-paged reads)

- Branch: `feat/tenant-customization` (feature branch, unpushed; `main` is still `fe4b66e`)
- Range: `80a1df1..2093475`. Round-2 commits: `cd3ce35` fix(storage), `2093475` docs(adr)
- Report: `docs/reviews/pending/adr-0011-implementation.md`, section "Round 2"
- Round 1: `docs/reviews/2026-11-27-adr-0011-implementation.md` (ESCALATE; CHANGES C1 to C3)
- Verdict: **APPROVE**. The branch (gap 3 + ADR 0011) is ready for the human to merge.
  Phase 1 does not start from this verdict. The human starts it after merging.

## 1. The escalation answer

The worker and the orchestrator both report that the human answered the round-1
escalation in chat with the single letter "A": keep the work, fix C1 to C3, re-review,
merge, then Phase 1. Round 1 escalated because "ok go on next" did not choose an option.
"A" does choose one, and it is the explicit letter the decisions log asked for. The
`Answer:` line in `escalations.md` is still blank, because the worker correctly did not
write it. I have added a note there saying the answer was relayed, not recorded by the
human. This approval is safe on a relayed answer for two reasons. It authorises nothing
irreversible. And the next step, merging, is the human's own act, so it confirms the
choice anyway. Phase 1 still waits for the human.

## 2. C1 to C3

- **C1 (auto timestamps in UTC): satisfied.** `storage.GormConfig()` now sets
  `NowFunc: func() time.Time { return time.Now().UTC() }`. Both production open paths use
  it (`bootstrap/app.go` for SQLite, and `OpenPostgres` called with `GormConfig()`).
  `TestAutoTimestampsAreUTC` sets `time.Local` to +02:00. The storage package has no
  `t.Parallel`, so the global swap does not race. The test creates and updates rows with
  zero timestamps, checks that the stored SQLite text has no `+02:00`, pages by
  `created_at`, and filters by `updated_at`. **My own negative control:** with `NowFunc`
  removed, the test fails with `auto timestamp stored in local time: 2026-11-27
  17:37:16.71+02:00 ...`. Restored with `git checkout`. The guarantee comes from the
  stored-text check. The order and filter assertions alone would still pass with local
  time, because every row has the same offset. The text check is enough.
- **C2 (AssertPortable): satisfied.** `pkg/modulekit/paging_test.go` runs `AssertPortable`
  on `PageRequest{}`, `PageInfo{}` and a `StudentsPage`-shaped struct with `Extensions`.
  It also pins the JSON wire shape (`order_by`, `field`, `desc`, `limit`, `after`).
- **C3 (paging inside Transact): satisfied.** `TestPagingInsideATransaction` pages a
  `Transact` handle across three pages (limit 2, six rows), and the first row is one the
  transaction has not yet committed. A non-transactional handle could not see that row
  on PostgreSQL, so the test proves the pages run inside the transaction. It passes on
  both engines.
- **Non-blocking N1 taken:** an `In` over `[]time.Time` converts each element to UTC
  (ADR implementation note 6). N2 (unquoted sort columns) and N3 (load flakes) remain
  follow-ups, as recorded.

## 3. Runs (mine)

- `go build ./...`: passes. `go vet` on `pkg/modulekit` and `internal/platform/storage`: clean.
- SQLite, full suite, `-p 4 -count=1`: two runs, made under extra load because the
  PostgreSQL suite was running at the same time. Each run had one failure, and both are
  load flakes that the roadmap already records (N3):
  `TestSettingsConformance_ConcurrentTenants` (`SQLITE_BUSY`) in the first run, and
  `TestPublicAppRegistersWASMWithHostCallGrants` (WASM time limit) in the second. Every
  other package passed. Run alone, the conformance package passes (`-count=3` on the
  test, then the whole package), and the root package passes. Neither test is in the range
  (`git diff --stat 80a1df1..HEAD` touches only storage, webhooks, modulekit paging, one
  migration and docs).
- Local PostgreSQL 18 (DSN from the human), `SANNAD_TEST_POSTGRES_REQUIRED=1`,
  `TZ=Africa/Cairo`, `-p 4 -count=1`: every package passes. I re-ran the root, storage and
  modulekit packages on their own, because my first output was cut off before the root
  package, and all three pass. `TestAutoTimestampsAreUTC` and
  `TestPagingInsideATransaction` pass on PostgreSQL.

## 4. Other checks

- Kernel and SDK: no domain code. `pkg/modulekit/paging_test.go` uses a student-shaped
  struct only as a test fixture, which is allowed.
- The test's `Raw` read of `page_stamps` runs under `WithSystemContext` in test code, to
  inspect the stored text. It is not a production path.
- Commits: two logical commits on the feature branch. Each builds on its own.
- `git status` after review: only `docs/reviews/` changes (the worker's uncommitted
  round-2 report edit, plus my files).

## 5. Decisions

- The relayed "A" is accepted as the answer, because it names one option. Merging, which is
  the human's own act, confirms it.
- The branch is ready to merge. Phase 1 starts only when the human starts it, after the merge.
