# Pi Envoy architecture

`@sjawhar/pi-envoy` is the Oh My Pi plugin every session loads: the Envoy tools, delivery of the session's messages from the Envoy listener, the `dispatch` command, and the Dispatch context it adds to model requests.
A Legion pane also loads `@sjawhar/pi-legion`, which reaches this plugin only through the interface `packages/pi-shared/ARCHITECTURE.md` describes, with the rules both plugins follow.
claude-envoy is the same design for Claude Code.
`AGENTS.md` has the rules for working here.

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

- A removal refused as `interest_order_superseded` stays registered, and no heartbeat or resume resends it: only a later explicit removal may do so.
  A resume's own refused release restores the topic as followed, so it cannot later remove a newer process's interest.
  Each restore puts back exactly what the refused call sent, and only in the visit that made the call: the canonical topic of each short registry key it named, the follow time the relay and the parent's delivery held, and a task subagent's topic, without making that topic resume debt.
  The relay keeps the follow time of each topic it followed when the removal began until the removal is settled, and a heartbeat that waits for a subagent's removal waits for that settlement.
  A matching frame received during that wait gets `nak`, so refusal settlement restores its owner before redelivery chooses a destination.
  A topic followed again while its removal waits marks that removal: once it is accepted the topic's relay interval starts at the new follow, and a removal control stored before that follow removes nothing, also after a restart (`packages/envoy-client/ARCHITECTURE.md`).
  While a task subagent relays topics of the session, the parent's delivery also keeps apart the time a topic's mail starts and the time its removal controls count from: a refused removal puts back the mail start, and the controls still count from the newer follow.
  The session's ledger records a refused topic that no visit follows again in `refusedRemovals`, so a resume neither follows, releases nor retires it; a later explicit removal records the topic as owed again before it is sent.
  A refusal answered after the host left its visit restores nothing: it marks the topic in that session's own ledger when that session is open again and the ledger's write succeeds, and otherwise in a record in that session's Dispatch state directory.
  The next restore applies those records before anything of that visit runs, and a record is deleted only once a state write of the same ledger binding has carried it.
  An older removal's answer, accepted or refused, never settles a newer removal of the same session and logical interest, even after that newer removal answered.
  The marks of one removal are captured together before any topic closes, so one request that names both spellings is never newer than itself.
  Public removal debt and refusal protection identify qualified and legacy spellings as the listener does, while short registry keys remain exact.
  A refusal that a task subagent still holds stays recorded while the parent follows its twin spelling.
  Role-row cleanup and a controller's retirement respect the same refusal protection: they check it again once their turn comes and after a wildcard's expansion, send exactly what is left, and record their own refusal.
  A removal during visit opening writes its debt before its request without replacing unrelated restored follows, even while recovery's registry read waits.
  A same-visit refusal restores only the saved ownership captured before that debt, and its fallback record preserves that ownership when the ledger write fails.
  A refused removal of a follow that the visit has not yet seen accepted, and that the session never saved, is recorded as refused only, so the session does not take the topic as its own.
  While a visit is still opening, a registration can accept a follow that nothing saves yet, so a topic that the ledger names nowhere, as followed, owed or refused, counts as such a follow.
  Recovery settles its own late refusal against its captured origin before the old visit's guard can reject further actions.
  An ordinary role hand-back stays in the ledger while queued or unanswered, and the stop names every hold not handed back.
  A superseded hand-back stays separate from abandoned holds: settlement does not resend it, and the stop still names it.

- The session receives only from its durable consumer's relay subject, and answers `done` only once the host wrote the frame or skipped it on purpose.
  So a frame a stop or crash cut off comes back, and the session file's delivery ledger drops a repeat.

- Where Oh My Pi writes a resume record at each compaction, it copies into the record every entry before the cut of a `custom` or `custom_message` type no carry rule names.
  The plugin registers no session reducer, so Oh My Pi reads the whole session before the plugin's hooks run, and the plugin's readers never take the record's copies.
  So the extension declares, where the host offers `registerCarryRule`, that the record carries none of each kind the plugin writes or once wrote (`extensions/envoy.ts`, `src/carry-rules.ts`), and a new kind joins that list.
  If the plugin registers a session reducer, or a host stops reading the whole session for it, these rules must be decided again from what each reader takes back.

- These steps are claude-envoy's too, so a fix lands in both: inbound renders only through `renderInbound`, a person's Send or Aside becomes the user's turn only through `acceptUserTurn`, and role records go through `roleHeldBy` and `mayActOnRoleRecord`.

- A card reaches the session as an aside that triggers a turn, never as a steer:
  a steer joins the queue a person's typed message waits in, which releases one per step, so cards would pile up ahead of the person.
  The exceptions are a startup-phase card (`src/card-wake.ts`) and an inert card, a steer handed only to a settled host (`src/unwritten-frames.ts`).

- A `task` subagent's private address is an exact subject on its parent's consumer, so broker-bound pods do not need a new token or connection.
  The plugin advertises it only after the listener confirms support and accepts the subject.
  The host's roster or transcript ancestry identifies the owning relay.
  Worker-thread subagents use the main thread's relay through a process-local channel.
  The parent can revive a parked child to deliver a reply.
  A child attaches before its revival has ended, and a message written by then starts a turn that the revival waits for, after which Oh My Pi closes the child because it no longer runs.
  So the parent writes a direct message only once the revival has ended.
  A revived child's dedupe starts empty, so the parent's ledger records each direct message a child took: the parent drops a copy it holds before any revive, and a restart does not tell it to the parent.
  Oh My Pi reports each entry of a burst to the child one after another, so a child can close, or be handed a message again, before it has confirmed what it took.
  It then looks in its own session: a message its model has answered was taken, and one that stands there unanswered was not, because Oh My Pi also writes the messages a closing session still queues.
  The parent also routes ordinary topics to the main-thread conversations that follow them.
  Subagent interests are not restored as the parent's on resume, except private addresses, which are held until their subagent comes back or their waiting mail is told.

- While the parent's registration holds a private address, an agent's message for it ends in the subagent's conversation or in its parent's, never in a silent `done` (`src/ended-subagent-mail.ts`).
  Only a subagent that cannot be woken, or that ended, loses its address: one that is attached and slow to write keeps it, because a worker thread at work writes later than the parent waits.
  A subagent that is attached again takes its address back at once, with the mail its parent has not been told; only a card already handed to the parent stays the parent's.
  The address is released only after a quiet time, within one unbroken connection, that is longer than the listener's longest wait before it sends a refused message again, because an edge listener has few messages out at once and a release drops those still behind them.

- A Legion controller is told every event delivered to its conversation; a person's Dispatch post to it is first checked against Dispatch's stored copy.

- Every path that runs per model request, per watch or per history page follows pi-shared's read-once rule (`packages/pi-shared/ARCHITECTURE.md`): a typed turn's tag and a card's details are read once per process, and the projection of a card names the entry it wraps (`STORED_SOURCE`), so its readers share that read.
  A model request's card ages and failed replies, and a history page's handled deliveries and history start, are walked only over the entries the session gained since the last walk (pi-shared's grown fold).
  Before a main-loop request reads its branch, the walk of its cards' ages is advanced over what the branch gained in slices that yield the event loop, one request after another so each still decides in the order it came (`readCardTimesAhead`): the first request after a resume would otherwise read every entry of a long session in one block.
  A request whose host moved to another session while it waited on that walk writes nothing into the session the host moved to.

- The agent stream's history source hands the same array of the active branch's messages, and only appends to it, while the branch only grows at its tip, as the publisher's page index needs; a branch move, a cut, or a runtime note that goes after a message it names hands a new array.
  The first watch's projection of the branch is made as the stream's walk of the whole transcript reads it, so the walk's slices of the event loop hold its work too.

- What a transcript comes from is `incomplete` until a proof makes it `none` or `sessions` (`src/transcript-sources.ts`).
  A wrong `none` shows somebody a conversation that is hidden from them, and nobody can take it back; an `incomplete` too many costs a reader one session.
  The proof is the whole chain: in each session of it the header has the id that the child names, the file is named for that id, no entry shows words of a session that no header names, and the last header names no `parentSession`.
  A header that does not fit, such as one whose `parentSession` is no text, proves nothing, and no statement keeps a session from being registered.

- Words that the host itself carries over make a source, and words that somebody writes anew are a message.
  A fork, a branch, an import, a resumed history and a plan that is approved into a new session are carried over: the text of the other session goes on there as it stood.
  An Envoy message, text that a person pastes, a prompt that an agent writes for another session, and what an extension or a client puts into a session that it opens are written anew: they can reach any running session at any time, so no list of sources could be complete for them.
  The host's memory is neither: it is a store that a session searches, as it reads a file or an issue, and what a store may give to whom belongs to the store.
  `PLACES` in `src/transcript-sources.test.ts` lists each place in the host's source that opens a session or starts a thread, with the words that go along and their sign, and a new version of the host needs that list read again.

- Four signs in the entries show words of a session that no header names: the import entry `foreign_session_import`, an entry id that begins as only the host's importers begin theirs, a `mode_change` with `approvedPlanFilePath` that no `plan` mode comes before, and `session_init`, which only a subagent's transcript has.
  The ids show an import whose entry was damaged, since the host drops a damaged entry when it writes the file again.
  A session that made its plan itself has the `plan` mode first, so the entries are read in their order from the start, and the host's list and each file of the chain go through the same function.
  A subagent's transcript can get a new id whose header names the parent and not the subagent's former id.
  The transcript of an advisor holds the words of the session it watches and shows none of the four: only its file, which is not named for its id, tells it from a session of its own.

- A statement about a session that names no parent is looked at again at each message and before each answer.
  The host announces the new session for an approved plan first and writes the approval and the plan into it after that, so the session says `none` while it is empty and then names the session that was left.
  After a restart nothing names that session, so the statement is `incomplete`.
  Each of the other three signs makes the statement `incomplete` without the session that was left, since those words do not come from it.

- The session's own part of that chain comes from the host's manager (`getHeader`, `getEntries`), since a host that keeps its sessions in a database, as in a Legion pod, has no file of them.
  The host's list proves nothing where the host left out a record that it could not parse, has not yet read the entries before the newest compaction, or has closed the session and emptied the list.
  A host that does not count the records it left out has its session's file read instead.

- The parents' part comes from their session files, which the plugin reads itself.
  The host's own reader of a header stops after 4 KB, where a long list of directories can still hide the parent, and a branch of an imported session holds the other agent's words without the entry that says so, which stands behind the message where it left: only its parent's file, read whole, shows it.
  The host finds a parent that is named by its id alone or that moved (`pi.pi`), and an id that two files have proves nothing.
  A parent that is in a database alone cannot be read, so a fork of it is whole only in the process that made the fork, and `incomplete` with the parent's id once it is resumed.
  A session whose header names the session that was just left takes over that one's proof only where its own entries, read whole, and the name of its file show nothing else; otherwise it is read as any other.

- A session without an entry, or that the host keeps in memory alone (`--no-session`), proves something only where the plugin saw it begin.
  It began in itself where the host says that a session starts, its header names no parent, and each of its entries is of a kind that is known to hold no words.
  A branch of a session that the host keeps in memory has no `parentSession`, so the plugin takes the session that it left at `session_branch`, as far as that one was proven.

- The first registration of a session waits for the files that its chain still needs, at most `TRANSCRIPT_SOURCES_WAIT_MS` and once for each session.
  A parent that cannot be read must not keep a session from being reached: the registration then says `incomplete`, and the next two try the chain again without waiting.
  They try no further, since a parent that is gone would be searched for in the whole session store at every heartbeat.
  Whenever a longer list or a proof comes after a shorter list was stated, the session sends its state again and registers again.

- A history request reads a subagent's record only through the cursor the session made for it when the session's own `task` lifecycle event named that record for a subagent the session listed (`src/agent-stream-work.ts`, `src/subagent-transcripts.ts`, pi-shared's `src/agent-stream-children.ts`).
  The cursor is a random token, not a path, so a request from a browser can only choose among the subagents the session has listed, and any other cursor of that form gets no answer; a move to another session, but not a fork of the whole session, forgets every cursor.
  The record is read through the session's own storage (`sessionManager.getStorage()`), whose keys are paths that need not exist on the disk, as in a SQL store.
  It is read from where the last read stopped, in windows of 8 MiB, or more for a longer line, and it follows the leaf Oh My Pi would load (`activeLeafId`).
  Each window starts with the last line already read; when that line is no longer in place, the record was rewritten, and it is read again from its start.
  One request does that at most three times; when the line is missing once more, it gets no answer.
  A record that is no longer where the event named it is read from the session's present folder, as `/move` takes the records along.
  A record the store has in neither place (`ENOENT`) reads as empty when nothing of it was read before, and any other failed read gets no answer, so a fault of the store never shows as an empty transcript.
  At most four subagents keep a parsed record and a ready page index in memory, and none past a minute with no read.

- A page of a subagent's record says what the session says of itself, and what the record brings besides (`subagent` in `src/transcript-sources.ts`), since the page goes out as the session's.
  The record's header decides: a parent that is the session, or that the session names already, brings nothing, and any other parent is followed as a session's own is.
  The session's id stands in no such list, and the session's own statement takes nothing over from a subagent, whose result reaches it as a message.
  Every subagent's record has a `session_init` and is named for the agent, so neither counts against the record itself, and both still count against a parent behind it.
  Oh My Pi copies a consulted session (`seance`) whole into the record, and the header names it twice: by its id as `parentSession` and by its path as `seanceSource`.
  A record that moves to a file of its own can get the session as its `parentSession` and keeps `seanceSource`, so where the two differ the page says `incomplete` and names the consulted session.
  The statement belongs to the read that gave the page its rows and is made when the page is, so a record that is replaced in between never puts its statement on the old rows.
  The files behind a record are read once for as long as the record is held, since a consulted session can be long.

- The bundle loads on our pinned fork and on upstream Oh My Pi, each of which refuses a whole extension for one statically imported name its module lacks, and upstream also for a dynamically imported `@oh-my-pi/pi-tui/` subpath it does not serve.
  So the message renderer returns rows drawn at a width, the one form both hosts take, and imports nothing from `@oh-my-pi/pi-tui` statically; the pack check (`scripts/pack-check.sh`) holds the packed bundle to what upstream serves (`scripts/host-exports.json`), and the `*-omp` suites load the extension in the fork `.omp-pin` names.

- On Linux, at load, before Oh My Pi takes the snapshot of `process.env` it builds every command's and every service's environment from, the extension sets `OMP_SERVICE_REQUESTER` to name its own process, `<boot id>:<pid>:<start ticks>`, over any inherited value (`src/service-requester.ts`).
  agent-secrets-helper signs a service under Oh My Pi's service broker as the session of the process that value names, so the services this process asks for name it rather than a value it inherited; where `/proc` cannot name it the value is empty, which the helper refuses.

## Build and deploy

`scripts/pi-plugin-prepack.sh` packs the Oh My Pi plugins: for this one, the entry and the `dispatch` CLI bundled into `dist/` with every dependency but Oh My Pi's host packages, and the skills of `skills/` it ships (root `ARCHITECTURE.md`, "Skills, in `skills/`").
The release workflow (`.github/workflows/release.yaml`) points the manifest at the bundle in a tree it discards, packs, publishes to npm and tags `pi-envoy-v<version>`; nothing commits a version.
A session installs it with `omp plugin install @sjawhar/pi-envoy`, the worker image carries it, and this checkout's root `package.json` loads the source entry (`README.md`, "Published package").

## Where to start

- `extensions/envoy.ts`

- `src/registration-state.ts`

## Component notes

- `.dispatch/architecture/pi-envoy.md` at the repository root: the Oh My Pi Envoy plugin.
