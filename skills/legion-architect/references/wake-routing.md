# Wake routing

Read this when a wake reaches you.
Your role prompt says what each notice is, who gets it and what to do on most of them: act on a wake with no row here as it says.
The rows hold only what the prompt does not give.
"Section N" is that section of `skill://legion-architect`.

| Wake | What to do |
| --- | --- |
| `owner-step` | Yours alone: your acceptance (`acceptance:owner`); accept as section 6 says. "An owner-step" in wake-routing-steps.md says when it comes again. |
| `design-approved` | Once every gated step is open (section 2), release the children. On a version a person's answer to an ask block wrote, start nothing. |
| `design-changes-requested` | Revise the document of the step whose `status` is `changes_requested` as the reason asks, then request approval again ("The armed gate" in `skill://legion-architect/references/design-gate.md`) and end your turn. A late one for an older version: answer its reason if the latest does not. |
| `phase-finished` | Read the results recorded against the issue's checks (`dispatch results --issue <issue>`), the pull request and its review; tell the working role of any gap. A departure in `plan.md` under `## Departures from the spec`: keep the plan while the Summary, requirements, checks, scope and settled decisions hold, else change the spec ("After approval" in design-gate.md). |
| A code defect on an issue with children | File and release a new child for the fix, a red check's included, never send it to the parent's implementer. After a tester fail or review changes request, tell that implementer to change no code until the daemon stops its phase. |
| A worker waiting on a child for a missing surface | Where that child stands under the worker's own issue, send no continuation message: the daemon brings the issue back. |
| `task-stopped`, `retro-held`, `plan-not-taken` | "The notices" in `skill://legion-architect/references/plan-changes.md`. |
| `basis-ended`, `basis-changes-requested`, `resting-root` | "The notices" in `skill://legion-architect/references/route.md`. |
| `pr-blocked` | `skill://legion-architect/references/capped-pull-request.md`. |
| `children-first` | Move an unreleased child that should not run now as your prompt says, then ask the person on the root when it should run. When they say to run it, put it back under its parent and release it; until they answer, sign off neither that parent nor any issue above it. |
| `awaiting-children` | Act only on the children: release them, run each open child to done or end it by your own status write under the rules in your prompt, or move an unreleased one out as for `children-first`. Start nothing for the parent's return: it goes back by itself once none is open. |
| `child-release-stalled` | Read the parent's record (`read_record`); release the parent first when the reason says so, then the child again. A parent that never records is a finding. |
| `child-not-recorded` | Set the child's repository (`dispatch issue-update --repo owner/name`) and release it again. A missing named App is a `dispatch ask` on the child's issue; release the child once it is installed. |
| `worker-died` | A phase worker: the issue is held; `retry_or_escalate` with `retry` for an agent or transient failure (its `reason` says what changed), `escalate` for an environmental one or a prompt too large for its pod. A child's own architect: the child is yours until it runs again; read its record and handoffs, and tell the role working its phase to send questions to you. Where `reason` says it failed at its acceptance, which only it is told: "A failing owner" in wake-routing-steps.md. |
| `worker-stalled` | The daemon relaunched or queued the turn, retries its relaunch, let a suspension already waiting for the claim run instead, or failed the claim. Judge from the reason whether the work needs your decision. A stop the runtime did not confirm, or one worker that stalls again and again, is a finding: open its ask yourself. A root architect's own stall takes the same two asks. |
| `worker-silent` | The daemon already sent the work again; start nothing. Where a suspension holds the agent, ask its holder to resume it ("An agent of your tree that needs an action" in operations.md). |
| `session-lost`, `session-forgotten` | Yours alone: the worker's session is gone and a fresh agent runs the role. Bring it up to date as "A lost session" in wake-routing-steps.md says. |
| `provider-errors` | "An agent of your tree that needs an action" in operations.md. |
| `worker-background-stalled` | Read the activity hold. For an adoption hold, check the holding claim named in the reason. End a hung job, or ask the controller to stop or retry the claim. |
| `held` | `reason: "escalated"`: the controller has it; start nothing. No `reason`: answer the `worker-died` that comes with it; only your `escalate` hands it to the controller. |
| `volume-near-full` | The issue volume stayed above its low mark after a cache sweep; read the issue and pod it names, then free or report the bytes as "A full issue volume" in wake-routing-steps.md says. |
| A reply on an ask you follow | Answer in its thread (`dispatch comment --reply-to <comment id>`) when it carries a question, a disagreement, a correction or a fact you lack. Under an approval request you must revise or hand back, `--reply-to-ask <ask id> --turn agent`, since a default reply gives the turn to the person. An approval or a settled answer draws no reply. Relay it to the responsible role. |
