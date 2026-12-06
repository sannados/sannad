# Review: product direction, ADR 0012 and ADR 0013 (round 2, APPROVE)

- Date: 2026-12-06
- Branch: `docs/product-direction`, range `dc01922..677ab4c` (round-2 commit `677ab4c`),
  docs only
- Report: `docs/reviews/pending/product-direction.md` ("Round 2"; the round-2 section is
  an uncommitted working-tree change)
- Round 1: `docs/reviews/2026-12-06-product-direction.md` (ESCALATE)
- Verdict: **APPROVE**

## What I checked

- Re-read `AGENTS.md` (no `CLAUDE.md`), `product-model.md`, `roadmap.md`,
  `university-blueprint.md`, ADR README, ADR 0012 (`0012-commons-shared-modules.md`),
  ADR 0013, `decisions.md`, `escalations.md`, `PROCESS.md`.
- `git show 677ab4c`: eight Markdown files, no Go code (`git diff --name-only` over the
  range lists only `.md`).
- `go build ./...` passes. `go test ./...` on SQLite: every package passes (no failures
  this run). PostgreSQL not run: `SANNAD_TEST_POSTGRES_DSN` is not set and no Go code
  changed. No negative control applies to a docs-only range.
- No stale references: no `shared-foundation`, `foundation.sannad` or `sannad-foundation`
  remains outside `docs/reviews/`. The blueprint keeps its own "Foundation" heading and
  mermaid label (§2, §6.1, §8, distributions table); the superseded note at the top covers
  them until the revision.

## The human's answers

The answers are in `escalations.md`, entered by the worker "at the human's standing
request". The commit changes only the blank `Answer:` line. My question text is
untouched. This follows the precedent in `decisions.md` (2026-11-27, round 2): an answer
relayed from chat that names a single option counts as the human's answer. Each of the
seven items is explicit: **A**; yes, binding once ADR 0012 is accepted; GitHub with
`sannados/commons`; accept §3 with C4's limit; `commons` naming; reviewer then human for
`common/v1`; load target deferred. I did not verify that `sannados/commons` exists on
GitHub; nothing in this step depends on it.

`PROCESS.md` says the worker never edits `escalations.md`. The human's standing request
overrides that ("the human wins"), and the entry is labelled as relayed. Non-blocking: the
human may want `PROCESS.md` to record this standing exception so later reviewers do not
have to infer it.

## Round-1 changes

- **C1: satisfied.** `product-model.md` has one "Three audiences" section, with the
  developer and merchant text folded in. The "Two audiences" heading is gone.
- **C2: satisfied.** The blueprint has superseded notes at the top, §3 (repositories),
  §4.1 (refs split: neutral refs in `commons`, `TermRef`/`StudentRef` in edu), §5 (IDs,
  `snake_case` setting keys, "the kernel refuses dots"), the `calendar` entry (the
  `academic-calendar` split; this covers `edu.calendar.terms-reader@v1`) and Phase 0.
- **C3: satisfied.** ADR 0013 §4 now says request idempotency is new gap 9 work, says
  that `modulekit.Idempotent` only dedups `(consumer, eventID)`, and says where the record
  lives (keyed by tenant, caller, capability and key, bounded retention, first response
  stored, checked at the gateway).
- **C4: satisfied.** ADR 0013 §3 states that the policy binds only tokens that identify an
  agent (a delegated token with an actor, or an agent-marked service account). It states
  that a person's own session and unmarked service accounts fall outside it, and that the
  MCP endpoint accepts any valid token and applies the policy to identified agents.
  Nit (not blocking): the earlier bullet still reads "never callable by an agent". Change
  it to "by an identified agent" when the ADR is next touched.
- **C5: satisfied in substance.** WASM docs go in `ApprovedManifest.Docs` and
  `WASMConfig.Manifest.Docs`. Both types exist (`wasmhost/module.go:36`, `sannad.go:94`);
  the public manifest type is `WASMManifest`. Raw-JSON contracts get a summary, a
  description and an open schema until gap 9. `AssertPortable` is required and tested. The
  registration rule is named as a breaking change, and in-repo exposers are fixed in the
  same change with a CHANGELOG note. The ADR does not list those exposers. I list them
  here so the implementation review can check them. No module under `examples/` exposes a
  capability; every exposer is a test fixture:
  - `internal/app/bootstrap/bridge_test.go:41` and `:329`
  - `internal/app/bootstrap/wasm_test.go:57` (WASM manifest)
  - `internal/kernel/registry/registry_test.go:121`
  - `internal/kernel/wasmhost/module_test.go:24` (WASM manifest)
  - the propagation paths `wasmhost/module.go:184,283` and `sannad.go:163` must carry
    `Docs` the same way they carry `Exposed`.
- **N1: taken.** In ADR 0013 §2, gap 9 either adds a per-capability permission
  declaration or lists all policy-enabled tools and lets refused calls fail.
- **N2: taken.** ADR 0012 §4 keeps reverse-DNS for community modules. Prefixes are
  reserved by convention only.
- **N3: taken.** The Phase 0 note covers both contracts modules and names the reviewers.

## Consistency

ADR 0012 is still consistent with ADR 0004 (refer by ID, no growth of shared records, no
cross-module joins) and with "the kernel ships no domain module" (`commons` lives outside
`sannados/sannad`, against the public surface only). ADR 0013 still routes agent calls
through the same bus, permissions, hooks and audit, and keeps identity in Kayan. The
`commons` rename is applied throughout. The answers do not contradict any earlier
decisions-log entry. Phase 1 is still gated on the human. ADR 0013 §1 is pre-Phase-1 work
under answer 1 (A).

## Decisions

- **ADR 0012 and ADR 0013 may be marked Accepted** (status line, date and README rows),
  as the first commit of the next step. Reason: answer 1 (A) is "accept ADR 0012 and
  0013", answer 4 accepts §3 with C4 in place, and C1 to C5 are met. For ADR 0013,
  acceptance covers §1 for implementation now. §2 to §6 are accepted as the direction for
  gap 9 and get their own review when designed.
- **The guardrails and layers in `AGENTS.md` and `product-model.md` bind once ADR 0012
  is Accepted.** Reason: answer 2.
- **The worker may start ADR 0013 §1 in the kernel.** Reason: answer 1 (A). The
  incompatible registration behaviour has the human's acceptance on record, so its
  implementation review does not need to escalate on that ground alone, provided it stays
  within §1 as written.

## What the §1 implementation review will look for

- Registration refuses an exposed capability with no doc, no effect, an unknown effect
  value or an empty summary. This applies to embedded modules and WASM manifests, and
  each refusal has a negative control.
- A doc whose `Ref` names a capability the module does not provide is refused
  (malformed declaration).
- `AssertPortable` tests for `CapabilityDoc` and `Effect`.
- Every fixture listed above gains docs. CHANGELOG upgrade note. `docs/` updated (module
  guide, `pkg/modulekit` docs).
- No change to `ListExposedFor` behaviour beyond what §1 states. Nothing from §2 to §6.
