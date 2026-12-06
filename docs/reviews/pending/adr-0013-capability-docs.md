# Checkpoint: ADR 0013 §1 implemented (exposed capabilities declare their effect)

Branch `feat/capability-docs`, from `docs/product-direction`. Range `d703bba..1a3c4eb`
(`d703bba` itself accepts ADR 0012/0013 and records the relayed-answer exception in
`PROCESS.md`, as the round-2 review decided). Neither branch is merged to `main`.

## What shipped

| Commit | Content |
|---|---|
| `34f528f` feat(modulekit) | `pkg/modulekit/capdocs.go`: `Effect` (`read`/`write`/`destructive`, `Valid`), `CapabilityDoc{Ref, Effect, Summary, Description}` with JSON names, `ValidateDocs`. `Descriptor.Docs`. `Registry.RegisterModule` calls `ValidateDocs` after the exposed-must-be-provided check, wrapped in `ErrInvalidDescriptor`. WASM: `ApprovedManifest.Docs`, copied in the manifest normalization (`module.go:188`) and into the guest descriptor (`module.go:288`); `sannad.WASMManifest.Docs` copied in `App.RegisterWASM`. Fixture docs at every exposer the reviewer listed (`bridge_test.go` ×2, `wasm_test.go`, `registry_test.go`, `wasmhost/module_test.go`). New tests: `TestExposedCapabilitiesMustBeDocumented`, `TestUndocumentedExposedGuestCapabilityIsRefused`, `TestCapabilityDocsArePortable`. |
| `1a3c4eb` docs | CHANGELOG "Breaking" entry with upgrade note; module guide section "Exposed capabilities say what they do"; ADR 0013 implementation note 1; roadmap gap 9 entry updated. |

## What testing found

- Full suite green on SQLite and on local PostgreSQL 18 (DSN from the human,
  `SANNAD_TEST_POSTGRES_REQUIRED=1`, `TZ=Africa/Cairo`, `-p 4`).
- Running the suite after adding the rule found the undocumented exposers (gRPC and HTTP
  bridge tests, WASM gateway test, registry and wasmhost fixtures), exactly the set the
  round-2 review listed. No example module exposes a capability.
- **Negative control:** with the `ValidateDocs` call disabled in `RegisterModule`,
  `TestExposedCapabilitiesMustBeDocumented` fails on every refusal case ("no doc",
  "no effect", "unknown effect", ...) and `TestUndocumentedExposedGuestCapabilityIsRefused`
  fails (`want refusal, got <nil>`). Restored.
- Refusal cases covered: no doc; empty effect; unknown effect; whitespace summary; doc for
  a capability not provided; documented twice. Accepted: documented destructive exposure;
  unexposed capability without docs.

## Scope

Nothing from ADR 0013 §2–§6 (no MCP endpoint, no delegation, no agent policy, no request
idempotency, no redaction).

## Open decisions

None for the reviewer. Next step per the plan (human answer 1, "A"): the `commons`
repository setup and the shared contracts (`common/v1`, needs sketches for university,
project management, ERP, e-commerce; `parties`/`org`/`calendar` v1 contracts), whose
`common/v1` gets the agreed two-person review (reviewer agent, then the human). Merging
`docs/product-direction` and `feat/capability-docs` to `main` is the human's call.

## Round 2: response to CHANGES (review `2026-12-06-adr-0013-capability-docs.md`)

Range now `d703bba..c6d6f1f`.

- **C1** `TestPublicAppWASMExposureNeedsDocs` in `sannad_test.go`: registers the existing
  `guest.wasm` through `sannad.App.RegisterWASM` with `Exposed` + matching `Docs` (succeeds)
  and without `Docs` (refused, error names `CapabilityDoc`). Negative control: deleting the
  `Docs:` line in `sannad.go` RegisterWASM makes the success case fail ("documented exposed
  guest capability refused: ... declares no CapabilityDoc"). Restored. Root package passes
  on SQLite and local PostgreSQL 18 (DSN from the human).
- **C2** `wasm-authoring.md`: the "Exposed publishes it" comment now says an exposed
  capability needs a `Docs` entry with `Effect` and `Summary`, or registration refuses it.
- **N1** ADR 0013 implementation note: `Describe()` arrives with the gap 9 schema generator;
  the public RegisterWASM path's test is named.
