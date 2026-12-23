---
name: legion-retro
description: "Use when the Legion daemon assigns an issue's retro before or alongside the merge, or after the issue closes."
---

# Legion retro

Record the change's defects and reusable lessons without returning work or holding the merge or close.

**Done when:**
- Each defect is recorded through `report_defect` or sent to the architect as step 6 directs.
- One issue comment records the cross-checked lessons, declined bot threads, runs still going and smaller findings, unless there is nothing to record.
- `handoff_complete` accepts the summary and the plan rating where the tool takes it.

Run every step in your own session, even for a small change.
The retro is a task with no phase.
The last task step starts it alongside the merger.
On an older run whose `Steps:` line ends `then Legion's retro and merge.`, run the same steps before the merge.
They also apply after close.
`<issue>` is your `LEGION_ISSUE`.

Keep the workspace, branches and bookmarks unchanged: the merger uses the head the last step passed, and a push would add an unreviewed commit.
Make no commit or push, and write no handoff.
If a step fails, follow [When the retro stops](#when-the-retro-stops).

## Steps

1. **Read the records and keep the reviewed head.** Read the issue, agreed spec, pull request, reviews, threads and each plan task thread.
   Run `dispatch results`, `dispatch steps` and, if there was a tester step, `dispatch handoff-read`.
   Use each command's `--help`.
   Keep `<head>` as the last worker step's full lowercase commit ID for the entire retro, not the merge commit or a head refreshed from the pull request.

   - For each `before_merge` check whose `dispatch results` lists this pull request, look for a pass at `<head>`.
     Match `#<n>` in the issue's repo, otherwise `<owner>/<repo>#<n>`.
     After merge, the reference may appear only in `--json` `compared_with`.
     Use these records without `--at`.
   - Take a `ci_check` pass from the CI result.
     A failure or a conclusion of `skipped`, `neutral` or `cancelled` is no pass.
     The merger decides at merge whether the base or the change caused a failed `ci_check`.
   - A run that has not concluded is neither a pass nor a fail.
     Record it as step 3 directs and continue without waiting.

2. **Start the goal check if there was no acceptance step.** Give `task(agent="goal-red-team")` the goal, each requirement in the agreed spec, the plan, the pull request body and the diff.

3. **Account for bot threads and runs still going.**
   If there was no reviewer step, list the pull request's unresolved threads opened by bots.
   Leave a thread that needs a fix open and report its defect in step 6.
   Reply `Declined: <reason>` to each other thread, then resolve it with `gh api graphql -f owner=<owner>` (`resolveReviewThread`).
   An opaque node ID does not select Legion's credential owner.
   For the comment in step 7, record each declined thread's node ID and reason.
   Also record each unfinished run from step 1 and when you read it: it may open more threads.

4. **List reusable lessons.** Keep what this issue taught that changes what a later agent does: a constraint the spec did not state, a choice between working options, an approach that failed or reusable code.

   - Search Dispatch with two or three query words; use `dispatch search --help` for the arguments.
     Search the repository's docs and the skills and role prompts the lesson would change.
     Drop lessons those sources already hold.
   - Cite the file and symbol or quote the relevant text from the file, and name the commit you read.
     Use the symbol or text rather than a line number that later edits can move.

5. **Cross-check the lessons.** Give `task(agent="fresh-reader")` the issue, the pull request body, the diff and your points.
   Ask it to try to show each point wrong or true of this issue alone, and to name a reusable lesson you missed.
   Use `wait` to read its answer and any answer from step 2.
   Drop every point it shows to be wrong or true only here.

6. **Report each defect.** Use `report_defect` for an ordinary open issue, even if its pull request has merged.
   For a closed issue or a merge into another issue's branch, publish findings to the tree's root architect's topic named in the task.
   That architect puts an unmet requirement to the person as one decision.

   | What you found | What to do |
   | --- | --- |
   | An unmet requirement from step 2 | Report it. If another open sibling carries it, leave it pending instead. |
   | A `before_merge` check from step 1 with no pass at `<head>`, other than a failed `ci_check` | Report it. If its `ci_check` names `ci-ok`, a test job or a name no run answers, or its `run` is a whole test suite, send it instead as a finding to the architect's topic on your `Legion addressing` line. |
   | A defect you see in the work, such as a bot thread that needs a fix | Report it. |
   | A defect a review found that the work did not fix | Report it. Put smaller findings in the step 7 comment instead: a defect holds the close. |

   Give `report_defect` the issue, the defect and its evidence, and the last worker step's full lowercase commit ID.
   For a defect about a check, include the check's block ID.
   An answer of `recorded`, `same` or `joined` records the defect for the issue's next change without starting a change or moving a phase.
   Continue without calling `request_backward_move` or waiting for the architect.

7. **Post one comment with the lessons and other findings.**
   Use `dispatch comment --help` for the write.
   If the deployment names another destination for lessons, send the lessons there too.
   If there is nothing to record, skip the comment.
   Use this form for each point and add `## Declined threads`, `## Runs still going` and `## Smaller findings` after the points when steps 3 and 6 name any:

   ```md
   ## Retro learnings

   ### <the lesson, in one line>

   <what a later agent does differently, and why, in a few lines about the work, never about this pull request>

   Evidence: <file and symbol, or quoted text, with its commit, and what went wrong>.
   Belongs in: <the path of the file: a skill, a role prompt or a repository guide>.
   Replaces: <a wrong instruction and its path>, or nothing.
   ```

8. **Update required path lines.** Check the pull request template, contributing guide, agent guide and body-reading workflow for required body lines derived from changed paths.
   If the repository requires those lines, follow `skill://legion-retro/references/update-body.md`; otherwise skip this step.

9. **Complete the retro.** Apply [Before you complete](#before-you-complete), then call the `legion` tool's `handoff_complete` with a two-sentence summary for the architect.
   Rate the plan the issue ran, its steps and the roles that worked them.
   Give `plan_rating` from 1 (the plan cost the work) to 5 (the plan fit the work).
   Give `plan_reason` in one sentence that cites the step records.
   Omit both fields if the tool takes neither.
   The daemon refuses a missing, single, off-scale, blank, over-2,000-character or unsupported rating.
   A refusal records nothing; fix it and complete again.

## When the retro stops

If a read fails or Dispatch or GitHub refuses a write, stop before completion.
Send the command and its output to the architect's topic on your `Legion addressing` line.

## Before you complete

- Use the directory on the task's `Working copy:` line as `<copy>`, as "In an issue's pod" says.
  Use `$LEGION_WORKSPACE` if the line names none.
  `jj -R "<copy>" diff --from <head> --to @ --name-only` must succeed and list no paths.

- Each defect is reported and the pull request is still at the head you found.

- The comment is posted or your summary says there was nothing to record.
