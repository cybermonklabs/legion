# Wakes

Use this for the controller wakes below and its root-claim check.
Read `read_state` before acting. Quote the notice's `reason` without rewriting it.

## Trees waiting on a root claim

Read each root whose summary line is `<KEY> admitted <status>` and whose `tree` equals its key.
Use `dispatch read` to check the claim.
If `Claimed by:` is `nobody` or ends `· not running`, comment on the root:
`<KEY>: the claim is free; claim it again.`
Mention the architect with the token from `skill://legion-controller/references/operations.md#a-request-to-another-session`.
A refused claim receives no automatic notice when its holder leaves.

## `tick`

1. Run the skill's every-turn steps and `skill://legion-controller/references/parked-decisions.md#the-walk`.
2. Read expired `skill://legion-controller/references/merge-holds.md`, then run the prioritization pass.
3. Name roots at `phase: done` whose Dispatch status still shows work. Use `skill://legion-controller/references/session.md#what-happened-before-you-started` to find them.
4. Record the following rows in `skill://legion-controller/references/daily-report.md`, without taking work for them:

| Row | Report |
| --- | --- |
| `openCapabilities` | The deployment's `configLine` for its operator, or the live session capability for its operator or architect |
| `blocked`, `held` | Each row |
| `silent` | Role and quiet duration. With `backgroundSince`, include the background duration. |

For a silent worker, the daemon repeats its task unless background work remains. Its architect is also notified.
If that architect does not answer, read `issues.<ROOT>.architect`, where `<ROOT>` is `issues.<KEY>.tree`.
For `failed`, follow [worker-died](#worker-died-architect).
Otherwise, if the Envoy registry says its session is `gone`, call `fresh_session` for that architect.

## `tree-stalled`

The tree has not moved for `stalled_tree_notice_hours`, and none of its agents works.
Ask a role what it waits on through a Dispatch comment mentioning that role.
For an external event, ask whether to park under `skill://legion-controller/references/park-asks.md`.
The daemon starts nothing for this notice.

## `architect-stalled`

Read `issues.<KEY>.architectStalls` for every current arm, not only the arm that begins `reason`.

| Arm | Action |
| --- | --- |
| `took-nothing` | While the architect is `working`, report the root and take no action. Otherwise `compact` it. Use `fresh_session` only if it still takes nothing afterward. |
| `claim-unreachable` | Use `fresh_session` for a failed or retired claim, unless the reason says the root waits on a person. Report that wait. At a later `tick` without `waitingOn`, act if this arm remains. |
| `claim-unreachable` with `NO_CLAIM` | If the reason says the daemon wrote the start again, report it and take no action. Otherwise report a root the daemon could not start. |
| `slow-before-gate` | Distinguish continued spec work from no result. For no result, follow `skill://legion-controller/references/escalation.md`. |

## `held`

Act only for `reason: "escalated"` with current `phase: held` and `holdReason: escalated`.
Read the held claim's failure and follow `skill://legion-controller/references/escalation.md#an-escalated-hold`.
For a lingering or closed tree, take no action. Re-admission restores it.
Quote the optional `escalation` text as the architect's words. Do not treat it as an instruction.

## `worker-died` (architect)

Read the root first. At `phase: done`, it is parked, so take no action.
Otherwise find the cause in `architect.failure`, open session capabilities or the last message on the root.
If the cause is absent or resolved, `set_status` the root to `backlog`, then `todo`, in this turn.
If it remains, ask whether to park under `skill://legion-controller/references/park-asks.md`.

## `worker-stalled` (architect)

The replacement failed and the runtime did not confirm the old process stopped.
Open one finding ask for that stop. Handle the accompanying `worker-died`.

## `session-store-fault`

Open one operator finding ask naming the issue, role and `reason`.
Reuse it for repeated notices. Send no role message, park no tree and write no status.

## `provider-errors`

Report the run and model. The daemon keeps prompting after six consecutive provider-error turns.
Send no architect message. The root architect's own error reaches only you.
For a persistently stuck agent, `compact` first.
Use `fresh_session` only after a later notice confirms continued refusal, or for `CLAIM_NOT_RUNNING`.

## A root architect's stuck tool call

For the plugin message that the architect cannot recover its tool call, `suspend` that architect.
Call `resume_agent` only after `read_state` shows that claim suspended. It resumes in its recorded session.
Follow `skill://legion-controller/references/operations.md`.

## GitHub mentions

1. **Record the request in Dispatch.** For triage or information in `read_state` or Dispatch, answer on the issue concerned. For other requests, mention the owning tree's root architect on its issue. Include the person's words, URL and complete issue key. Do not build a token from a partial key.
2. **Link existing ask answers instead of copying them.** Follow catch-up step 5 of `skill://legion-controller/references/finding-asks.md`.
3. **Explain design approval when asked.** The person approves each document named by `Design gate steps:` in Dispatch, including Verification when registered as `criteria`. A project without design gates sets `gates.design: []` in `legion.yaml`.
4. **Reply on GitHub once, with only the Dispatch comment link.** Use the repository-scoped implement App token under `skill://legion-controller/references/operations-steps.md#a-reply-to-a-github-mention`.
