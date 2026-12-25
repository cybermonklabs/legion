---
name: legion-retro
description: "Use when Legion assigns you a retro for an issue's delivery or close."
---

# Legion retro

Report what the change left, and record what it taught. The retro returns no work, and it holds neither the merge nor the close.

**Done when:**

- each defect that you found is recorded with `report_defect` or sent to the architect as step 6 says
- the learnings that passed a cross-check, the declined bot threads and the runs still going are one comment on the issue
- your `handoff_complete` rates the plan

Use the assigned delivery and its revision from the task brief. A retro can work beside the merger or after close. Keep the workspace, commits and branch as you found them.

## Steps

1. **Read the work.** Read the issue, agreed spec, selected plan, assigned pull request, task reports, reviews, threads and `dispatch results`. Read a named handoff with `dispatch handoff-read`.
   - Keep `<head>` as the exact head named for the delivery. If the pull request moved, assess and report the assigned revision.
   - Check standing `before_merge` results for the assigned pull request at its required head. Once it merges, find that pull request in `dispatch results --json` under `compared_with` when the ordinary output omits it.
   - A check with `ci_check` takes its pass from CI's result. A fail, and a run that concluded `skipped`, `neutral` or `cancelled`, are no pass. A failed `ci_check` is the merger's: it decides at the merge whether the base or the change broke it.
   - Put still-running checks in the issue comment in step 7. Continue the retro while they run.
2. **Check the goal when the plan has no acceptance for this work.** Give `task(agent="goal-red-team")` the goal, each requirement of the agreed spec, the plan, the pull request body and the diff for `<head>`. Read its answer with `wait` in step 5.
3. **Answer the bot threads when the plan has no reviewer for this work.** On a thread that needs a fix, report the defect under step 6 and leave the thread open. On each other bot thread reply `Declined: <reason>` and resolve it with `gh api graphql -f owner=<owner>` (`resolveReviewThread`), since a node ID does not select Legion's credential owner. In step 7 give its thread ID and the reason. Include each still-running check and the time you read it.
4. **List the learnings.** Write what this issue taught that no skill says yet. It can be a constraint that the spec did not state, or a choice between two working options. It can also be an approach that failed, or reusable code.
   - Keep a point only if it changes what a later agent does.
   - Search Dispatch with two or three query words. Search the repository's docs, and the skills and role prompts that the point would change. Use `dispatch search --help` for query arguments. Drop a point that one of them holds.
   - Each point cites evidence of this change: the file and symbol, or text quoted from the file. It names the commit that you read it at. Never a line number, which the next edit above it moves.
5. **Cross-check the learnings.** Give `task(agent="fresh-reader")` the issue, the body, the diff and your points. Ask it to show each point wrong, or true of this issue alone. Ask it also to name a reusable learning that you missed. Then read its answer, and the answer of step 2, with `wait`. Drop each point that it shows to be wrong or true only here.
6. **Report each defect** by the route your task gives. On an open issue use `report_defect`. On a closed issue send the findings to the root architect's topic named in the task. Report each of these:
   - each requirement that step 2 found unmet, except one another open sibling carries, which stays pending
   - a `before_merge` check of step 1 with no pass at that head, other than a failed `ci_check`. A `ci_check` that names `ci-ok`, a test job or a name that no run answers, and a check whose `run` is a whole test suite, have wrong words: send each to the architect's topic on your `Legion addressing` line as a finding instead.
   - a defect that you see in the work, such as a bot thread that needs a fix
   - a finding that a review named as a defect of the change and that the work did not fix. A smaller finding is no defect, since a defect holds the close: step 7 records it in the learnings comment.

   For `report_defect`, give the issue, affected work, defect evidence and exact revision. For a check defect, include the check block ID.
   A recorded defect is evidence for the architect to use in a new task on the same issue.
   Finish the retro without waiting for that task.
7. **Record the learnings** as one comment on the issue, with the declined threads and the runs still going of step 3 and the smaller findings of step 6. Where the deployment's instructions name another destination for learnings, send them there too. With nothing to record, write no comment. Use `dispatch comment --help` for the write. Give each point this form, and after the points add `## Declined threads`, `## Runs still going` and `## Smaller findings` where steps 3 and 6 name any:

   ```md
   ## Retro learnings

   ### <the lesson, in one line>

   <what a later agent does differently, and why, in a few lines about the work, never about this pull request>

   Evidence: <file and symbol, or quoted text, with its commit, and what went wrong>.
   Belongs in: <the path of the file: a skill, a role prompt or a repository guide>.
   Replaces: <a wrong instruction and its path>, or nothing.
   ```

8. **Update the body.** Where the repository requires body lines derived from changed paths, update only those lines using the assigned delivery's head.

   Skip this step if the repository requires no such lines. Save the current body to a private `mktemp -d` directory. Read it before you write the revised body through GitHub's API. Use `gh api --help` for the write.
9. **Complete** with `handoff_complete` and a summary. Give `plan_rating` from 1 (the plan cost the work) to 5 (the plan fit the work) and a `plan_reason` that cites the tasks or reports behind your rating.

## When the retro stops

When a step fails, because a read fails or Dispatch or GitHub refuses a write, do not complete. Send the command and its output to the architect's topic on your `Legion addressing` line.

## Before you complete

- Each defect is recorded at the affected task's revision.
- The comment is posted, or your summary says that it had nothing to record.
