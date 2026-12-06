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
