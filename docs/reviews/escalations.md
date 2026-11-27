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
