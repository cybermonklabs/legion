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

- A `task` subagent's private address is an exact subject on its parent's consumer, so broker-bound pods do not need a new token or connection.
  The plugin advertises it only after the listener confirms support and accepts the subject.
  The host's roster or transcript ancestry identifies the owning relay.
  Worker-thread subagents use the main thread's relay through a process-local channel.
  The parent can revive a parked child to deliver a reply.
  The parent also routes ordinary topics to the main-thread conversations that follow them.
  Subagent interests are not restored as the parent's on resume.

- A Legion controller is told every event delivered to its conversation; a person's Dispatch message is first checked against Dispatch's stored copy.

- The live view's adapter only maps Oh My Pi's facts to lifecycle events of work, the start, progress and end of a child or a background job, the start of a child's own file, the end of a process and the host's list of the jobs it runs at a take-up, with one mapping for the session's own records and a child's own file alike, and pi-shared alone derives the state of that work and the status of each call that started it from those events.
  So a call, a `task` call included, reads alike in the session's rows and on a child's page.
  A child's own session maps onto the session's one work under that child's scope, since a subagent can call `task` too and only its own session records the children it starts: so its children are listed, ordered and counted with the session's, and its process end reaches only the work below it.
  Its records are read off its own binding in this process until that binding stops, since the release empties a disposed session's entries, else through the session's own storage at the child's key, so a session kept as rows of a database reads as one kept in files.
  Under SQL storage a child's key that another process made after this one loaded the folder above it would read as not yet written; none does, since the release's claims move a second live process on a session, and its subagents with it, to a sibling session, and every subagent runs in the process holding the session and writes through that session's storage.
  Only a child no binding of this process reports, another process's run or a worker thread's, is polled for growth, and one is polled only until its binding reports it.
  A child starts when its own session's header was written, as the release made the session for its first run: read off its binding (`getHeader`) or as the first line of a stored read, so a live view and a later read give one start; until that record is read, its start frame's arrival, and never a record of its parent's, which says it runs but not since when, so a child whose session was never made shows no start.
  A message that runs a child, a prompt or a delivery its own session records as starting a turn (`startedTurn`), dated after its end, starts a later run of it, which a later record of its end ends; any other message it is handed runs nothing.
  A later run of a child whose runs this process's events give starts when the release recorded the message that started its turn, as a later read of its records dates it, since its own binding hears that message end; until then it starts at its start frame's or its `agent_start`'s arrival.
  The end of the run a child's `task` call began ends all the work the child's own records started too, since Oh My Pi reaps every job a subagent owns as that run ends; a later run of a subagent it keeps alive reaps none, so the end of such a run ends only the subagent.
  A result's row of a child the session's work keeps no facts of, one forgotten past its limit or one behind a compaction's cut that a restore read no record of, is the row the work kept as it forgot the child, else the one that result's own progress gives.
  Where that progress gives the child no end, as a background `task` call's result written at spawn gives each child `pending`, its state is the one a work of its own gives it, from the newest take-up's list, the later job snapshots of the session that name it, this process's runs of it and its own file, since only those record its end; and its page, read from its file beside the session's into that work, is given only where that file is stored.

- The adapter reads where the session's turns start from its records alone, live and on a replay alike: a prompt, or a delivery the release records as starting a turn, that comes after the reply or the process end that ended the session's run, so the pinned list and subagents a replay shows are those live showed.
  A restore whose live part starts past a compaction's cut reads the turns behind the cut too, since the newest turn can have started there, by each entry's type, a message's role and stop, a custom entry's `customType` and a custom message's `startedTurn`: a reply that stopped to run its calls goes on, and one with any other stop ended its run.
  Behind the cut the release keeps in memory each entry's type, a message's role and stop, and the `customType` of a custom entry it keeps whole, of a tool's start and of a person's to-do edit, and reads the rest back from the session's store as each is read, a custom message's `startedTurn` and the `customType` of a `session_exit` among them.
  A turn a batch of background results starts keeps each subagent it reports through that turn, however long before the turn that subagent ended, and lets go of a subagent whose end the turn before took.
  One rule reads how a reply ended its run for each reader, a run's live `agent_end`, a child's records and the session's turns: a failed or aborted reply ended it whatever calls it holds, a reply with any other stop, one cut at its output limit among them, completed it where it holds no call, and the result of a `yield` that answers for the run ended it `completed` at the reply that called it, since the release ends the run past that result.

- A boundary ends a child with no end `incomplete` then, with the work below it, each at that time, unless the child's state is newer news: its own session's record of its process's end, its binding's stop with its run open, or a move's cancel of the job that runs it.
  Such an end, as a take-up's (below), says nothing of how the run went, so an end of the child's own that a record or a frame gives, an abort's included, replaces it at the time that record or frame gives, which can be earlier than the boundary, a bound child's included, since the release disposes the session of a run it does not keep alive before it sends that run's end frame, and aborts a run it cancels only after the move's first hook; no boundary replaces an end of the child's own or moves another boundary's time, so an exit that comes after a run's own end ends nothing, and the child's own judgments correct each other in the release's order, its end frame over its last reply's stop.
  The end of the run a child's `task` call began that replaces such an end ends the work below the child at its own time, work its records name only later included, since that run's end is what reaps it.
  A child's last own record, a reply that ended a turn with no call left to run, is such an end, as that reply stopped, but for a reply that stopped normally or failed while work of its own still ran, since that reply paused on it, which its own records show where a job its calls started has no record of its delivery yet, its `async-result` or a `wait` that lists it ended; an aborted reply ends its run whatever still runs, since the release settles an aborting run at once.
  Work of its own that had ended before that reply, as work the end of an earlier run of the child reaped has, ran no longer then, though no record delivered its end, so that reply paused on none of it.
  A child's run ends at the time of its own last reply in that run, its end's one source live, on a replay and at every take-up: its `agent_end` carries that reply's stamp, and a later record of its parent's, its job's or its call's result, gives how it ended but not when.
  No start or end is worked out from a run time a record gives.

- What this Oh My Pi process sees happen is recorded as it happens, once for the module (`src/omp-live-runs.ts`), since the release binds the extension anew for each session it runs, a subagent's included, and a subagent's hooks reach only its own binding.
  Each binding reports through a handle of its own, which lets go of every serving it began when the binding stops.
  A subagent's run opens at its start frame, which its spawner's bus carries before the subagent's own binding exists, or at its `agent_start`, and ends at its `agent_end`, one of a run an earlier serving of the session saw start included, since the release runs the subagent on across the host's moves, or at its binding's stop; a stop that waits on its background work ends no run.
  A prompt with no start frame before it that comes after a run's `agent_end` and before that run's end frame goes on with that run, as the release's reminder to answer through `yield` does, since a later run, a wake's or a follow-up's, sends its start frame first.
  The run a `task` call began is the one whose start frame names a call of its spawner's own binding, at every depth.
  How a run ended is the release's own judgment where its end frame gives one, which comes after the `agent_end` whose time the run keeps; else its last reply's stop says.
  A subagent's own calls, the `task` calls that start its own subagents among them, come from its own binding's events and session, and a call's result from the binding's `message_end` of it, kept until a read finds it on the branch or the binding stops, since the host queues the result's write behind the session's earlier writes before the extensions hear that; its session is read again as the binding hears an `async-result` end, which records the end of its own jobs.
  A child whose runs this process's events give takes its start and end from them alone, but the end of a run only a frame reported while no binding of this process reports the child, and a record of the release's judgment that a run they ended completed failed.
  A session's facts are kept from its `session_start` or `session_switch`, the start of that serving, outside its view's ring, so a heal that moves the session to a new id, with every subagent bound to it before, or a prune of its ring, keeps them; they go when the host no longer serves the session and its ring goes, or when the binding that began the serving stops, and a child's, with those of the subagents below it, when the session's work forgets it.
  The end each subagent's last run had by them, a frame's judgment included, and the start of that run where it was a later one, outlive them within the process (`src/omp-live-ended.ts`), so a later take-up of the session in this process gives them, since no record need hold them.
  A later serving of a session whose earlier serving's facts were still kept numbers each subagent's runs on from the runs those facts held, since a view of the session a viewer kept across both counted them, so a later run, a wake's among them, reads as later and not as one that view already holds.

- A subagent the release runs in a worker thread reports only through the lifecycle frames on its spawner's bus, which carry no time, so each frame is dated as it arrives; a frame of no known shape, or of a subagent of no call this serving saw start, changes nothing, but for an end frame of a subagent whose job a move of this process cut, which ends the run that job ran in the session whose file the frame's own file lies beside, and an end frame on a subagent's own bus, which ends that subagent's child in the session the subagent belongs to; a dropped one leaves the records to decide.
  Such a subagent has no binding in this process, but the work its later run, a wake's or a revive's, started while that run ran, from its start to its end, which the release runs on across the host's moves, is this process's work where this process saw that later run start, so a take-up after the host left the session and came back leaves it, and a record of its own end, its own file's among them, ends it; a move's cancel of a wake's job ends only that run (`task/executor.ts:3553-3581` registers the wake as a job of the session), while the cancel of the run its `task` call began reaps the work that run started, and a take-up ends the work a run of it that this process never saw start began, another process's, though this process saw an earlier run of it or runs it again later.
  An end frame of a subagent whose run started before its spawner's first run, the one a `task` call began, ended by that run's `agent_end`, and that comes before that run's own end frame, ends the subagent's run at that `agent_end`, since the release reaps every job the spawner owns as that run settles, before it sends the spawner's end frame, and a frame carries no time.

- At a take-up, the work no event of the serving saw start, neither its call nor a run of it, that began inside no run this process saw start of a child above it, from that run's start until it settled, whether a run of the current serving or a later run in any serving of the session, and that the host's list leaves out, ended with the earlier process: at that process's exit (`session_exit`, its `recordedAt`) wherever the release keeps it, off the active branch included, which a process that exits after this one took the session up leaves there, read through the session's own storage under file and SQL storage alike, the first exit recorded at or after the work's newest record being that of the process that wrote it, whether that exit is read before or after the work, or after a later exit that ended it first; else each at the later of its own newest record and the newest record of the earlier processes in any of the session's files this process reads, a subagent's included.
  A record counts as an earlier process's only where it lies in no time this process served the session, each serving from this binding's load or a move's first hook into the session to the move's cut away, under every id a heal gave it, and before the current serving's start, since the release writes records of this process's own on a resume before `session_start` and another process can serve the session between two servings of this one; each stretch between servings keeps its own newest record.
  A record of a subagent's own file in such a stretch is this process's own too where it lies in a run of that subagent this process saw start, from that run's start to its end, and for the last such run to its binding's stop, since the release writes its records, its dispose's exit among them, until then, or, for one no binding of this process ran, a worker thread's, to the end frame of that run, which the release sends once it disposed the session; it ran the subagent on across the time it did not serve the session, or began it then, while a record between two of its runs may be another process's.
  That stretch counts its records alone: a run of it owns the work begun from its start until it settled, after its last reply's calls ran, or while it is open or parked at a terminal `yield`, so work another process's run of it began later, its binding still alive, ended with that process.
  The process keeps when each run of a subagent it saw start ran, past the bound on the runs it keeps whole, each run apart, the newest 4,096 of them, so the work a run it let go of began still runs on, and the time between two of those runs, which another process may have served the session in, is no run of its own.
  A session the host left is served by no serving of this process until a move brings the host back to it, a view of it kept meanwhile or not, so a record reads alike whether a viewer kept that view.
  An exit read off the branch ends only the work the serving process did not see start and that began by then, so work this process started before that exit came runs on; nothing the serving saw start is ended by a take-up.
  A run of a subagent's own subagent that an earlier serving of this process saw start and nothing ended is carried into the next serving, its binding with it, and so is one the release parked at a terminal `yield` while its own jobs ran that neither its end frame nor its binding's stop finalized, which the release goes on from with a notice turn, so it and the work it began run on, since a move cancels only the jobs of the session's own agent and the cancel of a later run's job ends that run alone: a take-up leaves it, as its binding goes on reporting after its serving's facts went.
  The work the move's cancel ended, the session's own jobs and the run its call began of each subagent such a job ran with the work that run's end reaped, ended as the move left that serving where no record ended it.
  After a restart, or a move back to a session that another process served, a child's run that left no record of its end (one cancelled before its turn started, one a kill cut with no exit record, or a first run a move cut while it waited on its own background work, among them) shows as one run with the run that a wake in an earlier process gave it, from the first run's start, with the later wake's calls inside it.
  A wake in the process that took the run up starts a run of its own.

- A move back to a session whose records a viewer kept is a take-up too, since the release loads the session's file anew and another process may have written in it meanwhile: the records it gained are read first, and drawn only once the take-up ended their work, so no frame shows that work as it stood before.
  A branch the view's newest entry is not on, as one another process moved back past it leaves, replaces the view as a restore does, though the session's leaf the process read last is on that branch.
  The exits an earlier process left off the active branch that the host's copy of the session's file holds end their work before anything is drawn: at a restore after its records are read, and at a move back to kept records after the records it gained and before the take-up, so no shown end moves back to such an exit later.

- A restore of the session's records, at a process's start, at a move along its tree or for a branch the view holds none of, clears the session's work, and the children a child's own session names come back only as that session is read again.
  So a replay asked while those reads, those they begin of the children they name and the looks they begin for the children an open `task` call requests are under way waits for them, until three quarters of the time the viewer waits for its answer past the request's arrival (`AGENT_STREAM_REPLAY_WAIT_MS`): it leaves out no descendant the records hold, and a session that cannot be read in that time holds the answer no longer, a later `subagents` frame giving the children it names.

- A move away with `/new`, `/resume` or a branch, as its own event names it, ends the jobs of the session left, and each subagent such a job runs as a boundary, since the release cancels every job the session owns as it moves, but for the job of a later run, a wake's, whose cancel ends that run alone, since the release cancels only that turn; a reload, a switch to the session served, keeps its serving; a child's job the host's list gives as cancelled at a take-up ends that child as such a move does.
  The job of a later run, as this process's events gave that run at the cut, ends that run alone there once the child's records read the run, though the take-up came before they did.
  A job the host's list gives as cut by such a move is no work that took its id after the cut, another process's job numbered alike, so the list neither ends nor keeps that work.
  No record holds such a move's cut, nor a take-up's end: each keeps its time while its process lives, and a later process's take-up dates it again at the newest record written before that restart by the rule above, never earlier, so it may move at each restart, only later; an end a record holds never moves.
  Live, the work a move's cancel ends ends when the move's first hook came.
  From a move's first hook to its own event the host may hold its new id while the session left still reports, a background job's progress among it: no hook of the top-level binding heals the id then, and each takes the facts of the session left; a pass that finds the new id still moves those facts to it as a heal does, and the move's event moves them back under the session left.
  Since the release sends no event of a move another extension cancelled, a heal after it stands; an `agent_start` while the host's id is still the session a switch leaves ends that switch, which no run starts during, and heals nothing, but none ends a branch, since a turn may start while a branch's hook awaits, so a cancelled branch is under way until the next move.

- The adapter reports a turn boundary only where Oh My Pi itself ends a turn, never at a message a person or a card adds to a running turn, and pi-shared alone gives a call left with no result at a boundary `incomplete`.
  Oh My Pi's journal keeps no entry of a turn's end, and each call gets its result before its turn ends, so a call with none is one whose run or process stopped first.
  The boundaries are therefore Oh My Pi's own end of a turn, the end of the session's process, and a take-up of the session while no turn of this process runs on it; at such a take-up every turn of the records read has ended, so that boundary stands at the newest place the ring holds.

- How a reply ended comes from Oh My Pi's own record of the reply, never from its words: the error or abort line the terminal draws under it, and a retry saga's later stamp of the attempt, by which the live view sends the notice again under its id, or replaces the conversation where the terminal no longer draws it.
  A reply the release takes off the branch stays in the view, read through the marker the release writes in its place, since the terminal that ran the turn keeps it and no event tells an extension of the move; the records after it are read on from the reply's parent, also where the reply was read before the release took it off, as the release writes the reply before it drops it.
  A subagent's own page shows the same rows, on its first page and on earlier ones, from the child's own records: read from its file, a retry's stamp from the record the release appends and a held reply it dropped from the file's entries; read from its binding in this process, through that binding's own read of an entry.

- Every path that runs per model request, per watch or per history page follows pi-shared's read-once rule (`packages/pi-shared/ARCHITECTURE.md`): what names a stored entry, a typed turn's tag, a card's details, an answers message's record, is read once per process, and the projection of a card names the entry it wraps (`STORED_SOURCE`), so its readers share that read.
  A model request's takes, Stop withdrawals, answers records, cards' ages and failed replies, and a history page's handled deliveries and history start, are walked only over the entries the session gained since the last walk (pi-shared's grown fold).
  Before a model request's answers list is decided, the takes' walks are advanced over what the session gained in slices that yield the event loop (`readTakesAhead`): the first request after a resume would otherwise read every card's details and every typed turn's tag back from the session store in one block.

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
