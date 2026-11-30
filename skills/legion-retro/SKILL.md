---
name: legion-retro
description: "Use when the Legion daemon assigns the implementer Phase: retro after the task's last step passed, before the merger runs."
---

# Legion retro

Record reusable lessons and update the pull request body without changing the accepted head. Run every step, including on mechanical changes.

**Done when:** the required records are posted, the head is unchanged, and the daemon accepts completion.

## Limits

- **Change no workspace file, commit or branch.** Do not push, rebase, create a bookmark or write a handoff.
- **Write only retro's records.** These are the scratch directory, pull request body, Dispatch comment and message. Without a reviewer step, also answer and resolve review threads.
- **Set no GitHub or Dispatch label.** The daemon holds phase state.
- **Send learnings to the skill librarian through a Dispatch comment.** Do not write `docs/solutions/`.

## When retro stops

If a required read, computation or write fails, send the command and output to the architect's addressing topic.
Do not complete.
For a defect outside step 1's backward-move cases, send the evidence and wait for the architect's decision.
Only you can call `request_backward_move` while retro holds the phase.
End each waiting turn with `WAITING`, the defect and the answer needed.

## Steps

1. **Read the evidence at the last worker step's head.** Read the issue, `dispatch results --issue <issue>`, the pull request and every plan task's thread. Read the tester handoff when the task has a tester. Read the GitHub review when it has a reviewer. `<issue>` means `LEGION_ISSUE`.

   | Evidence at that head | Action |
   | --- | --- |
   | `ci_check` pass | Use the derived result under `skill://legion-worker/references/ci-checks.md`. |
   | `ci_check` failure | Name it in the retro message. Complete: the merger diagnoses whether the base or the change broke it. |
   | Run unfinished or GitHub unreadable | Do not watch or poll. Name every unfinished run with the time read in `Runs still going`. Continue. The daemon notifies the architect and current worker when CI settles. |
   | `ci_check` is `absent` because a job lacks its enabling label, or concludes `skipped`, `neutral` or `cancelled` | Treat it as no standing pass. Follow the no-pass procedure below. |
   | Any other `absent` run, or a check whose `run` is a whole suite | Report the incorrect check to the architect. Do not request a backward move for that finding. |
   | Other check has no standing pass, or its non-CI evidence is only a unit suite | Request a backward move as below. |

   For missing evidence, call `request_backward_move` to `implementing` for the implementer's result.
   Use `testing` for the tester's result when the task has a tester.
   Name the check's block id in the reason.
   Without a reviewer step, read unresolved bot threads under `skill://legion-worker/references/review-threads.md`.
   Answer each one. Request a move to `implementing` for a needed fix, with the thread URL as the reason.

2. **Get a second reading.** List unstated constraints, choices between working options, abandoned approaches and reusable code in your session. Give `task(agent="oracle")` the issue, body and diff. Ask for reusable lessons. Use `wait` for its answer. Keep only points supported by this pull request's file, symbol, quoted text or commit.

3. **Record the learnings.** Follow `skill://legion-retro/references/learnings.md` for one Dispatch comment. If no point qualifies, post no comment. State the reason in step 5.

4. **Update the pull request body.** Follow `skill://legion-retro/references/pr-body-content.md` for path-derived lines and safe body editing. Keep every check in `Checks`. Without a reviewer, also update `Threads` at the head read in step 1. Update `Not proven / risk` from the tester handoff when present, including each unfinished check. Use `skill://legion-worker/references/pr-body.md#the-brief-for-the-human`.

5. **Post one Dispatch message on the issue.** Use the format in `skill://legion-retro/references/learnings.md#the-message`. Keep it within 32,000 characters. Do not write a GitHub issue or add a Legion footer to Dispatch records.

6. **Complete with the `legion` tool.** Give `handoff_complete` a two-sentence summary for the architect. Rate the plan's actual steps and agents, not the planner's `plan.md`. Send both `plan_rating` and `plan_reason`, or neither when your tool accepts neither field.

   | Field or refusal | Meaning |
   | --- | --- |
   | `plan_rating` | Whole number from 1, the plan cost the work, to 5, the plan fit the work |
   | `plan_reason` | One sentence from step 1's evidence, nonblank and at most 2,000 characters |
   | `PLAN_RATING_REQUIRED` | Add both fields. |
   | `PLAN_RATING_INPUT` | Correct the missing or invalid field. |
   | `PLAN_RATING_UNEXPECTED` | This is not a retro completion. |

   A rating refusal records nothing. Correct it before completing again.

## Before you complete

1. **Confirm no workspace change.** `jj -R "$LEGION_WORKSPACE" diff --from "legion/${LEGION_ISSUE:?}@origin" --to @ --name-only` lists nothing.
2. **Check changed body claims.** Each claim of completed work names work this pull request did.
3. **Confirm the records and head.** Required comments and the message are posted. The pull request head is still the head read in step 1.
4. **Include the rating pair when supported.** Omit both fields only when the tool accepts neither.
