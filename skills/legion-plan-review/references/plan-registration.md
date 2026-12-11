# Plan registration

Read this before registering a plan, answering a refusal, or handling a `default` or `owner-alone` assignment.

## Registration and current limits

1. Read `read_record` for the issue's assignment and current plan.
2. Write executable `plan_task` blocks in that issue's Dispatch `plan.md`.
   A planner's blocks beneath an executable task guide its steps. Legion does not execute those elements.
   Put skills and documents in each task's `Skills:` and `Docs:` lines.
3. Register the exact document version with `register_plan`.
   Give a root's plan before its gate opens. Give a child's plan before `release_children`.
   The answer identifies the accepted plan, steps and running act. A refusal records nothing.
4. Correct every reported cause before registering another version.
   Legion bounds each kind's listed reasons and counts the rest. An omitted cause is not permission.

The current release takes one executable task with an `implementer` step.
Each role occurs at most once. The implementer precedes tester, reviewer and `acceptance:owner`.
Deployment implementation steps precede the built-in implementer.
A step can name a role listed in `Legion addressing`, including a deployment role.
A deployment role runs in phase `step`, whatever its type. Its prompt specifies the checks it performs.
A testing-type step follows the check-state decision rule, not a verdict substituted for missing evidence.
An omitted `steps` uses the project's defaults: `planner implementer tester reviewer acceptance:owner`.
A task with no acceptance step enters no `accepting` phase.
Legion supplies retro and merger. Do not list either as a plan step.
The last step starts them together. An older run can retain retro before merge.
With no reviewer or acceptance step, a `ci_check` holds merging only if the base requires it.
That exception excludes fix-taking tasks, whose pre-retro CI hold remains.
Fix mode remains off until separately enabled.
Missing Verification or no before-merge checks creates no acceptance step.
Add `acceptance:owner` when the owner must supply that reading.
For a root whose code comes only through children, an empty-commit PR requires an actual implementation step.
Do not invent that step or PR for a no-implementation task.

Registration and project-default loading retain the same refusals.
These include multiple tasks, `needs`, task `owner`, executable parts, repeated roles and unsupported ordering.
They also include a missing implementer, an unkeyed acceptance, and `owner` on a role other than acceptance.
Fresh acceptance launches remain disabled. General owner steps and owner-alone remain refused.
Every `+` join remains refused. Do not enable these features through prose, flags or a fixture.
Preserve the existing `acceptance:owner` path.

## Keys and actual agents

Write `role:key`, for example `planner:a implementer:a tester reviewer`.
Keys start with a lowercase letter and contain lowercase letters, digits and hyphens, at most 32 bytes.
Currently acceptance takes only `owner`. Other roles take no key or a key other than `owner`.
An attesting tester or reviewer must not use any implementation step's key for the task it judges.
The architect enforces this independence. A parser's acceptance does not prove it.

A key retains its earlier agent name across versions. Another agent cannot take that retained name.
For example, changing `implementer tester:a reviewer` to `implementer:a tester reviewer` can receive `PLAN_REFUSED`.
Read the refusal and stored assignment. Do not rename an existing claim to evade it.
Numbered agents, such as `implementer-2`, have distinct claims, sessions and tokens.
After numbered-name assignment is enabled, a collision gives a new agent the first free `<role>-<n>` name from 2.
That collision alone then causes no `PLAN_REFUSED`.
For example, over `implementer:a tester:a reviewer`, `implementer tester:a reviewer` keeps `implementer` for key `a`.
The fresh implementer becomes `implementer-2`. Do not confuse this later behaviour with the earlier refused-version example.
Address the actual agent through the run's stored claim token, not a token inferred from its role.
Read `skill://legion-pr-state/references/step-protocol.md` before addressing an agent or reading its reports.

Cross-role session execution remains conditional on its implementation reaching the release.
Until then, stored key identity does not establish a shared session across roles.
After cross-role execution is enabled, one key identifies one agent, claim and session across roles.
Each step still uses its own role's prompt and GitHub App.
A step without a key gets its own agent. A return finds that step's existing agent.
If a keyed session is lost, its enabled recovery starts fresh on the same claim and tells the architect.
Do not reproduce the obsolete permanent cross-role-key refusal after that cutover.

## Default and owner-alone assignments

Read the `plan` value of the recorded assignment. Do not infer the group from the task's steps.
A recorded `default` assignment takes no architect plan, apart from text-only changes to its running task `default`.
Other registrations and stops receive `PLAN_NOT_TAKEN`, including repeated calls.
A `plan-not-taken` notice names ignored versions and the group. It is not a request to register again.

Owner-alone is staged, not enabled by this reference.
When its assignment and execution are enabled, give an `owner-alone` issue no plan.
Legion refuses or does not take the owner's plan, with `PLAN_NOT_TAKEN`.
The issue runs one task `default` with one step `implementer:owner`.
Its own architect performs that step in its own session. It writes, commits, pushes and opens the pull request itself.
Legion starts no planner, implementer, tester or reviewer worker for that task.
The owner then performs its retro in that same session, with its plan rating.
Legion's merger and production check remain responsible for their ordinary work.
Repository-required approvals still hold the merge.

An enabled owner-alone assignment also refuses `stop_task` and repeated registrations without changing anything.
Its sole plan exception changes only the text of the running task `default`.
The first step ignores plans supplied before the recorded assignment, including a child's unreleased plan.
A later version cannot restart a stopped task through that text-only exception.
Restart an eligible stopped child through `backlog`, then `rerun_child`, not a substitute explicit owner-keyed plan.
The rerun retains the assigned group's one owner step.
Read `skill://legion-plan-review/references/owner-steps.md` before doing an enabled owner step or owner retro.

## Refusals and later versions

Read `skill://legion-plan-review/references/task-lifecycle.md` before changing, stopping or restarting a task.
Read `skill://legion-plan-review/references/plan-roles.md` before defining or changing a role.
Read `skill://legion-pr-state/references/joined-steps.md` before proposing a join or handling an enabled joined round.

An undefined role is invalid, not a promise of future support.
A removed deployment role stops its task. Change the plan, or restore the role and use the permitted restart.
`PLAN_REFUSED` covers a changed running task and the reserved-name cases that the current assignment implementation refuses.
Stop a task before changing more than its permitted text. A done task receives `TASK_DONE`.
Keep the same plan document. An older version receives `PLAN_VERSION_OLD`.
A repeated current version is answered as taken. A missing version receives `VERSION_NOT_IN_DISPATCH`.
Use Markdown, not stored-file bytes (`PLAN_VERSION_STORED_FILE`).
`ARTIFACT_NOT_ON_ISSUE`, `ISSUE_OUTSIDE_TREE` and `ISSUE_ALREADY_RELEASED` identify ownership or release mistakes.
`PLAN_STALE_GENERATION` requires a fresh record read before resubmission.
`TREE_LINGERING` takes no plan, including the version formerly in force.
No refusal authorizes a workflow or protocol change.
