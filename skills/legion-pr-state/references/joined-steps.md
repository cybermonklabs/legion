# Joined tester and reviewer

Read this before proposing a join or handling an enabled joined round.

## Release boundary

Public registration and project-default loading currently refuse every `+` join.
The serial default remains `planner implementer tester reviewer acceptance:owner`.
Do not change that default or its refusal through an instruction edit.
Internal seeded joins do not prove public availability.
Runs that started with serial steps retain that order, including older tasks with no `Steps:` line.

After the separate enabling release, the default becomes `planner implementer tester+reviewer acceptance:owner`.
The procedures below apply to a task that the enabled runtime actually assigns as a join.
They do not authorize a role to start another worker.

## Shape and identities

A join uses a no-space `+`: `tester+reviewer` or `reviewer+tester`.
No other joined roles are supported by this design.
The two steps keep their places, roles, agents, reports and completion phases.
The issue stands in the first step's phase. `tester+reviewer` therefore stands in `testing`.
Each task still names its own `Phase:` and `test` or `review` handoff word.
Each `phase-finished` notice names that step's phase, not the standing phase of the issue.

Numbered agents retain their own claims and sessions.
Use the claim token of the assigned run, not a role-derived topic.
Cross-role key execution follows `skill://legion-plan-review/references/plan-registration.md`, not an inferred shared session.
An incremental release can refuse two joined steps with the same key until sequential execution on one agent exists.
That is not a permanent same-key prohibition. Do not remove the refusal before its serialization code exists.

## The shared head and evidence

1. Read the common head that the task assigns.
2. The tester tests and records that head. It never substitutes an unassessed newer head.
3. The reviewer starts immediately on that same head, in its private clone.
   It does not wait for the tester's pass or adopt the tester's working copy.
4. Each role completes only its own step.
   The joined runtime waits for both reports at the current head before advancing.
   A tester report at another head restarts that step instead of proving this join.

With a serial preceding tester, the reviewer still requires its qualifying evidence or decides the missing checks itself.
With a joined tester, a check only the tester records does not hold reviewer approval.
The architect reads that tester evidence before acceptance.
The reviewer still checks its own requirements, required CI and applicable approval conditions.
Independent cleanup and result qualification remain in `skill://legion-pr-state/references/check-results.md`.
A join does not make implementation-author evidence independent.

## Failures and notices

After both reports, any failure produces one combined return.
The return includes the tester verdict and review. It selects the earliest required target, including `return_to`.
Counts use the standing-phase/target-phase pair, such as `testing` to `implementing`.
Only a request for changes counts a review round. A tester failure alone does not.

The architect receives the finished notices together after both reports.
A `review-stuck` notice or an approved blocked head can therefore occur while the issue stands in `testing`.
Read the round's record. No further action is needed only when that record shows the review round ended.
Do not infer a completed round from its phase name.
