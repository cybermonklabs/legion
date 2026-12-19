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

- The live view's adapter (`src/agent-stream-tools.ts`) only maps Oh My Pi's records to lifecycle events of work: each child a `task` call starts and its progress and end, each background job a result names and its end, and the end of the session's process (`session_exit`).
  One function maps them (`noteWork` in `src/omp-jobs.ts`), for the session's own records and for a child's own file alike.
  pi-shared alone derives the state of that work from them (`@legion/pi-shared/agent-work`): each child's state and times, both counts of the children left out, and the status and end of each call that started work, which its own result decides only where it started none.
  A child's own page and its card read its calls from its file by those events and the same rules (`BranchCalls`), so a call, a `task` call included, reads alike in the session's rows and on a child's page.
  No record of a child written before its end undoes that end.

- The adapter reports a turn boundary only where Oh My Pi's records end a turn, never at a message a person or a card adds to a running turn, and pi-shared alone gives a call left with no result at a boundary `incomplete`.
  Oh My Pi's journal keeps no entry of a turn's end, and each call gets its result before its turn ends, so a call with none is one whose process ended first: the boundaries are the end of the session's process (`session_exit`), a take-up of the session while no turn of this process runs on it, and the session's turn going idle.

## Build and deploy

`scripts/pi-plugin-prepack.sh` packs both Oh My Pi plugins: for this one, the entry and the `dispatch` CLI bundled into `dist/` with every dependency but Oh My Pi's host packages, and this plugin's share of `skills/` (root `ARCHITECTURE.md`, "Skills, in `skills/`").
The release workflow (`.github/workflows/release.yaml`) points the manifest at the bundle in a tree it discards, packs, publishes to npm and tags `pi-envoy-v<version>`; nothing commits a version.
A session installs it with `omp plugin install @sjawhar/pi-envoy`, the worker image carries it, and this checkout's root `package.json` loads the source entry (`README.md`, "Published package").

## Where to start

- `extensions/envoy.ts`

- `src/registration-state.ts`

## Component notes

- `.dispatch/architecture/pi-envoy.md` at the repository root: the Oh My Pi Envoy plugin.
