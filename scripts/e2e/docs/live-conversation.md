# live-conversation.ts

- `live-conversation.ts`

  Drives the live conversation event inventory through real Oh My Pi and Claude Code on the loopback delivery stack.
  One Chromium browser checks sender, exact event text, collapsed and expanded bodies, transcript order, duplicates, and both live delivery and replay.
  Run the same driver against the pinned baseline for the negative control.

This checks that the live view shows native conversation events in transcript order, live and after reload.
It uses [`envoy-session-delivery.sh --serve`](./envoy-session-delivery.md#envoy-session-deliverysh), a local database, the pinned runtimes, and the same Playwright package as the Dispatch browser tests.
Set `LEGION_TEST_PG_DSN`, `SESSION_DELIVERY_OMP` (or the pod's `LEGION_OMP_PATH`), and the delivery stack's model settings.
Pass a Chromium executable with `--chromium` or use Playwright's installed Chromium.
Put `TMPDIR` on a volume with room for the evidence and build outputs.
Go and Bun have separate caches.

From the head checkout, install the locked dependencies first.
The driver loads the Dispatch Playwright package before it starts the stack.

```sh
export GOCACHE="$TMPDIR/go-build" GOMODCACHE="$TMPDIR/go-mod"
export BUN_INSTALL_CACHE_DIR="$TMPDIR/bun-cache"
mkdir -p "$GOCACHE" "$GOMODCACHE" "$BUN_INSTALL_CACHE_DIR"
bun install --frozen-lockfile
bunx tsc --noEmit -p scripts/e2e/lib
```

Reuse the same caches and run the two commands in sequence, not at the same time:

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --baseline  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM"             # expect exit 0
```

The baseline builds both plugins and the web app from [the pinned main revision](https://github.com/cybermonklabs/legion/commit/ea1a15a6dd7ff40fe98228008d979e5071fe235e).
It uses the same driver, fixtures, and loopback services as the head run.
`--plugins-from REV` selects another revision.
`--web-dist DIR` accepts a prebuilt dashboard under `TMPDIR`, which the driver hands the stack as `SESSION_DELIVERY_WEB_DIST`.
For the baseline, build that dashboard from the same revision as the plugins.
Neither command switches branches or replaces the checkout's `web/dist`.

`--older-dispatch` marks a run whose Dispatch server and web app predate event rows, such as step 2 of `c-old-clients`: this checkout's plugins against `main`'s Dispatch.
Give it a dashboard built from that older revision with `--web-dist`, and an `envoy-dispatch` built from the same revision as `SESSION_DELIVERY_DISPATCH_BIN`, which the driver passes on to the stack with its environment.
An older web app draws an event frame, or an Oh My Pi Envoy card, as a person's row with the source heading as its first line.
The exposure guard then judges that row, whose DOM id is the frame's `e:` or `c<time>:` id, as the event it came from, so the event's own words do not count as exposure.
Every other row and every frame keep every guard.
The run's head expectations still fail where the older web app draws rows its own way, so step 2 reads the report's browser errors, the relay refusals in `dispatch.log` and the guarded-content cases.

One Chromium page sends in Dispatch's Send mode and observes its own live subscription.
The driver opens no second subscription.
The Send cases also watch live row insertions for a replaced Send element, lost composer or Send-row focus, and a moved reader's place.
The driver scrolls away from the live end when the pending Send appears.
Dispatch acceptance returns the page to the live end, so the driver scrolls away again.
Ordinary Sends use older history (`history`), anchored a few rows above the pending Send.
New rows above the Send appear below that anchor.
Both its viewport offset and `scrollTop` must stay within one pixel.
The busy Send uses `inside-send`, anchored on the pending Send itself.
Its top must be more than one pixel above the viewport's top edge.
Its bottom must extend more than one pixel below that edge.
The reader must also be more than one pixel from the live end.
Only the Send's viewport offset is compared, within one pixel.
Holding that offset can change `scrollTop` to compensate for the height inserted above it.
Each window records its baseline one animation frame after the driver's scroll.
An `inside-send` baseline also requires the geometry above.
For each insertion, the watch records the Send element and focus immediately.
It samples the reader's place in a task after the second animation frame's layout and ResizeObserver phase, against the window's existing baseline.
A row is unchecked if it arrived before that baseline, or if its window changed before the sample.
Ending the watch records pending insertions and waits for their samples.
It reads the final place in a task after the second animation frame's layout and ResizeObserver phase.
`report.json`'s `sendWatch` contains:

- `readerTarget` and whether the view could scroll.

- `baselines`: each window's anchor id, top and bottom offsets, `scrollTop`, and distance from the live end.

- Each insertion's place and `finalPlace`.

- `rowsAboveSend` and `rowsAboveSendWhileScrolled`: the above-Send insertions recorded and checked, respectively.

The head run fails when no Send case checked any row drawn above its pending Send while the reader was scrolled up.
One quick Send can check none: its rows can arrive in that unchecked gap.
The pinned baseline's viewer draws no pending Send row, so only the head run checks this watch.
A live Send is matched by its `data-dispatch-turn`, and after a reload it must keep its rendered place.
The Oh My Pi busy Send case sets the interrupt mode `wait` and the steering mode `one-at-a-time`, holds a foreground Bash call on a private FIFO, queues an RPC steer that asks for a second held call, and then presses Send.
Its body is one paragraph of 7,918 characters.
It has 96 numbered context sentences followed by `Reply CONVERSATION-PI-BUSY-SEND-ACK. Do not call tools.`
This makes the pending Send taller than the viewport.
Releasing the first FIFO draws the steer and the second call above the pending Send before the session takes it, and `report.json`'s `heldTurn` records the held call, the steering queue and the journal order.
On the head, the first FIFO release waits for the reader's after-acceptance baseline inside the pending Send.
The second release waits for an above-Send insertion checked against that baseline.
The case requires the `inside-send` target and valid inside-Send baselines.
At least one checked insertion must move the Send down the transcript by more than one pixel, measured by `scrollTop` plus its offset.
A long body or final place alone cannot pass.
The pinned baseline draws that Send at or above an earlier journal row.
Only this baseline case expects the wrong order.
It must still show the stored Send once, with its exact words and source.
Its `orderInversions` in `report.json` must record an inversion before reload and another after reload.
The head rejects every inversion, including this one.
The other inputs use Envoy's delivery API and the runtimes' native input and extension APIs.
The Oh My Pi cases cover all 45 indexed custom kinds, 28 additional kinds from pinned writers, and the historical `native-legacy-probe`.
The fixture uses `pi.sendMessage` for kinds without a dedicated runtime case.
The context and custom-event commands await each queued custom-message send before the next send or command completion.
The host writes those messages to its journal and the driver uses their native entry IDs.
The IRC case checks the sender and words separately from the runtime envelope.
The collaboration case checks the guest's exact name and literal punctuation, including a backslash and a literal entity.
Kinds with unknown producers keep the generic plug-in heading.

The native mode cases use `/prewalk anthropic/claude-fable-5-1` and the pinned host's `AgentSession.setVibeModeState`, not `pi.sendMessage`.
Keep the session on a different primary model, such as the default Haiku, because Prewalk skips a target that matches the primary model and effort.
The fixture disables tools for these prompts so Prewalk cannot continue through repeated tool calls.
It restores the previous tool roster and mount positions before the next case.
A separate observer counts one Prewalk plan and two equal-text Vibe notes from native `message_end` events.
Chromium compares each mode row with its neighboring user rows in that native order, not with the physical append order of the display metadata.
On head, each admission has its own display-only journal ID and one exact public row with the same wire ID live and after reload.
Both Vibe rows must start folded each time.
The pinned baseline must omit all three rows even though the same native observer sees the admissions.
The driver turns off both modes with `/prewalk off` and the same Vibe setter.
`report.json` records the exact control turn and its provider requests, which must carry neither the prior mode text nor its display metadata.

The instruction-section notice is a privacy control, not a visible event.
The extension sends a unique synthetic marker and the check requires its journal entry.
The marker must be absent from the wire and rendered thread both live and after reload.
A separate hidden custom notice must still appear on the head.
The fixture does not emit terminal-only `irc:relay` or `irc:workpool` observations.
It does not turn `source_session_init` or `task-launch-discarded` bookkeeping into messages.

The fixture tells the Oh My Pi model to give a fixed acknowledgement if the answer to the color ask starts a turn.
The driver still checks the native Dispatch answer record and does not ignore any browser errors.

An ordinary Pi prompt enters through the host's typed-input API.
The driver also submits a real `/skill:conversation-test-fixture` command and compares its person row with the agent's `skill-prompt` event.
After the unmanaged cases, the fixture claims a Legion role through Envoy.
Native RPC input appears under `Legion daemon`.
Native typed input with the controller tag appears under `Legion controller`.
The real composer sends different words into that same managed session, where they retain the stored Dispatch ID and person style.
The consumed fixture commands do not become their own conversation rows.

The Claude foreground Bash prompt enters through the native bridge and appears under `Legion`.
The real Claude composer Send remains a separate person row with its stored Dispatch ID.
For the followed-issue case, the driver asks Claude Code to call its native Envoy subscribe tool and confirms the follow in the listener.
The fixture person posts an issue message with no target or delivery mode.
The driver finds its `message.created` card in Claude's journal by the message ID that Dispatch returned.
On head, the wire and the rendered row must show the exact source heading, live and after reload.
Both must match the journal card's author, issue, kind, and exact body.
The Claude picture case sends a synthetic image through the fresh bridge's private Unix socket.
It checks the native user image block, the wire's `[image]` part, and the rendered placeholder.
It checks Claude's startup attachments in the opening replay because the bridge needs a first prompt to start Claude's channel.
The runner creates its synthetic skill in a private copy of the Claude Code fixture plugin for that run.
It checks the queued turn's `task_reminder` and the post-`/compact` `invoked_skills` as distinct attachments.
The compaction row takes its ID from `compact_boundary` and its body from the linked `isCompactSummary` record.
The only seeded journal is an invented Oh My Pi version-2 session with a `hookMessage` entry.
The driver opens the view before it resumes that session and does not edit the journal after resume.

The Oh My Pi roster case uses `anthropic/claude-fable-5-1` for two turns.
This model keeps the original prompt when the tool roster changes, so the runtime sends a roster notice.

The Oh My Pi background Bash case waits on a private FIFO made with `mkfifo`.
The driver releases it only after the original prompt yields and the first assistant reply exactly acknowledges the linked Bash job.
The job must deliver the matching command's exact output, and the second exact acknowledgement must follow the result row.

The Claude Code fixture enables the runtime's token-count reminder.

Set `ANTHROPIC_BASE_URL` to the model gateway for the continued-turn reminder case.
The loopback proxy forwards real model output, then closes the marked response after its first text delta.
It records the interruption but not the model output.
Without a gateway URL, the driver tries an abort and `/retry`.
The case fails if the transcript contains no reminder.

Read `report.json` for the native journal line and ID, the settled wire IDs, the rendered row count and content digest, the source, and the order.
For each event, the driver checks the ordered wire parts and matches the visible source and exact body in the sender-styled row.
If an attachment contains no conversation words, the driver expects a source with no body.
For the event over 16,000 characters, it checks the initial folded preview, opens the disclosure, and compares the entire body through the final words, live and again after reload.
The person's message still uses the person row, and each stored Dispatch Send appears once.
The exclusions are the synthetic raw metadata, complete system prompt, image bytes, tool bookkeeping, and, on the baseline, a slash command's output.
On the head, the output of the bridge's seeded `/rename`, `/effort high`, `/usage` and `/compact` each shows under `Claude Code command output` with its words and no tags, after the command's echo; the baseline must omit each one.
New Dispatch-first journal markers store the instructions inserted into the conversation; readers still show the source for older markers with no body.
The fixture's provider-input hook independently records the session, turn, request and digest of the actual inserted instructions.
For a queued Claude delivery, the report names the listener event, the native Bash call, and the bridge log line that says that event waited.
Exit 1 proves the baseline: the expected omissions, old user attribution, ordering defect, and ordinary checks hold live and after reload.
The old user attribution checks include the task notification, both Pi Legion turns, the Claude bridge prompt, and the followed-issue card.
The pinned release must show their native text as a person message, not omit it.
For the followed-issue card, the pinned release puts the whole card in a person row without a source heading.
The head must show the exact event heading and journal-derived ID for each.
Exit 2 means the proof failed.
A missing witness, unexpected attribution, browser or stack error, or failed head assertion produces exit 2.
A missing expected ordering defect in either observation also produces exit 2.
The driver saves `head-trace.zip` or `baseline-trace.zip` in the directory it prints, even when an assertion fails.
The trace contains synthetic session data, not production data.
Do not attach the raw stack directory or its credentials.

## Focused Claude Code attachment proof

Use the same setup above, but no model key or gateway is needed for these four commands.
For both `normal` commands, use the Oh My Pi release selected by this checkout's `.omp-pin`.
Set `SESSION_DELIVERY_OMP` to the absolute path of that release's `bin/omp`.
Use that same binary for the head and baseline, even if the pod's `LEGION_OMP_PATH` points to an older build.
With mise, set the path from the checkout before running the commands:

```sh
omp_pin=$(cat .omp-pin)
mise install "$omp_pin"
export SESSION_DELIVERY_OMP="$(mise where "$omp_pin")/bin/omp"
```

Run them in sequence: each starts one Chromium browser and a fresh loopback stack.

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --native-attachments plan --baseline    # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --native-attachments plan               # expect exit 0
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --native-attachments normal --baseline  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --native-attachments normal             # expect exit 0
```

Both sides use the CI pin, Claude Code **2.1.311**, and the same scripted loopback model responses.
The scripts return text and native tool requests to Claude Code; they write no journal rows or conversation frames.
On exit from either profile, the stack stops its client sessions, then stops the loopback Claude model provider and waits for it to exit.
The baseline builds both plugins and the web app from `ea1a15a6dd7ff40fe98228008d979e5071fe235e`.
The regular proof above keeps its own inputs and cases.

| Profile | Native append | What makes Claude Code write it |
| --- | --- | --- |
| `plan` | `plan_mode` | `--permission-mode plan` and the bridge's startup prompt |
| `plan` | `todo_reminder` | A real `TodoWrite` and more than ten subsequent steps without another write |
| `normal` | `nested_memory` | Two `Read` calls on files next to different synthetic `CLAUDE.md` files |
| `normal` | `hook_blocking_error` | A Bash call with a PostToolUse hook that writes fixture text to stderr and exits 2 |
| `normal` | `async_hook_response` | A Bash call with an asynchronous PostToolUse hook and a later prompt that admits `additionalContext` |
| `normal` | `diagnostics` | A `Write` call, a diagnostic from a test language server, and a later prompt that admits it |
| `normal` | `relevant_memories` | A `Read` call and a native memory selector request that chooses `rehearsal-color.md` |
| `normal` | `mcp_resource` | A real terminal submits an `@` reference to a resource from a local Model Context Protocol server |
| `normal` | `instructions` | The terminal admits its synthetic `MEMORY.md` under the local memory settings |
| `normal` | `output_style_instructions` and `output_style` | Claude Code starts and takes turns with the Explanatory style |
| `normal` | `language` | Claude Code starts with Japanese as the response language |
| `normal` | `budget_usd` | A turn has a synthetic maximum spend of 50 cents |
| `normal` | `hook_success` | The startup hook sends the authored-ask summary to the model |

One nested memory row fits exactly in 16,000 UTF-16 code units after the path is removed.
The other keeps up to 16,000 code units of its text, then adds `… truncated` instead of showing its native tail marker.
The hook headings name `SessionStart` and `PostToolUse`.
The blocking hook row shows stderr without the renderer's hook-name prefix or the command line.
The memory row shows the selected memory, not the index.

The driver joins each case to `e:<append UUID>`, compares the exact public words and sender on the page and its socket, and checks the append order against neighboring assistant replies.
The driver checks startup rows in opening replay and later rows live.
It checks both groups again after reload.
The baseline must omit these rows even though the same native appends exist.
Both profiles also require a real `prompt_snapshot` append and check that it stays off the wire and page.
Private path fields stay out of the public text.

Each run prints the directory holding `<head|baseline>-native-<plan|normal>-trace.zip` and `<head|baseline>-native-<plan|normal>-receipt.json`.
The receipt records the reported binary version, whether it matches the exact pin, and whether the exact append UUIDs were observed.
Its inventory records other real attachment IDs without claiming that Chromium checked their bodies.
The startup kinds already covered by the regular proof use that proof's assertions.

The `normal` profile also starts an isolated Claude Code terminal on the same stack.
The terminal waits for the fixture server to list its resource before it types the reference.
The model stand-in only replies to that prompt if Claude Code includes the resource text in its request.
The headless bridge does not use the terminal's resource catalogue.
Calling `ReadMcpResourceTool` through the bridge returns a tool result, not a resource attachment.

The `normal` profile primes a native Oh My Pi journal with `bash` and `write` using a synthetic provider bound to `127.0.0.1`.
A second Oh My Pi process resumes that journal with the selected release's packed Envoy plugin, a changed system section, and `read` added.
The browser watches the session before the second prompt.
The proof checks that the second provider request carries the changed private section and the `read` declaration.
On the head, the browser shows `The system prompt changed.` and `Added tools: read.` from `Oh My Pi runtime`.
The proof joins the two rows to the exact native journal IDs and checks that they appear before the ordinary second reply.
On the baseline, the same native journal appends occur, but the two rows are absent and the ordinary reply is shown.
Both runs check live frames and replay after reload.
They require the private section name and words and the three state records to stay off the wire and page.
The receipt records the provider request count and added tool names, not the private section.

## Native file and directory mentions

The `mentions` profile uses the same pinned Claude Code binary and scripted loopback model.
It needs no model key or gateway.
Run the head and baseline in sequence, with the same Oh My Pi binary selected above:

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --native-attachments mentions --baseline  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --native-attachments mentions             # expect exit 0
```

A real Claude Code terminal submits `@` mentions for an exact-cap text file, a longer text file, a directory, and a PNG.
The local model provider accepts the turn only after it receives both complete files, all 32 authored directory entries, and the exact PNG.
The browser joins each mention to its distinct native attachment UUID.
It checks relative names, exact public text, the picture placeholder, folding, truncation, neighboring replies, and order live and after reload.
Whole-page and all-frame checks exclude all four absolute attachment paths and the PNG bytes.
The shared terminal's resource and instructions cases run too.

Each run writes `<head|baseline>-native-mentions-receipt.json` and `<head|baseline>-native-mentions-trace.zip`.
The receipt includes the model-admission result, attachment UUIDs, and privacy-check counts without copying private content.

## Claude Code live view Stop

`--claude-stop` runs one step on the regular proof's stack and model settings, head and baseline in sequence:

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --claude-stop --baseline  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --claude-stop             # expect exit 0
```

A bridge prompt starts one foreground Bash call that sleeps, and once the call runs the driver presses the live view's own Stop, waits for `The turn stopped.` and for Claude Code's own `[Request interrupted by user` row in its journal.
The head must show that row under `Claude Code` with its exact words, between the stopped call and the next reply, live and after reload; the baseline must draw it as the person's own message.
The baseline builds the plugins and the web app from [main at #7231](https://github.com/cybermonklabs/legion/commit/f038551e7c3440bf5c3a087b4471834a6b65f95a), since the regular proof's pinned revision has no Stop, and each run writes `<head|baseline>-claude-stop-trace.zip` and `report.json`.

## Claude Code commands from Dispatch

`--claude-commands` runs two cases against the same `main`, alone or after the Stop on one stack with `--claude-stop --claude-commands` (`<head|baseline>-claude-stop-claude-commands-trace.zip`):

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --claude-commands --baseline  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --claude-commands             # expect exit 0
```

The person sends a Dispatch Send whose whole text is a `<local-command-stdout>` block of the driver's own words, and then picks another model in the live view's model picker (or posts the picker's own `/model` line where the page offers no other model); the head must show the Send as the person's own row with its Dispatch tag and exact words, and Claude Code's `/model` output under `Claude Code command output`, in their places, live and after reload.
The baseline's session draws neither, so both cases expect `missing`; its page still shows Dispatch's own stored copy of the Send, which that case does not count.

## Event rows older than the replay

`--history-page` runs one step on the regular proof's stack and model settings, alone or with the Claude Code steps on one stack (`<head|baseline>-history-page-trace.zip` and `report.json`):

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --history-page --baseline  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --history-page             # expect exit 0
```

The step has three phases, each on a session whose targets are event rows older than the replay window, and the driver opens each session's live view only after them.
After its targets each phase writes more rows that the view draws than the replay keeps messages (`AGENT_STREAM_LIMITS.historyMessages`, 200), so the session's ring keeps none of the targets and the page that draws each reads the session's transcript.
No row of that padding is a model turn.

The Oh My Pi session runs `/conversation-python` and `/conversation-custom-events`, with one turn after them, and then the test extension's `/conversation-history-cards` shows 201 visible Envoy cards with no turn.
Its targets are the Python execution, each custom event and the reply after them.

The stack's Claude Code pane, the session `legion claude-bridge` runs, answers one bridge prompt, whose `UserPromptSubmit` hook context the fixture plugin adds, and then one Envoy card that the listener delivers from `conversation-driver`, which the pane's inbox writes as a prompt of two text blocks.
Its targets are the hook context, the reply to the prompt, and the card, found by its own `id:` line; the turn the card starts is the model's to answer, by words or by a tool, so no target reads it.
The driver then sends 201 `/effort` commands through the bridge, each a local command that writes two rows: its echo, which `main`'s view draws too, and its output, which the head's view draws beside it.

A real Claude Code terminal with a loopback stand-in model runs one `!` command, whose output is its target, and then 101 more, each of which writes two rows the view draws: the person's line and what it printed.
The pane cannot run a `!` command, so this phase is the only one that checks `Claude Code bash output`.
The terminal runs the stack's own Claude Code (`bin/claude`), with `BUN_INSTALL_CACHE_DIR` when it is set, and its settings turn off `respondToBashCommands`, so no `!` command asks the model anything.

While each phase writes its padding, the step counts the Pi journal's replies, the pane journal's replies and the stand-in's requests, and fails on any.
Each target must be absent from the opening replay, with no row and no frame of it.
The driver then presses the thread's own "Load earlier turns", at most eight times, until the thread draws each target or a page names no older one.
It captures each history page the thread reads (`/stream/history?before=`, not the probe), so each target is checked against the page frame that drew it.
Each target must be drawn once, under its sender with its exact words, above every row the opening replay drew, and in journal order with the other targets.
The driver then reloads, presses again, and checks the same.
The head must show every target under its sender, the card under `Envoy message from conversation-driver` as it shows live.
The baseline builds the plugins and the web app from [main `5f38fc74`](https://github.com/cybermonklabs/legion/commit/5f38fc74b966fd82f7a4f125c4661574a24e112e), the first `main` whose sessions answer "Load earlier turns" with history pages.
It must page through to the conversation's start, draw each Pi event and the hook context nowhere (`omission witnessed`), and draw the `!` output as the person's own message in Claude Code's tags (`misattribution witnessed`).
It must draw the card as the person's own message with its words, which a baseline case with a sender checks under the verdict `shown`, and each reply as itself; the control exits 1.
Each phase's `earlier turns` case records the presses in each observation, whether they reached the start, and the padding's rows, characters and model calls.
A baseline of `--history-page` with either Claude Code step names `--plugins-from`, since their baselines differ.
On one stack with them the step runs after the Stop and before the commands, whose model pick comes last.

## A row's sender from its delivery

`--sender-origin` runs c-sender-origin on a stack with a Codex session ([`envoy-session-delivery.sh --codex`](./envoy-session-delivery.md#envoy-session-deliverysh)) and the regular proof's model settings, alone or with the other steps of such a stack:

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --sender-origin --baseline  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --sender-origin             # expect exit 0
```

[`lib/live-conversation-sender-origin.ts`](./lib/live-conversation-sender-origin.md#liblive-conversation-sender-origints) says what each case sends and requires.
The Codex session's rows come from Envoy cards and a person's messages the plugin takes by `codex queue` and by its `PostToolUse` hook; the Claude Code pane's from a card its inbox claims and the person's messages, checked again after the pane restarts under the same id.
The baseline builds the plugins and the web app from [`b34dd355`](https://github.com/cybermonklabs/legion/commit/b34dd355564e06eb7cf59bc4b79bf778af1ff645), which reads a row's sender from its words, and runs only the control: the person's message of a card's whole text, which it must draw as an Envoy card, live and after a reload (`misattribution witnessed`).
Each run writes `<head|baseline>-sender-origin-report.json` and `<head|baseline>-sender-origin-trace.zip`, and each report carries each delivery's record: the listener's event or the Dispatch message, the rollout line, the client id of a queued one and the plugin's own record of it.

### Local realtime backend

[`lib/live-conversation-realtime-backend.ts`](../lib/live-conversation-realtime-backend.ts) supplies a loopback WebSocket peer for the native Codex realtime producer proof.
No realtime model runs.
Use the unmodified Codex **0.154.0** binary with `features.realtime_conversation = true`.
Set `experimental_realtime_ws_base_url` in its isolated `CODEX_HOME/config.toml` to the `baseUrl` returned by `startLocalRealtimeBackend(evidenceDirectory)`, including `/v1`.
This changes only the realtime address, not the ordinary app-server model provider.
The server binds `127.0.0.1` on a kernel-chosen port and accepts native upgrades at `/v1/realtime`, including query parameters.
It needs no external realtime service or credential and never records authorization or the incoming session instructions.

Start native realtime with `version: "v2"`, `outputModality: "text"`, and `includeStartupContext: false`.
The module answers `session.update` with `session.updated` and a fresh session id.
Arm one action before each native `thread/realtime/appendText`:

- `arm("handoff")` sends `conversation.item.done` with a `background_agent` function call for the next `[USER] ` message.
  With no active turn, Codex starts a delegation turn.

- The same action during an active turn asks Codex to join that turn; the native `item/completed` row must have the existing turn id.

- `arm("tail")` sends `conversation.item.input_audio_transcription.completed` with that message's exact text and no handoff.
  Start this session with `flushTranscriptTailOnSessionEnd: true`, wait for Codex to observe the transcript, then call native `thread/realtime/stop`.
  Codex submits the remaining transcript with `source: transcript_tail_flush` after the stop.

Only `[USER] ` messages consume an action; `[BACKEND] ` result messages, function-call outputs, and model-response requests do not.
Unarmed input triggers no server action, and a second pending arm throws rather than replacing the first.
Codex builds the `<realtime_delegation>` wrapper, chooses turn start or steer, and writes its own rollout and app-server events.
The backend writes neither.

Keep the returned `sentFramesFile`, `local-realtime-sent-frames.jsonl`, beside the native rows.
Its first line identifies the local realtime backend and states that no realtime model runs.
Each `action: "sent"` line holds the complete server frame, its send timestamp, and its connection id, including the handshake and completed transcription.
Pair these frames with Codex's native `item/completed` rows rather than treating server frames alone as proof.
Always await `close()` in the owner's `finally` block: it stops all sockets and the listener, and reports client-protocol, send, or evidence-recording failures and any unconsumed action.
Evidence appends are synchronous, so no writes remain buffered when it returns.
Native voice stop closes only its socket; another native realtime session can connect until the owner closes the backend.

## The order of a person's Send

`--send-order` runs c-send-order's four cases on the Oh My Pi session and then the Claude Code pane, on the same kind of stack:

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --send-order --baseline  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --send-order             # expect exit 0
```

[`lib/live-conversation-send-order.ts`](./lib/live-conversation-send-order.md#liblive-conversation-send-orderts) says how each case holds the session and what it reads.
Case 2 kills and resumes each session under the same id, through the stack's SIGUSR2 and SIGUSR1, and runs last for each.
Claude Code's pane takes the Send and the Aside in the order they came, so its case 1 reports `runtime cannot produce` with the journal lines that show it.
The baseline builds the plugins and the web app from `b34dd355`, which keeps press order until a reload, and runs cases 1 and 3: case 1 must draw the earlier Send above the Aside while live, and case 3 must draw the reloaded Send below every later row, as a Send that waits again (`ordering defect witnessed`).
Each run writes `<head|baseline>-send-order-report.json` and `<head|baseline>-send-order-trace.zip`.

## Codex rows older than the replay

`--codex-history` runs c-codex-history on the same kind of stack:

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --codex-history --baseline  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --codex-history             # expect exit 0
```

[`lib/live-conversation-codex.ts`](./lib/live-conversation-codex.md#liblive-conversation-codexts) says what the rollout holds and how its deliveries are made.
Each target must be absent from the opening replay, then drawn once from the pages "Load earlier turns" reads, under its sender with its exact words, above every row the replay drew, live and after a reload.
The baseline builds the plugins and the web app from the merge base, [`dff85414`](https://github.com/cybermonklabs/legion/commit/dff85414b22a2d8dafb1d824efe10bcab13b8fde), whose Codex host answers no history page: no press reads one, and every target is an omission (`omission witnessed`).
A baseline of `--codex-history` with `--sender-origin` or `--send-order` names `--plugins-from`, since their baselines differ; on one head stack the three run in the order `--sender-origin`, `--send-order`, `--codex-history`, and write `head-sender-origin-send-order-codex-history-report.json` and its trace.
Each run writes `<head|baseline>-codex-history-report.json` and `<head|baseline>-codex-history-trace.zip`.

## An older Codex host

`--codex-old-plugin` runs c-codex-old-plugin alone, on the Codex host of the merge base (`dff85414`, or the revision `--plugins-from` names), with the web app `--web-dist` names, in two runs.
The first, `--older-dispatch`, runs against the merge base's own Dispatch, `SESSION_DELIVERY_DISPATCH_BIN` built from it, and its web app, and records each row that view draws.
The second runs against the head's and requires each of those rows, by its id and its words, live and after a reload.
Before the second command, set `REFERENCE` to the directory the first run prints after `Evidence:`:

```sh
SESSION_DELIVERY_DISPATCH_BIN="$BASE_DISPATCH" \
  bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --codex-old-plugin --older-dispatch --web-dist "$BASE_WEB"  # expect exit 0
REFERENCE="/path/to/reference-evidence"
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --codex-old-plugin \
  --codex-reference "$REFERENCE/reference-codex-old-plugin-report.json" --web-dist "$HEAD_WEB"                   # expect exit 0
```

The head run refuses to start without `--codex-reference`, and the first prints `Conversation proof: reference recorded`.
Both require no refusal in `dispatch.log` during the step, some fixture row as a live frame, and some message frame with no `order`, which the merge base's host never writes.
The head run requires no browser error.
The reference run allows one kind of browser error: the merge base's web sends the history support probe, which that Dispatch answers `409 AGENT_HISTORY_NO_ANSWER` for a host with no history responder, and Chromium logs that answer.
The report records these probe fields:

- `historyProbeErrors`: URLs of console errors from this session's support probe.

- `historyProbeResponses`: each response's URL, HTTP status and `probeHeader` boolean.

- `probeHeader`: whether Playwright's request headers contain `X-Dispatch-Agent-History-Probe: true` (`DISPATCH_AGENT_HISTORY_PROBE_HEADER`).

- `historyProbeFailures`: URLs of transfers that Playwright reports through `requestfailed`, even if response headers arrived.

These report fields contain no other headers, request bodies or failure text.
The reference exception requires all four conditions:

1. Every browser error comes from the support probe's URL.

2. The number of HTTP 409 responses equals the number of those errors.

3. Every other probe response has a 2xx status.

4. No probe transfer failed.

A matching URL alone excuses nothing.
HTTP 400, 403 and 500 responses, failed transfers, page errors and unrelated console errors invalidate the reference.
The control is the second command against a Dispatch or a web app built to refuse or throw on a message frame with no `order`, through `SESSION_DELIVERY_DISPATCH_BIN` or `--web-dist`; it must exit 2.
Each run writes `<reference|head>-codex-old-plugin-report.json` and `<reference|head>-codex-old-plugin-trace.zip`, whose case records the host's version and digests, the fixture's digest, what the transport carried, the refusals and the rows drawn.
