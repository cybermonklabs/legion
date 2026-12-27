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
  Every registration goes through the extension's one `registrationLane` (`packages/envoy-client/ARCHITECTURE.md`).
  A pass's registration is checked against its pass each time it is sent, so a pass that may no longer act sends nothing.
  Each pass and its inbound-open state belong to the lane's visit, not the session id, so leaving and returning to an id reopens its relay and cannot revive an old pass.
  A subscribe tool owns its visit's topics and registration answer; only state-only callers can move to another visit.
  A tool follows its new topics at the call, tagged with its visit until a registration of that visit carrying them is accepted; the session-id change undoes every tagged topic in the same synchronous step, before the next visit's first registration reads the followed set.
  The session file's record of followed topics leaves out a tagged topic until its tag ends, so returning to a session cannot restore one.

- The session receives only from its durable consumer's relay subject, and answers `done` only after its durable effect and append-only host record (`envoy-host-record`) are committed in the original journal.
  The parent session receives a card only through its own relay; a task subagent receives only the topics it follows through that relay.
  If the relay closes while a parent card is prepared, the frame goes back and a later relay of that session shows it.
  Once a confirming host has taken the card, the frame is not answered before the card's receipt settles, for at most 30 seconds after the close, within which one try of Oh My Pi to store a row ends: a message that went back earlier could show again while its first card is still on its way into the transcript.
  A card that Oh My Pi takes back unwritten, at an abort or a switch of the journal, never gets a row, so its failed receipt gives the frame back at once.
  On a host that exposes `sendMessageConfirmed` and `appendEntryConfirmed`, every card and host record waits for confirmed storage before answering `done`, and storage outages keep frames pending with `progress` rather than failing or giving up while the host holds acting model requests and tells the person which store does not answer.
  The records' first entry of a journal is saved before its first card, since the first confirmation of a journal can wait for other sessions' writes, and a card holds the model's requests while it waits.
  Older hosts without those calls use the same projection and repeat matcher in unconfirmed mode and do not advertise durable gap confirmation.
  Startup imports completed legacy entries, follows, command receipts and Stop withdrawals on upgrade and after rollbacks, and keeps all handled identities for the conversation's lifetime without count eviction.

- A role's topics stay registered after the role ends until the posts stored before that end have come.
  The end is saved after the claim that causes it, so a process can die between the two: a start therefore ends, at the time of the last claim, each role topic that the saved position still follows and that no role holds, or the first registration would drop the topic with the posts it was owed.

- The records are entries of the session's own Oh My Pi journal (`src/host-records.ts`), whose behaviour sets how they are read and saved.
  Oh My Pi gives an extension the confirmed calls only from `session_start` on, so nothing asks for them at load.
  A copied journal, such as a fork's, also holds the records of the session it was copied from, and the projection passes over those.
  A save that failed may have left its entry in the journal, so the next try confirms that entry and adds no second one.
  A typed turn's tag names the message and not the attempt, so the row of an attempt is the one between its own acceptance and the next.
  A host without the confirmed calls reports a message a moment before it lists the message's entry, so the records look for that row one turn of the event loop later.
  Oh My Pi copies the whole list of entries for each call, so the records ask for it only once the journal's leaf has moved, and they find a card by the keys in its `details`, which loads no old card's text.

- Where Oh My Pi writes a resume record at each compaction, it copies into the record every entry before the cut of a `custom` or `custom_message` type no carry rule names.
  The plugin registers no session reducer, so Oh My Pi reads the whole session before the plugin's hooks run, and the plugin's readers never take the record's copies.
  So the extension declares, where the host offers `registerCarryRule`, that the record carries none of each kind the plugin writes or once wrote (`extensions/envoy.ts`, `src/carry-rules.ts`), and a new kind joins that list.
  If the plugin registers a session reducer, or a host stops reading the whole session for it, these rules must be decided again from what each reader takes back.

- These steps are claude-envoy's too, so a fix lands in both: inbound renders only through `renderInbound`, a person's Send or Aside becomes the user's turn only through `acceptUserTurn`, what a Stop told a person is read only through pi-shared's `src/stop-told.ts`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.

- A card reaches the session as an aside that triggers a turn, never as a steer:
  a steer joins the queue a person's typed message waits in, which releases one per step, so cards would pile up ahead of the person.
  The exceptions are a startup-phase card (`src/card-wake.ts`) and an inert card, a steer handed only to a settled host (`src/unwritten-frames.ts`).

- A `task` subagent's private address is an exact subject on its parent's consumer, so broker-bound pods do not need a new token or connection.
  The plugin advertises it only after the listener confirms support and accepts the subject.
  The host's roster or transcript ancestry identifies the owning relay.
  Worker-thread subagents use the main thread's relay through a process-local channel.
  The parent can revive a parked child to deliver a reply.
  The parent also routes ordinary topics to the main-thread conversations that follow them.
  Subagent interests are not restored as the parent's on resume.

- A Legion controller is told every event delivered to its conversation; a person's Dispatch message is first checked against Dispatch's stored copy.

- Every path that runs per model request, per watch or per history page follows pi-shared's read-once rule (`packages/pi-shared/ARCHITECTURE.md`): a typed turn's tag and a card's details are read once per process, and the projection of a card names the entry it wraps (`STORED_SOURCE`), so its readers share that read.
  A model request's card ages and failed replies, and a history page's handled deliveries and history start, are walked only over the entries the session gained since the last walk (pi-shared's grown fold).
  Before a main-loop request reads its branch, the walk of its cards' ages is advanced over what the branch gained in slices that yield the event loop, one request after another so each still decides in the order it came (`readCardTimesAhead`): the first request after a resume would otherwise read every entry of a long session in one block.
  A request whose host moved to another session while it waited on that walk writes nothing into the session the host moved to.

- The agent stream's history source hands the same array of the active branch's messages, and only appends to it, while the branch only grows at its tip, as the publisher's page index needs; a branch move, a cut, or a runtime note that goes after a message it names hands a new array.
  The first watch's projection of the branch is made as the stream's walk of the whole transcript reads it, so the walk's slices of the event loop hold its work too.

- The bundle loads on our pinned fork and on upstream Oh My Pi, each of which refuses a whole extension for one statically imported name its module lacks, and upstream also for a dynamically imported `@oh-my-pi/pi-tui/` subpath it does not serve.
  So the message renderer returns rows drawn at a width, the one form both hosts take, and imports nothing from `@oh-my-pi/pi-tui` statically; the pack check (`scripts/pack-check.sh`) holds the packed bundle to what upstream serves (`scripts/host-exports.json`), and the `*-omp` suites load the extension in the fork `.omp-pin` names.

- On Linux, at load, before Oh My Pi takes the snapshot of `process.env` it builds every command's and every service's environment from, the extension sets `OMP_SERVICE_REQUESTER` to name its own process, `<boot id>:<pid>:<start ticks>`, over any inherited value (`src/service-requester.ts`).
  agent-secrets-helper signs a service under Oh My Pi's service broker as the session of the process that value names, so the services this process asks for name it rather than a value it inherited (its limits: `packages/envoy/cmd/cipher/README.md`, `register`); where `/proc` cannot name it the value is empty, which the helper refuses.

## Build and deploy

`scripts/pi-plugin-prepack.sh` packs both Oh My Pi plugins: for this one, the entry and the `dispatch` CLI bundled into `dist/` with every dependency but Oh My Pi's host packages, and this plugin's share of `skills/` (root `ARCHITECTURE.md`, "Skills, in `skills/`").
The release workflow (`.github/workflows/release.yaml`) points the manifest at the bundle in a tree it discards, packs, publishes to npm and tags `pi-envoy-v<version>`; nothing commits a version.
A session installs it with `omp plugin install @sjawhar/pi-envoy`, the worker image carries it, and this checkout's root `package.json` loads the source entry (`README.md`, "Published package").

## Where to start

- `extensions/envoy.ts`

- `src/registration-state.ts`

## Component notes

- `.dispatch/architecture/pi-envoy.md` at the repository root: the Oh My Pi Envoy plugin.
