---
name: legion-plan-review
description: "Use when a finished plan, or a later version that changes a task's steps or scope, needs review before approval, registration or handoff to the roles that build it."
---

# Plan review

Find the faults that would derail a finished plan.
Give fresh readers one lens each, run them together, and decide each finding yourself.

**Done when:**
- Both `plan-reviewer` calls and every lens that raised a finding have read the current steps and scope.
- Every finding is fixed in the plan or answered with evidence.
- Both `plan-reviewer` calls answer `approved` for the current steps and scope, and the completion names the version each verdict read.

## Steps

1. **Freeze the version.** Record the version and copy its text to a file in a directory made with `mktemp -d` outside the workspace.
   Leave the plan unchanged while the lenses run so each reads the same version.

2. **Start the lenses together.** Use fresh readers who did not write the plan.
   Verify the facts in each brief against their sources.
   Give each reader the goal before your view of the plan.

   | Lens | How | What it gets |
   | --- | --- | --- |
   | The document | `skill://ce-doc-review` with `mode:non-interactive` and the copy's path | The copy. Its personas each take one lens of their own. |
   | The goal and each requirement | `task(agent="plan-reviewer")` | The plan version, the agreed spec and its Verification document. The owner's task block defines the scope to leave out and the expected `parent` of each block. |
   | The architecture | `task(agent="plan-reviewer")`, for the architecture review alone | The plan, the spec's Design, its cited reference implementations and guides, the components' `ARCHITECTURE.md` files, and the relevant statements of the project's standing product description. |
   | The feedback loop | `task(agent="fresh-reader")`. Copy the four plan-review questions from `skill://legion-fast-feedback` (`skill://legion-fast-feedback/references/plan-review.md`) into the brief. This reader has no shell; load no skill that requires one. | The plan and the measured durations of the repository's CI and each named check. |

   Ask the architecture lens to:

   - Check the idioms of the language and framework.
     Flag dependency cycles and new code in an already oversized package.
   - Compare the files that open pull requests change with the planned parallel work.
   - Count the merge-train trips a split adds.
     Plan parts can share a pull request.

   Fix or separate a shared hotspot before the planned parallel work.

   Ask each reader to look in the plan and the rules it rests on for two agent-written rules that together make a step impossible.
   Ask which rule to change.
   For example, a 45-minute hold cannot cover an 80-minute job.

   Use `wait` for each result.
   Restart a call that returned an error: it yielded no answer.

3. **Decide each finding.** Check each one against the plan, the spec and the code.

   - Fix a valid finding in the plan.
   - If the spec, code or a recorded decision rules it out, answer with that evidence in a comment on your task's block.
   - Ask the architect on your task about a finding that would cross a Design boundary or change a goal, requirement or non-goal.
     Complete only after the question is resolved.
   - Treat each edit `ce-doc-review` makes to the copy as a finding.
     Apply only the edits you accept.

4. **Review the changed version.** Call each lens that raised a finding and each `plan-reviewer` lens whose material changed.
   Give them the changes since the last version a reader passed, or the whole plan if none passed, along with their earlier blockers.
   After a pass, review again only if a task's steps or scope change.
   In that case, call both `plan-reviewer` lenses and every lens whose material changed.

   If a finding repeats after a repair, `plan-reviewer` answers `No progress`, or a reviewer keeps a blocker you answered with evidence from its source, read `skill://legion-plan-review/references/stalled-review.md`.
   Send the architect only a dispute described there or a decision from step 3.
   Keep reviewing until the pass criteria hold; no round count ends owed work.

5. **Report the result.** Complete when both `plan-reviewer` calls answer `approved` for the current steps and scope and every other finding has a decision.
   Name the version each verdict read.
