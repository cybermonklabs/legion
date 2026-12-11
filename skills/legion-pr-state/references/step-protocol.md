# Step reports and agents

Read this before addressing a step agent, reading earlier reports, or completing a deployment-defined step.
The actual task and loaded tool determine which release features are available.
An indexed future rule does not enable its protocol.

## Actual recipients

1. Read `dispatch steps --issue <KEY>` for the task and run that needs the message.
2. Use its stored agent claim token as the suffix of `notifications.role.<claim-token>`.
3. Use `Legion addressing` for the architect's supplied topic.

Do not build a step recipient by replacing a role suffix.
`roleToken` identifies only a role's first agent.
A numbered agent, such as `implementer-2`, has its own claim, session and token.
The agent of a key can work another role after cross-role execution is enabled.
Its current role does not rename its token.
Send planner questions to the actual preceding planner agent when that step exists.

Send accepted review-thread IDs to the agent of the step that the task returns to.
Without a named return, use its latest applicable implementation step.
That includes an enabled owner implementation step.
Only the pull-request author's App can resolve the thread.
With no implementation step, keep the reply without pretending that another reviewer can resolve it.
The architect handles a resolution refusal through the existing person-ask procedure.

A finding's first line and a clear-defect report identify the writer's claim token.
A controller report about an agent identifies the target claim token, not only its issue and role.
Record questions and departures on the task thread. Send the decision link to the actual assigned recipient.

## Read every applicable preceding report

Read the issue, task, current plan and each preceding report that its task names.
A line `Step <j> (<role>) reported: <word> version <v>.` identifies the accepted handoff version.
Read that exact version with `dispatch handoff-read --issue <KEY> --phase <word> --version <v>`.
Do not replace several earlier reports with the role's newest unqualified handoff.
Read reports from your own earlier steps too.
A return's `Handoff:` identifies the failed report only when that step wrote a handoff.
A verdict and summary without a version are a stored completion, not a missing handoff.
Use `dispatch steps` for deployment roles' verdicts, summaries and runs.
The next task includes that summary after its reported verdict.
`Reason:` explains a return where one is present.

A tester reads the last preceding implementer report first when several precede it.
Retro reads every tester report.
Without a reviewer, the implementation agent updates the body's `Not proven / risk` after each tester step.
Write that body field only when the task has a pull request.
A retro or merger task can name `Task:` and `Steps:` without a `Step <i> of <n>` line.
A following step's `Handoff commit:` identifies the prior reported commit, including an enabled acceptance's reviewed commit.
No reported commit means no invented commit line.

## Handoffs and completion

Planning, implementing, testing and reviewing write their own required handoff first.
The tool selects the newest matching record written by the calling session, never another session's handoff.
A deployment-defined `step` writes no phase handoff.
Once that completion support is enabled, report `summary` and `verdict: pass|fail` with `handoff_complete`.
The tool reports the read commit as its contract specifies.
A missing verdict receives `STEP_VERDICT_REQUIRED`.
The ordinary built-in GitHub reviewer supplies its deciding review, not a phase verdict.
Owner/no-PR/fresh-acceptance verdict reviews require their separate enabled completion support.

Only a failure can name `return_to`, an earlier task-step place starting at 1.
`RETURN_TO_NEEDS_FAIL`, `INVALID_RETURN_TO` and `RETURN_REFUSED` record nothing.
Without a named target, failure returns to the first earlier implementation-type step.
With none, the supported no-implementation path stops for the owner's decision.
A testing-type step still needs its required check evidence. A verdict cannot manufacture a pass.

Read and obey a refusal instead of repeating an unchanged call.
`HANDOFF_NOT_THE_STEPS_WORKER` means another claim works that step. End the turn without completing.
Its worker fence retains no refusal under the call's key. It does not assign the step to you.
`HANDOFF_STALE_ENTRY` requires that entry's own task, work and completion, never the old report reused as new work.
With per-agent run records enabled, `HANDOFF_NOT_NEW` means one of that agent's runs already holds the record.
Before that support, it names the role row's earlier handoff. Write a new record for the actual assignment.
A merge-forward refusal completes nothing. Follow `skill://legion-pr-state/references/merge-the-base.md` at the resulting head.
Write a replacement handoff only where the phase writes one.
A merge-forward hold stops writes and old-head completion. It does not end your turn or your own background jobs.
For handoff-free step, merger or old pre-merge retro completions, a new commit starts a new refusal key.

## Update rounds

Each agent asked by a pod-update round answers for itself, including two agents of one role.
Read the round id, UTC end and reasons from that agent's request.
Do its five steps in order: preserve work, finish or stop own jobs, preserve evidence, answer, end the turn.
The request supplies the exact branch and the full preservation procedure.
A reviewer has no general no-commit exemption from preserving permitted cleanup.
A merger preserves its base merge. A fix or beside-step uses only its explicitly assigned branch.
Fix mode remains off until separately enabled.
Do not start new work. A named service does not delay the round and goes with the pod.
If an own job finishes after the answer, preserve its work and answer the same round again.
A normal round keeps the pod for unpushed work or a failed workspace read.
Breaking drift replaces it anyway. A retained volume is not permission to omit preservation.
After `ready_for_update`, end with `WAITING pod update round <round>`.
Keep awaiting-update behaviour and quiet handling of your own background work.
The round ends no phase. The same session resumes on the replacement pod.
