# Review: refusal sentinels and stable bridge error codes (round 1, ESCALATE)

- Date: 2026-12-08
- Branch: `feat/refusal-errors`, range `5217d59..cb69d3d` (`54d4031` code and docs,
  `cb69d3d` report)
- Report: `docs/reviews/pending/refusal-codes.md`
- Verdict: **ESCALATE** (a sequencing question for the human), with required changes
  C1 to C4 that apply if the human lets the work continue

## What I checked

- Re-read `AGENTS.md` (there is no `CLAUDE.md`), ADR 0013 §6 and §7, ADR 0003 (validator
  vetoes), ADR 0008 (`module_disabled`), `decisions.md`, `escalations.md` and the report.
  Read the whole diff. Read the approved commons contracts
  (`D:\Projects\commons\contracts\{parties,org,calendar}\v1\capabilities.go`) and the
  commons decisions log for the "refused when" wording.
- `go build ./...` and `go vet` on the changed packages pass.
  `go test -count=1 ./internal/kernel/bridge/ ./pkg/modulekit/ ./internal/app/bootstrap/`
  passes, and so does the full `go test -count=1 ./...` on SQLite. PostgreSQL was not run:
  `SANNAD_TEST_POSTGRES_DSN` is not set, and nothing here touches storage.
- Architecture: the three sentinels are plain `errors.New` values in `pkg/modulekit`.
  There is no engine type, no `internal/` import from modules and no tenancy change. The
  table lives in `internal/kernel/bridge`, which is the right place.

### Negative controls (mine)

1. Both transports return `err.Error()` instead of the fixed message:
   `TestCapabilityErrorDetailDoesNotReachTheCaller` (HTTP) and
   `TestGRPCCapabilityErrorDetailDoesNotReachTheCaller` both fail. Restored.
2. Both transports drop the code (HTTP `writeError`; gRPC message without the prefix):
   `TestGateway_DisablingAModuleIsPerTenantAndDistinct` fails. Restored.
   `git status` showed only `docs/reviews/` afterwards.

So no wrapped detail reaches the public message on either transport, and the guarantee
is held by end-to-end tests, not only by `TestRefusalMessageHidesDetail` (which tests the
table lookup only).

## Findings on the probes asked for

**Three-way split, agents (ADR 0013 §6).** Right. §6 asks a refusal to say whether to
change the request, ask a person, or retry. `invalid_request`, `precondition_failed` and
`version_conflict` are exactly those three, and the messages say so. Names, the shared
409, and the message-prefix convention are sound (decisions below).

**Three-way split, contract wording.** It covers every "refused when" in the three
contracts, but the contracts do not say which kind each refusal is, and several are
ambiguous. Examples: `parties.merge` "kinds differ / same party" is a request error, but
"already merged" is a precondition. `calendar` "dates fall outside the parent's" could
be either. `parties` "an identifier validator rejects a value" depends on how the
provider validates (see C3). The conformance-kit checkpoint must name the sentinel for
every refusal it asserts, and add it to the contract's `Description` (an addition, so
v1-compatible). Carried as N1.

**Detail leak.** None (controls above). The gRPC `ParseRef` path still returns
`err.Error()`, but that text is the caller's own input, so it is not a leak.

**Can HTTP and gRPC diverge?** Not for capability errors: `StatusFor`, `grpcCodeFor`
and both message paths read the same row. They still diverge on the early exits, which
are outside the table (C1). Example: an oversize body is HTTP 413 with no code, but gRPC
`InvalidArgument`. `TestRefusalTable` tests the table, not the wire. "Covers every row
on both transports" in the report overstates it: on the wire, only `module_disabled` is
covered.

**Ordering hazards.** The table matches the first row, so an error that wraps two
sentinels gets the earlier row's code. Meanwhile, `errors.Is` in a conformance kit sees
both. Example: `fmt.Errorf("%w: parent: %w", ErrPrecondition, storeErr)`, where
`storeErr` is `ErrNotFound`. The kit passes on `errors.Is(err, ErrPrecondition)`, but the
bridge answers `not_found`. So in-process and remote classification can disagree, and
nothing documents or tests the precedence (C4). `ErrModuleDisabled` and `ErrForbidden`
are independent `errors.New` values, as the comment says. Every other pair is
independent too.

**Sentinels that still fall to 500.**
- `modulekit.ErrCursorStale` is returned unwrapped by `storage/paging.go:315` to any
  list capability. A caller holding an old cursor gets 500 "internal error". Its own doc
  says the way forward is "restart from the first page". `ErrInvalidCursor` was mapped
  and this one was missed (C2).
- `modulekit.ErrHookRejected` (`hooks.RejectedError`) is a validator veto. ADR 0003 says
  "the caller receives every rejection reason". Through the bridge, the caller gets 500
  "internal error", the same as a crash. The `parties` contract names exactly this case
  ("an identifier validator rejects a value") (C3).
- `ErrSagaCompensated` also falls to 500. Worse, `saga.go:414` formats the step's
  reason with `%s`, so a refusal sentinel from a step is lost. This is not blocking for
  this checkpoint (N2).
- Not refusals, so 500 is defensible: `ErrUnconditional`, `ErrUnsupportedOperator`,
  `ErrPagingUnsupported`, `ErrNullSortKey`, `ErrTenantMismatch`, `ErrHookSubscriberFailed`,
  and the wasmhost faults (`ErrGuestTimeout` could later become 503/`Unavailable`).
  `auth.ErrPermissionDenied` does not reach the bridge: route guards turn it into 403
  before dispatch. The `ErrConcurrentChange` values in customfields, settings and
  modulepolicy go through admin routes, not the bridge. They are natural wrappers of
  `ErrVersionConflict` later (N3).

**Breaking note.** Incomplete and partly inaccurate. It says "every HTTP bridge error
body is `{error, code}`" and "every gRPC bridge status message is `<code>: <message>`".
In fact these paths have no code: `capability.go:86` (bad ref), `:95` (unknown
capability), `:101` (unreadable body), `:105` (body too large) and `:131` (encoding
failure), and `grpc.go:41`, `:48`, `:58` and `:77`. An agent that calls an unknown
capability gets no code at all. The note also leaves out the 400 message text change
("…; change the request"), and it will need `ErrCursorStale` and `ErrHookRejected` once
C2 and C3 land.

## Why ESCALATE

`decisions.md` (2026-12-06, round 2) accepted ADR 0013 "§2 to §6 as the direction for
gap 9, with their own review when designed", and ADR 0013 §7 places §6 after Phase 1.
This change edits §7 to pull the §6 refusal codes forward. It also changes the external
bridge's wire behaviour incompatibly: statuses change from 500 to 409/400, and the gRPC
message text changes for every existing code. By my rules, an accepted ADR's sequencing
changing, an incompatible public-contract change, and contradicting a decisions-log
entry are each the human's call. The cost is small: nothing is released (CHANGELOG
"Unreleased", no tags), and the next approved step needs at least the sentinels. So I
recommend A in `escalations.md`.

## Required changes (if the human chooses A or B)

- **C1. Every bridge error carries a code, and the wire is tested.** Write the early
  exits with a code on both transports. Bad ref and oversize body → `invalid_request`.
  Unknown or unexposed capability → `not_found`, keeping one identical answer for
  both, so the anti-enumeration rule stays. Encoding failure → `internal`. Keep HTTP 413
  for size if wanted, but use the same code on both transports. Add one HTTP test and one
  gRPC test that check the status and code of a new refusal on the wire (for example
  `version_conflict`) and of `unknown capability`. Correct the report's "both
  transports" claim.
- **C2. `ErrCursorStale` is not 500.** Give it its own row: 400 / `InvalidArgument`,
  code `cursor_stale`, message "the cursor no longer resolves; restart from the first
  page". Reason: the way forward is specific and different from "change the request",
  and renaming a code later is itself a breaking change. Add it to `TestRefusalTable`.
- **C3. `ErrHookRejected` is not 500.** Give it its own row, placed after the three
  refusal rows: 422 / `FailedPrecondition`, code `rejected`, message "refused by a
  validation rule; change the request, or ask a person". Because of where the row sits,
  a provider that wraps a veto in one of the three refusals (for example
  `ErrInvalidRequest` for `parties`' identifier validator) gets that code. Returning
  the reasons stays out of scope; it is a gap 9 redaction question. Add a test case.
- **C4. Precedence is documented and pinned.** Above the three sentinels in
  `errors.go`, say: wrap exactly one refusal sentinel; if an error wraps several, the
  bridge reports the first in this order: (the table's order). Add a `TestRefusalTable`
  case for a two-sentinel error, so reordering the table fails a test. Complete the
  CHANGELOG Breaking note (the early exits, the 400 message text, C2 and C3). Complete
  the ADR 0013 §6 table with every code: `unauthorized`, `internal`, the
  `invalid_request` members, and C2 and C3.

## Non-blocking

- N1 (carry to the conformance-kit checkpoint): each "refused when" in the parties, org
  and calendar `Description`s names its sentinel, and the kit asserts it with `errors.Is`.
- N2: `saga.go` should wrap the step's error with `%w` so that a step's refusal survives
  compensation, and the saga sentinels then need a table decision.
- N3: the admin `ErrConcurrentChange` errors could wrap `ErrVersionConflict` when the admin
  routes adopt codes.
- N4: `docs/architecture/modules.md` should tell module authors to return the three
  sentinels, wrapped with detail. That gives authors one obvious way.

## Decisions on the worker's open questions (if the work continues)

1. Names `ErrInvalidRequest` / `ErrPrecondition` / `ErrVersionConflict`: accepted. They
   follow the gRPC codes they map to, and `ErrConflict` would blur version and state.
2. HTTP 409 for both precondition and version conflict: accepted. Both are conflicts with
   the resource's state, and the code tells them apart. 422 is kept for content-rule
   vetoes (C3).
3. Code as a gRPC message prefix rather than `errdetails.ErrorInfo`: accepted. It is the
   existing `module_disabled` convention and adds no dependency. `ErrorInfo` can be
   added alongside it in gap 9 without breaking anything.
4. The Breaking note: the listing is right, but it must be completed (C4).
