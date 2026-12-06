---
name: legion-retro
description: "Use when the Legion daemon gives you, the implementer, an issue's retro: before or beside its merge, or after its close."
---

# Legion retro

Report what the change left, and record what it taught. The retro returns no work, and it holds neither the merge nor the close.

**Done when:**
- each defect that you found is reported with `report_defect`
- the learnings that passed a cross-check are one comment on the issue
- your `handoff_complete` rates the plan

The task's last step starts the merger and the retro together. The retro is a task with no phase, in your own session. In an older run whose `Steps:` line ends `then Legion's retro and merge.`, the retro comes before the merge. Every step below holds there too, and after a close. `<issue>` is your `LEGION_ISSUE`. Run every step, also on a small change.

The retro commits nothing and pushes nothing. The merger merges the head that the last step passed, and a push would put an unreviewed commit above it. Change no file of the workspace, no branch and no bookmark, and write no handoff.

## Steps

1. **Read the evidence:** the issue, its agreed spec, the pull request, its reviews and threads, and each plan task's thread. Read the check results (`dispatch results`) and step records (`dispatch steps`). Where the task has a tester step, read its handoff (`dispatch handoff-read`). Use each command's `--help` for its arguments.
   - A pass must stand at the last step's head for each `before_merge` check.
   - A check with `ci_check` takes its pass from CI's result. A fail, a run that concluded `skipped`, `neutral` or `cancelled`, and a job held back without its label are no pass. A failed `ci_check` is the merger's: it decides at the merge whether the base or the change broke it.
   - A run that has not concluded is neither a pass nor a fail. Never wait for it: name it in your summary, and go on.
2. **Check the goal where your task has no acceptance step.** Give `task(agent="goal-red-team")` the goal, each requirement of the agreed spec, the plan, the pull request body and the diff. Read its answer with `wait`. Each `unmet` item is a defect for step 3.
3. **Report each defect** with the `legion` tool's `report_defect`. Give the issue, the defect with its evidence, and the last step's head as 40 lower-case hex. For a defect about a check, give the check's block id. Report:
   - a requirement that step 2 found unmet
   - a `before_merge` check with no pass at that head, other than a failed `ci_check`
   - a defect that you see in the work, such as a bot thread that needs a fix
   - a smaller finding that a review named and the work did not fix

   An answer of `recorded`, `same` or `joined` is a pass. The report starts the issue's next change and is the record. So add no message, comment or body edit about it. Never call `request_backward_move`. When `report_defect` refuses a report because the issue closed, send the defect as your task says.
4. **List the learnings.** Write what this issue taught that no skill says yet. It can be a constraint that the spec did not state, or a choice between two working options. It can also be an approach that failed, or reusable code. Generic advice for work that stops converging is a proposed row of `skill://legion-stalled-work`.
   - Keep a point only if it changes what a later agent does.
   - Search Dispatch with two or three query words. Search the repository's docs, and the skills and role prompts that the point would change. Use `dispatch search --help` for query arguments. Drop a point that one of them holds.
   - Each point cites evidence of this change: the file and symbol, or text quoted from the file. It names the commit that you read it at. Never a line number, which the next edit above it moves.
5. **Cross-check the learnings.** Give a fresh reader with `model: "@review"` the issue, the body, the diff and your points. Read its answer with `wait`. Ask it to show each point wrong, or true of this issue alone. Ask it also to name a reusable learning that you missed. Drop each point that it shows to be wrong or true only here.
6. **Record the learnings** as one comment on the issue. Send them to the destination named by instructions in your context. With no point left, write no comment. Use `dispatch comment --help` for the write. Give each point this form:

   ```md
   ## Retro learnings

   ### <the lesson, in one line>

   <what a later agent does differently, and why, in a few lines about the work, never about this pull request>

   Evidence: <file and symbol, or quoted text, with its commit, and what went wrong>.
   Belongs in: <the skill, prompt or guide where a reader would look>.
   Replaces: <a wrong instruction and its path>, or nothing.
   ```

7. **Update the body's path lines,** where the repository requires body lines derived from the pull request's changed paths. Its pull request template, contributing guide, agent guide and body-reading workflow say so. List the paths changed at the last step's head. Save the body in a directory that you make with `mktemp -d`. Stop unless the read is not empty. Change only those lines, leaving every other line as it is. Write the body back through GitHub's API. Use `gh api --help` for the write. A body edit changes no commit, so no result or approval moves.
8. **Complete** with the `legion` tool's `handoff_complete`, with a summary of two sentences for the architect. Rate the plan that the issue ran, its steps and the roles that worked them. Give `plan_rating` from 1 (the plan cost the work) to 5 (the plan fit the work). Give `plan_reason`, one sentence that cites the step records. Send neither where your tool takes neither field. The daemon refuses a missing, single, off-scale, blank, over-2,000-character or unsupported rating. A refusal records nothing: fix it, and complete again.

## When the retro stops

When a step fails, because a read fails or Dispatch or GitHub refuses a write, do not complete. Send the command and its output to the architect's topic on your `Legion addressing` line.

## Before you complete

- A read-only diff from `legion/<issue>@origin` to the working copy lists no changed path.
- Each defect is reported, and the pull request's head is still the head that you found.
- The comment is posted, or you name in your summary why no point passed.
