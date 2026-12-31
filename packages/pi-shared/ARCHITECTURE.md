# Pi Shared architecture

`@legion/pi-shared` is a private package, never published, holding what Legion's agent plugins must do alike.
Two of the Oh My Pi plugins compile it in: `@sjawhar/pi-envoy`, which every session loads, and `@sjawhar/pi-legion`, which a Legion pane loads beside it; claude-envoy inlines it too.
This file owns the interface between those two plugins and the rules both follow.
`AGENTS.md` has the rules for changing the interface.

## Parts

- The plugin interface (`src/interface.ts`), below.

- The Legion modules: the daemon client, the claim boot, the `legion` tool's phase ops and the phase reminder.
  pi-legion and claude-envoy's MCP server both run them, so each host is a thin adapter.
  They read the daemon's answers through `@legion/contracts/legion-api` schemas, since the Go daemon owns that shape.
  A regular completion with the current task's report identity goes directly to Dispatch with the host's session credential.
  The identity belongs to the task message, not to the claim or the session: a reused session can receive the next task before the previous turn ends.
  A bound merger can send the head and merge commit of its protected delivery in the same report, which Dispatch checks against the recorded merge.
  A completion without a task report identity goes to the daemon, as do production checks.

- The steps every host takes alike: a person's turn from Dispatch, the live view's session side, the commit trailers and the role skills.

- The harness both plugins' tests share, which runs them on a real Oh My Pi host.

## The interface between the plugins

- Each plugin bundles its own copy of `src/interface.ts`, so nothing in it is shared by import:
  the one object lives on `globalThis` under a `Symbol.for` key both copies compute.
  Call `envoyPluginInterface()` at each use so the plugin reads the current process-wide object from its key.

- pi-envoy publishes into it from its factory; pi-legion reads it at `session_start` and refuses to run when it is absent or at another version.

- `ENVOY_PLUGIN_INTERFACE_VERSION` says which shape a copy expects.
  The two plugins install and release separately, so the daemon's boot gate (`packages/daemon/internal/daemon/bootgate.go`) refuses a pair whose interface versions differ.
  Change the version when the shape of `EnvoyPluginInterface` or what either side reads from it changes.

- The daemon's load probe (`packages/daemon/internal/daemon/probe.mjs`) uses the `Symbol.for` strings of `ENVOY_PLUGIN_INTERFACE_KEY`, `LEGION_PLUGIN_LOADED_KEY` and `LEGACY_LEGION_LOADED_KEY`.
  Renaming any of those keys requires the probe to change with the plugins.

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
  An accept refused with `ACCEPT_ALREADY_ACCEPTED` counts as one that did not land: Dispatch took another attempt, or an earlier request of this session whose answer was lost, and neither showed this frame's message.

- A message whose person was told of a Stop neither runs nor shows by itself, and Dispatch can hold what the person was told before the host's records do.
  So a host with a Stop reads the attempt at Dispatch (`src/stop-told.ts`) before it goes on with one that was begun here and has no completion, and after a refused accept that does not itself say that a Stop withdrew it.
  Dispatch's accept looks for an earlier accept and a later attempt before it looks at whether this attempt failed, so a Retry that the notice asked for hides `ACCEPT_FAILED`, and the read follows each of the three refusals.
  It also follows an accept without an answer, where the message came again or the session was stopped after Dispatch made it: a Stop speaks of the newest attempt that Dispatch made before it, also of one whose frame is still on its way.
  A direct post is a comment, and its own session may take one attempt of it again, so a host that did not read first would run a stopped post after a restart.
  A notice is known again only by its words, so a host that reads what a Stop told sends the texts of that file, and a changed wording adds one to its list.
  An attempt that failed after a session accepted it is read as failed by that session, whatever its words, and one that no session accepted is a Stop's only by its words, since Dispatch fails such an attempt too.

- `src/role-skills.json` is the one role skill catalog, which also names the Legion skills pi-legion ships, and `src/role-skills.ts` holds the one model-invocation policy.
  Each community skill it names, one a role loads but its release keeps for a person's command, loses its `disable-model-invocation` line in that row's copy, since no person types in a role.

- A module claude-envoy bundles imports Oh My Pi as types only: that host has none.

- No path that runs per model request, per watch or per history page reads a fact it keys on from a field Oh My Pi keeps behind an accessor, such as an older message's tag or a card's details, more than once per entry per process (`src/read-once.ts`); a projection that wraps an entry names the entry it wraps, so its readers share the entry's read.
  Oh My Pi parses an entry's stored record again on each such access, so a walk of a long session's branch that read them each time would block the loop for seconds; pi-envoy's extension test counts those reads over a stored session.
  Apart from the facts below, a message's content and a custom entry's data are read on demand when a row is rendered, once for each commit or history page that renders the row, and the ring keeps the rendered frame, not the content (pi-envoy's `ARCHITECTURE.md`).
  `storedFacts` reads the tag of a user or custom message, and a custom message's details only for the two types a reader keys on, an Envoy card and a skill prompt: Oh My Pi keeps no details larger than a few hundred bytes in memory, so each such read parses the whole stored record, and Oh My Pi runs a full collection after each 16 MiB of records parsed, which holds the loop for up to most of a second on a long session.
  It keeps only what a reader reads: a card's event id, dedupe key and Dispatch message id as non-empty strings, and a skill prompt's submitted prompt, or its name and arguments when it has no prompt, each cut at `AGENT_STREAM_LIMITS.partChars` with `capAgentStreamText`.
  A card also keeps the handled identity it was written with (`envoyIdentity`), which the records parse, and whether it carries the local-notice mark.
  A card without an event id has its content read once, in the same read: the head of its text for the event id it names and, when it has neither a minted card key (`envoyCard`) nor a Dispatch message id, its whole text for the card's key.
  A start looks for the line of an accepted message only while the records hold no end of it (`handledMessages`), so a start does not parse each message that a person ever sent.

- A reader that walks a session's entries on every model request or history page walks only the entries the session gained since it last walked that array (`src/grown-fold.ts`): in a tree of entries, an array that holds the entry a walk ended at, at the place it ended, holds every entry before it.
  A model request of a long session otherwise walks hundreds of thousands of entries for each such reader, and together they block the loop for most of a second.

- While the history source hands the same array of messages, a page after the first reads only its own rows, the rows the array gained and what its source reads to build those rows: the agent stream places the transcript's rows once, keeps them in place order and walks only the rows that array gains (`AgentStreamPublisher`'s page index); a source that hands a new array has its rows placed again.
  Claude Code's source builds a TaskCreate or TaskUpdate result's change to the task list from the task rows it folded as it indexed the transcript, so for each such result on a page it reads the task rows since the checkpoint before the result, or since the page's previous such result when at most one checkpoint spacing of task rows lies between them (`planFold` in claude-envoy's `src/claude-transcript.ts`).
  The index keeps each row's place, its index in the array and a short key, and only a weak reference to the array, so it holds no message and grows with the number of rows, not with their size.
  The short key is the row's key when that is a message or tool key (`m:` or `t:`) of at most 43 printable ASCII characters, and otherwise the row's tie (`transcriptIndexKey` in `src/agent-stream-history.ts`).
  The index works out the tie of a row that keeps its key, a SHA-256 digest of the key, only where a page needs it: to order two rows at one place, for each row the page returns, and to find the row a picture cursor names.
  `retained()` reports the index, the coverage walk of the source and the started and ended tool call ids at what the heap test measures each entry to keep (`agent-stream-heap.test.ts`); an index or coverage row is reported at what it keeps just past 16,384 rows, where Bun's map table grows and a row keeps the most of the sizes the test measures (4,000, 16,385 and 50,000 rows), so a larger index is reported above its heap.

- The ring keeps, for each row, only the frame it shows, rendered from the message once and cut to one frame while it is built (`renderBody` in `src/agent-stream-render.ts`): the frame's fields as UTF-8 bytes, the tool describer's fields beside them, and the description of its pictures (`RenderedBody`).
  It keeps no reference to the message and no string read from it, except for the one assistant message that the host still streams: the ring renders each snapshot from that object until the message ends.
  After a compaction Oh My Pi keeps an older entry's large fields in a store and reads them back at each access, so a copy of the message, or a value read from it and kept, would hold that body in memory for the session.
  Each string a row keeps, such as its key or tie, is a copy, since a slice of a longer string keeps the whole string in memory.
  The ring charges a row the bytes of its arrays, two bytes per character of its strings, a fixed `ROW_FIXED_BYTES` for its objects, `ROW_ARRAY_BYTES` for each array its body keeps beside the frame (the describer's fields, the description of its pictures) and `ROW_PICTURE_STATE_BYTES` for its picture state (`storedAgentStreamRow`); the heap test measures each of these layouts and fails if one costs more than its charge.
  The ring evicts its oldest rows past 200 rows or past `AGENT_STREAM_RING_BYTES` (2 MiB) charged bytes; the streaming row does not count toward the 200.
  A row that does not fit even without the describer's fields is not kept: where history is attached and its source can page the row, the ring gives it up with every older row, so history pages serve them from the transcript, and otherwise the stream reports the row (`row-over-budget`).
  A source that reads the transcript asynchronously proves that it can page the row only by reading the row's body in its body-read scope (`withMessageBodies`) and finding the row's key at its place; until then the ring keeps the older rows, and where that read fails, does not find the row or supplies another row, it keeps them and the stream reports the row.
  A source that reads the transcript at once proves it by the row's place in the transcript's walk.
  A message longer than one frame keeps the parts that fit and the truncation marker, as a history page shows it, and its live frame is cut the same way.
  A text built before a cut, such as a tool call's arguments or a tool result's joined text, stops one character past the longest text `capAgentStreamText` returns unchanged, so its cut is the cut of the whole text.
  Arguments are built that way only while they hold plain JSON values: plain objects and arrays whose properties are own data properties, strings, numbers, booleans and null.
  Arguments that hold anything else before the cut, such as a class instance, a proxy, an accessor, a `toJSON` method, a function, or an object property whose value is `undefined` or a symbol, are serialized whole with each string capped and then cut (`fullArguments`), so that fallback reads all of them.
  A cycle before the cut, or arguments that `JSON.stringify` cannot serialize, such as a BigInt, show `[unserialisable arguments]`.
  A frame carries the describer's fields only while the frame with them fits; a call's start and its running status come from the stream at each frame.

- No frame carries the bytes of a picture in the conversation (`src/agent-stream-images.ts`).
  A message or a tool result lists each picture's type, size and a cursor, which the attached history's secret signs as it signs a history cursor.
  The cursor names the row by its history tie, which has a fixed length however long the tool call's id is, and the picture by its content part and a digest of its bytes.
  The history request finds the row in the ring or the transcript and answers with the bytes of the part that match the digest, in pieces within the page budget; each piece names the cursor of the next.
  A row keeps the type, byte count, digest and place of each picture its frame lists, and a count of the others, never their bytes.
  The bytes of a picture whose row the transcript does not hold yet come from the picture hold (`PictureHold`), which keeps its own copy of at most 32 pictures and 6 MiB decoded (`PICTURE_HOLD_COUNT`, `PICTURE_HOLD_BYTES`), each owned by the row versions that list it: a new picture evicts the oldest, and a batch or a restore takes only the room that is free.
  A held picture is released once a read through the attached history returns bytes with its digest; from then on the transcript answers the read, as it answers the read of an older row.
  A row whose parts moved still answers with the same picture, and a row that no longer holds it answers nothing, never another picture.
  A message or a tool result counts in `imagesOmitted` each picture part it does not list: past the limit, a stored `blob:` reference that holds no bytes, a missing or empty type, a type longer than the wire carries, data that is not base64, no attached history, or bytes that neither the hold keeps nor the attached history has shown that it can serve.
  Base64 without padding or with line breaks is listed and sent padded when it holds at most `PICTURE_NORMALIZE_CHARS` (8 MiB) characters besides its whitespace; longer data is counted, not listed.
  A picture part with no data lists nothing and counts nothing, so it keeps its `[image]` text: Claude Code passes a picture in a message that way.
  Claude Code passes a picture in a tool result as the text `[image]`, and Codex passes the text `[image]` only for a generated image.
  An event row lists its pictures as a message does: an Envoy card, a collaborator's prompt, an `@file` mention, `!command` output, developer and hook context, generated input and Legion turns.
  A tool result also lists the pictures it records in its own facts rather than its content, as `generate_image` does in `details.images` and a device dispatch in `details.xdev.inner.images`.
  The facts are read once at the render, for the description and the hold's copy, and again when the transcript answers a read of a picture's bytes.
  The pictures of the message that the host still streams are read from that message.
  A conversation row lists and counts only the picture parts its frame keeps, an event or a card only those whose place its kept text holds, and a tool result only those among the parts its joined text reached before it stopped; none opens a part after the one its text cut falls in.
  A delivered message lists and counts the pictures of all its parts, and a tool result opens at most 32 of the pictures in its facts and counts the rest unopened.
  Of the parts it opens, a row lists the first 16 pictures it can send and counts every other picture part that has data, so a part that holds no bytes hides none.

- The walk that arms the agent stream after a restore of part of the transcript, at the first watch or at a branch move a viewer watches, reads the whole transcript in slices of the event loop, and so does the history page index (`src/agent-stream.ts`).
  The stream arms, and puts anything on the wire, only once that read has placed every entry, so no frame, replay or cursor carries a place it would change; a record or a watch that comes meanwhile waits for it.
  A replay asked while that read runs, or before a readiness the host tracks (`trackReady`) settles, waits for it at most `AGENT_STREAM_REPLAY_WAIT_MS`, and at that limit it is answered with an empty replay, which holds no frames.
  While 8 replays wait (`MAX_DEFERRED_REPLIES`), another is answered with an empty replay at once.
  After it sends an empty replay the stream owes a `replay-needed` notice, which it sends once it arms with history attached.
  A reset or a replacement of the conversation answers each waiting replay with nothing.
  Each arm puts the state and the replacement on the wire once, and nothing before it: a watch announces an arm its own call makes, the stream announces any later arm, and a restore that arms the stream says so, so its caller adds no replacement.
  A restore stores a row as committed, so that a later record of it is ignored, only where the host keeps journal order: without it, as on Claude Code and Codex, a live report of a row that the restore already read is drawn again.

- The agent stream's publisher asks its host from which sessions the transcript comes at each state frame, replay and history answer it sends, never once for all: a branch or a late read changes the answer under a live publisher.
  The host is required to give one, so a new host cannot leave it out; one that cannot tell gives `UNKNOWN_TRANSCRIPT_SOURCES`.
  Where the answer changes while a viewer watches, the host has the state sent again.
  A source-only announcement for a transcript switch does not resend the lists of the transcript that was left; a full state announcement still sends work before its replay-needed notice.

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
