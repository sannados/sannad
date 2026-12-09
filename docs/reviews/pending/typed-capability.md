# Checkpoint: `modulekit.Capability[Req, Resp]`

Branch `feat/typed-capability`, commit `19fe9ec` (merged with `main` `815d49f` as
`d05e401`).

Autonomy: since 2026-12-08 the worker merges and pushes after APPROVE (human's words:
"push and go as u think ... dont bother me unless it is very critical decision").

## Why

Writing the commons conformance kits showed the approved contracts never state what a
call returns: `CapabilityRef` names a call, and the caller of `CallTyped` picks the
response type itself. Nothing says `party.merge` returns the survivor, or what
`relationship.remove` returns. A kit, a caller and a provider could each assume
differently, and only a runtime `ErrTypeMismatch` would tell.

## What changed

- `pkg/modulekit/capability.go`: `Capability[Req, Resp]{Ref}`, `NewCapability`, `Key`,
  `Call` (wraps `CallTyped`) and `Handle` (wraps `HandleTyped`); `Empty` for "nothing".
  Wire unchanged.
- `pkg/modulekit/capability_test.go`: Handle and Call meet in process and through an
  encoded `RawPayload`; a refusal sentinel survives `Call`; `Empty` encodes `{}` and is
  portable.
- Docs: product-model.md example and bullet; CHANGELOG Added.

## Commons use (separate checkpoint)

Commons `feat/conformance-kits` declares every capability `ref[Request, Response](...)`
and `contracttest` enforces it.

## Verification

`go vet ./pkg/modulekit/`, `go test -count=1 ./pkg/modulekit/` green.

## Decisions for the reviewer

1. A generic struct over a generic function pair: mirrors `TypedSetting`, keeps the
   ref as one value the contract exports.
2. `Empty` in modulekit, not in commons `common/v1`, so every product uses one type.
