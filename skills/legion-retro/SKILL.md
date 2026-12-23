---
name: legion-retro
description: "Use when the Legion daemon assigns a retro before or alongside the merge, or after the issue closes."
---

# Legion retro

Record defects and reusable lessons. The retro itself neither returns work nor holds the merge or close.

**Done when:**
- Every defect follows step 6's reporting route.
- One issue comment records step 7's entries, if any.
- `handoff_complete` accepts the summary and any rating fields from step 9.

Run every step in your own session, even for a small change.
The retro is a task with no phase.
When the plan task's last step passes, Legion starts its retro and merger together.
On an older run whose `Steps:` line ends `then Legion's retro and merge.`, run the same steps before the merge.
They also apply after close.
`<issue>` is your `LEGION_ISSUE`.

Do not edit workspace files, branches or bookmarks. The merger uses the head the last step passed.
Make no commit or push. Write no handoff report. Complete as step 9 directs.
For read failures or refused Dispatch or GitHub writes, follow [When the retro stops](#when-the-retro-stops).

## Steps

1. **Read the records.** Read the issue, agreed spec, pull request, reviews, threads and each plan task thread.
   Use `dispatch results` and `dispatch steps`. For the plan task's tester step, read its handoff with `dispatch handoff-read`. Read each command's `--help` first.
   Pin `<head>` to the last worker step's full lowercase commit ID, not the merge commit. Note the pull request's head separately for the final check.

   - For each `before_merge` check whose `dispatch results` lists this pull request, look for a pass at `<head>`.
     Match `#<n>` in the issue's repo, otherwise `<owner>/<repo>#<n>`.
     After merge, the reference may appear only in `--json` `compared_with`.
     Use these records without `--at`.
   - For a `ci_check`, use the CI result that Dispatch reads.
     A failure or a conclusion of `skipped`, `neutral` or `cancelled` is no pass.
     The merger decides at merge whether the base or the change caused a failed `ci_check`.
   - For an unfinished run, record it as step 3 directs. Continue without waiting or treating it as a pass or fail.

2. **Start the goal check if the plan task has no acceptance step.** Give `task(agent="goal-red-team")` the goal, each requirement in the agreed spec, the plan, the pull request body and the diff.

3. **Account for bot threads and runs still going.**
   If the plan task has no reviewer step, list the pull request's unresolved bot threads.
   Leave a thread that needs a fix open. Report its defect in step 6.
   Reply `Declined: <reason>` to each other thread. Resolve it with `gh api graphql -f owner=<owner>` (`resolveReviewThread`).
   Use the pull request repository's owner for `<owner>`: the thread's node ID does not select the credential.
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
   Use `wait` to collect its answer and the goal check's answer if you started it.
   Drop every point it shows to be wrong or true only here.

6. **Report each defect.** Use `report_defect` on open issues, including after merge, unless the next line applies.
   If the issue is closed or its pull request merged into another issue's branch, use the root architect's topic named in the task.
   That architect puts an unmet requirement to the person as one decision.

   | What you found | What to do |
   | --- | --- |
   | An unmet requirement from step 2 | Report it unless another open child of the same parent covers it. If so, leave it pending without a report. |
   | An existing, unfinished run from step 1 | List it in step 7. |
   | A failed `ci_check` from step 1 | Leave it to the merger. |
   | Another `before_merge` check from step 1 with no pass at `<head>` | Report a defect. If `ci_check` names `ci-ok`, a test job or a run absent at `<head>`, or `run` is a whole test suite, send a finding to the architect's topic on your `Legion addressing` line instead. |
   | A defect you see in the work, such as a bot thread that needs a fix | Report it. |
   | A defect a review found that the work did not fix | Report it. Put smaller findings in the step 7 comment instead: a defect holds the close. |

   Give `report_defect` the issue, the defect, its evidence and `<head>`.
   For a check defect, give the check's block ID from `dispatch results`.
   An answer of `recorded`, `same` or `joined` records the defect for the issue's next change without starting a change or moving a phase.
   Continue without calling `request_backward_move` or waiting for the architect.

7. **Post one comment with the lessons and other findings.**
   Use `dispatch comment --help` for the write.
   If the deployment's instructions name another destination, send the lessons there too.
   If there is nothing to record, skip the comment.
   Use the form below for each lesson. Add only the headings with entries from steps 3 and 6: `## Declined threads`, `## Runs still going` and `## Smaller findings`.

   ```md
   ## Retro learnings

   ### <the lesson, in one line>

   <what a later agent does differently, and why, in a few lines about the work, never about this pull request>

   Evidence: <file and symbol or quoted text, with the commit and, if anything failed, what failed>.
   Belongs in: <the path of the file: a skill, a role prompt or a repository guide>.
   Replaces: <a wrong instruction and its path, or leave empty>.
   ```

8. **Update required path lines.** Check the pull request template, contributing guide, agent guide and workflow that reads the pull request body for required lines based on changed paths.
   If the repository requires those lines, follow `skill://legion-retro/references/update-body.md`; otherwise skip this step.

9. **Complete the retro.** Apply [Before you complete](#before-you-complete), then call the `legion` tool's `handoff_complete` with a two-sentence summary for the architect.
   Rate how well the plan's actual steps and assigned roles fit the work.
   Give `plan_rating` from 1 (the plan hindered the work) to 5 (the plan fit the work).
   Give `plan_reason` in one nonblank sentence of at most 2,000 characters that cites the step records.
   Send both fields together. Omit them only if the tool takes neither field.
   If the tool or daemon refuses the rating, correct it and try again. A refusal records nothing.

## When the retro stops

If a read fails or Dispatch or GitHub refuses a write, stop before completion.
Send the command and its output to the architect's topic on your `Legion addressing` line.

## Before you complete

- Use the directory on the task's `Working copy:` line as `<copy>`.
  Use `$LEGION_WORKSPACE` if the line names none.
  `jj -R "<copy>" diff --from <head> --to @ --name-only` must succeed and list no paths.

- Every defect is reported. The pull request still has the head you saw in step 1.

- The comment is posted or your summary says there was nothing to record.
