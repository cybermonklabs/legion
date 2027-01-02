---
name: legion-retro
description: "Use when the Legion daemon assigns a retro for an issue's delivery or close, before or alongside the merge or after the issue closes."
metadata:
  plugins: pi-legion
---

# Legion retro

Record defects and reusable lessons.
Complete the retro without returning work, waiting for a fix or holding the merge or close.

**Done when:**

- Every defect follows step 6's reporting route.
- One issue comment records step 7's entries, if any.
- `handoff_complete` accepts the summary and rating.

Use the delivery and revision in the task brief.
Run every step in your own session, even for a small change.
Leave base integration to the assigned merger.
Do not edit the working copy, move a branch or bookmark, commit or push.
The retro is a task with no phase.

## Steps

Before step 1, record the change ID and the commit ID of `@` in the shared workspace for the last checks.
Record them once and never replace them.
`<copy>` is the directory on the task's `Working copy:` line, or `$LEGION_WORKSPACE` if the line names none.
If the task gives a command that opens the working copy, run that command first.

```sh
jj -R "<copy>" log -r @ --no-graph -T 'change_id ++ "\n" ++ commit_id ++ "\n"'
```

1. **Read the work.** Read the issue, agreed spec, selected plan and its task threads, assigned pull request, task reports, reviews, threads and `dispatch results`. Read a named handoff with `dispatch handoff-read`.
   - Use the exact assigned delivery revision as `<head>`, not the merge commit. Read the change at `<head>` and give each reader that diff, even if the merger has already pushed. If the pull request's head moved, assess and report the assigned revision.
   - For each `before_merge` check on the assigned pull request, read the standing result at its required head. Match `#<n>` in the issue's repository, otherwise `<owner>/<repo>#<n>`. After a merge, use `dispatch results --json` and its `compared_with` field if the ordinary output omits it. Do not use `--at` to make a result stand.
   - A `ci_check` derives its result from CI. A failure, skip, neutral or cancelled run is no pass. Record unfinished runs for step 3. Do not wait for them or treat them as successes or failures.
2. **Start the goal check if the plan assigns no acceptance for this work.** Give `task(agent="goal-red-team")` the goal, each requirement of the agreed spec, the plan, the pull request body and the diff at `<head>`.

3. **Account for review threads and unfinished runs.**

   - If the plan assigns no reviewer for this work, read its unresolved review threads.
     Include the URL of each thread that needs a fix in the defect report in step 6.
     After you have a recorded defect ID, reply `Reported as defect <id>: <one line>` in the thread and resolve it.
     Keep the thread open if you have no defect ID.
     For each other unresolved bot thread, reply `Declined: <reason>`, resolve it and record its node ID and reason for step 7.
     Resolve threads with `gh api graphql -f owner=<owner>` (`resolveReviewThread`), using the pull request repository's owner to select the credential.

   - Record each unfinished run from step 1 and when you read it, even if the plan assigns a reviewer.
4. **List reusable lessons.** Keep only what changes what a later agent does: a constraint the spec did not state, a choice between working options, a failed approach or reusable code.
   - Search Dispatch with two or three query words. Use `dispatch search --help` for the arguments. Search the repository's docs and the skills and prompts the lesson would change. Drop lessons those sources already hold.
   - Cite a file and symbol or quote the relevant text. Name the commit you read. Do not cite a line number.
5. **Cross-check the lessons.** Give `task(agent="fresh-reader")` the issue, pull request body, diff and your lessons. Ask it which are wrong or true only here, and which reusable lesson you missed. Use `wait` to read its answer and the goal check's answer if you started one. Drop each point it shows to be wrong or true only here.

6. **Report each defect.**
   Use the findings table to decide what needs a defect report.
   Use the route below for those reports.

   - After close, publish the finding to the tree's root architect role topic named in the retro brief.
     Use the same route if `report_defect` returns `DEFECT_ISSUE_CLOSED` during the retro, and continue.
     The root architect puts an unmet requirement to the person as one decision.

   - For a merge into another issue's branch or a join branch, or without authority to record a defect, send the finding to the tree's root architect role topic.
     A `Task report identity:` alone grants no authority to record a defect.

   - For other open issues, use `report_defect` with your retained retro or phase authority, including after a merge.
     A new defect notifies the architect responsible for the issue.

   | What you found | What to do |
   | --- | --- |
   | An unmet requirement | Report it unless another open child of the same parent carries it. If so, leave it pending without a report. |
   | A failed `ci_check` | Leave it to the merger. |
   | A `ci_check` that names `ci-ok`, a test job or a name no run can answer, or a check that runs a full suite | On an open issue, send the finding to the architect's topic on your `Legion addressing` line. After close, send it to the tree's root architect. |
   | An applicable `before_merge` check with no qualifying pass | Report the defect, except for unfinished runs and the cases above. |
   | A defect you see or a review found that remains unfixed | Report it. Put smaller findings in the step 7 comment instead. |

   Give the issue, affected task, full assigned revision, evidence and the check block ID if one applies.
   For `report_defect`, put the full commit ID in `head`, the problem and evidence in `defect` and the block ID in `check`.
   Only `recorded`, `same` or `joined` confirm a defect record.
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
9. **Complete the retro.** Confirm that each defect was recorded or sent to the architect at the affected revision. Confirm that you posted the comment or explain in the summary why there was nothing to record. Follow `skill://legion-retro/references/before-you-complete.md`. Call `handoff_complete` with a two-sentence `summary` for the architect. If the task has a `Task report identity:` line, copy its JSON unchanged into `task_report`. Send no `verdict`, `report` or `failed_tasks`. Rate how well the plan's tasks and assigned roles fit the work:
   - `plan_rating`: 1 (the plan hindered the work) to 5 (the plan fit the work).
   - `plan_reason`: one nonblank sentence of at most 2,000 characters. Cite the tasks or reports behind the rating.
   Send both fields together. Omit them only if the tool accepts neither. If the tool or daemon refuses the rating, correct it and try again.

## When the retro stops

If a read fails or Dispatch or GitHub refuses a write, stop before completion.
For `DEFECT_ISSUE_CLOSED`, use step 6's route and continue.

Before you send anything, ask `envoy_role_get` who holds the architect's role.
`<role>` is the part of the architect's topic on your `Legion addressing` line after `notifications.role.`.
If the role has a `live` holder, or you cannot find out, send the command and its output to that topic.

If it has no `live` holder, send nothing to that topic and do not wait for the architect:

1. Check the shared workspace with step 3 of `skill://legion-retro/references/before-you-complete.md`.
   `<revision>` is the pull request's current head, or `<head>` if there is none or you cannot read it.
2. Write a comment to a file in your scratch directory and post it with `dispatch comment --issue <key> --mention-role <role> --body-file <path>`.
   Give the command that stopped you, each read, write or check that you could not finish, the lessons and other findings that you could not post, and the result of the workspace check.
   Put command output in a code block, so that a link in it notifies nobody.
3. Send the comment's link to the project's controller on your `Legion addressing` line, whether the workspace check passed or failed.
   If Dispatch refuses this comment, send its text to the controller instead of the link, and go on with point 4.
4. If the workspace check failed, do not complete.
   If it passed, report your result as step 9 says, with its summary and rating, and link the comment in the summary if Dispatch took it.
   No other condition in “Done when”, step 9 or `before-you-complete.md` holds back this completion.
