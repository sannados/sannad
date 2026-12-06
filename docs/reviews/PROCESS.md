# Worker ↔ reviewer loop

How Claude Code works on Sannad without a human relaying every checkpoint.

## Roles

- **Worker:** the main Claude Code session. Plans, writes ADRs, implements, tests, commits.
- **Reviewer:** the `sannad-reviewer` subagent (`.claude/agents/sannad-reviewer.md`).
  Independent; verifies against the repository, not against the worker's summary.
- **Human:** answers escalations, merges to `main`, pushes, and owns the decisions log.

## The loop

At every point where the work would previously have stopped for human approval:

1. **Worker writes a checkpoint report** to `docs/reviews/pending/<topic>.md`:
   what shipped (commits), what testing found, what was deviated from and why, what is
   carried forward, and open decisions (each with options and a recommendation).
2. **Worker invokes the `sannad-reviewer` subagent** with the report path and commit
   range. It does not paraphrase the work for the reviewer.
3. **On APPROVE:** the worker applies the reviewer's decisions, moves the report to
   `docs/reviews/done/`, and continues to the next step of the plan.
4. **On CHANGES:** the worker makes the changes, updates the report, and invokes the
   reviewer again. After the third CHANGES round on the same checkpoint, the reviewer
   escalates.
5. **On ESCALATE:** the worker stops all work, leaves the question in
   `docs/reviews/escalations.md`, and ends its turn with a short summary for the human.
   It does not continue on a guess.

## Rules for the worker

- Never edit `docs/reviews/decisions.md`, a review file, or `escalations.md`. Those are
  the reviewer's and the human's. **Standing exception (human, 2026-11-27 and
  2026-12-06):** the human answers escalations in chat and does not want to write them
  in; the worker enters those answers on the `Answer:` line, quoting the human and
  marking them as relayed. It never changes the question text or answers on the human's
  behalf.
- Never push, merge to `main`, rebase published history, or delete branches.
- Work on a feature branch. Commit in logical pieces, each building and passing tests.
- An ADR still needs the reviewer's APPROVE before implementation starts.
- If the reviewer and an instruction from the human disagree, the human wins: stop and
  escalate.

## For the human

- Check `docs/reviews/escalations.md` when the worker stops. Answer under each question.
  Then tell the worker to continue.
- Skim `docs/reviews/decisions.md` regularly. Every decision there is one you now own.
  Overrule any entry by writing an answer below it. The reviewer must follow it.
- Merge and push yourself, after reading the reviews for the branch.
