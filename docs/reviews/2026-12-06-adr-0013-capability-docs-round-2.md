# Review: ADR 0013 §1 implementation, capability docs (round 2, APPROVE)

- Date: 2026-12-06
- Branch: `feat/capability-docs`, range `d703bba..c6d6f1f`; the round-2 change is `c6d6f1f`
- Report: `docs/reviews/pending/adr-0013-capability-docs.md`, section "Round 2"
- Round 1: `docs/reviews/2026-12-06-adr-0013-capability-docs.md` (CHANGES: C1, C2, N1)
- Verdict: **APPROVE**

## What I checked

- Read the whole of `c6d6f1f`. It changes three files: `sannad_test.go` (+36),
  `docs/architecture/wasm-authoring.md` and `docs/architecture/adr/0013-agent-access.md`.
  It changes no production code. The commit can be built on its own and is on the
  feature branch, not `main`.
- `go build ./...` and `go vet .` pass.
- `go test ./... -count=1 -p 4` on SQLite: every package passes except
  `internal/kernel/conformance`, where `TestSettingsConformance_ConcurrentTenants` failed
  once under full-suite load with `database is locked (5) (SQLITE_BUSY)`. A 1.1 s
  slow-SQL log line came with it. This is the load-dependent flake already recorded in the
  ADR 0011 reviews (round-3 store pagination; implementation N3). The package is untouched
  by this branch, and it passes when rerun alone (`ok`, 22.8 s). It does not block.
- On local PostgreSQL 18 (DSN from the human, `SANNAD_TEST_POSTGRES_REQUIRED=1`,
  `TZ=Africa/Cairo`, `-count=1 -p 4`), every package passes.

## Round-1 items

| Item | Result |
|---|---|
| C1: public `RegisterWASM` path covered | Met. `TestPublicAppWASMExposureNeedsDocs` registers `guest.wasm` through `sannad.App.RegisterWASM` with `Exposed` and a matching `Docs` entry, and expects success. The same manifest without `Docs` must be refused with an error naming `CapabilityDoc`. Each case uses a fresh `sannad.New(testConfig(t))`, so it runs on both engines. |
| C2: WASM authoring guide | Met. The comment in the public manifest example says that an exposed capability needs a `Docs` entry, a `modulekit.CapabilityDoc` with an `Effect` (read, write or destructive) and a `Summary`, or registration refuses the guest. It cites ADR 0013 §1. |
| N1: ADR note on `Describe()` | Met. The implementation note says that the `Describe()` interface arrives with the gap 9 schema generator. It also names the public-path test. |

## Negative control (my own, restored with `git checkout sannad.go`)

I deleted the `Docs: append(...config.Manifest.Docs...)` line at `sannad.go:167` and ran
`go test . -run TestPublicAppWASMExposureNeedsDocs`. The test failed at
`sannad_test.go:297` with "documented exposed guest capability refused: ... exposes
public.sandbox.exposed@v1 but declares no CapabilityDoc for it". This confirms the worker's
claim. With the line restored, `git status` showed only `docs/reviews/` changes.

## Decisions

None was asked. The branch is ready for the human to merge. Merging `feat/capability-docs`
(and `docs/product-direction`) to `main` is the human's call, not the reviewer's.
