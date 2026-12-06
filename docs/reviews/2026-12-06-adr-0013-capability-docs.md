# Review: ADR 0013 §1 implementation, capability docs (round 1, CHANGES)

- Date: 2026-12-06
- Branch: `feat/capability-docs` (from `docs/product-direction`), range `d703bba..1a3c4eb`
  (`34f528f` code, `1a3c4eb` docs)
- Report: `docs/reviews/pending/adr-0013-capability-docs.md`
- Checklist: `docs/reviews/2026-12-06-product-direction-round-2.md`, "What the §1
  implementation review will look for"
- Verdict: **CHANGES** (two small required changes, both tests or docs)

## What I checked

- Re-read `AGENTS.md` (no `CLAUDE.md`), ADR 0013 §1, `decisions.md`, `PROCESS.md`, the
  round-2 review and the report. Read the whole diff.
- `go build ./...` passes. `go test ./...` on SQLite: every package passes. On local
  PostgreSQL 18 (DSN from the human, `SANNAD_TEST_POSTGRES_REQUIRED=1`,
  `TZ=Africa/Cairo`, `-count=1 -p 4`): every package passes.
- Scope: only ADR 0013 §1. No MCP endpoint, delegation, agent policy, idempotency or
  redaction. `ListExposedFor`, `IsExposed` and the bridges are unchanged.
- Architecture: the new types are in `pkg/modulekit` and contain plain data, with JSON names
  only and no engine tags. No `internal/` import from modules. There is no storage, tenancy
  or security-model change. Registration validates docs before any registry state is
  mutated (`registry.go:366`, before the lock). A refused WASM guest is closed
  (`bootstrap/app.go` `RegisterWASM`, `errors.Join(err, module.Close(ctx))`).
- "Declared, not defaulted": no effect is defaulted, and an empty or unknown effect is
  refused. The doc comment on `ValidateDocs` gives the reason.
- Exposers: `git grep "Exposed:"` finds no exposer outside tests, and none in `cmd/` or in
  generator templates. Every fixture listed in round 2 has docs (`bridge_test.go` ×2,
  `wasm_test.go`, `registry_test.go`, `wasmhost/module_test.go`).
- CHANGELOG "Breaking" entry with an upgrade note: present. Module guide section: present.
  ADR 0013 implementation note and roadmap gap 9: updated. The round-2 nit ("by an
  identified agent") is already in the ADR (line 103).

## Round-2 checklist

| Item | Result |
|---|---|
| Refuse: no doc, no effect, unknown effect, empty summary (embedded) | Met, `TestExposedCapabilitiesMustBeDocumented` |
| Same rule for WASM manifests | Met on the internal path (`TestUndocumentedExposedGuestCapabilityIsRefused`); public path untested, see C1 |
| Doc for a capability not provided is refused | Met (plus "documented twice") |
| `AssertPortable` for `CapabilityDoc` and `Effect` | Met, `TestCapabilityDocsArePortable` |
| Fixtures gain docs; CHANGELOG; docs | Met, except the WASM authoring guide, see C2 |
| No `ListExposedFor` change; nothing from §2–§6 | Met |

## Negative controls (my own; all restored with `git checkout`)

1. With the `ValidateDocs` call in `RegisterModule` replaced by a no-op, all six refusal
   cases of `TestExposedCapabilitiesMustBeDocumented` fail with `got <nil>`, and
   `TestUndocumentedExposedGuestCapabilityIsRefused` fails with `want refusal, got <nil>`.
2. With the `Docs` copy removed from `wasmhost.Module.Descriptor` (`module.go:288`),
   `TestWASMModuleEndToEnd` fails ("exposes sandbox.echo@v1 but declares no
   CapabilityDoc"). This propagation is covered.
3. With the `Docs` copy removed from `validateManifest` (`module.go:188`), every test
   still passes. This is expected: `manifest := input` already carries the slice, and the
   line is a defensive deep copy, so it is not a functional path. No test is required.
4. **With the `Docs` copy removed from `sannad.App.RegisterWASM` (`sannad.go:167`),
   `go test .` still passes.** The public API is the only way an external application
   registers a WASM guest. Dropping that line would make every exposed public-API guest
   fail registration, and no test would notice. Round 2 named this propagation path
   explicitly. See C1.

## Required changes

- **C1: cover the public WASM path.** In `sannad_test.go`, add a test that registers a
  guest through `sannad.App.RegisterWASM` with `Exposed` and a matching `Docs` entry and
  expects success. Use the existing `guest.wasm` and its echo export, as the test at
  line 48 does. Add the inverse too: the same manifest without `Docs` is refused. Then
  confirm that removing `Docs: append(...config.Manifest.Docs...)` at `sannad.go:167`
  makes the first case fail.
- **C2: WASM authoring guide.** `docs/architecture/wasm-authoring.md` (around line 148)
  shows the public manifest and says "Exposed publishes it to the external HTTP/gRPC
  bridge too". Add that an exposed capability also needs a `Docs` entry
  (`modulekit.CapabilityDoc` with `Effect` and `Summary`), or registration refuses the
  guest. Either a one-line comment or a commented `Docs:` line in the example is enough.

## Non-blocking

- N1: ADR 0013 §1 also describes the optional `Describe() map[string]string` interface
  for field descriptions, and the open schema for raw-JSON contracts. Both are consumed
  only by the gap-9 schema and tool generator, so leaving them out is correct. The ADR's
  implementation note says "§1 implemented" without that caveat. Add one sentence: "The
  `Describe()` field-description interface arrives with the schema generator (gap 9)."

## Decisions

None was asked. The registration rule itself needed no escalation, per the round-2
decision. It stays within §1 as written.
