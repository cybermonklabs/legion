# Pi Legion architecture

`@sjawhar/pi-legion` is the Oh My Pi plugin a Legion pane loads beside `@sjawhar/pi-envoy`.
It turns a session into a Legion role (a root architect, a phase worker or the controller): it claims the session, gives it its role's skills and task agents, and, outside Legion's launcher, serves the `legion` tool.
Outside a Legion pane or the operator's controller it gives the session only Legion's own skills.
It reaches pi-envoy only through the interface `packages/pi-shared/ARCHITECTURE.md` describes, with the rules both plugins follow; claude-envoy runs the same Legion modules for Claude Code.
`AGENTS.md` has the rules, and `README.md` the install and the release.

## Parts

- The entry: the claims, the turn outcomes reported to the daemon, the stall watch and the role's skills.
  The daemon client, the claim boot, the phase ops and the phase reminder are pi-shared's.

- `agents/`: the one set of task agents Legion's prompts dispatch, for every install and launch; claude-envoy's build converts them for Claude Code.

- `preload/`: the Bun preload a microVM pod's worker shim names by path, so the agent's process is not dumpable before its own code runs and no command it runs can act as it through ptrace.
  The shim cannot set this itself, since an exec makes a process dumpable again.

## Invariants

- In a Legion session the entry exits, which the daemon sees as a failed launch, when no pi-envoy is loaded, the loaded one speaks another interface version, or the pre-split package is still installed: every role claims through pi-envoy.

- Outside Legion's launcher, the `legion` tool is a role's only agent-facing route to the daemon, the controller's grant-bearing actions included; operations that need a daemon grant mint it in-process.
  A task-bound completion goes directly to Dispatch, as described in `packages/pi-shared/ARCHITECTURE.md`.
  It answers only for a claimed role session or the claimed controller, so a `task` subagent cannot use it.

- A process that Legion's launcher runs, which `ENVOY_LAUNCHER_SOCKET` marks, gets no `legion` tool and no phase reminder, in every role.
  Its agent reaches the daemon through the `dispatch` and `legion controller` commands, and the launcher, not the plugin, tells the daemon of each end of a turn.
  The process keeps the rest: its claim, its Envoy role, its role's skills, its activity reports and the stall notice of a tool call that hangs.

- A Legion session's skills are its row of `packages/pi-shared/src/role-skills.json`, with no profile selection, and pi-shared's model-invocation policy applied.
  A custom role of the issue's plan takes the row of Legion's role of its step's type, which the daemon tells it in `LEGION_ROLE_TYPE`.
  The daemon marks a retrospective it generated so that the plugin adds `legion-retro` to its skill collection without adding it to other review workers.

- The controller works no checkout, so the daemon sends its default repository's skills with its registration, and the entry serves them beside its row.

- A prompt names a task agent only as `task(agent="<name>")` and a skill only as `skill://<name>`, the forms the daemon's boot gate checks (`skills/AGENTS.md`, "Links and names").

- The vendor base prompt trial is off unless `LEGION_VENDOR_BASE_TRIAL` names a trial file, and its prompt text lives only in the module that file names, which the operator mounts: this public repository holds none of it.
  Its arm is the issue key's, so every role of an issue and every subagent share one arm.
  A failed Dispatch read keeps the last assignee read for the issue, also in a subagent's worker thread, so an outage does not change the prompt that the runs of one process get.
  After a restart the newest decision in a session's record, that the issue takes part or that it has another assignee, stands for that read, for the session and for each subagent of its process (`tookPartInVendorBase`).
  The record does not name the person, so a trial for another person needs an `experiment` name of its own.
  In the vendor arm, a role that runs in a process of its own and has no record cannot tell until Dispatch answers.
  The read ends after 5 s, well before Oh My Pi ends the handler at 30 s, and a failed one is not repeated for 10 minutes where an assignee is known.
  It changes a run's blocks at `before_agent_start` and each request's system text at `before_provider_request`, so a turn Oh My Pi starts without preparing a run carries the same arm.
  Once a turn of a session ran on it or on an instruction trial, each later run without a trial returns the host's own prompt with `replaceSystemPromptPrefix`, since Oh My Pi otherwise keeps the prompt that a GPT-6.2 session first sent, also over a restart (`hasPreparedTrialPolicy`, `ranOnVendorBase`).
  The trial is over at its end time, or once its file is gone.
  A run that cannot tell whether the vendor base trial still applies, since it cannot read the issue key, the trial file, the module or, in the vendor arm with no decision on record, the assignee, asks for no change of the prompt.
  A session on a model whose requests Oh My Pi only appends to, such as GPT-6.2, then keeps the prompt that stands at its front, with a notice of the sections of the host's own prompt beside it.
  A Claude session runs on the host's own prompt until a run can tell again.

- A Task child's live instruction-trial lookup waits at most 1 s to choose its prompt.
  Only its root's authenticated roster can supply an arm.
  After the bound the child keeps its ordinary prompt, but a late positive answer records unverified ancestry without an issue or arm, once, at its first provider request or immediately if that request has gone out.
  No answer or a no-trial answer records nothing.
  The listener does not keep the worker alive, and shutdown, a session change or replacement of a run that sent no request closes it.

- A claimed role in the memory arm looks up Oh My Pi's enabled `reflect` tool before the first task reaches the model.
  The daemon carries the arm in the launch attributes, and the tool uses the session's configured memory bank.
  Oh My Pi records the attempt's outcome with the task.
  The plugin sends recalled text as conversation data while the session has the memory arm.

## Decisions

- The manifest declares no `omp.skills`, since Oh My Pi would then give every session every skill shipped here: `resources_discover` returns a private directory holding the row instead.

- The committed manifest declares no daemon API contract; the release writes one into `legion.daemonApiVersion` before it packs, so the boot gate refuses a plugin linked from a checkout.

- The entry tells the phase reminder that a turn started only at `agent_start`, since Oh My Pi emits `message_start` also when it stores a message without starting a run.
  Inbound messages and news start the reminder's count again when their `message_start` arrives, and the session's stop or a closed run's `agent_end` settles the reminder.

- The phase reminder runs for every claim the entry boots outside the launcher, an architect's as well as a phase worker's, and the entry wires its task read to the daemon (`POST /legion/v1/claims/task`).
  Sending its task again to an agent idle between turns is the plugin's job and not the daemon's, which keeps the record each answer comes from, so an architect that owes an open acceptance's owner step is asked from its own timer, as a phase worker is.

- A daemon-launched controller keeps pi-envoy's start-turn mark, which holds Envoy cards back from the session's first turn, while its claim runs.
  Outside the launcher the daemon sends the start message as a prompt, so the claim leaves the mark standing for up to 30 s after the controller topic's subscription.
  Beside the launcher the daemon sends that message through Envoy, so the claim clears the mark once the role claim and that subscription are done, before it reports ready; a card held meanwhile then starts a turn at pi-envoy's next check.

- Beside the launcher, a daemon-launched controller's claim runs after its `session_start` handler returns, not inside it.
  Oh My Pi answers the launcher's request for the conversation only once every `session_start` handler has ended, and Envoy's program beside the agent answers the controller topic's subscription only in that conversation: it waits 10 s for the conversation, then answers 503, so a subscription inside the handler waits for itself.
  Oh My Pi opens a stored conversation with `session_switch` before the process's first `session_start`, and answers the launcher only after both, so the claim of that `session_switch` is left to the `session_start` that follows.
  A claim that fails after the handler returned still ends the process with status 1, so the daemon launches it again.
  Outside the launcher the handler still waits for the claim, and each `session_switch` claims.

- The first main-loop request after a compaction, a restart or a hand-off reads the open goal of the root architect.
  If Oh My Pi compacts between tool calls, the next request in that same run gets the context.
  Oh My Pi writes a handoff compaction in the background, and its entry lands at the next turn boundary or when the session goes idle.
  During the handoff, each turn gets the context on its first request, a turn that an Envoy message starts among them, and the first request after the entry lands gets it again.
  A turn's later requests during the handoff get it again only after a new message joins the turn, such as an Envoy card steered into it.
  A retry reads the goal again because Oh My Pi rebuilds the request before the provider has answered.
  An ordinary wake does not get the context.
  The context links the selected plans and lists each open plan task with its state, worker activity and last movement.
  The context gives the architect the `read_goal_context` operation for any task or requirement lines that do not fit.

## Build and deploy

`scripts/pi-plugin-prepack.sh`, shared with the other Oh My Pi plugins, bundles the entry into `dist/legion.js` with pi-shared, contracts and envoy-client inlined, and stages the Legion skills the role rows name; the tarball also carries the pinned community skill packages whole.
The release workflow (`.github/workflows/release.yaml`) publishes it to npm and tags `pi-legion-v<version>`, on a version line of its own, and a `legion` release goes out only once both plugins it links are on npm.
The daemon's profile and the operator's controller machine install both plugins, and the worker image carries both (`README.md`, "Installing both into the daemon's profile").

The scenario parsers build against each selected checkout's Go metadata, not the module layout of the checkout that supplies their templates.
The shared Go import materializer under `scripts/e2e/lib` changes only parsed import literals in scratch copies, so old served builds keep their dependency pins and API-specific glue while canonical templates stay unchanged.
Ask-route overlays are selected from the checkout's declarations in the legacy API, shared core or extracted asks packages.
Each form owns its anchor adapter; a partial or mixed declaration set is refused rather than built against another form.

## Where to start

- `extensions/legion.ts`

- `src/tools.ts`

## Component notes

- `.dispatch/architecture/pi-legion.md` at the repository root: the Oh My Pi Legion plugin.

- `.dispatch/architecture/skill-scenario-rig.md` at the repository root: the skill-scenario rig (`scripts/skill-scenarios`) and the test helpers (`test`).

- `.dispatch/architecture/skills.md` at the repository root: the skill catalogs and their distribution.
