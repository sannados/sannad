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
