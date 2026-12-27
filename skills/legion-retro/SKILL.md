---
name: legion-retro
description: "Use when the Legion daemon gives you an issue's retro: before or beside its merge, or after its close."
---

# Legion retro

Report what the change left, and record what it taught. The retro returns no work, and it holds neither the merge nor the close.

**Done when:**
- each defect that you found is recorded with `report_defect` or sent to the architect as step 6 says
- the learnings that passed a cross-check, the declined bot threads and the runs still going are one comment on the issue
- your `handoff_complete` rates the plan

The task's last step starts the merger and the retro together. The retro is a task with no phase, in your own session. In an older run whose `Steps:` line ends `then Legion's retro and merge.`, the retro comes before the merge. Every step below holds there too, and after a close. `<issue>` is your `LEGION_ISSUE`. Run every step, also on a small change.

The retro commits nothing and pushes nothing. Only the merger may integrate the base during the merge. Change no file of the workspace, no branch and no bookmark, and write no handoff.

## Steps

1. **Read:** issue, agreed spec, PR, reviews, threads, each plan task thread, `dispatch results`, `dispatch steps`, `dispatch handoff-read` if a tester step.
   Use each command's `--help`.
   Keep `<head>` as the last worker step's full lowercase commit ID, not the merge commit.
   Never refresh it, even from the PR.
   Read the change and give each reader the diff at `<head>`, even if the merger has already pushed.
   - A pass must stand at the last step's head for each `before_merge` check whose `dispatch results` lists this PR (`#<n>` in the issue's repo, else `<owner>/<repo>#<n>`; once merged, maybe only `--json` `compared_with`). Never use `--at`.
   - A check with `ci_check` takes its pass from CI's result. A fail, and a run that concluded `skipped`, `neutral` or `cancelled`, are no pass. A failed `ci_check` is the merger's: it decides at the merge whether the base or the change broke it.
   - A run that has not concluded is neither a pass nor a fail. Never wait for it: name it as step 3 says, and go on.
2. **Start the goal check where your task has no acceptance step.** Give `task(agent="goal-red-team")` the goal, each requirement of the agreed spec, the plan, the PR body and the diff. Read its answer with `wait` in step 5.
3. **Answer the bot threads.** Where your task has no reviewer step, list the PR's unresolved threads that a bot opened. A thread that needs a fix is a defect for step 6: leave it open. On each other thread, reply `Declined: <reason>` and resolve it with `gh api graphql -f owner=<owner>` (`resolveReviewThread`), since an opaque node id does not select Legion's credential owner. In your comment (step 7), name each declined thread by node id with its reason. Name there also each run of step 1 that has not concluded, with the time you read it: it may open more threads.
4. **List the learnings.** Write what this issue taught that no skill says yet. It can be a constraint that the spec did not state, or a choice between two working options. It can also be an approach that failed, or reusable code.
   - Keep a point only if it changes what a later agent does.
   - Search Dispatch with two or three query words. Search the repository's docs, and the skills and role prompts that the point would change. Use `dispatch search --help` for query arguments. Drop a point that one of them holds.
   - Each point cites evidence of this change: the file and symbol, or text quoted from the file. It names the commit that you read it at. Never a line number, which the next edit above it moves.
5. **Cross-check the learnings.** Give `task(agent="fresh-reader")` the issue, the body, the diff and your points. Ask it to show each point wrong, or true of this issue alone. Ask it also to name a reusable learning that you missed. Then read its answer, and the answer of step 2, with `wait`. Drop each point that it shows to be wrong or true only here.
6. **Report each defect** by the route your task gives. Use `report_defect` for an ordinary open issue, including one whose PR merged. For a closed issue, publish findings to the tree's root architect's topic named in the task instead; that architect puts an unmet requirement to the person as one decision. Report:
   - each requirement that step 2 found unmet, except one another open sibling carries, which stays pending
   - a `before_merge` check of step 1 with no pass at that head, other than a failed `ci_check`. A `ci_check` that names `ci-ok`, a test job or a name that no run answers, and a check whose `run` is a whole test suite, have wrong words: send each to the architect's topic on your `Legion addressing` line as a finding instead.
   - a defect that you see in the work, such as a bot thread that needs a fix
   - a finding that a review named as a defect of the change and that the work did not fix. A smaller finding is no defect, since a defect holds the close: step 7 records it in the learnings comment.

   For `report_defect`, give the issue, the defect with its evidence, and the last worker step's full lowercase commit ID.
   For a defect about a check, give the check's block id.
   An answer of `recorded`, `same` or `joined` records the defect for the issue's next change; the report starts no change and moves no phase.
   Never call `request_backward_move`, and do not wait for an architect's answer.
7. **Record the learnings** as one comment on the issue, with the declined threads and the runs still going of step 3 and the smaller findings of step 6. Where the deployment's instructions name another destination for learnings, send them there too. With nothing to record, write no comment. Use `dispatch comment --help` for the write. Give each point this form, and after the points add `## Declined threads`, `## Runs still going` and `## Smaller findings` where steps 3 and 6 name any:

   ```md
   ## Retro learnings

   ### <the lesson, in one line>

   <what a later agent does differently, and why, in a few lines about the work, never about this pull request>

   Evidence: <file and symbol, or quoted text, with its commit, and what went wrong>.
   Belongs in: <the path of the file: a skill, a role prompt or a repository guide>.
   Replaces: <a wrong instruction and its path>, or nothing.
   ```

8. **Update the body.** Change only the path lines, where the repository requires body lines derived from the pull request's changed paths. Its pull request template, contributing guide, agent guide and body-reading workflow say so. List the paths changed at the last step's head. Leave every other line as it is.

   Without such lines, skip this step. Save the body in a directory that you make with `mktemp -d`. Stop unless the read is not empty. Write the body back through GitHub's API. Use `gh api --help` for the write. A body edit changes no commit, so no result or approval moves.
9. **Complete** with the `legion` tool's `handoff_complete`, with a summary of two sentences for the architect. Rate the plan that the issue ran, its steps and the roles that worked them. Give `plan_rating` from 1 (the plan cost the work) to 5 (the plan fit the work). Give `plan_reason`, one sentence that cites the step records. Send neither where your tool takes neither field. The daemon refuses a missing, single, off-scale, blank, over-2,000-character or unsupported rating. A refusal records nothing: fix it, and complete again.

## When the retro stops

When a step fails, because a read fails or Dispatch or GitHub refuses a write, do not complete. Send the command and its output to the architect's topic on your `Legion addressing` line.

## Before you complete

Report each defect. Confirm that you posted the comment or explained in your summary why you had nothing to record.
If any check below fails or evidence is missing, follow “When the retro stops”. Never move the checkout.

1. **Identify the revision.** For a task without a PR, set `<revision>` to `<head>` and continue at step 3. Otherwise read the PR head from GitHub as `<revision>`. If it equals `<head>`, continue at step 3.
2. **Verify a changed PR head.** Stop unless your retro runs beside the merge.
   - Trace every push from `<head>` to the current PR head. Confirm each with the assigned merger's record or directly with that merger. Match the task, PR, previous head, new head, base branch and base tip at each push.
   - Require exactly two parents per update: the previous head first and that base tip second. Run `git show --remerge-diff --format= --no-ext-diff --no-textconv <new-head>` in the backing Git repository for each update. Require success with no diff.
   - Name both the accepted and current heads in the summary. Keep the assessment, checks and plan rating on `<head>`. Never carry a pass to the integration commit.
3. **Check the shared workspace.** Require `@` to be `<revision>` or its direct child with no other parent.
   Run `jj -R "$LEGION_WORKSPACE" diff --from <revision> --to @ --name-only`. Require success with no paths.
4. **Confirm stability.** If there is a PR, read its head again. Require the same commit as in step 1.
