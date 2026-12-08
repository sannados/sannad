# Escalations

Questions the reviewer hands to the human. Answer under each one, then tell the worker to continue.

## 2026-11-27: when is ADR 0011 implemented, and does Phase 1 start? (from the ADR 0011 review)

The ADR 0011 *revisions* (CHANGES C1 to C9) do not depend on your answer and may proceed.
What waits for your answer: implementing ADR 0011, and any Phase 1 work. The decisions log
says "starting Phase 1 is a human decision". The blueprint's Phase 0 exit is also "gap 3
merged", and merging is yours to do.

**Decision:** once ADR 0011 is approved, which of these happens?

- **A. Implement ADR 0011 now, before Phase 1** (SDK types, the adapter on both engines,
  webhook delivery history and the custom-fields listing moved onto it). Then merge, then
  Phase 1. Cost: one more kernel gap before the vertical slice. Without real Phase 1
  lists, there is a risk of shaping the API for imagined needs.
- **B. Start Phase 1, with ADR 0011's implementation as its first task** (the worker's
  recommendation). Cost: Phase 1 starts with kernel work rather than domain modules, and
  you must merge gap 3 first or accept that Phase 1 builds on an unmerged branch.
- **C. Pause after the ADR is approved.** Nothing more until you have reviewed and merged
  `feat/tenant-customization`. Cost: the work idles until you merge.

**Reviewer's recommendation: B, after you merge gap 3.** The slice's rosters and queues are
the first real users of pagination and will show whether the API is right. The
implementation is small and does not depend on the domain. Merging first keeps Phase 1 off
an unreviewed-by-human branch.

Answer: **A**, then merge. (Human, in chat, 2026-11-27. Entered by the worker at the human's explicit request; the human merged `feat/tenant-customization` into `main` as `747aebd`.)

## 2026-11-27: did "ok go on next" answer the sequencing question? (from the ADR 0011 implementation review)

The worker took your chat reply "ok go on next" to authorise implementing ADR 0011, and did
so on `feat/tenant-customization` without merging. The answer line above is still blank.
What was built matches **A**, or **B without merging first**. It does not match my
recommendation, **B after you merge gap 3**. The code passes on both engines but needs three
small fixes (C1: auto timestamps not UTC on SQLite; C2 and C3: missing tests). See
`docs/reviews/2026-11-27-adr-0011-implementation.md`.

**Decision:** how does the work continue?

- **A. Keep it.** The worker fixes C1 to C3 on this branch, then I re-review. You merge the
  branch (gap 3 + ADR 0011), and then Phase 1 starts. Cost: none beyond the fixes. This
  ratifies the worker's reading.
- **B. Merge, then Phase 1.** Same fixes first, because the code is already on the branch.
  Then you merge, and Phase 1 starts with the slice. Cost: in practice the same as A, now
  that the implementation exists.
- **C. Pause.** No more work until you have reviewed and merged the branch. Cost: idle
  time. The C1 to C3 fixes wait too.

**Reviewer's recommendation: A.** The work is done, reversible and sound apart from C1 to
C3. Fixing those and then merging costs the least. Undoing it would gain nothing.

Answer: **A**. (Human, in chat, 2026-11-27: "A". Entered by the worker at the human's explicit request. C1–C3 fixed and approved in round 2; merged as `747aebd`.)

_Reviewer note (round 2, 2026-11-27): the worker and the orchestrator relayed your answer
from chat as **"A"**. The round-2 review approved on that basis
(`docs/reviews/2026-11-27-adr-0011-implementation-round-2.md`). Please confirm by writing
it on the Answer line above, or by merging. Phase 1 still waits for you to start it._

## 2026-12-06: product direction, ADR 0012 and ADR 0013 (from the product-direction review)

The docs on `docs/product-direction` (`7d2717a`) record your direction: four products,
one framework, agent-friendly. They also add rules you did not write yourself: five
layers, seven guardrails, separate repositories, and an SDK rule for agents. Review:
`docs/reviews/2026-12-06-product-direction.md`. Five small doc fixes (C1 to C5) are
needed whatever you choose.

**Decision 1: what happens before Phase 1?**

- **A. As proposed.** Accept ADR 0012 and 0013, revise the blueprint, write three needs
  sketches (project management, ERP, e-commerce), and build ADR 0013 §1 (every exposed
  capability declares `read`/`write`/`destructive` plus a summary, and registration
  refuses it otherwise). Then Phase 1 builds general `parties`/`org`/`calendar`. Cost:
  perhaps one to two more checkpoints before the slice starts. Existing exposed
  capabilities (examples, WASM manifests) must add docs.
- **B. Phase 1 first, generalize later.** Build the slice as the blueprint says, then
  extract a foundation. Cost: the extraction rewrites `calendar` and `common/v1`, and
  adding effects later touches every module.
- **C. A without ADR 0013 §1 before Phase 1.** Accept the direction and ADR 0012, keep
  all of ADR 0013 for gap 9. Cost: every Phase 1 module is retrofitted with effects later.

**Reviewer's recommendation: A.** The generalization costs least before any module
exists, and §1 is a small, checkable declaration. I did not choose this for you, because
it changes the plan's order and the SDK registration contract.

**Decision 2: are the seven guardrails and the layers binding on every agent now?**
(yes / yes after edits / no, keep them as proposals). Recommendation: yes, once
ADR 0012 is accepted. They match ADR 0004.

**Decision 3: repositories.** `sannad-foundation` plus `sannad-edu` (you create them on
GitHub), or local folders until you do, or keep everything in this repository for now
(contradicts "the kernel ships no domain module" unless kept under `examples/`).
Recommendation: local folders until you create the repositories.

**Decision 4: agent security model (ADR 0013 §3).** Delegated agent tokens via Kayan
token exchange, an audit record showing "agent X for person Y", and a tenant agent policy
that defaults to read only. Accept as the direction for gap 9? Recommendation: yes,
after C4 (the policy can only bind tokens that identify an agent).

**Decision 5: naming prefix** `foundation.sannad.<module>`, or a shorter `core.`/`base.`.
Recommendation: as proposed.

Still open from before: who performs the two-person review of `common/v1`, and the
registration-day load target (suggested 20,000 students / 2,000 concurrent).

Answer (human, in chat, 2026-12-06; entered by the worker at the human's standing request):

1. **A**, prep first.
2. **Yes**, the guardrails and layers bind every agent and contributor once ADR 0012 is
   accepted.
3. **GitHub.** The human created `sannados/commons` for the shared modules (one
   repository, one Go module per folder, per-module version tags; split by functional
   area later, OCA style, if needed). Product repositories are `sannados/<product>`
   (`sannados/edu` first), not `sannad-<x>`, because the kernel is `sannados/sannad`.
   A vanity import path is still open (no domain chosen yet).
4. **Accept**, with C4's limit written in.
5. **`commons`**, replacing "foundation": module IDs `commons.sannad.<module>`,
   capabilities `commons.<module>.<noun>@vN`, events `commons.<module>.<entity>.<verb>`.
   ("core" was considered and rejected: it reads as the kernel.)
6. Two-person review of `common/v1`: **the reviewer agent first, then the human
   approves**.
7. Registration-day load target: not yet decided; asked again at the load-test step.

## 2026-12-08: refusal codes before Phase 1 (from the refusal-codes review)

The conformance kits for `parties`, `org` and `calendar`, your next approved step, must
check *which* refusal a provider returns. To make that possible, branch
`feat/refusal-errors` adds three SDK sentinels and also brings forward part of ADR 0013
§6, the stable bridge error codes, which you had placed after Phase 1 (gap 9). That
changes the external API incompatibly. `ErrDuplicate`, and the paging and custom-field
errors, go from 500 to 409/400, and every gRPC error message gains a `code: ` prefix.
Nothing is released yet. Review: `docs/reviews/2026-12-08-refusal-codes.md`.

**Decision: bring the §6 refusal codes forward to now?**

- **A. Yes, as proposed, after fixes C1 to C4.** Cost: one more review round. External
  clients that matched gRPC message text or 500 statuses change, but there are none
  released.
- **B. Sentinels only now.** The bridge maps only the three new sentinels (an addition)
  and leaves existing statuses and messages until gap 9. Cost: `ErrDuplicate` and stale
  cursors stay 500. Two error formats coexist, and gap 9 makes a second breaking change.
- **C. Nothing now.** Cost: the kits cannot check the refusals the approved contracts
  promise. Those checks wait for gap 9.

**Reviewer's recommendation: A.** The kits need it, the change is small and
unreleased, and one breaking change now is cheaper than two later.

Answer: **A**. (Human, in chat, 2026-12-08, choosing "A: go ahead (Recommended)". Entered by the worker, relayed. C1–C4 follow.)
