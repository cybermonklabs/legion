---
name: legion-retro
description: "Use when Legion assigns a retro for an issue's delivery or close, including before or alongside the merge."
---

# Legion retro

Record defects and reusable lessons. The retro itself neither returns work nor holds the merge or close.

**Done when:**

- Every defect follows step 6's reporting route.
- One issue comment records step 7's entries, if any.
- `handoff_complete` accepts the summary and rating.

Run every step in your own session, even for a small change. A retro can work beside the merger or after close.
Use the delivery and revision in the task brief. Do not edit the working copy, move a branch or bookmark, commit or push.
Only the assigned merger may integrate the base during the merge.
The retro is a task with no phase.
For read failures or refused Dispatch or GitHub writes, follow [When the retro stops](#when-the-retro-stops).

## Steps

1. **Read the work.** Read the issue, agreed spec, selected plan and its task threads, assigned pull request, task reports, reviews, threads and `dispatch results`. Read a named handoff with `dispatch handoff-read`.
   - Use the exact assigned delivery revision as `<head>`, not the merge commit. Read the change at `<head>` and give each reader that diff, even if the merger has already pushed. If the pull request's head moved, assess and report the assigned revision.
   - For each `before_merge` check on the assigned pull request, read the standing result at its required head. Match `#<n>` in the issue's repository, otherwise `<owner>/<repo>#<n>`. After a merge, use `dispatch results --json` and its `compared_with` field if the ordinary output omits it. Do not use `--at` to make a result stand.
   - A `ci_check` derives its result from CI. A failure, skip, neutral or cancelled run is no pass. Record unfinished runs for step 3. Do not wait for them or treat them as successes or failures.
2. **Start the goal check if the plan assigns no acceptance for this work.** Give `task(agent="goal-red-team")` the goal, each requirement of the agreed spec, the plan, the pull request body and the diff at `<head>`.
3. **Account for bot threads and unfinished runs.**
   - If the plan assigns no reviewer for this work, read the unresolved bot threads. Leave each thread that needs a fix open and report its defect in step 6.
   - Reply `Declined: <reason>` to each other bot thread. Resolve it with `gh api graphql -f owner=<owner>` (`resolveReviewThread`). Use the pull request repository's owner, because a thread node ID does not select Legion's credential owner.
   - Record each declined thread's node ID and reason for step 7. Record each unfinished run from step 1 and when you read it, even if the plan assigns a reviewer.
4. **List reusable lessons.** Keep only what changes what a later agent does: a constraint the spec did not state, a choice between working options, a failed approach or reusable code.
   - Search Dispatch with two or three query words. Use `dispatch search --help` for the arguments. Search the repository's docs and the skills and prompts the lesson would change. Drop lessons those sources already hold.
   - Cite a file and symbol or quote the relevant text. Name the commit you read. Do not cite a line number.
5. **Cross-check the lessons.** Give `task(agent="fresh-reader")` the issue, pull request body, diff and your lessons. Ask it which are wrong or true only here, and which reusable lesson you missed. Use `wait` to read its answer and the goal check's answer if you started one. Drop each point it shows to be wrong or true only here.
6. **Report each defect.** Use the route for your assignment:

   - On an open issue, use `report_defect` only if you have the daemon's retained retro assignment or phase that authorizes it. This includes an authorized retro after the pull request merges.
   - A `Task report identity:` line does not authorize `report_defect`. Without a retained assignment, preserve the evidence and send the finding to the root architect's topic on your `Legion addressing` line. Do not say that Dispatch recorded a defect.
   - If the issue closed, or the merge went into another issue's branch or a join branch, send the findings to the root architect instead. That architect puts an unmet requirement to the person as one decision. If `report_defect` returns `DEFECT_ISSUE_CLOSED` because the issue closed during the retro, use the same route and continue.

   | What you found | What to do |
   | --- | --- |
   | An unmet requirement | Report it unless another open child of the same parent carries it. If so, leave it pending without a report. |
   | A failed `ci_check` | Leave it to the merger. |
   | A `ci_check` that names `ci-ok`, a test job or a name no run can answer, or a check that runs a full suite | Send a finding to the architect's topic on your `Legion addressing` line. |
   | An applicable `before_merge` check with no qualifying pass | Report the defect, except for unfinished runs and the cases above. |
   | A defect you see or a review found that remains unfixed | Report it. Put smaller findings in the step 7 comment instead. |

   For either route, give the issue, affected task, exact assigned revision and evidence. For a check defect, include its block ID. In `report_defect`, use `head` for the full commit ID, `defect` for the problem and evidence, and `check` for the block ID if applicable. Only `recorded`, `same` or `joined` confirm a defect record for a later change. Do not return work or wait for a fix.
7. **Post one comment with the lessons and other findings.** Use `dispatch comment --help` for the write. If the deployment names another destination for lessons, send them there too. If there is nothing to record, skip the comment. Use the form below for each lesson. Add only the headings with entries: `## Declined threads`, `## Runs still going` and `## Smaller findings`.

   ```md
   ## Retro learnings

   ### <the lesson, in one line>

   <what a later agent does differently, and why, in a few lines about the work, never about this pull request>

   Evidence: <file and symbol or quoted text, with the commit and, if anything failed, what failed>.
   Belongs in: <the path of the file: a skill, a role prompt or a repository guide>.
   Replaces: <a wrong instruction and its path, or leave empty>.
   ```

8. **Update required path lines.** Read the pull request template, contributing guide, agent guide and workflow that reads the body. If the repository requires lines based on changed paths, follow `skill://legion-retro/references/update-body.md`. Write only when the pull request's current head is the assigned `<head>`. Otherwise leave the body unchanged.
9. **Complete the retro.** Apply [Before you complete](#before-you-complete). Call `handoff_complete` with a two-sentence `summary` for the architect. If the task has a `Task report identity:` line, copy its JSON unchanged into `task_report`. Send no `verdict`, `report` or `failed_tasks`. Rate how well the plan's tasks and assigned roles fit the work:
   - `plan_rating`: 1 (the plan hindered the work) to 5 (the plan fit the work).
   - `plan_reason`: one nonblank sentence of at most 2,000 characters. Cite the tasks or reports behind the rating.
   Send both fields together. Omit them only if the tool accepts neither. If the tool or daemon refuses the rating, correct it and try again.

## When the retro stops

If a read fails or Dispatch or GitHub refuses a write, stop before completion. The close race in step 6 uses that step's alternate route.
Send the command and its output to the architect's topic on your `Legion addressing` line.

## Before you complete

- Each defect is recorded or sent to the architect at the affected revision.
- The comment is posted, or your summary says there was nothing to record.
- You did not move or push the branch.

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
     Keep the assessment, checks and plan rating on `<head>`, the original assignment revision. Never transfer a pass to the integration commit.
3. **Check the working copy.** Use the directory on the task's `Working copy:` line as `<copy>`.
   Use `$LEGION_WORKSPACE` if the line names none.
   Require `@` to be `<revision>` or its direct child with no other parent.
   `jj -R "<copy>" diff --from <revision> --to @ --name-only` must succeed and list no paths: the working copy has no edits from your retro.
4. **Confirm stability.** If there is a pull request, read its head again and require it to equal `<revision>`.
