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
  A session this process left keeps its role topics at the listener, where the posts stored for it wait until it runs again and learns who holds the role, and the session the process moved to is owed none of them.

- The session receives only from its durable consumer's relay subject, and answers `done` only after its effect and its append-only host record (`envoy-host-record`) were handed to the original journal.
  On a host that confirms a save it also waits for that confirmation. Today's Oh My Pi confirms none, so a kill in that moment can still show a message again.
  The parent session receives a card only through its own relay; a task subagent receives only the topics it follows through that relay.
  If the relay closes while a parent card is prepared, the frame goes back and a later relay of that session shows it.
  Once a confirming host has taken the card, the frame is not answered before the card's receipt settles, for at most 30 seconds after the close, within which one try of Oh My Pi to store a row ends: a message that went back earlier could show again while its first card is still on its way into the transcript.
  A card that Oh My Pi takes back unwritten, at an abort or a switch of the journal, never gets a row, so its failed receipt gives the frame back at once.
  A card that a confirming host took is never handed to it a second time, since that host passes it on to the agent by itself.
  A card is registered as waiting for its write before Oh My Pi gets it, since the host can report it written before the call returns.
  The plugin takes the next frame as soon as it has handed this one to the records, which keep the frames in order: a frame that waits for the records would otherwise hold the later ones back, where no Stop reaches them.
  A command can end while the session stops, after its relay closed and before its journal does, so its frame then saves the outcome by itself; the frame of a card that the host took does not, since its delivery outlasts the relay and saves its own.
  The notice of a message that the session could not be shown is a card with that message's identity, and the message counts as handled only once the card's row is saved, since a kill before that would lose the message and the word of its loss.

- On a host that exposes `sendMessageConfirmed` and `appendEntryConfirmed`, every card and host record waits for confirmed storage before answering `done`, and storage outages keep frames pending with `progress` rather than failing or giving up while the host holds acting model requests and tells the person which store does not answer.
  The save of an entry that Oh My Pi repeats by itself stays Oh My Pi's, and the plugin's one hold covers the saves and reads that the plugin asks for.
  Oh My Pi tells of its store only while a request waits behind a card that it took, so the plugin tells the agent itself of a message that waits for the records before that, and of a start that cannot open them, and says nothing while such a card is out.
  That line is an ordinary message, which holds no request, and it waits for an idle host as every notice does, since a running turn would run one more model turn for it.
  The records' first entry of a journal is saved before its first card, since the first confirmation of a journal can wait for other sessions' writes, and a card holds the model's requests while it waits.
  Oh My Pi waits for the plugin's event handlers, so a handler waits for a written message to settle only on a host that confirms nothing, which lists the message at once, and never on a confirming host, whose store can be out.
  Older hosts without those calls use the same projection and repeat matcher in unconfirmed mode and do not advertise durable gap confirmation.
  The listener tells such a host of a loss without waiting for its word, so the notice of a named loss is kept under an id made from the loss, and a restart shows it no second time.
  A notice with such a lasting id, which the notice of an answer that Dispatch did not confirm also has, is saved before the host gets it and counts as shown only once its row is written, since the host writes the row later and a kill can come between.
  Such a host gives a journal no id, so its records name the session in that place, and they stay the session's own once a later Oh My Pi has given the journal an id.

- Startup imports completed legacy entries, follows, command receipts and Stop withdrawals on upgrade and after rollbacks, and keeps all handled identities for the conversation's lifetime without count eviction.
  The plugin marks its own command receipts with `host_records`, since takeover would otherwise take them for an older plugin's.
  Takeover confirms only the newest row it imports, since an entry's confirmation covers each entry before it.
  An imported row keeps the time it was written, since a Retry counts its 72 hours from when the message was shown.
  An older entry names a person's words by id alone, so takeover imports the id as a message and as a comment, which never share one.
  Each imported record gets a new id, since a later takeover can compute the same content again and the records refuse a used id on another record.
  The follow times are saved with a relay position only when they changed, so a position without them leaves the times saved before it as they are.

- A person's message stays where a Stop finds it from its arrival until Oh My Pi queues it, or until the start of a shell command is saved, whatever it waits for: the records, a read of Dispatch, the accept, or another message's picture.
  It is in `heldInputs` before Dispatch is asked and in `pendingInputs` from then on, with no gap between them, and each step after a wait checks again that no Stop took it back.
  Where Dispatch is still asked for the message, its answer decides: an accepted message is taken back then, and the Stop's answer waits for it.
  That Stop is saved on the attempt at the press, so a kill before Dispatch's answer leaves the message taken back.
  A Stop names a message as withdrawn only once the records hold the withdrawal of its newest attempt made up to the press, the one that Dispatch marks as not run, and no copy of that attempt has shown or still waits, since the person would otherwise read "not run" of words that the agent has (`README.md`, "Stop a turn from Dispatch").
  Oh My Pi's queue knows a message and not its attempts, so an attempt that a Stop withdrew leaves the turns that are found by message, and waits on its own until its person is told.
  Only the row of a turn that Oh My Pi was given and no longer queues can show what became of it at a Stop, so the person is told that its outcome is not known only where the journal holds no such row.
  That Stop is saved on the attempt before it is answered, since the session can be left before the row could come, and the message would then show on its return.
  It names at most `AGENT_STREAM_LIMITS.withdrawnMessages` messages, since Dispatch refuses the whole answer where the list is longer.

- A person's command goes through the shared records like every other message: it is saved as started before it runs, and one whose session leaves before that save is answered as not run.
  Whether it may run is decided at that save (`begin` in the shared delivery) and not when it came, since a copy can start, or a Stop can come, while it waits.
  A command that the session could not start within a minute of its accept does not run, since its person no longer expects it. That counts from the accept's record, and only where the process was gone or the records were silent at some time since then, so a command that waits only for a long turn or a picture still runs.
  A started command that comes back never runs again: Dispatch is asked first whether its person has an answer, and is told that the result is not known only where there is none.
  A command that was sent before an upgraded session began its records never runs either, since it may have run already.
  Between that save and the start, the plugin also writes `envoy-dispatch-command-receipt`, the one entry by which a release without these records sees that the command was started, so a return to it neither runs the command nor shows it as a card.
  This build decides nothing by its own mark.

- A Stop's notice that Dispatch did not take and did not refuse for good stays owed, and is sent again at a later heartbeat.
  The answer to a side question, a refusal of a message and a command's outcome are sent again by `sendDispatchAnswer` (`packages/envoy-client/ARCHITECTURE.md`) for as long as the process runs.
  Such an answer belongs to its session, not to the time that the session is open: it is still sent while the process has another session open, and the message, which comes back once its own session is open again, joins that answer and is neither asked nor run again.
  Where Dispatch refuses it for good meanwhile, the notice waits for its session, and the message is recorded only after the notice.

- A role's topics stay registered after the role ends until the posts stored before that end have come.
  The end is saved after the claim that causes it, so a process can die between the two: a start therefore ends, at the time of the last claim, each role topic that the saved position still follows and that no role holds, or the first registration would drop the topic with the posts it was owed.

- The records are entries of the session's own Oh My Pi journal (`src/host-records.ts`), whose behaviour sets how they are read and saved.
  Oh My Pi gives an extension the confirmed calls only from `session_start` on, so nothing asks for them at load.
  A copied journal, such as a fork's, also holds the records of the session it was copied from, and the projection passes over those.
  A save that failed may have left its entry in the journal, so the next try confirms that entry and adds no second one.
  A typed turn's tag names the message and not the attempt, and an attempt is saved before Dispatch is asked for it, so a refused Retry can stand between a message and its line.
  Dispatch gives a session one attempt of a message, and the line belongs to that one: the plugin knows it from the answer to its accept, and after a restart from how the other attempts ended.
  Where two attempts are left, the line belongs to neither until a returning copy of one has asked Dispatch, and to both where Dispatch will never say, so the words show once in each case.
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
  A revived child's dedupe starts empty, so the parent writes each direct message a child took into its own host records: the parent drops a copy that they hold before any revive, and a restart does not tell it to the parent.
  The parent also routes ordinary topics to the main-thread conversations that follow them, and still takes the posts that a role's ended topic is owed.
  Subagent interests are not restored as the parent's on resume, except private addresses, which are held until their subagent comes back or their waiting mail is told.

- While the parent's registration holds a private address, an agent's message for it ends in the subagent's conversation or in its parent's, never in a silent `done` (`src/ended-subagent-mail.ts`).
  Only a subagent that cannot be woken, or that ended, loses its address: one that is attached and slow to write keeps it, because a worker thread at work writes later than the parent waits.
  A subagent that is attached again takes its address back at once, with the mail its parent has not been told; only a card already handed to the parent stays the parent's.
  The parent's host records hold each message that it was told of, and only then is the message answered, so a kill before that brings it back.
  The address is released only after a quiet time, within one unbroken connection, that is longer than the listener's longest wait before it sends a refused message again, because an edge listener has few messages out at once and a release drops those still behind them.

- A Legion controller is told every event delivered to its conversation; a person's Dispatch post to it is first checked against Dispatch's stored copy.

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

`scripts/pi-plugin-prepack.sh` packs the Oh My Pi plugins: for this one, the entry and the `dispatch` CLI bundled into `dist/` with every dependency but Oh My Pi's host packages, and the skills of `skills/` it ships (root `ARCHITECTURE.md`, "Skills, in `skills/`").
The release workflow (`.github/workflows/release.yaml`) points the manifest at the bundle in a tree it discards, packs, publishes to npm and tags `pi-envoy-v<version>`; nothing commits a version.
A session installs it with `omp plugin install @sjawhar/pi-envoy`, the worker image carries it, and this checkout's root `package.json` loads the source entry (`README.md`, "Published package").

## Where to start

- `extensions/envoy.ts`

- `src/registration-state.ts`

## Component notes

- `.dispatch/architecture/pi-envoy.md` at the repository root: the Oh My Pi Envoy plugin.
