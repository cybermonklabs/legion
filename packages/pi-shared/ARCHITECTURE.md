# Pi Shared architecture

`@legion/pi-shared` is a private package, never published, holding what Legion's agent plugins must do alike.
Both Oh My Pi plugins compile it in: `@sjawhar/pi-envoy`, which every session loads, and `@sjawhar/pi-legion`, which a Legion pane loads beside it; claude-envoy inlines it too.
This file owns the interface between the two Oh My Pi plugins and the rules both follow.
`AGENTS.md` has the rules for changing the interface.

## Parts

- The plugin interface (`src/interface.ts`), below.

- The Legion modules: the daemon client, the claim boot, the `legion` tool's phase ops and the phase reminder.
  pi-legion and claude-envoy's MCP server both run them, so each host is a thin adapter.
  They read the daemon's answers through `@legion/contracts/legion-api` schemas, since the Go daemon owns that shape.

- The steps every host takes alike: a person's turn from Dispatch, the live view's session side, the commit trailers and the role skills.

- The harness both plugins' tests share, which runs them on a real Oh My Pi host.

## The interface between the plugins

- Each plugin bundles its own copy of `src/interface.ts`, so nothing in it is shared by import:
  the one object lives on `globalThis` under a `Symbol.for` key both copies compute.

- pi-envoy publishes into it from its factory; pi-legion reads it at `session_start` and refuses to run when it is absent or at another version.

- `ENVOY_PLUGIN_INTERFACE_VERSION` says which shape a copy expects.
  The two plugins install and release separately, so the daemon's boot gate (`packages/daemon/internal/daemon/bootgate.go`) refuses a pair whose interface versions differ.

- Store only process-wide state on the interface, never a function bound to one extension instance:
  Oh My Pi re-binds every extension factory for each in-process `task` subagent, so a stored callback would be a subagent's.

## Invariants

- Neither plugin's shipped code imports the other's:
  each bundles alone, so the import would inline a second instance of the sibling's state.
  pi-legion's `src/no-cross-import.test.ts` checks its imports with `test/cross-imports.ts`.
  Code both need goes here.

- Every tool schema field, the phase ops' included, is built with the host's Zod, `pi.zod` in Oh My Pi:
  Oh My Pi's converter reads internals only its own Zod produces, and one field from another Zod fails the whole extension load.

- A person's Dispatch post becomes the user's own turn only through `acceptUserTurn`, which every host runs.
  Any session on the bus can publish a frame saying a person wrote it, so only Dispatch's accept makes a turn, with the body Dispatch stored.

- `src/role-skills.json` is the one role skill catalog, which also names the Legion skills pi-legion ships, and `src/role-skills.ts` holds the one model-invocation policy.
  Each community skill it names, one a role loads but its release keeps for a person's command, loses its `disable-model-invocation` line in that row's copy, since no person types in a role.

- A module claude-envoy bundles imports Oh My Pi as types only: that host has none.

- No path that runs per model request, per watch or per history page reads a field Oh My Pi keeps behind an accessor, such as an older message's tag or content, a card's details or a custom entry's data, more than once per entry per process (`src/read-once.ts`); a projection that wraps an entry names the entry it wraps, so its readers share the entry's read.
  Oh My Pi parses an entry's stored record again on each such access, so a walk of a long session's branch that read them each time would block the loop for seconds; pi-envoy's extension test counts those reads over a stored session.
  `storedFacts` reads a custom message's details only for the types a reader keys on (`KEYED_CUSTOM_TYPES`): Oh My Pi keeps no details larger than a few hundred bytes in memory, so each such read parses the whole stored record, and Oh My Pi runs a full collection after each 16 MiB of records parsed, which holds the loop for up to most of a second on a long session.

- A reader that walks a session's entries on every model request or history page walks only the entries the session gained since it last walked that array (`src/grown-fold.ts`): in a tree of entries, an array that holds the entry a walk ended at, at the place it ended, holds every entry before it.
  A model request of a long session otherwise walks hundreds of thousands of entries for each such reader, and together they block the loop for most of a second.

- While the history source hands the same array of messages, a page after the first reads only its own rows and the rows the array gained: the agent stream places the transcript's rows once, keeps them in place order and walks only the rows that array gains (`AgentStreamPublisher`'s page index); a source that hands a new array has its rows placed again.

- The walk that arms the agent stream after a restore of part of the transcript, at the first watch or at a branch move a viewer watches, reads the whole transcript in slices of the event loop, and so does the history page index (`src/agent-stream.ts`).
  The stream arms, and puts anything on the wire, only once that read has placed every entry, so no frame, replay or cursor carries a place it would change; a record or a watch that comes meanwhile waits for it.
  Each arm puts the state and the replacement on the wire once, and nothing before it: a watch announces an arm its own call makes, the stream announces any later arm, and a restore that arms the stream says so, so its caller adds no replacement.

- The session and role commit trailers come from a jj config overlay, never from the role, and a failure gives no trailer rather than a wrong one.

- The claim boot takes the session's Envoy name at its first turn, or at a bound if no turn comes: the listener hands a role's kept lane over the moment the role is claimed, so a claim before the daemon's task would let that lane take the first turn, and a session given no task would stay unaddressable without the bound.

- The phase reminder stays quiet while the same confirmed wait stands and the session has had no ordinary news for it.
  The daemon's owed answer normally establishes that wait.
  When the host observes a daemon-confirmed declaration with a wake time during the current turn, settlement can use that declaration while the same wait still stands.
  Resume and due checks use the daemon's owed answer.
  Ordinary news ends the quiet before its report reaches the daemon, and news the session could not send is kept for the same wait after relaunch.
  A tool call written as text still gets its correction during the wait, with no completion ask, and the architect's notice names that cause rather than an unanswered completion.

- The live view's publisher signs every cursor it hands out, its own and those an adapter mints (`mintCursor`), with a key of its process, so a history request reaches only a page or an image the session listed, never a path or an id the request names.
  It answers each image's pieces itself from the bytes the adapter reads again (`imageData`), so no adapter keeps a piece size of its own.

- A redraw of a result the ring no longer holds reads that one result from the history source when that result is among those a transcript page served or the ring dropped, of which the publisher keeps a bounded set, since a viewer can hold it from that page, a ring page or a live frame.
  It sends the result as a page draws it, under a new `seq`.

- A runtime's adapter only maps its records to lifecycle events of work, the start, end or link of a subagent or a background job, a call's resume of an ended subagent, the end of a process and the host's list of the work it runs when it takes the session up, and pi-shared alone derives the state of work from them (`src/agent-work.ts`): the status of each call that started work, each child's state, the order of the children, both counts of the children left out, and the fit of the `subagents` frame.
  One work holds every child of the session, a subagent's own subagents included: each event a subagent's own records give carries that subagent's scope, so the end of its process, a take-up that ends it and a move of its records to another branch reach the work below it and no other.
  By default a subagent's recorded end is no end of its process, so work of its own that runs on keeps running until a record or a process end ends it; an adapter whose runtime ends that work with the subagent's run maps that end to the end of its process too.
  A take-up ends only the work the adapter says the process serving the session never saw start and that the host's list leaves out, neither itself nor a child above it, since work a process starts can be missing from its own list.
  So a take-up ends the work below a child it ends, unless the serving process saw that work start.
  That work ended at the first exit an earlier process recorded at or after its newest record, the exit of the process that wrote that record, whether that exit is read before or after the work, or after a later exit that ended the work first; else at its newest record the module holds, or the record that named a child still pending, or at the newest record of the earlier processes, whichever is later, since it ran until that process ended, a child waiting on work of its own too.
  Work of that kind a later read adds ends so at the record that names it, where that record is dated at or before the take-up, whose time bounds what the earlier process wrote.

- The adapter tells the module the times the process serving the session served it, each serving from its start to the move that left it: a record of any of the session's files, a subagent's included, dated in one of them is that process's own and never an earlier process's, and any other record dated before the current serving's start is, the newest of each stretch between servings ending the work of that stretch; one read later moves the ends a take-up gave on, never back, but for an exit, which ends the work it is the first exit after as the rule above says.
  A record of a subagent's own file in a stretch between servings is the serving process's own too where the adapter says that process ran the subagent at that record's time (`ran`), since it ran the subagent on across that time or began it then, and any other record of it there an earlier process's; the module hands `ran` the ends the subagent's own records gave its process, since a run whose end the adapter never heard ran no longer than the first of them after its start.
  Work of an earlier serving of the serving process that a take-up ends, no record ending it, ended when that serving ended, a move's cut keeping its time across servings; work the adapter says that process saw start, which can be work that began inside a run of a child above it that the process saw start, from that run's start until it settled, after its last reply's calls ran, a later run's in any serving among them, by the time the record that named the work was dated, the take-up leaves.
  An exit the session's process recorded ends its open work and moves those ends on to it; one read apart from the records' order, as a process that exits after another took the session up leaves it, is the newest record of its stretch and ends only the work the serving process did not see start and that began by then.
  The end of a child's process that its own records or events give ends the work below it named before then, which ran no longer than that process; read after an end of the session's process or a take-up as late or later ended the child or that work, it dates them at it and holds them there, since the child's process ended by then.
  No record tells where one process's records end and the next one's begin within a stretch, so a later process's take-up dates an end no record holds again, at the newest record written before it, never earlier, while an end a record holds never moves.
  An earlier process's job whose id a later job takes ends by the same rule, and a later read moves that end on as it moves a take-up's, or back to the first exit after its newest record.
  A child's own record read after its end gives the child its start where nothing did, and moves an end no record gave, a process's, to that record, since the child ran until then.
  A run an event or a record of the runtime starts gives the child that start, after an end too, and a run that follows an end is no run its call began, so an adapter can tell the end of each; an end dated after the child's end, read before the record of the run it ends, ends that run once the run's start is read.
  The run a child's call began starts when the child's own session's first record was written, where the adapter read that record, before the event that started the run or after it, so a live view and a later read give one start.
  The runtime's own judgment that a run an event ended `completed` failed or was stopped, read later, makes that end `failed` or `incomplete`, at its own time.
  A runtime gives the id of a live job to no other job but can give an ended job's id to a later one, so a job id names one job at a time: a job started after another call's job that held its id takes the id, the old one ended first, so every later record naming the id reads the new job; an earlier process's job read after the new one started is kept apart, and only a record dated before the new job's start reaches it.

- The count of the children left out that a `subagents` frame sends holds only those it still pins, each with no end and each whose end the session's newest turn took, so an ended child leaves it at the next turn as a kept one leaves the frame; every publisher hands the module its turn start for this (`turnStartedAt`), and one whose frame pins an ended child by more than that start, as Oh My Pi's keeps each child the batch of background results that started the turn reports, its frame's own test (`pinned`).
  It stays exact past the module's bounds, except for a child the module let go of by id: neither a take-up's list nor a record of that child's end can be matched to it, so it counts as running until the end of its process, and once ended it counts only before the session's first turn.
  A child the module forgot past its limit keeps the row the result of the call that started it shows, and its page, from the row it showed as the work forgot it, which ForgottenChildren keeps (`src/forgotten-children.ts`).
  A resumed subagent's next run is the work of the call that resumed it, from the resume, for that call's status and end, and the call that ran it before keeps the end that run had; a `subagents` frame's entry still names the call that started the child, with the state and times of its newest run.
  A resume read before the child's own records gave the end of the run before, of a child with no end yet or one whose one end is a process's that came before any record said it ran, waits for that end, which reaches the call before: where it is dated before the resume, the resuming call takes the child's next run then, and the adapter reads that run as it does one a resume took at once (`resumed`); where it is dated at or after, the resume's message went to the run that end ended, as a message and an end that one file's records hold in order say.
  A resume dated at the very millisecond of an end went to the run that end ended whichever is read first, since one file's records then hold the message before the end, as Codex records a `followup_task` and the interrupt that ends that run.
  The end of the session's process at a known time, the bound a restart gives the end of the process before it, dates the work it ended then, so the next turn leaves a child it ended.
  A result's status and end come from `AgentWork.result` on every surface: those of the work the call started, which can outlive the call's own record, else the call's own.
  An event that moves a call's end names that call for a redraw (`callsMoved`) whether or not its status moved too, as an own end that replaces a boundary's end in the same `incomplete` state does, so a viewer holding the result draws its new end.

- An end the end of a process, a take-up or the host's cancel of a job gave a child says nothing of how its run went, so an end of the child's own of any kind replaces it, at that end's own time, earlier than the boundary's or not, and none of those ends replaces an end of the child's own, so an exit after a run's own end ends nothing.
  A child that such an end ended before it ran, with no start and no session of its own, keeps that end, since no run of it went on past it, unless the adapter says the serving process saw it run.
  The end of the run a child's call began that replaces such an end reaps at its own time the work below the child that end ended, and the work below it that its records name only later, since the run's end is what reaps it.
  The host's cancel of the job of a child's later run, a wake's, ends that run alone, as it ends a job, and the work the child started runs on, since the release cancels only that turn; a take-up's list that gives that cancel before the child's records read the run ends the run once they do (`laterRunCancelled`).
  A later run's start the adapter says the serving process saw, where the records read that run as part of the run before, which left no record of its end, is the child's start.
  A child's own last record, a reply that ended a turn, ends it so where nothing of its own ended it, but for a reply that stopped normally or failed while the child's own work still ran, since that reply paused on it; the adapter tells the module so where the child's own records show such work not yet delivered.
  Work below the child that had ended before that reply ran no longer then, though no record says how it ended, as work the end of an earlier run of the child reaped, so that reply paused on none of it.
  An aborted reply ends the run whatever still runs.
  A child's run ends at its own last reply in that run, whatever later record of its runtime gives its end, so every source gives one time, live, on a replay and at a take-up.

- A call with no result whose turn has ended goes out `incomplete` by one pi-shared rule (`settledCallStatus`) on every surface, so a viewer draws each call as the frames carry it.
  Each adapter feeds the rule the turn ends its runtime itself reports, in its records or in its host's own turn-end event (`turnEnded`), each a place in the conversation order rather than a time, since a frame compares it with its row's place.
  A `turn` frame's idle state ends no turn, since a host also reports it where only its link to the runtime dropped while a call runs.
  The publisher applies the newest boundary of the session to every frame it builds, through a clear, a replacement and a restore, and a child's page and card apply the child's end.

- A runtime adapter whose replies carry their own ending hands the publisher the notice of it, which the publisher keeps right after the reply through every record of the reply.
  A later record of the runtime that changes a notice's words sends it again under its id; one that withdraws it replaces the conversation as a branch move does, with a replay-needed notice, since no frame removes one row.

- The phase reminder, not the daemon, wakes a claim that sits between turns: a due timer of a phase worker that owes its phase sends the task the daemon records for its step (`POST /legion/v1/claims/task`), an architect's timer sends the task the daemon records for it, a timer whose owed read fails asks again at the reminder's interval, and a turn closed with no `session_stop` pass arms a timer for the reminder it earned.
  An empty answer does not end the asking: a timer that finds a worker owes nothing, or an architect's that finds no task, asks again at the reminder's interval and reports no wake, so the daemon's silence rule reads the claim's quiet as before.
  The daemon keeps the record of each step and its task and sends no task because an agent is silent.
  No task is read while a declared wait stands.

- Shared real-host test caches publish under locks bounded by the test or proof's deadline.
  Which of the two forms a plugin's tests take follows from how its targets are cut:
  pi-legion's plugin tests are one long target (`bun_test_plugin`), so its `before` hook prepares the cache, and preparation and workers use the same writable cache root inside that target's deadline; cold extraction, plugin parsing, acquisition and normal cleanup share that boundary.
  pi-envoy's `*_omp` targets are many of 60 s each, and in each of them the preparation would come out of the tests' own time, so Bazel builds one cache for them all (`//packages/pi-envoy:omp_test_cache`), outside every test's deadline.
  Ordinary OMP preparation observes direct-child completion and process-group absence before native validation or parse-database access, with finite file capture rather than an inherited pipe's EOF.
  Group absence does not cover descendants that left the group, establish the adopting reaper's promptness or guarantee disposal by a blocked or dead preparer.
  Exclusively owned private-build population, snapshot and metadata APIs run without a test's deadline or shared-cache lock, and pi-envoy's cache build is their one caller; each Oh My Pi that they or the build start is killed after 300 s, which only a hang reaches.
  Built-cache consumers leave their input immutable and serialize updates to their writable shared cache.
  Refusing optional cache retention must not keep a fixture's server, process or scratch directory alive; its cleanup owner still releases the remaining resources and preserves the failure.

## Build and deploy

Each plugin's bundle inlines this package; nothing builds it alone.
A change here releases pi-envoy, pi-legion and claude-envoy, whose entries in `.github/release-version-args.json` name it.

## Where to start

- `src/interface.ts`

- `src/accept-user-turn.ts`

## Component notes

- `.dispatch/architecture/pi-shared.md` at the repository root: the Oh My Pi plugin interface and the modules both entries inline.

- `.dispatch/architecture/dispatch-agent-conversations.md`: the live view of an agent, whose session side is `src/agent-stream.ts`.
