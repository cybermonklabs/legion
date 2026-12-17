---
name: legion-plan-review
description: "Use when a plan is finished, or a later version changes a task's steps or scope, and must be reviewed before it is approved, registered or handed to the roles that build it."
---

# Plan review

Find each fault of a finished plan that would derail the work. Use several fresh readers at one time, each with one lens. Then decide each finding yourself.

**Done when:**
- both `plan-reviewer` calls and each lens that found something read the current steps and scope
- each finding is fixed in the plan or answered with evidence
- both `plan-reviewer` calls answer `approved` for the current steps and scope

## Steps

1. **Freeze the version.** Note the plan version that you review. Copy its text to a file in a directory that you make with `mktemp -d`, outside the workspace. Every lens reads that version, so make no edit while they run.
2. **Start the lenses at one time,** each a fresh reader that did not write the plan. Verify facts in each brief against their sources. Give each reader the goal before your own view of the plan.

   | Lens | How | What it gets |
   | --- | --- | --- |
   | The document | `skill://ce-doc-review` with `mode:non-interactive` and the copy's path | The copy. Its personas each take one lens of their own. |
   | The goal and each requirement | `task(agent="plan-reviewer")` | The plan version, the agreed spec and its Verification document. The owner's task block, as the scope that it leaves out and the expected `parent` of each block. |
   | The architecture | `task(agent="plan-reviewer")`, asked for the architecture review alone | The plan and the spec's Design. Its cited reference implementations and guides. The components' `ARCHITECTURE.md` files, and the relevant statements of the project's standing product description. |
   | The feedback loop | `task(agent="fresh-reader")`. Copy the four questions of the plan-review lens of `skill://legion-fast-feedback` into its brief. Load no command-demanding skill in this no-shell reader. | The plan, and the measured durations of the repository's CI and each named check. |

   Ask the architecture lens also whether the code follows the idioms of its language and framework. A dependency cycle is a finding, and so is new code in a package that is already too large.
   Ask the architecture lens also to compare the files that open pull requests change with the plan's parallel work. A shared hotspot is fixed or separated first.
   Ask it to count the merge-train trips that a split adds. The plan's parts need not be separate pull requests.

   Ask each reader also for two agent-written rules that together make a step impossible. Check the plan and the rules it rests on. An example is a hold of 45 minutes on a job that runs 80. Ask it to propose which rule changes.

   `wait` for each result. A call that ends in an error gave no answer: start it again.
3. **Decide each finding.** Read it against the plan, the spec and the code.
   - A valid finding changes the plan.
   - A finding that the spec, the code or a recorded decision rules out gets your answer with that evidence. Write it in a comment on your task's block.
   - A finding that would cross a boundary of the Design goes to the architect as a question on your task. So does one that would change a goal, a requirement or a non-goal. Do not complete while it is open.
   - `ce-doc-review` may edit the copy. Treat each edit as a finding, and carry into the plan only the ones that you accept.
4. **Review the changed version.** Give each lens that found something, and each `plan-reviewer` lens whose material changed, a new call. Give it the change since the last version that a reader passed, or the whole plan where none passed, with its earlier blockers. After the pass, a version goes to review again only when it changes a task's steps or scope: then to both `plan-reviewer` calls and to each lens whose material it changes. When a finding repeats after your repair, or `plan-reviewer` answers `No progress`, start no identical round. Find why the repair failed and change method at the cause: settle a disputed fact from its source, or redesign the task from the code that defines the behaviour. When a reviewer keeps a blocker that you answered with evidence from its source, write the dispute, with both sides' evidence, as a comment on your task's block. The issue's architect decides it as a plan-authority question, and the next call gets that decision. Send the architect only such a dispute or a decision that step 3 gives it. No round count ends owed work.
5. **Name the result.** The pass is both `plan-reviewer` answers `approved` for the current steps and scope, with no other finding left undecided. Name the version each verdict read in your completion.
