# Review: refusal sentinels and stable bridge error codes (round 2, CHANGES)

- Date: 2026-12-08
- Branch: `feat/refusal-errors`, new commit `78f3885` on top of `cb69d3d`
- Round 1: `docs/reviews/2026-12-08-refusal-codes.md` (ESCALATE; the human answered **A**,
  relayed in `escalations.md`, so C1 to C4 apply)
- Report: `docs/reviews/pending/refusal-codes.md`, section "Round 2"
- Verdict: **CHANGES** (two small changes; this is the second CHANGES-type round on this
  checkpoint, so a third would escalate)

## What I ran

- `go build ./...` and `go vet` on the bridge and modulekit packages pass.
- `go test -count=1 ./internal/kernel/bridge/ ./pkg/modulekit/ ./internal/app/bootstrap/`
  passes. The full `go test -count=1 ./...` on SQLite passes with no failures.
  PostgreSQL was not run: `SANNAD_TEST_POSTGRES_DSN` is not set, and no storage code
  changed.

### Negative controls (mine)

1. HTTP bad-ref exit writes the body without a code:
   `TestRefusalsOnTheWire/bad_ref` fails on HTTP. Restored.
2. gRPC encoding-failure exit goes back to a raw `status.Error(codes.Internal,
   "internal error")`: `TestRefusalsOnTheWire/unencodable_result` fails on gRPC.
   Restored.
3. Move the `rejected` row (C3) to the top of the table, above `not_found` and the three
   refusals: **every test in `bridge` and `modulekit` still passes.** Restored. See R1.

`git status` showed only `docs/reviews/` afterwards.

## C1 to C4

**C1, codes on every bridge exit, with wire tests: met inside the bridge, with one gap in
front of it (R2).** In `internal/kernel/bridge`, `writeError` and every raw `status.Error`
are gone. Grep finds one remaining `WriteHeader` (inside `writeErrorCode`) and one
`status.Error` (inside `refusal.grpcError`). Bad ref and unreadable body are
`invalid_request`. Oversize is `invalid_request` with 413 on HTTP and `InvalidArgument`
on gRPC. Unknown and unexposed capabilities get the identical `not_found` answer, so the
anti-enumeration rule holds. Encoding failure is `internal`. `wire_test.go` drives the
real `Dispatch` handler and the real `GRPCService.Call` for each case. It checks status,
gRPC code, code or prefix, and that the wrapped detail (`u-secret`) is absent on both
wires. Controls 1 and 2 show it catches a regression on either transport.

**C2, `ErrCursorStale`: met.** It has its own row: 400 / `InvalidArgument`,
`cursor_stale`, with the message I asked for. It is in `TestRefusalTable`.
`storage/paging.go:315` returns it unwrapped, and `errors.Is` matches.

**C3, `ErrHookRejected`: met, except the placement is not pinned (R1).** The row is
422 / `FailedPrecondition`, `rejected`, and sits after the three refusal rows.
`hooks.RejectedError.Unwrap` returns `modulekit.ErrHookRejected`, so a real validator
veto reaches the row. The public message is fixed, so the subscribers' reasons are not
sent. That is the agreed scope.

**C4, precedence documented and pinned; CHANGELOG and ADR complete: partly met.**
`TestRefusalPrecedence` pins `precondition + not_found → not_found` and
`version_conflict + invalid_request → invalid_request`. The comment at the table states
the rule. The CHANGELOG Breaking note now lists every code, the early exits, the new
`invalid_request` text, C2, C3 and the 413 / `InvalidArgument` split. ADR 0013 §6 has the
second table. Two gaps remain:
- C3's reason for the placement, "a provider that wraps a veto in one of the three
  refusals gets that code", is the case that matters to the `parties` kit, and no test
  holds it (control 3). The `errors.go` sentence names only "not_found, forbidden and
  invalid_request come before precondition and version conflict". It does not say where
  `cursor_stale`, `rejected` or `duplicate` fall.
- The "every bridge error" claim overstates the wire (R2).

## Required changes

- **R1. Pin the `rejected` placement.** Add to `TestRefusalPrecedence`:
  `fmt.Errorf("%w: %w", modulekit.ErrHookRejected, modulekit.ErrInvalidRequest)` answers
  `invalid_request`, and the same with `ErrPrecondition` answers `precondition_failed`.
  Then moving the row above the refusals fails a test (my control 3). In the
  `errors.go` precedence sentence, state the whole order, or say "the bridge's table
  order: not_found, module_disabled, forbidden, invalid_request, cursor_stale,
  precondition_failed, version_conflict, rejected, duplicate, unauthorized".
- **R2. The bridge's auth front has no code, and the docs say every error does.** A
  request to `/api/v1/capabilities/:ref` with no token or an expired token gets 401
  `{"error": "missing bearer token"}` or `{"error": "invalid or expired token"}`
  (`requireAuth`, `app.go:830`, `:839`, through `writeError` at `app.go:1108`), with no
  `code`. The tenant rate limiter inside `requireAuth` answers 429 the same way. On gRPC,
  `grpcAuthInterceptor` (`app.go:1207`) returns `Unauthenticated "missing
  bearer token"` / `"invalid or expired token"` / `"missing metadata"` without the
  `unauthorized: ` prefix. Yet the CHANGELOG says "Every HTTP bridge error body … is
  `{"error", "code"}`; every gRPC bridge status message is `<code>: <message>`". The
  smallest fix is to narrow that sentence in the CHANGELOG and in ADR 0013 §6. Say that
  authentication (401) and rate-limit (429) answers come from the shared auth layer before
  the bridge, and carry no code until gap 9. Either option is acceptable.
  Alternatively, give both auth fronts the `unauthorized` code, and `rate_limited` for
  429, with one wire test per transport. That is additive on HTTP. On gRPC it changes the
  message text for every service on the server, so the Breaking note must say so.

## Non-blocking

- N1 to N4 from round 1 stand (N1 carried to the conformance-kit checkpoint in commons).
- The wire test has no `cursor_stale` case. It is not needed: the row is in
  `TestRefusalTable`, and the wire path is the same `refusalFor` call that controls 1 and
  2 exercise.
- `grpc.go` computes `code := grpcCodeFor(err)` only for the log line, then calls
  `refusalFor(err)` again. This is harmless; one lookup would do.

## Decisions

None new. The round-1 decisions (names, shared 409, message prefix) stand.
