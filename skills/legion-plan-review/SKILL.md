---
name: legion-plan-review
description: "Use when a plan version is finished and must be reviewed before it is approved, registered or handed to the roles that build it."
---

# Plan review

Find each fault of a finished plan that would derail the work, through several fresh readers at one time, each with one lens. Then decide each finding yourself.

**Done when:** each lens read the same plan version, each finding is fixed in the plan or answered with evidence, and both `plan-reviewer` calls answer `approved` for that version.

## Steps

1. **Freeze the version.** Note the plan version that you review. Copy its text to a file in a directory that you make with `mktemp -d`, outside the workspace. Every lens reads that version, so make no edit while they run.
2. **Start the lenses at one time,** each a fresh reader that did not write the plan. Give each the goal before your own view of the plan.

   | Lens | How | What it gets |
   | --- | --- | --- |
   | The document | `skill://ce-doc-review` with `mode:non-interactive` and the copy's path | The copy. Its personas each take one lens of their own. |
   | The goal and each requirement | `task(agent="plan-reviewer")` | The plan version, the agreed spec and its Verification document, and the owner's task block as the scope that it leaves out and the expected `parent` of each block. |
   | The architecture | `task(agent="plan-reviewer")`, asked for the architecture review alone | The plan, the spec's Design with the reference implementations and guides that it cites, the `ARCHITECTURE.md` files of each component that the plan touches, and the statements of the project's standing product description that bear on the change. |
   | The feedback loop | A fresh subagent with `model: "@review"`, told to load `skill://legion-fast-feedback` and to apply its plan-review lens | The plan, and how long the repository's CI and each named check run. |

   Ask the architecture lens also whether the code follows the idioms of its language and framework. A dependency cycle is a finding, and so is new code in a package that is already too large.

   Ask each reader also for two rules that agents wrote, in the plan or in the rules it rests on, that together make a step impossible, such as a hold of 45 minutes on a job that runs 80. Ask it to propose which rule changes.

   `wait` for each result. A call that ends in an error gave no answer: start it again.
3. **Decide each finding.** Read it against the plan, the spec and the code.
   - A valid finding changes the plan.
   - A finding that the spec, the code or a recorded decision rules out gets your answer with that evidence, in a comment on your task's block.
   - A finding that would cross a boundary of the Design, or change a goal, a requirement or a non-goal, goes to the architect as a question on your task. Do not complete while it is open.
   - `ce-doc-review` may edit the copy. Treat each edit as a finding, and carry into the plan only the ones that you accept.
4. **Review the changed version.** Give each lens that found something the new version and its earlier blockers, in a new call. When a round closes no blocker and finds no new one, or `plan-reviewer` answers `No progress` on its second line, send the open blockers and both rounds to the architect.
5. **Name the result.** The pass is both `plan-reviewer` answers `approved` at one version, with no other finding left undecided. Name that version and each lens's verdict in your completion.
