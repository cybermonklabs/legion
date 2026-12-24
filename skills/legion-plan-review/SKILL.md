---
name: legion-plan-review
description: "Use when a finished plan, or a later version that changes a task's steps or scope, needs review before approval, registration or handoff to the roles that build it."
---

# Plan review

Find faults that would prevent or delay the work in a finished plan.

**Done when:**
- Every finding is fixed in the plan or answered with evidence. For a question in step 3, cite the architect's recorded decision.
- Both `plan-reviewer` calls answer `approved` for the current steps and scope.

## Steps

1. **Freeze the version.** Record the version. Save its text in a directory made with `mktemp -d` outside the workspace.
   Do not edit the plan while readers review it. Give `ce-doc-review` its own copy because it can edit that file.

2. **Start the lenses together.** Start new calls with readers who did not write the plan.
   Verify the facts in each brief against their sources.
   Give each reader the goal before your view of the plan.

   | Lens | How | What it gets |
   | --- | --- | --- |
   | The document | `skill://ce-doc-review` with `mode:non-interactive` and its copy's path | Its own copy of the plan. |
   | The goal and each requirement | `task(agent="plan-reviewer")` | The plan version, the agreed spec and its Verification document. Identify the owner's task block. Exclude that task from review and check that each other task block names it as `parent`. |
   | The architecture | `task(agent="plan-reviewer")`, for architecture alone | The plan, the spec's Design and the implementations and guides it cites. Give the components' `ARCHITECTURE.md` files and the relevant parts of the project's product description. |
   | The feedback loop | `task(agent="fresh-reader")`. Copy the four questions and finding criteria from `skill://legion-fast-feedback` (`skill://legion-fast-feedback/references/plan-review.md`) into the brief. | The plan and the measured durations of the repository's CI and each named check. |

   Ask the architecture lens to:

   - Check the idioms of the language and framework.
     Flag dependency cycles and new code in an already oversized package.
   - Compare the changed files of open pull requests with the files the parallel tasks will edit. Flag edits that would conflict.
   - Count the extra merge-train runs that splitting a pull request would require.
     Plan parts can share a pull request.

   Resolve those conflicts or separate the conflicting edits before the planned parallel work starts.

   Ask each reader to look in the plan and the rules it rests on for two agent-written rules that together make a step impossible.
   Ask which rule to change.

   Use `wait` for each result.
   Restart a call that returned an error.

3. **Decide each finding.** Check each one against the plan, the spec and the code.

   - Fix a valid finding in the plan.
   - If the spec, code or a recorded decision disproves a finding, cite that evidence in your plan task thread.
   - If fixing a finding would depart from the spec's Design or change a goal, requirement or non-goal, ask the architect in your plan task thread.
     Resolve the finding with the architect's recorded decision before you complete.
   - Treat each edit `ce-doc-review` makes to the copy as a finding.
     Apply only the edits you accept.

4. **Review the changed version.** After the plan passes, review again only if a task's steps or scope change.
   Call each lens that raised a finding. Call both `plan-reviewer` lenses if a task's steps or scope changed.
   Before a pass, also call each `plan-reviewer` lens whose relevant inputs changed. After a pass, also call every other lens whose relevant inputs changed.
   Give each reader the changes since it last gave a passing verdict, or the whole plan if it gave none. Include its earlier blockers.

   - **Change the method when review stalls.** If a finding recurs after a repair, find why the repair failed.
     If `plan-reviewer` answers `No progress`, find why the blockers remain.
     Before another round, settle a disputed fact from its source or redesign the task using the code that defines its behaviour.
     Do not repeat a round unchanged.

   - **Ask the architect to decide a remaining blocker.** If a reviewer keeps a blocker after you cite the source for the disputed claim, comment in your plan task thread.
     Include both sides' evidence.
     The issue's architect decides whether the blocker stands.
     Give that decision to the reviewer in the next call.

   Send the architect only a dispute above or a question from step 3.
   The number of rounds does not end a plan review.

5. **Report the result.**
   In your completion report, give each lens's verdict and the version that lens read.
