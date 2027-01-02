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
  The goal context reader reads the selected plan and task states through the daemon and joins them with Dispatch's approved spec and last goal-check document.
  A regular completion with the current task's report identity goes directly to Dispatch with the host's session credential.
  The identity belongs to the task message, not to the claim or the session: a reused session can receive the next task before the previous turn ends.
  A bound merger can send the head and merge commit of its protected delivery in the same report, which Dispatch checks against the recorded merge.
  The task report sender saves the submission and its request key in the session's SQLite store so it can retry after a restart.
  A conflict refusal gets a fresh key for the next send, so Dispatch can make a new decision.
  After a conflict refusal, a call with the same text asks under the new key, and a call with other text saves a new report, also when the refused report was since accepted under its new key.
  Once a newer report is saved for the same task identity, no older report of it is sent again, in the send loop or after a restart.
  If Dispatch already holds different facts for the submission, the conflict ends the pending report.
  When the report that Dispatch took is in the store with another verdict, the answer names that verdict and the issue's architect: only the issue's daemon can return a taken report.
  When the store does not know the verdict that Dispatch took, a report with a verdict hears that, and to write to the architect if it is not its own.
  An input refusal, an in-flight key response, or a send whose outcome is unknown keeps the same key for replay.
  Startup replay includes an unanswered resend of a previously refused report.
  When Dispatch takes a replayed report that it refused before, the sender tells the agent that the report now stands.
  A delayed refusal notice leaves a newer send pending while its outcome is unknown.
  Changing the pull request repository or number replaces the pending report under a new key.
  An accepted response settles its own submission, and Dispatch decides which of two in-flight reports counts.
  After ten minutes of waiting for Dispatch to confirm the pull request's identity, the sender uses the host's Envoy publisher to tell the architect and records the acknowledgment in SQLite.
  The sender asks the daemon for the current architect at publication time and uses the root architect when the answer names no owner.
  Notice attempts run separately from report retries.
  The sender uses the saved request key to deduplicate a notice if the process stops after publishing it and before recording the acknowledgment.
  A completion without a task report identity goes to the daemon, as do production checks.

- The steps every host takes alike: a person's turn from Dispatch, the live view's session side, the commit trailers and the role skills.

- The check-in timer (`src/check-in-timer.ts`): it reads the check-ins that name a session, waits for each due time, has Dispatch record the reminder and gives the host the message Dispatch composed for the agent, unchanged.
  It reads them from the issue list with `check_in=<session>&include=check_in`, every page; a Dispatch that refuses `check_in` as an unknown query key is older than the filter, and the client reads that Dispatch's session list of check-ins in its place.
  It keeps the request key while the write's outcome is unknown and reads the schedule again after an unavailable answer.
  A refusal whose answer echoes the request key is one Dispatch kept under that key: it ends that check-in's wait, and the timer sends the reminder again only after it reads the list again, so the same refused write does not go out each minute.
  It reads the list at once after a refusal of a paused check-in, a closed issue or another session's check-in, and after a kept refusal whose key was made before the latest `check_in.changed` notice or Envoy connection, or for a due time other than the one the refused attempt read, since such a refusal can be stale.
  A refusal without the echo, such as a `403` for a token that may only read, kept nothing, so the timer sends it again each minute with the same key.
  When Dispatch confirms a write without returning the reminder, the timer waits for the next due time.
  A Dispatch that has no check-in routes gets one info line and no retry each minute: the timer reads the list again only at the next Envoy connection or `check_in.changed` notice.
  pi-envoy runs it today; the Dispatch plugin takes it over when the plugins split.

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

- Each tool a plugin registers passes through `withoutHostIntent` (`src/host-intent.ts`), before any check of its fields:
  with `tools.intentTracing` off, Oh My Pi hands a tool the intent `i` that a model still sends out of habit, and our tools refuse a field they do not name.

- A person's Dispatch post becomes the user's own turn only through `acceptUserTurn`, which every host runs.
  Any session on the bus can publish a frame saying a person wrote it, so only Dispatch's accept makes a turn, with the body Dispatch stored.
  An accept refused with `ACCEPT_ALREADY_ACCEPTED` counts as one that did not land: Dispatch took another attempt, or an earlier request of this session whose answer was lost, and neither showed this frame's message.
  A host whose records say whether the message was shown asks for its earlier take (`resumesTake`): where Dispatch shows that this session took this attempt, and the records hold neither its end nor its line, the message is the person's turn.
  The records are asked for the message and the attempt alone, since a frame can name any edit time and any recipient.

- A message whose person was told of a Stop neither runs nor shows by itself, and Dispatch can hold what the person was told before the host's records do.
  So a host with a Stop reads the attempt at Dispatch (`src/stop-told.ts`) before it goes on with one that was begun here and has no completion, and after a refused accept that does not itself say that a Stop withdrew it.
  Dispatch's accept looks for an earlier accept and a later attempt before it looks at whether this attempt failed, so a Retry that the notice asked for hides `ACCEPT_FAILED`, and the read follows each of the three refusals.
  It also follows an accept without an answer, where the message came again or the session was stopped after Dispatch made it: a Stop speaks of the newest attempt that Dispatch made before it, also of one whose frame is still on its way.
  A direct post is a comment, and its own session may take one attempt of it again, so a host that did not read first would run a stopped post after a restart.
  A notice is known again only by its words, so a host that reads what a Stop told sends the texts of that file, and a changed wording adds one to its list.
  An attempt that failed after a session accepted it is read as failed by that session, whatever its words but one, and one that no session accepted is a Stop's only by its words, since Dispatch fails such an attempt too.
  The one exception is the text that a Stop withdrew the attempt (`STOP_WITHDREW`): a host sends it only for a withdrawal that its records hold, so it reads as Dispatch's own mark of a withdrawal does.
  A start tells a withdrawal that Dispatch does not show with that text where Dispatch made a later attempt, since only the newest attempt gets the mark, and otherwise says that the outcome is not known.
  A host on Envoy's native path tells a Stop that its records hold as `stop-not-known` in the same way, at each look until Dispatch shows an end of the attempt (`untoldStops`).

- `src/role-skills.json` is the one role skill catalog, which also names the Legion skills pi-legion ships, and `src/role-skills.ts` holds the one model-invocation policy.
  Each community skill it names, one a role loads but its release keeps for a person's command, loses its `disable-model-invocation` line in that row's copy, since no person types in a role.

- A module claude-envoy bundles imports Oh My Pi as types only: that host has none.

- No path that runs per model request, per watch or per history page reads a field Oh My Pi keeps behind an accessor, such as an older message's tag or content, a card's details or a custom entry's data, more than once per entry per process (`src/read-once.ts`); a projection that wraps an entry names the entry it wraps, so its readers share the entry's read.
  Oh My Pi parses an entry's stored record again on each such access, so a walk of a long session's branch that read them each time would block the loop for seconds; pi-envoy's extension test counts those reads over a stored session.
  `storedFacts` reads a custom message's details only for the types a reader keys on (`KEYED_CUSTOM_TYPES`): Oh My Pi keeps no details larger than a few hundred bytes in memory, so each such read parses the whole stored record, and Oh My Pi runs a full collection after each 16 MiB of records parsed, which holds the loop for up to most of a second on a long session.
  A start looks for the line of an accepted message only while the records hold no end of it (`handledMessages`), so a start does not parse each message that a person ever sent.

- A reader that walks a session's entries on every model request or history page walks only the entries the session gained since it last walked that array (`src/grown-fold.ts`): in a tree of entries, an array that holds the entry a walk ended at, at the place it ended, holds every entry before it.
  A model request of a long session otherwise walks hundreds of thousands of entries for each such reader, and together they block the loop for most of a second.

- While the history source hands the same array of messages, a page after the first reads only its own rows and the rows the array gained: the agent stream places the transcript's rows once, keeps them in place order and walks only the rows that array gains (`AgentStreamPublisher`'s page index); a source that hands a new array has its rows placed again.

- No frame carries the bytes of a picture in the conversation (`src/agent-stream-images.ts`).
  A message or a tool result lists each picture's type, size and a cursor, which the attached history's secret signs as it signs a history cursor.
  The cursor names the row by its history tie, which has a fixed length however long the tool call's id is, and the picture by its content part and a digest of its bytes.
  The history request finds the row in the ring or the transcript and answers with the bytes of the part that match the digest, in pieces within the page budget; each piece names the cursor of the next.
  A row whose parts moved still answers with the same picture, and a row that no longer holds it answers nothing, never another picture.
  A message or a tool result counts in `imagesOmitted` each picture part it does not list: past the limit, a stored `blob:` reference that holds no bytes, a missing or empty type, a type longer than the wire carries, data that is not base64, a part that stands for such a picture with `omitted: true`, or no attached history.
  Base64 without padding or with line breaks is listed and sent padded.
  A picture part with neither data nor a byte count, and no `omitted: true`, lists nothing and counts nothing, so it keeps its `[image]` text.
  A picture part with a type and a byte count but no data is a picture whose bytes only the runtime's record keeps, as Claude Code's mod posts a picture too large for its post: it is listed, its cursor names the picture by that byte count in place of a digest, and the record answers with the part at that place when its bytes have that count, and with no other part.
  Claude Code's publisher gives a picture part its type and bytes wherever Claude Code recorded the picture as base64, in a message, an event or a tool result.
  Codex's rows do the same for a picture that a person's message or a tool's output records as a base64 data URL with a type; a person's picture that Codex records only by its local path or by a remote address lists nothing, and Codex passes the text `[image]` for a generated image.
  In the Codex live view, `sizedImage` replaces each picture part as an event enters the drawing, so no waiting event, row or kept tool result holds picture bytes, and the rollout answers the read.
  The rollout's follower keeps the last line it read, with any picture in it, until the next one.
  `sizedImage` gives a picture it can read as its type and byte count, a part that counts in `imagesOmitted` as `{ type: "image", omitted: true }`, and any other part as a bare picture part that lists and counts nothing; none of them holds a string cut from the data URL, so the row lists and counts what a row read from the rollout does, before and after a late failure.
  The rows of Claude Code and Oh My Pi keep their pictures' bytes in the ring.
  An event row lists its pictures as a message does: an Envoy card, a collaborator's prompt, an `@file` mention, `!command` output, developer and hook context, generated input and Legion turns.
  A tool result also lists the pictures it records in its own facts rather than its content, as `generate_image` does in `details.images` and a device dispatch in `details.xdev.inner.images`.
  A row keeps a description of each such picture, its place, type, byte count and digest, and never its bytes: the facts are read once for the description, and again when a viewer asks for a picture's bytes.
  The ring keeps an event row, an Envoy card, and a tool result that records pictures in its own facts without those pictures' bytes, so a frame lists them from the descriptions and the transcript answers the read, as it answers the read of an older row.
  Such a card or tool result keeps only a weak reference to the host's own row, which answers a read that comes before the transcript holds the row.
  A picture in the content of a person's or an agent's message, or of a tool result, stays with its row while the ring holds it.
  A row lists the first 16 pictures it can send and counts every other picture part, so a part that holds no bytes hides none.

- The walk that arms the agent stream after a restore of part of the transcript, at the first watch or at a branch move a viewer watches, reads the whole transcript in slices of the event loop, and so does the history page index (`src/agent-stream.ts`).
  The stream arms, and puts anything on the wire, only once that read has placed every entry, so no frame, replay or cursor carries a place it would change; a record or a watch that comes meanwhile waits for it.
  Each arm puts the state and the replacement on the wire once, and nothing before it: a watch announces an arm its own call makes, the stream announces any later arm, and a restore that arms the stream says so, so its caller adds no replacement.
  A walk that reads in slices (`src/loop-slice.ts`) ends each slice on a timer of no delay, not an immediate: Bun runs an immediate queued outside another immediate's callback before the timers that are due, so the host's display and its terminal input would wait out a second slice.

- The agent stream's publisher asks its host from which sessions the transcript comes at each state frame, replay and history answer it sends, never once for all: a branch or a late read changes the answer under a live publisher.
  The host is required to give one, so a new host cannot leave it out; one that cannot tell gives `UNKNOWN_TRANSCRIPT_SOURCES`.
  Where the answer changes while a viewer watches, the host has the state sent again.
  A source-only announcement for a transcript switch does not resend the lists of the transcript that was left; a full state announcement still sends work before its replay-needed notice.

- The session and role commit trailers come from a jj config overlay, never from the role, and a failure gives no trailer rather than a wrong one.

- The claim boot takes the session's Envoy name at its first turn, or at a bound if no turn comes: the listener hands a role's kept lane over the moment the role is claimed, so a claim before the daemon's task would let that lane take the first turn, and a session given no task would stay unaddressable without the bound.
  A claim is the session's registration at the listener and then the role itself.
  It is made again (`claimRoleAgainOnBusy`) after 1, 2, 4, 8 and 16 s and then every 30 s, until it lands or the session stops, for each failure that an outage gives: a connection that was refused or reset, an answer that did not come in time, a 503, and a session with no relay subject yet.
  Oh My Pi registers again at each try, and Claude Code and Codex register only until the listener has accepted a registration of the session.
  Any other answer ends the claim, since the listener judged it, but after a 408 or a 5xx other than 503 `setRole` first asks again itself for up to 30 s.
  A credential that the secrets broker refuses ends the claim too, whatever the tries before it met: after a request without an answer, that failure is an `EnvoyCredentialError`.
  The failure can be the cause of another error, and the plugin that reads it is not the one that made it, so `claimAgainReason` reads the names of an error and of its causes.
  An answer or a credential failure among them decides, and without one a connection failure among them has the claim made again, whether or not it carries a cause of its own.
  A pi-envoy older than that name throws an `EnvoyUnansweredError` with the credential failure as its cause and with that failure's own message, and the message tells it from a request that got no answer.
  Each try after the first asks for the role only if no other session holds it (`/v1/roles/set-if-holder`), so a session that comes back from an outage leaves the role with a session that took it meanwhile.
  Three repeats inside `setRole` ask outright instead, and can take it: those after a first claim whose connection was refused, and those after a first claim that the listener answered with `role_claim_not_written`, each for up to 30 s, and each one after a 405 from an older listener, which has no conditional route.
  A claim names as replaced only the session that the daemon gives, because the listener hands that session's messages over with the role.
  Where a repeat finds the role still with an earlier session of the same process, because handing it back failed in the outage, pi-envoy hands it back again and asks once more in that try.
  If handing it back fails again, the role stays with the earlier session: the try fails with that session's name and the reason, and the claim is made again like any claim that met that failure.
  A claim that a person typed stops after five tries and shows its failure.
  A role that the session held in an outage counts as regained at the first heartbeat that the listener answers again, and a Legion claim then sends `claims/ready` once more.
  A role that the session took after the outage does not, since the outage took nothing from it.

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

- The phase reminder saves a 429's `Retry-After` floor as its report key's not-before time, and a floor too long for a number is saved as `Number.MAX_VALUE`, not `Infinity`: the record's JSON writes `Infinity` as `null`, which the restore drops, so a relaunched host would tell the architect before the wait ends.

- The phase reminder has at most one publication of a report key in flight: a reminder that comes before its answer publishes nothing, since a second attempt could go out inside the `Retry-After` that answer names.

- Shared real-host test caches publish under locks bounded by the test or proof's deadline.
  Which of the two forms a plugin's tests take follows from how its targets are cut:
  pi-legion's plugin tests are one long target (`bun_test_plugin`), so its `before` hook prepares the cache, and preparation and workers use the same writable cache root inside that target's deadline; cold extraction, plugin parsing, acquisition and normal cleanup share that boundary.
  pi-envoy's `*_omp` targets are many of 60 s each, and in each of them the preparation would come out of the tests' own time, so Bazel builds one cache for them all (`//packages/pi-envoy:omp_test_cache`), outside every test's deadline.
  Ordinary OMP preparation observes direct-child completion and process-group absence before native validation or parse-database access, with finite file capture rather than an inherited pipe's EOF.
  Group absence does not cover descendants that left the group, establish the adopting reaper's promptness or guarantee disposal by a blocked or dead preparer.
  Exclusively owned private-build population, snapshot and metadata APIs run without a test's deadline or shared-cache lock, and pi-envoy's cache build is their one caller; each Oh My Pi that they or the build start is killed after 300 s, which only a hang reaches.
  Built-cache consumers leave their input immutable and serialize updates to their writable shared cache.
  Refusing optional cache retention must not keep a fixture's server, process or scratch directory alive; its cleanup owner still releases the remaining resources and preserves the failure.

- A real-host test's home is removed only after every process that has it as its `HOME` has ended.
  Oh My Pi leaves a worker daemon in its home that outlives a killed host by up to 18 s, and a daemon that is still starting makes a removed home again.

## Build and deploy

Each plugin's bundle inlines this package; nothing builds it alone.
A change here releases pi-envoy, pi-legion and claude-envoy, whose entries in `.github/release-version-args.json` name it.

## Where to start

- `src/interface.ts`

- `src/accept-user-turn.ts`

## Component notes

- `.dispatch/architecture/pi-shared.md` at the repository root: the Oh My Pi plugin interface and the modules both entries inline.

- `.dispatch/architecture/dispatch-agent-conversations.md`: the live view of an agent, whose session side is `src/agent-stream.ts`.
