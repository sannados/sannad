# Checkpoint: product direction recorded; ADR 0012 and ADR 0013 proposed

Branch `docs/product-direction` (from `main` at `dc01922`). Range `dc01922..7d2717a`. Docs only.

## Source of the direction (human, in chat, 2026-12-06)

The owner stated, in their own words across several messages:
- modules should be general enough for other products (a calendar usable by the university
  and by a project-management tool);
- project management (vs Jira/ClickUp) is "a real plan for future", alongside an ERP
  (vs Odoo) and e-commerce (vs Shopify);
- the goal is "one fit framework, using the power of abstraction, headless and flexibility
  with developer experience";
- it must also be "Agent-Friendly";
- "write it so you can remember as long as u or any agent working on this project".

The worker proposed the layering, guardrails, two ADRs and docs sequence in chat; the owner
answered "yes" to proceeding with the docs work, no code.

## What shipped (`7d2717a`)

- `product-model.md`: "Product direction: one framework, tailored products" (products
  table, layer table, seven guardrails) and "Three audiences" (developers, merchants, AI
  agents; build and operate sides).
- `AGENTS.md`: "Product direction" section summarizing the above for every agent.
- ADR 0012 (Proposed): shared foundation modules: three layers, rule of two in writing,
  how a domain builds on the foundation, naming (`foundation.sannad.<module>`),
  repositories (`sannad-foundation`, one repo per product), versioning with conformance
  kits, first modules `parties`/`org`/`calendar` + `academic-calendar`.
- ADR 0013 (Proposed): agent access: declared effects (`read`/`write`/`destructive`) and
  summaries for exposed capabilities, refused when absent; MCP bridge; delegated identity
  through Kayan; tenant agent policy; idempotency, preview, approval; redaction; error
  codes. Only §1 before Phase 1; the rest as kernel gap 9.
- ADR README rows and summaries; roadmap "known gaps" entries for gap 9 and foundation.

Not in this range: the university blueprint revision and the three needs sketches
(project management, ERP, e-commerce). They are the next checkpoint, once this direction
and ADR 0012 are settled.

## Testing

Docs only. `go build ./...` unaffected.

## Open decisions

1. **Sequencing (human).** This inserts work before Phase 1: ADR 0012/0013 acceptance,
   blueprint revision, needs sketches, and ADR 0013 §1 (an SDK addition). Options: as
   proposed; or Phase 1 first and generalize after. Recommendation: as proposed; ADR 0013
   §1 is cheap now and touches every module later.
2. **Naming prefix** `foundation.sannad.<module>`. Options: as proposed; shorter
   (`base.sannad.`, `core.sannad.`). Recommendation: as proposed (unambiguous).
3. **Repositories:** `sannad-foundation` + `sannad-edu` (owner creates them on GitHub, or
   the worker starts in local folders). Recommendation: local folders until the owner
   creates the repos.
4. **ADR 0013 §1 default of "declared, not defaulted"** for exposed capabilities' effects:
   existing exposed capabilities in examples would need docs added. Recommendation: yes.
5. **Still open from before:** who performs the two-person review of `common/v1` (Phase 0
   exit), the registration-day load target (suggested 20,000 students / 2,000
   concurrent), setting-key convention (`snake_case`, now in ADR 0012 §4).

## Round 2: human answers and review changes

Range now `dc01922..677ab4c`. The human answered every decision in chat (recorded in
`escalations.md` at the human's request, 2026-12-06): 1 **A**; 2 **yes**, binding once
ADR 0012 is accepted; 3 **GitHub**, the human created `sannados/commons`; 4 **accept**
with C4's limit; 5 the shared layer is named **`commons`** (module IDs
`commons.sannad.<module>`), not "foundation" or "core"; 6 common/v1 review by the reviewer
agent, then the human; 7 load target deferred to the load-test step.

- **Rename:** ADR 0012 file is now `0012-commons-shared-modules.md`; "foundation" → `commons`
  throughout ADR 0012/0013, product model, AGENTS.md, roadmap, ADR README. §5 now: repos
  are `sannados/<name>`; one `commons` repository, per-module semver tags; area splits
  later (OCA style); vanity import path is decision-to-revisit 2.
- **C1** product-model.md: one "Three audiences" section (developers, merchants, agents);
  the old "Two audiences" heading removed.
- **C2** university-blueprint.md: superseded notes at the top, §3 (repositories), §4.1
  (refs split), §5 (naming, snake_case setting keys), the `calendar` entry, and Phase 0
  (N3: exit covers both contracts modules; reviewers as decided).
- **C3** ADR 0013 §4: request idempotency is new gap 9 work; `modulekit.Idempotent` is
  event-consumer dedup only; record keyed by (tenant, caller, capability, key), checked
  at the gateway.
- **C4** ADR 0013 §3: the policy binds only tokens that identify an agent (delegated or
  agent-marked service account); what the MCP endpoint accepts.
- **C5** ADR 0013 §1: WASM declares docs in `ApprovedManifest.Docs` / `WASMConfig.Manifest.Docs`;
  raw-JSON contracts get summary/description and an open schema until gap 9; `CapabilityDoc`
  and `Effect` must pass `AssertPortable` (tested); the registration rule is stated as a
  breaking change for undocumented exposers, with in-repo exposers fixed in the same change.
- **N1** ADR 0013 §2: permission filtering needs a per-capability permission declaration
  (gap 9) or falls back to policy-filtered listing with permission errors on call.
- **N2** ADR 0012 §4: community modules keep reverse-DNS IDs; prefixes are convention.

Docs only; `go build ./...` unaffected.
