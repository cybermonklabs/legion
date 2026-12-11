---
name: legion-plan-review
description: "Use when reviewing a finished plan, registering it, answering a plan refusal, changing a task, or handling an owner step."
---

# Plan review

Find each fault of a finished plan that would derail the work. Use several fresh readers at one time, each with one lens. Then decide each finding yourself.

**Done when:**
- both `plan-reviewer` calls and each lens that found something read the final version
- each finding is fixed in the plan or answered with evidence
- both `plan-reviewer` calls answer `approved` for that version

## Registration and task guidance

Read `skill://legion-plan-review/references/plan-registration.md` before registration, refusals, step-key choices, or `default` and `owner-alone` assignments.
Read `skill://legion-plan-review/references/plan-roles.md` before defining or changing a role.
Read `skill://legion-plan-review/references/task-lifecycle.md` before task changes, stops, restarts or lifecycle notices.
Read `skill://legion-plan-review/references/owner-steps.md` before an owner step or owner retro.
These references distinguish current refusals from separately enabled behaviour.
An architect's own plan is not sent through the review procedure below.

## Steps

1. **Freeze the version.** Note the plan version that you review. Copy its text to a file in a directory that you make with `mktemp -d`, outside the workspace. Every lens reads that version, so make no edit while they run.
2. **Start the lenses at one time,** each a fresh reader that did not write the plan. Give each the goal before your own view of the plan.

   | Lens | How | What it gets |
   | --- | --- | --- |
   | The document | `skill://ce-doc-review` with `mode:non-interactive` and the copy's path | The copy. Its personas each take one lens of their own. |
   | The goal and each requirement | `task(agent="plan-reviewer")` | The plan version, the agreed spec and its Verification document. The owner's task block, as the scope that it leaves out and the expected `parent` of each block. |
   | The architecture | `task(agent="plan-reviewer")`, asked for the architecture review alone | The plan and the spec's Design. Its cited reference implementations and guides. The components' `ARCHITECTURE.md` files, and the relevant statements of the project's standing product description. |
   | The feedback loop | `task(agent="fresh-reader")`. Tell it to load `skill://legion-fast-feedback` and apply its plan-review lens. | The plan, and how long the repository's CI and each named check run. |

   Ask the architecture lens also whether the code follows the idioms of its language and framework. A dependency cycle is a finding, and so is new code in a package that is already too large.

   Ask each reader also for two agent-written rules that together make a step impossible. Check the plan and the rules it rests on. An example is a hold of 45 minutes on a job that runs 80. Ask it to propose which rule changes.

   `wait` for each result. A call that ends in an error gave no answer: start it again.
3. **Decide each finding.** Read it against the plan, the spec and the code.
   - A valid finding changes the plan.
   - A finding that the spec, the code or a recorded decision rules out gets your answer with that evidence. Write it in a comment on your task's block.
   - A finding that would cross a boundary of the Design goes to the architect as a question on your task. So does one that would change a goal, a requirement or a non-goal. Do not complete while it is open.
   - `ce-doc-review` may edit the copy. Treat each edit as a finding, and carry into the plan only the ones that you accept.
4. **Review the changed version.** Give the new version to both `plan-reviewer` calls and to each other lens that found something, each in a new call with its earlier blockers. A round can close no blocker and find no new one, or `plan-reviewer` can answer `No progress`. Then send the open blockers and both rounds to the architect.
5. **Name the result.** The pass is both `plan-reviewer` answers `approved` at one version, with no other finding left undecided. Name that version and each lens's verdict in your completion.
