---
name: legion-plan-review
description: "Use when a finished plan needs review before approval, registration or handoff, or when a later version changes a task's steps or scope."
metadata:
  plugins: pi-legion
---

# Plan review

Find faults that would prevent the work or make it miss a requirement or check.
Decide each finding yourself.

**Done when:** Both plan reviewers' approvals stand, or you completed step 5 after round three.
No blocker makes the work impossible, and the architect has answered each question about Design or scope.

## Steps

1. **Freeze the version.** Record the version. Save its text in a directory made with `mktemp -d` outside the workspace.
   Do not edit the plan while readers review it. Give `ce-doc-review` its own copy because it can edit that file.

2. **Start all four lenses together in round one.** Use readers who did not write the plan.
   Verify the facts in each brief against their sources.
   Give each reader the goal before your view of the plan.

   | Lens | How | What it gets |
   | --- | --- | --- |
   | The document (first round only) | `skill://ce-doc-review` with `mode:non-interactive` and its copy's path | Its own copy of the plan. |
   | The goal and each requirement | `task(agent="plan-reviewer")` | The plan version, the agreed spec and its checks: on an issue with no parent where a person has written in its conversation tree, the accepted check nodes, else its Verification document. Identify the owner's task block. Exclude that task from review and check that each other task block names it as `parent`. |
   | The architecture | `task(agent="plan-reviewer")`, for architecture alone | The plan, the Design (on an issue with no parent where a person has written in its conversation tree, the `Design` part of the plan, else the spec's) and the implementations and guides it cites. Give the components' `ARCHITECTURE.md` files and the relevant parts of the project's product description. |
   | The feedback loop | `task(agent="fresh-reader")`. Copy the four questions and finding criteria from `skill://legion-fast-feedback/references/plan-review.md` into the brief. | The plan and the measured durations of the repository's CI and each named check. |

   Ask the architecture lens to:

   - Check the idioms of the language and framework.
     Flag dependency cycles and new code in an already oversized package.
   - Compare the changed files of open pull requests with the files the parallel tasks will edit. Flag edits that would conflict.
   - Count the extra merge-train runs that splitting a pull request would require.
     Plan parts can share a pull request.

   Resolve those conflicts or separate the conflicting edits before the planned parallel work starts.

   Ask each reader to find pairs of agent-written rules that make a step impossible, in the plan or its sources.
   Ask which rule to change.

   Use `wait` for each result.
   Restart a call that returned an error.

3. **Decide each finding.** Check each one against the plan, the spec and the code.

   - A blocker makes the work fail or miss a requirement or check. Fix blockers within the Design and the spec's scope.
   - If the spec, code or a recorded decision disproves a finding, cite that evidence in your plan task thread.
   - If fixing a finding would depart from the Design or change a goal, requirement or non-goal, ask the architect in your plan task thread.
     Resolve the finding with the architect's recorded decision before handoff.
   - Treat each edit `ce-doc-review` makes to the copy as a finding.
     Check later fixes against its findings yourself.
   - For nonblocking findings, leave the plan as it is. Note them for the implementer in your handoff without another review.

4. **Review only changed inputs and open blockers.** Count rounds across versions.
   A version written after a step back or for a changed Design starts a new review at round one.
   In rounds two and three, call only reviewers who rejected or whose approval lapsed under "Review approvals" in "In every role".
   Do not call the document lens again. Other approvals stand.
   Give each reader the diff since its last review and its open findings. Give it any part of its scope not yet reviewed.
   After the plan passes, review again only if a later version adds, removes or changes a task's steps or scope.

   If a finding recurs or a reviewer answers `No progress`, find why the repair failed.
   Before another round, settle the disputed fact from its source or redesign the task within the spec's limits.
   Do not repeat a round unchanged.

5. **Finish when both approvals stand or after round three.** Do not edit an approved plan for optional improvements.
   If a blocker remains after round three, record what the tester or reviewer must check in code.
   Ask the architect in your plan task thread if a blocker makes the work impossible or if step 3 requires a decision.
   Wait for that decision before handoff.
   Report the final plan version and each lens's verdict, with the version it read.
