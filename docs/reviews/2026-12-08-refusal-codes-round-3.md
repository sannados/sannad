# Review: refusal sentinels and stable bridge error codes (round 3, APPROVE)

- Date: 2026-12-08
- Branch: `feat/refusal-errors`, new commit `c6869c4` on top of `78f3885`
- Round 2: `docs/reviews/2026-12-08-refusal-codes-round-2.md` (CHANGES: R1, R2)
- Report: `docs/reviews/pending/refusal-codes.md`, section "Round 3"
- Verdict: **APPROVE**

## What I ran

- `go build ./...` and `go vet ./internal/kernel/bridge/ ./pkg/modulekit/` pass.
- `go test -count=1 ./internal/kernel/bridge/ ./pkg/modulekit/ ./internal/app/bootstrap/`
  passes. The full `go test -count=1 ./...` on SQLite passes with no failures.
  PostgreSQL was not run: `SANNAD_TEST_POSTGRES_DSN` is not set, and the commit touches
  one test, one doc comment and two docs; no storage code.

### Negative control (mine)

Moved the `rejected` row of `refusals` in `internal/kernel/bridge/refusal.go` to the top
of the table (my round-2 control 3). `TestRejectedRanksAfterRefusals` now fails on both
cases: `rejected+invalid_request answered "rejected"` and `rejected+precondition_failed
answered "rejected"`. Restored with `git checkout`; `git status` was clean before I wrote
this file.

## R1: met

`TestRejectedRanksAfterRefusals` (`refusal_test.go`) wraps `ErrHookRejected` with
`ErrInvalidRequest` and with `ErrPrecondition` and expects the refusal's code. That is
the case I asked for, and the control above shows it holds the placement. The
`errors.go` sentence now lists the full order: not_found, module_disabled, forbidden,
invalid_request, cursor_stale, precondition_failed, version_conflict, rejected,
duplicate, unauthorized. I checked it row by row against `refusals` in `refusal.go`, and
it matches.

## R2: met (the narrowing I preferred)

The CHANGELOG Breaking note now says "Every HTTP bridge error body from dispatch". It adds
that the 401 and 429 from the shared authentication and rate-limit step in front of the
bridge carry no code until gap 9. ADR 0013 §6 says the same. Gap 9 is the ADR's own
sequencing label (§7, roadmap "Gap 9: agent access"), so the carry-forward has a home.
No code changed for R2, which is what the narrowing option means.

## Non-blocking

- N5 (wording). The CHANGELOG says the uncoded 401 and 429 occur "on HTTP and gRPC alike".
  gRPC has no rate limiter (`grpcAuthInterceptor`, `app.go:1207`, only authenticates), so
  only its `Unauthenticated` is uncoded. Gap 9 should code three things: the HTTP 401
  from `requireAuth`, the HTTP 429s (the per-tenant limiter and the global IP limiter at
  `app.go:668`, whose body is Fiber's default), and the gRPC `Unauthenticated` from the
  interceptor. The worker may tighten the sentence, but this round does not require it.
- The new ADR 0013 §6 sentence is one over-long source line. This is cosmetic.
- N1 to N4 from round 1 stand. N1 is carried to the conformance-kit checkpoint in commons.

## Process note

`c6869c4` also commits my round-2 review and its `decisions.md` entry. I compared both
with what I wrote and found no edits. Earlier rounds on this branch were committed the
same way (`78f3885` carries the round-1 files).

## Decisions

None new. The round-1 decisions (names, shared 409, message prefix) and the human's
answer **A** stand. R2 was resolved by narrowing. Coding the auth-front 401 and 429 is
gap 9 work, not part of this branch.

## Next

The checkpoint is approved. The worker moves the report to `docs/reviews/done/`. Merging
`feat/refusal-errors` to `main` and pushing are the human's.
