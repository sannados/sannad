# Review: product direction, ADR 0012 and ADR 0013 (round 1, ESCALATE)

- Date: 2026-12-06
- Branch: `docs/product-direction`, range `dc01922..7d2717a` (one commit, docs only)
- Report: `docs/reviews/pending/product-direction.md`
- Verdict: **ESCALATE**

## What I checked

- Read `AGENTS.md` (no `CLAUDE.md` exists), `product-model.md`, `roadmap.md`,
  `university-blueprint.md`, ADR README, ADR 0012, ADR 0013, `decisions.md`,
  `escalations.md`, `PROCESS.md`.
- `git diff dc01922..7d2717a`: six files, 399 insertions, no deletions, no Go code.
- `go build ./...` passes. `go test ./...` was run on SQLite (result in the decisions
  entry). PostgreSQL was not run: `SANNAD_TEST_POSTGRES_DSN` is not set and no Go code
  changed. No negative control applies to a docs-only range.
- Factual claims in ADR 0013 checked against code: `Registry.ListExposedFor` exists and
  filters by tenant module policy (`internal/kernel/registry/registry.go:513`);
  `Descriptor.Exposed` exists (`pkg/modulekit/module.go:46`); gateway error bodies carry
  a `code` (`customfields_http.go`); `ErrNullSortKey` exists; service accounts exist. The
  ADR 0012 claim "the kernel refuses dots" in setting keys is correct
  (`settingschema/schema.go:20`, `^[a-z][a-z0-9_]{0,63}$`).

## Why this escalates

The reviewer instructions require escalation for each of the following, and each applies:

1. **Plan reordering.** The report inserts work before Phase 1 (ADR acceptance, blueprint
   revision, three needs sketches, ADR 0013 §1 SDK work). The decisions log says Phase 1
   "starts only when the human starts it"; changing what precedes it is the human's call.
2. **Security and tenancy model.** ADR 0013 §3 adds delegated agent identity, an actor in
   the audit trail, and a tenant agent policy. These change the security model.
3. **Public SDK contract.** ADR 0013 §1 makes registration refuse any exposed capability
   without a `CapabilityDoc`. Every existing module that exposes a capability (including
   WASM manifests via `wasmhost/module.go:283` and `sannad.go:163`) stops registering
   until updated. Additive in types, incompatible in behaviour.
4. **Repositories.** ADR 0012 §5 creates `sannad-foundation` and per-product repositories.
   Creating repositories and moving the product's code out is the owner's decision.
5. **Binding force of worker-authored rules.** `product-model.md` and `AGENTS.md` state the
   layers and seven guardrails as the owner's direction ("a design that contradicts it is
   wrong"). Per the report, the owner stated the goals (general modules, four products,
   abstraction/headless/DX, agent-friendly); the layering and guardrails were the worker's
   proposal, answered with "yes" to proceeding with docs work. Whether that "yes" makes
   them binding is for the owner to confirm, not the reviewer.

## Faithfulness and consistency

The goals as quoted in the report are recorded faithfully: four products, one framework,
abstraction/headless/flexibility/DX, agent-friendly, written so any agent remembers. The
direction is consistent with ADR 0004 (one owner per record, no universal entity), with
AGENTS.md (kernel ships no domain module; foundation lives outside the kernel), with
ADR 0010 (custom fields, hooks as extension routes), and with ADR 0002 (only `Exposed`
capabilities reach the outside). ADR 0013's "declared, not defaulted" reasoning for effects
is correct: there is no safe default. "Read only" as the default tenant agent policy is the
safe choice and acceptable as a default.

## Changes required once the human answers (if the direction is kept)

- **C1. Stale "Two audiences" section.** `product-model.md` now has "Three audiences"
  (line 77) followed by the old "Two audiences" (line 102). Fold the developer and
  merchant text into "Three audiences" and delete the old heading.
- **C2. Blueprint marked as pending revision.** The blueprint still specifies an academic
  `calendar` (§6, `edu.calendar.terms-reader@v1`), `TermRef`/`StudentRef` in `common/v1`
  (§4.1), and `<area>.<name>` setting keys (§5, which the kernel already refuses). An
  agent reading it builds the wrong thing. Add a short note at the top of
  `university-blueprint.md`, and in §4.1, §5 and the `calendar` entry, that ADR 0012
  supersedes these pending the blueprint revision.
- **C3. ADR 0013 §4 idempotency is not existing.** `modulekit.Idempotent` dedups event
  consumers by `(consumer, eventID)` inside a module's store; webhooks send an idempotency
  header outbound. Nothing honours a caller-supplied idempotency key on a capability call.
  Say the request-level idempotency key is new gap 9 work, and where it is stored.
- **C4. ADR 0013 §3 overclaims the agent policy.** The gateway cannot tell an agent using
  a person's own session, or an ordinary service account, from the person or service. The
  policy can bind only identified agent tokens (delegated tokens, agent-flagged service
  accounts). State that scope, and state whether the MCP endpoint accepts anything else.
  "A destructive tool is never callable by an agent unless the tenant allows it" must be
  qualified accordingly.
- **C5. ADR 0013 §1 tier coverage and migration.** State how a WASM module declares
  `Docs` (manifest fields) and how field descriptions work for raw-JSON WASM contracts,
  where no Go `Describe()` exists; state that `CapabilityDoc` and `Effect` pass
  `AssertPortable`; list the existing exposed capabilities in examples and tests that
  must gain docs in the same change.

## Not blocking

- N1. ADR 0013 §2 filters the tool list by "the caller's permissions", but capabilities
  declare no required permission in the SDK today; permission checks live inside modules.
  The gap 9 design must add that declaration or drop the filter.
- N2. ADR 0012 §4 module IDs (`foundation.sannad.<module>`) differ from the reverse-DNS
  example in the repository (`com.community.announcements`). Say that the reverse-DNS form
  stays the convention for community modules.
- N3. The Phase 0 exit ("`common/v1` reviewed by two people") now covers two contracts
  modules (foundation and edu). The blueprint revision should restate it.

## Open questions from the report

All five are routed to the human in `escalations.md`; none is decided here. My
recommendations are there.
