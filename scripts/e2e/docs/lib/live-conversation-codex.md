# lib/live-conversation-codex.ts

The Codex session of [`live-conversation.ts`](../live-conversation.md#live-conversationts), on the stack [`envoy-session-delivery.sh --codex`](../envoy-session-delivery.md#envoy-session-deliverysh) starts, and its two proofs, `codexOldPluginScenario` and `codexHistoryScenario`.

The stand-in `codex` runs no model, so the driver plays the rest of Codex: it writes the session's rollout lines as Codex 0.154.0 writes them, and, after a tool call, runs each `PostToolUse` command the installed plugin's `hooks/hooks.json` declares, through `sh -c` in the session's directory, with `PLUGIN_ROOT` and `PLUGIN_DATA`, the event's JSON on its standard input, killed at the hook's own `timeout`.
It writes the `additionalContext` the hook printed into the rollout as a developer item of kind `hooks.additional_context`, word for word.
The stand-in runs the plugin's `SessionStart` hooks itself as it starts the session, and writes what each printed, with its exit status, only to its hook log (`--hook-log`, `CodexRuntime.hookLog`).
So the driver writes into the rollout, in the same way, each context those hooks gave Codex (`sessionStart`): of a hook that exited 0, the `additionalContext` of its JSON output, or else its whole output trimmed, which is how `codex-hook.js session-start` prints its context.
Every row whose sender is a delivery comes from the plugin itself: an Envoy card goes through the listener (`POST /v1/messages/send`) and a person's message through Dispatch (`POST /api/v1/agents/<id>/messages`, as the live view's Send makes it), and the plugin hands each to `codex queue` while the session is idle, or to its inbox for the hook while a turn runs.
No provenance record and no frame is written by hand.

A turn opens with a `task_started` line, and nothing the plugin does shows that its follower read that line, so `inTurn` sends an Envoy card after it.
A card that lands in the session's inbox says the follower read the turn's start; one that `codex queue` takes instead is an ordinary queued delivery, that turn ends, and a new one opens, at most five times.
`inTurn` runs its step inside the turn and then writes the turn's `task_complete` line, whether the step returned or threw, so a step that fails leaves no turn running for a later card to wait behind.
The plugin writes one delivery into the inbox behind another, and a write settles only when a hook takes it, so a person's message reaches the inbox only once a hook took the card before it.
So `hookTurn` makes two tool calls in the one turn.
It sends a person's message while the card waits, writes the first tool call, runs the hook, which takes the card, and writes the context the hook printed and the call's output.
Once the person's message waits in the inbox, it writes the second tool call, runs the hook, which takes that message, and writes that context and that call's output.
Each context is a developer item of its own, in the order the hook printed them: the card's row is the first item of the first context, and the person's row the first item of the second.
For each delivery the driver keeps, without its words, what the plugin recorded: `sent/<sha256>.json` for a queued text, with the run's start and whose message it was, or the record of the one context that carried it, and for a queued user message its client id and the time that version-7 id names.
The plugin keeps a context's record under the digest of its words and the byte the rollout ended at when its hook wrote it (`contexts/<sha256>/<byte>-<random>.json`).
As the plugin's own reader does, the driver asks of each context of those words in rollout order, and each takes the earliest record at or before the byte its row starts at that no earlier one took (`contextRecord` in `lib/live-conversation-codex-inbox.ts`).
For each `SessionStart` context it keeps, also without its words, its hook's command, its entry id and the plugin's record of it, as the report's `sessionStart`.

`codexHistoryScenario` writes the c-codex-frames rollout (`packages/claude-envoy/tests/fixtures/codex/rollout-kinds.jsonl`) but its three entries a delivery makes and the context of the plugin's own SessionStart hook, then each context the session's own SessionStart hooks gave Codex, then a queued Envoy card, a queued person's message, and a hook turn's card and person's message with a typed Dispatch item header.
Its cases are each event row of the fixture, with the id, sender and words of `conversation-kinds.frames.json`; each SessionStart context's row, under the sender that file gives the fixture's SessionStart context (`Codex hook`), which the host takes from the plugin's `contexts/` record, with the context as its words; and each delivery's row: a card under its sender with its message as its words, and a person's message as the person's row with its Dispatch tag.
It then waits until the host has published the hook's person's message: it subscribes the session's agent view over Dispatch's live socket as the rig's person, as the live view does, and waits up to 60 seconds for a message frame that names the message's Dispatch id (`dispatchMessageId`), in the replay the host answers or published after it.
Dispatch refuses a signed-in person's socket that names no page build, so the socket names `dev` in `web_build`, as [`lib/live-socket.ts`](live-socket.md#liblive-socketts) builds it.
The socket is the driver's own, so the page does not open the session before the rows that follow.
The merge base's host places a message the hook took once it sees the hook take it, past every row it placed before, so one it placed after reading those rows would stand below them, inside the replay window; the wait keeps that message older than the window on every run, on either host.
Without that frame, the hook's cases fail as a native operation.
It then writes 201 assistant rows and a turn whose card is queued at its end, which says the follower read past them, and only then opens the view, where `checkPhase` presses "Load earlier turns".
A baseline host answers no history page, so its presses read none (`historyOffered: false`) and every case is an omission, while the opening must still draw rows of the session's replay.

`codexOldPluginScenario` writes half the fixture and an assistant marker row, then opens the view and waits for that marker's exact words.
Each marker uses the timestamp of the fixture line before it, not the wall clock, so it stands after its half on the fixture's timeline, and both comparison runs use the same old host and fixture timeline.
The driver writes the other half and a second marker, which must arrive as a live frame.
After reload, the replay must contain both markers' captured wire IDs.
Neither marker counts as the required live fixture frame.

It records the host's version, the revision the stack built it from, the merge base the driver derived, and the SHA-256 of its `dist/envoy-channel.js` and of the stand-in, the fixture's SHA-256, and what the transport carried by mode and kind.
It fails unless that revision is the merge base, and unless frames in the shape the merge base's host writes and the head's does not crossed the transport (`OLD_HOST_FRAME_SHAPE`, `oldHostWitness`): a message frame with a tool-call part that names no `kind`, or a tool-result frame that names no `status`, since the head's host names each call's kind and each result's status through the shared publisher's `describeTools` and the merge base's names neither.
It reads `dispatch.log` only from the byte offset recorded at the start of the step.
It reads it, and the driver judges the browser's errors, only once the page's document has recorded an answer or a failure of every history probe it sent, and the console error of each of those probes answered 400 or more, within 60 s (`settledOldPluginRefusals`, `historyProbesOwed`): Dispatch logs a probe's 409 as it answers it, before the page records that answer and the console error after it.
A probe still owed then fails the step and excuses nothing: a probe with no answer or failure by its address, and console errors still to come by their count.
A probe an earlier document sent, which the page's reload abandoned, owes nothing, since the page may get neither an answer nor a failure of it, nor a console error of an answer that comes.
The page starts a document at the main frame's `framenavigated` event, which Playwright delivers in order with the requests, answers and console messages around it, so a probe the old document sent is never taken for the new one's.
It fails on a browser error and on a line there that `dispatchLogRefusals` refuses: an error, a warning that names an agent, a frame or a stream, or a request answered 4xx or 5xx.
The one exception is a reference run's console error for the merge base's own history support probe, which that web sends and its Dispatch answers 409 for a host with no history responder, and that Dispatch's log lines of those answers (`oldPluginRefusals`).
`ConversationPage` records candidate console-error URLs in `historyProbeErrors`.
It records response URLs, statuses and the public probe-header flag in `historyProbeResponses`.
It records failed HTTP transfers in `historyProbeFailures`, from Playwright's `requestfailed` event.
A transfer can fail after response headers arrive.
These report fields contain no other headers, request bodies or failure text.
The reference exception requires matching console-error and HTTP 409 counts.
Every browser error must come from the support probe's URL.
Every other probe response must be 2xx, and no probe transfer may fail.
Other statuses, failed transfers and unrelated browser errors invalidate the reference.
Run against the merge base's own Dispatch and web, it records each row that view draws, by its id and its words; run with that report, it requires each of those rows, live and after the reload.
