---
name: legion-retro
description: "Use when the Legion daemon gives you, the implementer, an issue's retro: beside its merge, or after its close."
---

# Legion retro

Report what the change left, and record what it taught. The retro returns no work, and it holds neither the merge nor the close.

**Done when:** each defect that you found is reported with `report_defect`, the learnings that passed a cross-check are one comment on the issue, and your `handoff_complete` rates the plan.

The task's last step starts the merger and the retro together. The retro is a task with no phase, in your own session. In an older run whose `Steps:` line ends `then Legion's retro and merge.`, the retro comes before the merge. Every step below holds there too, and after a close. `<issue>` is your `LEGION_ISSUE`. Run every step, also on a small change.

The retro commits nothing and pushes nothing: the merger merges the head that the last step passed, and a push would put an unreviewed commit above it. Change no file of the workspace, no branch and no bookmark, and write no handoff.

## Steps

1. **Read the evidence:** the issue, its agreed spec, the check results (`dispatch results --issue <issue>`), the pull request with its reviews and threads, the thread of each plan task, the step records (`dispatch steps`), and the tester's handoff (`dispatch handoff-read --issue <issue> --phase test`) where the task has a tester step.
   - A pass must stand at the last step's head for each `before_merge` check.
   - A check with `ci_check` takes its pass from CI's result. A fail, a run that concluded `skipped`, `neutral` or `cancelled`, and a job held back without its label are no pass. A failed `ci_check` is the merger's: it decides at the merge whether the base or the change broke it.
   - A run that has not concluded is neither a pass nor a fail. Never wait for it: name it in your summary, and go on.
2. **Check the goal where your task has no acceptance step.** Run `task(agent="goal-red-team")` with the goal, each requirement of the agreed spec, the plan, the pull request body and the diff, and read its answer with `wait`. Each `unmet` item is a defect for step 3.
3. **Report each defect** with the `legion` tool's `report_defect`: the issue, the defect with its evidence, the last step's head as 40 lower-case hex, and the check's block id where the defect is about a check.
   - a requirement that step 2 found unmet
   - a `before_merge` check with no pass at that head, other than a failed `ci_check`
   - a defect that you see in the work, such as a bot thread that needs a fix
   - a smaller finding that a review named and the work did not fix

   An answer of `recorded`, `same` or `joined` is a pass. The report starts the issue's next change and is the record, so add no message, comment or body edit about it. Never call `request_backward_move`. When `report_defect` refuses a report because the issue closed, send the defect as your task says.
4. **List the learnings.** Write what this issue taught that no skill says yet: a constraint that the spec did not state, a choice between two working options, an approach that failed, reusable code. Generic advice for work that stops converging is a proposed row of `skill://legion-stalled-work`.
   - Keep a point only if it changes what a later agent does.
   - Search for what holds it already: `dispatch search --query '<two or three words>'`, the repository's docs, and the skills and role prompts that the point would change. Drop a point that one of them holds.
   - Each point cites evidence of this change: the file and symbol, or text quoted from the file, and the commit that you read it at. Never a line number, which the next edit above it moves.
5. **Cross-check the learnings.** Give a fresh reader with `model: "@review"` the issue, the body, the diff and your points, and read its answer with `wait`. Ask it to show each point wrong or true of this issue alone, and to name a reusable learning that you missed. Drop each point that it shows to be wrong or true only here.
6. **Record the learnings** as one comment on the issue. Its reader is the skill librarian, who decides where each point belongs. With no point left, write no comment.

   ```bash
   dispatch comment --issue '<issue>' --body-file - <<'EOF'
   ## Retro learnings

   ### <the lesson, in one line>

   <what a later agent does differently, and why, in a few lines about the work, never about this pull request>

   Evidence: <file and symbol, or quoted text, with its commit, and what went wrong>.
   Belongs in: <the skill, prompt or guide where a reader would look>.
   Replaces: <a wrong instruction and its path>, or nothing.
   EOF
   ```

7. **Bring the body's path lines up to date,** where the repository requires body lines derived from the paths that a pull request changes. Its pull request template, its contributing guide, its agent guide and the workflow that reads the body say so. List the paths that the pull request changes at the last step's head. Save the body to a directory that you make with `mktemp -d`, and stop unless the read is not empty. Change only those lines, and leave every other line as it is. Write it back with `gh api --method PATCH repos/<owner>/<repo>/pulls/<n> -F body=@"$dir/body.md"`. A body edit changes no commit, so no result or approval moves.
8. **Complete** with the `legion` tool's `handoff_complete`, with a summary of two sentences for the architect. Rate the plan that the issue ran, its steps and the roles that worked them: `plan_rating` from 1 (the plan cost the work) to 5 (the plan fit the work), and `plan_reason`, one sentence that cites the step records. Send neither where your tool takes neither field. The daemon refuses a missing, single, off-scale, blank or over-2,000-character rating (`PLAN_RATING_REQUIRED`, `PLAN_RATING_INPUT`, `PLAN_RATING_UNEXPECTED`), and a refusal records nothing: fix it, and complete again.

## When the retro stops

When a step fails, because a read fails or Dispatch or GitHub refuses a write, do not complete. Send the command and its output to the architect's topic on your `Legion addressing` line.

## Before you complete

- `jj -R "$LEGION_WORKSPACE" diff --from "legion/${LEGION_ISSUE:?}@origin" --to @ --name-only` lists nothing.
- Each defect is reported, and the pull request's head is still the head that you found.
- The comment is posted, or you name in your summary why no point passed.
