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
`<issue>` is your `LEGION_ISSUE`.

Do not edit workspace files, branches or bookmarks.
Only the assigned merger may integrate the base during the merge.
Make no commit or push. Write no handoff report. Complete as step 9 directs.
For read failures or refused Dispatch or GitHub writes, follow [When the retro stops](#when-the-retro-stops).
Outside the retro, a worker can save its own work on a new recovery branch from a separate copy without moving the reviewed head.

## Steps

1. **Read the records.** Read the issue, agreed spec, pull request, reviews, threads and each plan task thread.
   Use `dispatch results` and `dispatch steps`. For the plan task's tester step, read its handoff with `dispatch handoff-read`. Read each command's `--help` first.
   Pin `<head>` to the last worker step's full lowercase commit ID, not the merge commit.
   Read the change at `<head>` and give each reader that diff, even if the merger has already pushed.

   - For each `before_merge` check whose `dispatch results` lists this pull request, look for a pass at `<head>`.
     Match `#<n>` in the issue's repo, otherwise `<owner>/<repo>#<n>`.
     After merge, the reference may appear only in `--json` `compared_with`.
     Use these records without `--at`.
   - For a `ci_check`, use the CI result that Dispatch reads.
     A failure or a conclusion of `skipped`, `neutral` or `cancelled` is no pass.
   - For an unfinished run, record it as step 3 directs. Continue without waiting or treating it as a pass or fail.

2. **Start the goal check if the plan task has no acceptance step.** Give `task(agent="goal-red-team")` the goal, each requirement in the agreed spec, the plan, the pull request body and the diff.

3. **Account for bot threads and runs still going.**
   If the plan task has no reviewer step, list the pull request's unresolved bot threads.
   Leave a thread that needs a fix open. Report its defect in step 6.
   Reply `Declined: <reason>` to each other thread. Resolve it with `gh api graphql -f owner=<owner>` (`resolveReviewThread`).
   Use the pull request repository's owner for `<owner>`.
   For the comment in step 7, record each declined thread's node ID and reason.
   Also record each unfinished run from step 1 and when you read it: it may open more threads.

4. **List reusable lessons.** Keep what this issue taught that changes what a later agent does: a constraint the spec did not state, a choice between working options, an approach that failed or reusable code.

   - Search Dispatch with two or three query words; use `dispatch search --help` for the arguments.
     Search the repository's docs and the skills and role prompts the lesson would change.
     Drop lessons those sources already hold.
   - Cite the file and symbol or quote the relevant text from the file, and name the commit you read.

5. **Cross-check the lessons.** Give `task(agent="fresh-reader")` the issue, the pull request body, the diff and your points.
   Ask it to try to show each point wrong or true of this issue alone, and to name a reusable lesson you missed.
   Use `wait` to collect its answer and the goal check's answer if you started it.
   Drop every point it shows to be wrong or true only here.

6. **Report each defect.** Use `report_defect` on open issues, including after merge.
   If the issue is closed, use the root architect's topic named in the task instead.
   That architect puts an unmet requirement to the person as one decision.

   | What you found | What to do |
   | --- | --- |
   | An unmet requirement from step 2 | Report it unless another open child of the same parent covers it. If so, leave it pending without a report. |
   | A failed `ci_check` from step 1 | Leave it to the merger. |
   | Another `before_merge` check from step 1 with no pass at `<head>` | Report a defect. If `ci_check` names `ci-ok`, a test job or a run absent at `<head>`, or `run` is a whole test suite, send a finding to the architect's topic on your `Legion addressing` line instead. |
   | A defect you see in the work, such as a bot thread that needs a fix | Report it. |
   | A defect a review found that the work did not fix | Report it. Put smaller findings in the step 7 comment instead: a defect holds the close. |

   Give `report_defect` the issue, the defect, its evidence and `<head>`.
   For a check defect, give the check's block ID from `dispatch results`.
   An answer of `recorded`, `same` or `joined` records the defect for the issue's next change.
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
   If the tool or daemon refuses the rating, correct it and try again.

## When the retro stops

If a read fails or Dispatch or GitHub refuses a write, stop before completion.
Send the command and its output to the architect's topic on your `Legion addressing` line.

## Before you complete

Report each defect. Confirm that you posted the comment or explained in your summary why you had nothing to record.
If any check below fails or evidence is missing, follow [When the retro stops](#when-the-retro-stops).
Never move the checkout.

1. **Identify the revision.** Without a pull request, set `<revision>` to `<head>` and go to step 3.
   Otherwise read the current pull request head from GitHub as `<revision>`.
   If it equals `<head>`, go to step 3.
2. **Verify each update.** Stop unless your task says “the merger merges its pull request beside this retro”.
   - Trace every push from `<head>` to `<revision>` using the assigned merger's records or direct confirmation from that merger.
     Match the task, pull request, previous head, new head, base branch and base tip at each push.
   - Require exactly two parents per update: the previous head first and that base tip second.
     Run `git show --remerge-diff --format= --no-ext-diff --no-textconv <new-head>` in the backing Git repository for each update.
     Require success with no diff.
   - Name `<head>` and `<revision>` in the summary.
     Keep the assessment, checks and plan rating on `<head>`. Never transfer a pass to the integration commit.
3. **Check the shared workspace.** Use the directory on the task's `Working copy:` line as `<copy>`.
   Use `$LEGION_WORKSPACE` if the line names none.
   Require `@` to be `<revision>` or its direct child with no other parent.
   `jj -R "<copy>" diff --from <revision> --to @ --name-only` must succeed and list no paths.
4. **Confirm stability.** If there is a pull request, read its head again and require it to equal `<revision>`.
