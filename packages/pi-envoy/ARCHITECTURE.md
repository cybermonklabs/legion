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
  Registration and delivery state belong to the open session, which may change during any `await`.
  In a reconcile pass or a branch that spends a person's delivery attempt, read `sessionOpen` again after each `await` (`src/registration-state.ts`).
  Every registration goes through the extension's one `registrationLane` (`packages/envoy-client/ARCHITECTURE.md`).
  A pass's registration is checked against its pass each time it is sent, so a pass that may no longer act sends nothing.
  Each pass and its inbound-open state belong to the lane's visit, not the session id, so leaving and returning to an id reopens its relay and cannot revive an old pass.
  A subscribe tool owns its visit's topics and registration answer; only state-only callers can move to another visit.
  A tool follows its new topics at the call, tagged with its visit until a registration of that visit carrying them is accepted; the session-id change undoes every tagged topic in the same synchronous step, before the next visit's first registration reads the followed set.
  The session file's record of followed topics leaves out a tagged topic until its tag ends, so returning to a session cannot restore one.

- The session receives only from its durable consumer's relay subject, and answers `done` only once the host wrote the frame or skipped it on purpose.
  So a frame a stop or crash cut off comes back, and the session file's delivery ledger drops a repeat.

- Where Oh My Pi writes a resume record at each compaction, it copies into the record every entry before the cut of a `custom` or `custom_message` type no carry rule names, and once the plugin registers a session reducer, a resumed session's hooks read from the newest compaction on; no reader is handed those copies, which the host keeps only to build the next record.
  So the extension declares, once per process from the copy that registered its reducers (`declareSessionReducers` in `packages/pi-shared/src/session-reducers.ts`), the carry rule `none` for each kind it writes or once wrote, and the record holds none of the thousands of entries a long session writes.
  The plugin registers its reducers only on a host whose `sessionReducerReads` is 1 or more, which says that the host's own readers take a session read from its newest compaction on too.
  There every reader of those kinds reads a reducer, whose state the record stores, the turn-end stale-ask check included: its reducer keeps the newest valid ledger of each session (`pi-envoy.stale-asks` in `src/stale-ask-ledgers.ts`).
  The live view's to-do list, which the host's own `todo` entries hold, is read the same way (`pi-envoy.todo-plan` in `src/agent-stream-work.ts`): its reducer keeps the branch's newest list whole, and leaves one that is too long out of a record rather than shorten it.
  On any other host with carry rules, the plugin keeps full-history admission, so no reader takes a copy either.
  A new kind joins `ENVOY_UNCARRIED` (`src/session-reducers.ts`), the list the extension declares beside `MESSAGE_TAKEN_ENTRY`, and its readers read a session reducer: a raw read of a resumed session's entries stops at the host's history fence.

- These steps are claude-envoy's too, so a fix lands in both: inbound renders only through `renderInbound`, a person's Send or Aside becomes the user's turn only through `acceptUserTurn`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.

- A card reaches the session as an aside that triggers a turn, never as a steer:
  a steer joins the queue a person's typed message waits in, which releases one per step, so cards would pile up ahead of the person.
  The exceptions are a startup-phase card (`src/card-wake.ts`) and an inert card, a steer handed only to a settled host (`src/unwritten-frames.ts`).

- A `task` subagent's private address is an exact subject on its parent's consumer, so broker-bound pods do not need a new token or connection.
  The plugin advertises it only after the listener confirms support and accepts the subject.
  The host's roster or transcript ancestry identifies the owning relay.
  Worker-thread subagents use the main thread's relay through a process-local channel.
  The parent can revive a parked child to deliver a reply.
  A revived child's dedupe starts empty, so the parent's ledger records each direct message a child took: the parent drops a copy it holds before any revive, and a restart does not tell it to the parent.
  The parent also routes ordinary topics to the main-thread conversations that follow them.
  Subagent interests are not restored as the parent's on resume, except private addresses, which are held until their subagent comes back or their waiting mail is told.

- While the parent's registration holds a private address, an agent's message for it ends in the subagent's conversation or in its parent's, never in a silent `done` (`src/ended-subagent-mail.ts`).
  Only a subagent that cannot be woken, or that ended, loses its address: one that is attached and slow to write keeps it, because a worker thread at work writes later than the parent waits.
  A subagent that is attached again takes its address back at once, with the mail its parent has not been told; only a card already handed to the parent stays the parent's.
  The address is released only after a quiet time, within one unbroken connection, that is longer than the listener's longest wait before it sends a refused message again, because an edge listener has few messages out at once and a release drops those still behind them.

- A Legion controller is told every event delivered to its conversation; a person's Dispatch post to it is first checked against Dispatch's stored copy.

- Every path that runs per model request, per watch or per history page follows pi-shared's read-once rule (`packages/pi-shared/ARCHITECTURE.md`): a typed turn's tag and a card's details are read once per process, and the projection of a card names the entry it wraps (`STORED_SOURCE`), so its readers share that read.
  A model request's card ages and a history page's turn origins read their session reducers, which fold only the entries the session gained since the last read: the host's own fold, or, on a host without session reducers, `readReducer`'s fallback fold (`packages/pi-shared/src/session-reducers.ts`).
  A history page's handled deliveries and history start are walked only over the entries the session gained since the last walk (pi-shared's grown fold).
  Before a main-loop request reads its card times, a host without session reducers has that reducer's fallback fold advanced over what the session gained in slices that yield the event loop, one request after another so each still decides in the order it came (`readReducersAhead`): the first request after a resume would otherwise fold every entry of a long session in one block.
  A request whose host moved to another session while it waited on that walk writes nothing into the session the host moved to.

- The agent stream's history source hands the same array of the active branch's messages, and only appends to it, while the branch only grows at its tip, as the publisher's page index needs; a branch move, a cut, or a runtime note that goes after a message it names hands a new array.
  The first watch's projection of the branch is made as the stream's walk of the whole transcript reads it, so the walk's slices of the event loop hold its work too.

- The bundle loads on our pinned fork and on upstream Oh My Pi, each of which refuses a whole extension for one statically imported name its module lacks, and upstream also for a dynamically imported `@oh-my-pi/pi-tui/` subpath it does not serve.
  So the message renderer returns rows drawn at a width, the one form both hosts take, and imports nothing from `@oh-my-pi/pi-tui` statically; the pack check (`scripts/pack-check.sh`) holds the packed bundle to what upstream serves (`scripts/host-exports.json`), and the `*-omp` suites load the extension in the fork `.omp-pin` names.

- On Linux, at load, before Oh My Pi takes the snapshot of `process.env` it builds every command's and every service's environment from, the extension sets `OMP_SERVICE_REQUESTER` to name its own process, `<boot id>:<pid>:<start ticks>`, over any inherited value (`src/service-requester.ts`).
  agent-secrets-helper signs a service under Oh My Pi's service broker as the session of the process that value names, so the services this process asks for name it rather than a value it inherited (its limits: `packages/envoy/cmd/cipher/README.md`, `register`); where `/proc` cannot name it the value is empty, which the helper refuses.

## Build and deploy

`scripts/pi-plugin-prepack.sh` packs the Oh My Pi plugins: for this one, the entry and the `dispatch` CLI bundled into `dist/` with every dependency but Oh My Pi's host packages, and the skills of `skills/` it ships (root `ARCHITECTURE.md`, "Skills, in `skills/`").
The release workflow (`.github/workflows/release.yaml`) points the manifest at the bundle in a tree it discards, packs, publishes to npm and tags `pi-envoy-v<version>`; nothing commits a version.
A session installs it with `omp plugin install @sjawhar/pi-envoy`, the worker image carries it, and this checkout's root `package.json` loads the source entry (`README.md`, "Published package").

## Where to start

- `extensions/envoy.ts`

- `src/registration-state.ts`

## Component notes

- `.dispatch/architecture/pi-envoy.md` at the repository root: the Oh My Pi Envoy plugin.
