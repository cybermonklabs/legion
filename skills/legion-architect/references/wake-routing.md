# Wake routing

Read this when a wake reaches you.
A wake about an issue reaches its own architect while it holds its role, else the nearest one above that does.
A `child-status` or `child-closed`, and a `worker-died` or `worker-stalled` about a child's own architect, reach the architect above the child.
A root architect's own stall takes the same two finding asks as a child's own architect's (`worker-stalled`).
Your prompt or its row describes each notice.
A `low` notice starts no turn: you read it at your next turn.
When a wake leaves an issue in `accepting` waiting on no child, run its last round.
"Section N" is that section of `skill://legion-architect`.
Where a row says to ask a person, a child's own architect asks the architect above it.

| Wake | What to do |
| --- | --- |
| `catch-up` | Start or resume from it as your role prompt says. Accept each issue its `accepting` names as waiting for you (section 6), a parent only after its last round. |
| `owner-step` | Yours alone: your acceptance (`acceptance:owner`); accept as section 6 says. "An owner-step" in wake-routing-steps.md says when it comes again. |
| `design-approved` | One gated step opened; `gatedSteps` in `read_record` says which. Once every step is `approved`, release the children (section 2). A task saying "this resume is your design-approved wake" is this wake. On a `handed_over` root, or a version a person's answer to a decision block wrote, start nothing. |
| `design-changes-requested` | Revise the document of the step whose `status` is `changes_requested` as the reason asks, then request approval again ("The armed gate" in `skill://legion-architect/references/design-gate.md`) and end your turn. A late one for an older version: answer its reason if the latest does not. |
| `carried-gate-opened` | Start and release nothing. |
| `resting-root` | A root rests on your approval: `change: opened` and `pending` are `low`; `ended`, `closed` and `left` are `med` (the root no longer holds your sign-off, close or retro). Move nothing of it; your role prompt gives the holds. |
| `phase-finished` | The next phase started, or `retro-held` came too. Your role prompt lists when it is `low`. Read `dispatch results`, the pull request and its review; tell the working role of any gap. A departure in `plan.md` under `## Departures from the spec`: keep the plan while the Summary, requirements, checks, scope and settled decisions hold, else change the spec ("After approval" in design-gate.md). When the step before `acceptance:owner` finishes, section 6 applies. A worker reporting no surface reaches the changed path: build one in this tree, then tell it to continue. |
| `retro-held`, `task-stopped`, `plan-not-taken` | Act as "The notices" in `skill://legion-architect/references/plan-changes.md` says; `retro-held` and `plan-not-taken` are `low`. |
| `pr-blocked` | Decide in this turn, as `skill://legion-architect/references/capped-pull-request.md` says. |
| `checks-red` | It is `low` when it names a `head` and no `hold` while a planner, implementer, tester, reviewer or merger works the issue's phase; at the `step` of a role the deployment defines it is `med`. Start nothing ("A conflicting head" in acceptance.md). |
| `review-stuck` | No review decides the round, or the approval is of other code: tell the reviewer on the notice's `topic` to approve the head or request changes; ask a person when it answers again with no review. GitHub will not merge the head (no `topic`): sort its `merge_state`, `not_passed` and the other fields as your role prompt says. |
| `pr-merged` | Merged, not closed: it is `low`. Start nothing. |
| `base-merged` | Stacked work's base merged: act as your prompt's acceptance part says. |
| `pr-closed-unmerged` | Decide whether the work reopens, restarts or ends, and give the reason. A phase worker makes the repository change. |
| `pull-request-missing` | Tell the implementer to open the pull request from the branch its `branch` names. |
| `child-status` | The daemon starts what runs. `change: todo`, `joined` and `started` are `low`. |
| `child-closed` | Section 2. File any new child it calls for as `skill://legion-architect/references/decomposition.md` says, and release it at once. |
| `children-first` | Release every child that should run. Move one that should not run now where your role prompt's `children-first` paragraph says. A `blocked_by` link up the parent chain: ask a person to remove it. |
| `child-release-stalled` | Read the parent's record (`read_record`). Release the issue `blocker` names, or the `parent` of a row with `parent_recorded: false`, then the child again. With `unrecorded-ancestor`, release the child again once `ancestor` records; releasing `ancestor` first stalls the same way. A parent that never records is a finding. |
| `child-not-recorded` | Set the child's repository (`dispatch issue-update --repo owner/name`) and release it again. A missing named App is a `dispatch ask` on the child's issue; release the child once it is installed. |
| `worker-died` | A phase worker: the issue is held; `retry_or_escalate` with `retry` for an agent or transient failure (its `reason` says what changed), `escalate` for an environmental one or a prompt too large for its pod. A child's own architect: the child is yours until it runs again; read its record and handoffs, and tell the role working its phase to send questions to you. Where it carries `owner_restart`, it failed at its acceptance, which only it is told: "A failing owner" in wake-routing-steps.md. A finished role: nothing is held; read its handoff. |
| `worker-stalled` | Judge from its `end`, `stop` and `launch_failures` whether the work needs your decision. A stop the runtime did not confirm (`stop: unconfirmed`), or one worker that stalls again and again, is a finding: open its ask yourself. |
| `worker-silent` | The daemon already sent the work again; start nothing. Where a suspension holds the agent, ask its holder to resume it ("An agent of your tree that needs an action" in operations.md). |
| `session-lost`, `session-forgotten` | Yours alone: the worker's session is gone and a fresh agent runs the role. Bring it up to date as "A lost session" in wake-routing-steps.md says. |
| `provider-errors` | "An agent of your tree that needs an action" in operations.md. |
| `worker-background-stalled` | Read the activity hold. When it names `adopting`, `claim` waits on background work reported by `holder`. End a hung job, or ask the controller to stop or retry the claim. |
| `held` | No `reason`: answer the `worker-died` that comes with it. Only your `escalate` hands it to the controller. `reason: "escalated"`: the controller has it; start nothing; with `hold: escalation` it is `low`. |
| `message-refused` | Post what a person still needs yourself. Where Dispatch refused the status itself, ask a person to set it. |
| `status-reasserted` | Ask a person when the status write the daemon set back reads as a wish to stop the tree. |
| `volume-near-full` | Read the issue and the pod that `volume.podUid` names, then act as "A full issue volume" in wake-routing-steps.md says. |
| A reply on an ask you follow | Answer in its thread (`dispatch comment --reply-to <comment id>`) when it carries a question, a disagreement, a correction or a fact you lack. Under an approval request you must revise or hand back, `--reply-to-ask <ask id> --turn agent`, since a default reply gives the turn to the person. An approval or a settled answer draws no reply. Relay it to the responsible role. |
