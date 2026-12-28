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

- A person's Dispatch post becomes the user's own turn only through `src/accept-user-turn.ts`: `acceptUserTurn` for a frame, and `recoverReservations`, where its host asks for a handoff, for a reservation the session saved.
  Any session on the bus can publish a frame saying a person wrote it, so only Dispatch's answer to an accept or a recovery makes a turn, with the body Dispatch stored.
  A frame of an attempt a release before write receipts recorded handled and never accepted, as a stop between the two leaves it, makes the one accept that states so (`handled=before_receipts`), which Dispatch takes past its minute where nothing answered the attempt, and only where the host's record holds none of the Send's words, since such a release also kept as a card an attempt whose accept failed.
  Where that record or Dispatch's thread cannot be read, the frame stays unresolved (`UserTurnUndecidedError`), with no card and no turn, since a card could show the Send a second time.
  A frame whose accept or recovery Dispatch answers with such a release's acceptance, made without a write receipt and naming a reply, goes by Dispatch's thread and that record the same way, as a frame of an attempt that release handled does: the host's record that the release handled it can be gone, as a new pod's is, and the reply may be the session's own moved-Send reply, which says only that its relay closed before the host had the Send.
  The host records such an attempt handled by that release before its reservation goes (`recordBeforeReceipts`), so every later frame of it, after a restart too, goes the same way.
  A recovery pass that Dispatch answers so records the same and leaves the Send to its frame, handing nothing over: only Claude Code keeps that record, and its passes hand it no Send as the person's turn, while Codex's pass, which hands Codex a Send Dispatch holds accepted and unwritten, keeps none.
  A frame of an attempt that release accepted whose Send the host recorded delivered, as when a frame comes back after the Send ran, hands nothing over and posts nothing ("taken"), since the Send already reached the host.
  A frame that waited behind the hold of the host's bridge, which held this session's lines unanswered, makes its first accept state so (`handled=behind_bridge_hold`), which Dispatch takes past its minute where nothing answered the attempt, since the hold, not the person, kept that accept back.
  The host's own record of the hold decides, and covers only two waits: a frame on its first delivery whose hold ran from Envoy's store of it to its receipt, which the listener kept back behind the window those held lines fill, and a frame received within the minute whose hold ran from its receipt to the accept.
  A copy delivered before, or a wait with a gap in the hold, may have reached a host already or waited for another cause, so it keeps the minute.

- In every host, each action on an attempt of a person's Send or Aside runs through that attempt's one owner, one action at a time (`actOnAttempt` in `src/accept-user-turn.ts`): a frame's accept, a recovery step, a settle, a reply or refusal posted on the attempt, and the host's handoff.
  Under the owner an action reads the attempt's state and acts on that alone, so two paths never act on one attempt at once, and a path that finds the attempt settled by another leaves it alone.
  An action never waits under the owner for something that needs the same attempt, such as the host's queue, a Stop or the person, since the two would then wait for each other for good.
  A Stop records its withdrawal outside the owner, since that record only ever adds, and each path that would hand the Send over reads it under the owner; a BTW's reply, which answers an attempt nothing else acts on, and Oh My Pi's moved-Send reply, which must not hold up the returned copies of its frame, do not take the owner.
  The owner is module state, and each host process bundles one copy, so it covers one process: after a restart, the saved state and Dispatch decide.
  Codex processes restored reservations in order, including a step waiting for its attempt's owner.
  The next Send can reach the Codex inbox once the previous Send's handoff is recorded and its input is inserted.
  The hook can take the previous input later.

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
