# Review: `modulekit.Capability[Req, Resp]` (round 1)

- Branch: `feat/typed-capability`. Change: `19fe9ec`. Report: `8633ed6`. `d05e401` only
  merges `main`.
- Report: `docs/reviews/pending/typed-capability.md`.
- Verdict: **APPROVE**.

## What I verified

- `go build ./...` passes. `go vet ./pkg/modulekit/` is clean.
  `go test -count=1 ./pkg/modulekit/` passes.
- I did not run PostgreSQL or the full suite. No storage, kernel or bridge code changed,
  and the caller limited the run.
- The diff matches the report: one new SDK file, one test file, a CHANGELOG line, and a
  product-model edit. The wire is unchanged. `Ref` is a plain `CapabilityRef`.

## Guarantees kept

`Call` and `Handle` are one-line delegations to `CallTyped` and `HandleTyped` with
`c.Ref`, so they keep every guarantee those functions give, by construction:
- `RawPayload` decoding (the last step of `coerce`) applies on both the request and the
  response side.
- Pointer forms (`*Req`, `*Resp`) are still accepted.
- Errors keep their wrapping. A decode or type failure is `ErrTypeMismatch`, prefixed
  `capability <key>:` or `capability <key> response:`. Handler errors are returned as they
  are, so refusal sentinels still match with `errors.Is`. `TestCapabilityCallPassesRefusals`
  pins that.

Negative control: I replaced `Handle`'s body with a plain `r.(Req)` assertion on
`RegisterCapability`, which drops `RawPayload` decoding. `TestCapabilityHandleAndCall`
failed: `encoded request = <nil>, modulekit: type mismatch`. I restored the file with
`git checkout`.

## `Empty`

`Empty` is `struct{}`. It encodes as `{}` and passes `AssertPortable` (tested). On the
request side, both bridge transports already turn an empty body or payload into `{}`
(`bridge/capability.go`, `bridge/grpc.go`), so an `Empty` request is callable with no
body. A `null` response decodes into it without error.

## Architecture checks

- Additive `pkg/modulekit` API with no incompatible change and no `internal/` import. It
  has no domain words: the example in the doc comment uses `org.UnitGet`, which is the
  commons contract name, inside a comment only.
- No tenancy, auth or storage effect.
- Commons `feat/conformance-kits` (a glance only, not a review) uses it as described:
  `ref[Req, Resp](name)` wrapping `NewCapability`, with `modulekit.Empty` for removes.

## Decisions on the worker's open questions

1. **A generic struct, not a generic function pair.** Accepted. It is one exported value
   per call, and it mirrors `TypedSetting`. `Descriptor.Provides` still takes `.Ref`, so
   nothing else changes.
2. **`Empty` lives in modulekit.** Accepted. Every product and tier should share one
   "nothing" type, and it is not a commons concept.

## Decisions on the probe points

- **Naming (`Capability` vs `CapabilityRef`).** Accepted. `Capability` is the typed
  declaration, and `CapabilityRef` is its untyped name, reached as `.Ref`. The doc
  comment states the relation. A rename to `TypedCapability` would only add length;
  `TypedSetting` was named that way because `Setting` and `SettingDef` already existed.
- **One obvious way.** Keeping `CallTyped` and `HandleTyped` is right. They are the layer
  beneath `Capability`, they serve refs built at runtime, and removing them would break
  the SDK. The obvious way for a contract is now `Capability`. See N1.

## Notes (not blocking)

- **N1.** State the rule once, where an author looks: in a contract, declare
  `modulekit.NewCapability`. `CallTyped` and `HandleTyped` are for a ref with no
  declared types. Put this in the `CallTyped` and `HandleTyped` doc comments or the
  product-model bullet. Today the bullet says only that commons does it.
- **N2.** `examples/contracts/directory`, which product-model.md calls "the reference",
  still declares `Reader` as a bare `CapabilityRef`. Move it to `Capability` when you
  next touch it, so the reference shows the obvious way.
- **N3.** The new tests do not cover the pointer forms or a `RawPayload` response
  through `Call`. Both are inherited from `coerce` and are tested there, so this is not
  needed now.
