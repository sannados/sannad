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

Answer: _(A / B / C, and whether you merge first)_
