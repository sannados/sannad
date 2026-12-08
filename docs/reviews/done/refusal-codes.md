# Checkpoint: refusal sentinels and stable bridge error codes

Branch `feat/refusal-errors`, commit `54d4031`, base `main` `5217d59`.

## Why now

The approved commons contracts (`parties`, `org`, `calendar` v1) promise "refused with a
version conflict", "refused when the parent is closed", "more than 500 IDs is refused".
The next checkpoint is their conformance kits (ADR 0012 §6). A kit must assert *which*
refusal a provider returns, through `errors.Is`, across any tier. The SDK had no sentinel
for any of the three, and the bridge mapped `ErrDuplicate`, paging and custom-field
errors to 500. ADR 0013 §6 (stable error codes) was sequenced after Phase 1; this pulls
only the refusal codes forward.

## What changed

- `pkg/modulekit/errors.go`: `ErrInvalidRequest`, `ErrPrecondition`,
  `ErrVersionConflict`, each documenting the way forward and its mapping.
- `internal/kernel/bridge/refusal.go`: one ordered table, sentinel to HTTP status, gRPC
  code, stable code and fixed public message. `StatusFor`, `grpcCodeFor`, the HTTP
  dispatch and list handlers, and the gRPC call and list handlers all read it.
  `publicMessage` and `publicGRPCMessage` are gone.
- Every bridge error now carries a code: HTTP body `{"error","code"}`, gRPC message
  `<code>: <message>` (the convention `module_disabled` already used).
- `ErrDuplicate` 500 to 409/AlreadyExists; `ErrInvalidPage`, `ErrInvalidCursor`,
  `ErrExtensionValue`, `ErrUnknownExtension` 500 to 400/InvalidArgument.
- Docs: ADR 0013 §6 table and §7 sequencing note; CHANGELOG Breaking and Added.

## Verification

- `go build ./...`, `go vet` on the changed packages.
- `go test -count=1 ./internal/kernel/bridge/ ./pkg/modulekit/ ./internal/app/bootstrap/`
  green (bootstrap includes the existing HTTP and gRPC bridge tests, among them the
  `module_disabled` code test).
- `TestRefusalTable` covers every row, wrapped, on both transports;
  `TestRefusalMessageHidesDetail` checks the public message never carries the detail.
- Negative control: renaming the `version_conflict` code in the table fails
  `TestRefusalTable`; restored.

## Decisions for the reviewer

1. Names: `ErrInvalidRequest` / `ErrPrecondition` / `ErrVersionConflict`, after gRPC's
   InvalidArgument / FailedPrecondition / Aborted. Alternatives: `ErrRefused`,
   `ErrConflict`.
2. HTTP 409 for both precondition and version conflict (the code tells them apart)
   rather than 422 for precondition.
3. gRPC code text as a message prefix, not `errdetails.ErrorInfo`, to match the existing
   `module_disabled` convention and avoid a new dependency.
4. Changing the gRPC message text for existing codes ("not found" to
   "not_found: not found") is listed as Breaking.

## Round 2

Escalation answered **A** by the human (relayed, `escalations.md`). Fixes:

- **C1:** the bridge's own refusals carry codes on both transports through the same
  `refusal` type: malformed reference and unreadable or oversize body are
  `invalid_request`, unknown or unexposed capability is `not_found` (one answer for
  both), unencodable result is `internal`. `writeError` and the raw `status.Error`
  calls are gone from the bridge. `wire_test.go` drives `Dispatch` and
  `GRPCService.Call` for version conflict, precondition, hook rejected, unknown
  capability, bad ref, oversize body and unencodable result, checking status, code and
  that the wrapped detail is absent on both wires.
- **C2:** `ErrCursorStale` row: 400 / InvalidArgument, `cursor_stale`.
- **C3:** `ErrHookRejected` row: 422 / FailedPrecondition, `rejected`, after the three
  refusal rows.
- **C4:** precedence documented in `errors.go` and at the table; `TestRefusalPrecedence`
  pins two two-sentinel cases. CHANGELOG Breaking lists every code, the early exits,
  the new `invalid_request` text, C2, C3 and the 413/InvalidArgument size split. ADR
  0013 §6 has a second table covering every other sentinel.

Verification: build, vet; `go test -count=1 ./internal/kernel/bridge/
./internal/app/bootstrap/ ./pkg/modulekit/` green. Negative controls: blanking the
unknown-capability code fails `TestRefusalsOnTheWire` (HTTP and gRPC); moving the
`rejected` row's sentinel to `ErrDuplicate` fails three cases. Both restored.

N1 (name the sentinel in each contract Description) is carried to the conformance-kit
checkpoint in commons.

## Round 3

- **R1:** `TestRejectedRanksAfterRefusals` pins `rejected` after `invalid_request` and
  `precondition_failed`. Negative control: moving the `rejected` row to the top of the
  table fails it; restored. The `errors.go` sentence lists the full table order.
- **R2:** took the reviewer's preferred fix. CHANGELOG and ADR 0013 §6 now say the 401
  and 429 from the shared authentication and rate-limit step in front of the bridge carry
  no code until gap 9; the claim is narrowed to dispatch errors and the bridge's own
  refusals.

Verification: `go test -count=1 ./internal/kernel/bridge/ ./pkg/modulekit/` green.
