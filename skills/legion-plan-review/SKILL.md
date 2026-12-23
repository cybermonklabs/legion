---
name: legion-plan-review
description: "Use when a finished plan, or a later version that changes a task's steps or scope, needs review before approval, registration or handoff to the roles that build it."
---

# Plan review

Find faults that would prevent or delay the work in a finished plan.
Run independent reviews together. Resolve each finding or send it to the architect as step 3 directs.

**Done when:**
- Both `plan-reviewer` calls and every lens that raised a finding have read the current steps and scope.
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
   | The document | `skill://ce-doc-review` with `mode:non-interactive` and its copy's path | Its own copy of the plan. The skill selects its own reviewers. |
   | The goal and each requirement | `task(agent="plan-reviewer")` | The plan version, the agreed spec and its Verification document. Identify the owner's task block. Exclude that task from review and check that each other task block names it as `parent`. |
   | The architecture | `task(agent="plan-reviewer")`, for architecture alone | The plan, the spec's Design and the implementations and guides it cites. Give the components' `ARCHITECTURE.md` files and the relevant parts of the project's product description. |
   | The feedback loop | `task(agent="fresh-reader")`. Copy the four questions and finding criteria from `skill://legion-fast-feedback` (`skill://legion-fast-feedback/references/plan-review.md`) into the brief. Do not ask this reader to load skills that require a shell. | The plan and the measured durations of the repository's CI and each named check. |

   Ask the architecture lens to:

   - Check the idioms of the language and framework.
     Flag dependency cycles and new code in an already oversized package.
   - Compare the changed files of open pull requests with the files the parallel tasks will edit. Flag edits that would conflict.
   - Count the extra merge-train runs that splitting a pull request would require.
     Plan parts can share a pull request.

   Resolve those conflicts or separate the conflicting edits before the planned parallel work starts.

   Ask each reader to look in the plan and the rules it rests on for two agent-written rules that together make a step impossible.
   Ask which rule to change.
   For example, a 45-minute hold cannot cover an 80-minute job.

   Use `wait` for each result.
   Restart a call that returned an error: it yielded no answer.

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

   If a finding recurs after a repair or `plan-reviewer` answers `No progress`, read `skill://legion-plan-review/references/stalled-review.md`.
   Read it also if a reviewer keeps a blocker after you cite the source for the disputed claim.
   Send the architect only a dispute from that reference or a question from step 3.
   Keep reviewing until the pass criteria hold. The number of rounds does not end a plan review.

5. **Report the result.** Complete only when the conditions under **Done when** hold.
   In your completion report, give each lens's verdict and the version that lens read.
