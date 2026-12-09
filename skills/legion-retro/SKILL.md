---
name: legion-retro
description: "Use when the Legion daemon gives you, the implementer, an issue's retro: before or beside its merge, or after its close."
---

# Legion retro

Report what the change left, and record what it taught. The retro returns no work, and it holds neither the merge nor the close.

**Done when:**
- each defect that you found is recorded with `report_defect` or sent to the architect as step 6 says
- the learnings that passed a cross-check, the declined bot threads and the runs still going are one comment on the issue
- your `handoff_complete` rates the plan

The task's last step starts the merger and the retro together. The retro is a task with no phase, in your own session. In an older run whose `Steps:` line ends `then Legion's retro and merge.`, the retro comes before the merge. Every step below holds there too, and after a close. `<issue>` is your `LEGION_ISSUE`. Run every step, also on a small change.

The retro commits nothing and pushes nothing. The merger merges the head that the last step passed, and a push would put an unreviewed commit above it. Change no file of the workspace, no branch and no bookmark, and write no handoff. Outside the workspace, write only step 3's replies and resolutions, step 6's reports, step 7's comment, and step 8's `mktemp -d` directory and body. Set no label.

## Steps

1. **Read the evidence:** the issue, its agreed spec, the pull request, its reviews and threads, and each plan task's thread. Read the check results (`dispatch results`) and step records (`dispatch steps`). Where the task has a tester step, read its handoff (`dispatch handoff-read`). Use each command's `--help` for its arguments.
   - A pass must stand at the last step's head for each `before_merge` check.
   - A check with `ci_check` takes its pass from CI's result. A fail, a run that concluded `skipped`, `neutral` or `cancelled`, and a job held back without its label are no pass. A failed `ci_check` is the merger's: it decides at the merge whether the base or the change broke it. Report it to no one, and name it in step 7's comment.
   - A run that has not concluded is neither a pass nor a fail. Never wait for it: name it as step 3 says, and go on.
2. **Start the goal check where your task has no acceptance step.** Give `task(agent="goal-red-team")` the goal, each requirement of the agreed spec, the plan, the pull request body and the diff. Read its answer with `wait` in step 5.
3. **Answer the bot threads.** Where your task has no reviewer step, list the pull request's unresolved threads that a bot opened. A thread that needs a fix is a defect for step 6, which replies on it and resolves it. On each other thread, reply `Declined: <reason>` and resolve it with GitHub's `resolveReviewThread`. In your comment (step 7), name each declined thread by node id with its reason. Name there also each run of step 1 that has not concluded, with the time you read it: it may open more threads.
4. **List the learnings.** Write what this issue taught that no skill says yet. It can be a constraint that the spec did not state, or a choice between two working options. It can also be an approach that failed, or reusable code.
   - Keep a point only if it changes what a later agent does.
   - Search Dispatch with two or three query words. Search the repository's docs, and the skills and role prompts that the point would change. Use `dispatch search --help` for query arguments. Drop a point that one of them holds.
   - Each point cites evidence of this change: the file and symbol, or text quoted from the file. It names the commit that you read it at. Never a line number, which the next edit above it moves.
5. **Cross-check the learnings.** Give `task(agent="fresh-reader")` the issue, the body, the diff and your points. Ask it to show each point wrong, or true of this issue alone. Ask it also to name a reusable learning that you missed. Then read its answer, and the answer of step 2, with `wait`. Drop each point that it shows to be wrong or true only here.
6. **Report each defect** as `skill://legion-retro/references/report-defects.md` says: read it before your first report. It says what you report, where each report goes, the fields of the call, and what its answer or refusal means. While the issue is open, beside the merge too, each defect goes to `report_defect`, and the issue's next change carries it: the report starts no change. After a close, or a merge into another issue's branch, your task names the root architect's topic instead.
   Never call `request_backward_move`, and do not wait for an architect's answer.
7. **Record the learnings** as one comment on the issue, with the declined threads and the runs still going of step 3. Where the deployment's instructions name another destination for learnings, send the learnings there too. With nothing to record, write no comment. Use `dispatch comment --help` for the write. Give each point this form, and after the points add `## Declined threads` and `## Runs still going` where step 3 names any:

   ```md
   ## Retro learnings

   ### <the lesson, in one line>

   <what a later agent does differently, and why, in a few lines about the work, never about this pull request>

   Evidence: <file and symbol, or quoted text, with its commit, and what went wrong>.
   Belongs in: <the skill, prompt or guide where a reader would look>.
   Replaces: <a wrong instruction and its path>, or nothing.
   ```

8. **Update the body.** Change only these lines, leaving every other line as it is:
   - the path lines, where the repository requires body lines derived from the pull request's changed paths. Its pull request template, contributing guide, agent guide and body-reading workflow say so. List the paths changed at the last step's head.
   - the `Fast-follow` line, where the body has one, with each smaller finding of step 6 that it does not hold yet.

   With neither, skip this step. Save the body in a directory that you make with `mktemp -d`. Stop unless the read is not empty. Write the body back through GitHub's API. Use `gh api --help` for the write. A body edit changes no commit, so no result or approval moves.
9. **Complete** with the `legion` tool's `handoff_complete`, with a summary of two sentences for the architect. Rate the plan that the issue ran, its steps and the roles that worked them. Give `plan_rating` from 1 (the plan cost the work) to 5 (the plan fit the work). Give `plan_reason`, one sentence that cites the step records. Send neither where your tool takes neither field. The daemon refuses a missing, single, off-scale, blank, over-2,000-character or unsupported rating. A refusal records nothing: fix it, and complete again.

## When the retro stops

When a step fails, because a read fails, Dispatch or GitHub refuses a write, or `report_defect` refuses other than with `DEFECT_ISSUE_CLOSED`, do not complete. Send the command and its output to the architect's topic on your `Legion addressing` line.

## Before you complete

- A read-only diff from `legion/<issue>@origin` to the working copy lists no changed path.
- Each defect is reported, and the pull request's head is the head that you found, or one that the merger's `forward merge <old head> → <new head>` comments lead to from it.
- The comment is posted, or your summary says that it had nothing to record.
