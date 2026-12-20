# Pi Envoy architecture

`@sjawhar/pi-envoy` is the Oh My Pi plugin every session loads: the Envoy tools, delivery of the session's messages from the Envoy listener, the `dispatch` command, and the Dispatch context it adds to model requests.
A Legion pane also loads `@sjawhar/pi-legion`, which reaches this plugin only through the interface `packages/pi-shared/ARCHITECTURE.md` describes, with the rules both plugins follow.
claude-envoy is the same design for Claude Code.
`AGENTS.md` has the rules for working here, and `README.md` how each part behaves.

## Parts

- The extension: the session's registration and role state at the listener, inbound delivery, a person's turns from Dispatch, and the model-request context.
  It publishes the plugin interface from its factory.

- The `dispatch` command: a second bundle of `@legion/envoy-client`'s CLI, on the session's `PATH`.
  The extension registers no Dispatch tool, so every host reaches Dispatch through one executor.

## Invariants

- Registration and role state change only inside `src/registration-state.ts`: through its two serial queues, reconcile passes and role moves, or through a named operation it makes on purpose outside any queue, such as `refreshRegistration`.
  Each queued step goes through a handle that refuses it past the deadline or once its session is no longer open, so a pass the host left writes nothing.

- The session receives only from its durable consumer's relay subject, and answers `done` only once the host wrote the frame or skipped it on purpose.
  So a frame a stop or crash cut off comes back, and the session file's delivery ledger drops a repeat.

- These steps are claude-envoy's too, so a fix lands in both: inbound renders only through `renderInbound`, a person's Send or Aside becomes the user's turn only through `acceptUserTurn`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.

- A card reaches the session as an aside that triggers a turn, never as a steer:
  a steer joins the queue a person's typed message waits in, which releases one per step, so cards would pile up ahead of the person.
  The exceptions are a startup-phase card (`src/card-wake.ts`) and an inert card, a steer handed only to a settled host (`src/unwritten-frames.ts`).

- A `task` subagent registers no session, since it would heartbeat a row for the life of its parent's process.
  Its reply address is its parent's, found among the sessions each top-level instance publishes (`src/envoy-session.ts`), and never an unrelated session's.

- A Legion controller is told every event delivered to it; a person's Dispatch message is first checked against Dispatch's stored copy.

- The live view's adapter only maps Oh My Pi's facts to lifecycle events of work, the start, progress and end of a child or a background job, the start of a child's own file, the end of a process and the host's list of the jobs it runs at a take-up, with one mapping (`noteWork`) for the session's own records and a child's own file alike, and pi-shared alone derives the state of that work and the status of each call that started it from those events.
  So a call, a `task` call included, reads alike in the session's rows, on a child's page and on its card.
  A child's own file maps onto the session's one work under that child's scope, since a subagent can call `task` too and only its own file records the children it starts: so its children are listed, ordered and counted with the session's, and its file's process end reaches only the work below it.
  That file's first record is the child's start where no event of this process gave one, since once the parent's `task` call has returned no record of the parent's says when a background child began.
  That file is read as it grows while its child runs or while work its records started has no end, since Oh My Pi writes the end of that work there whether or not the session records more progress.
  The end of the run a child's `task` call began ends all the work the child's own records started too, since Oh My Pi reaps every job a subagent owns as that run ends; a later run of a subagent it keeps alive reaps none, so the end of such a run ends only the subagent.
  No record of a child written before its end undoes that end, and no start or end is worked out from a run time a record gives.

- What this Oh My Pi process sees happen is recorded as it happens, once for the module (`src/omp-live-runs.ts`), since the release binds the extension anew for each session it runs, a subagent's included, and a subagent's hooks reach only its own binding.
  A subagent's runs start at its `agent_start` and end at its `agent_end`, its first run being the one its `before_agent_start` gives the reason `prompt`, and a stop that waits on its background work ends no run.
  A subagent the release runs in a worker thread reports only through the lifecycle frames on its parent's bus, which carry no time, so each frame is dated as it arrives; a frame of no known shape changes nothing, and a dropped one leaves the files to decide.
  A child whose runs this process's events give takes no start from a record, and an end only where its events have none yet, so one run has one source.
  A session's facts are kept from its `session_start` or `session_switch`, the start of that serving, outside its view's ring, so a heal of its id or a prune of its ring keeps them; they go when the host no longer serves the session and its ring goes, or when its binding stops, and a child's when the session's work forgets it.
  At a take-up, the work no event of the serving saw start, neither its call nor a run of it or of a child above it, and that the host's list leaves out, ended with the earlier process; nothing the serving saw start is ended by it.
  A move away with `/new` or `/resume` ends the work of the session left, since the release cancels every job the session owns first.

- The adapter reports a turn boundary only where Oh My Pi itself ends a turn, never at a message a person or a card adds to a running turn, and pi-shared alone gives a call left with no result at a boundary `incomplete`.
  Oh My Pi's journal keeps no entry of a turn's end, and each call gets its result before its turn ends, so a call with none is one whose run or process stopped first.
  The boundaries are therefore Oh My Pi's own end of a turn, the end of the session's process, and a take-up of the session while no turn of this process runs on it; at such a take-up every turn of the records read has ended, so that boundary stands at the newest place the ring holds.

## Build and deploy

`scripts/pi-plugin-prepack.sh` packs both Oh My Pi plugins: for this one, the entry and the `dispatch` CLI bundled into `dist/` with every dependency but Oh My Pi's host packages, and this plugin's share of `skills/` (root `ARCHITECTURE.md`, "Skills, in `skills/`").
The release workflow (`.github/workflows/release.yaml`) points the manifest at the bundle in a tree it discards, packs, publishes to npm and tags `pi-envoy-v<version>`; nothing commits a version.
A session installs it with `omp plugin install @sjawhar/pi-envoy`, the worker image carries it, and this checkout's root `package.json` loads the source entry (`README.md`, "Published package").

## Where to start

- `extensions/envoy.ts`

- `src/registration-state.ts`

## Component notes

- `.dispatch/architecture/pi-envoy.md` at the repository root: the Oh My Pi Envoy plugin.
