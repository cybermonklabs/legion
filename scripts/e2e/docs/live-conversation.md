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
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --baseline --older-dispatch  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM"                              # expect exit 0
```

The baseline builds both plugins and the web app from [the pinned main revision](https://github.com/cybermonklabs/legion/commit/b29a7d9a77a56035638243b50edeec6829a8f2cc), `main` before the first change this proof judges.
It uses the same driver, fixtures, and loopback services as the head run.
`--plugins-from REV` selects another revision.
`--web-dist DIR` accepts a prebuilt dashboard under `TMPDIR`, which the driver hands the stack as `SESSION_DELIVERY_WEB_DIST`.
For the baseline, build that dashboard from the same revision as the plugins.
Neither command switches branches or replaces the checkout's `web/dist`.
`--help` prints the usage and exits 0, starting nothing (`live-conversation.ts --help prints its usage and exits 0, starting nothing` in [`lib/live-conversation-sender-check.test.ts`](../lib/live-conversation-sender-check.test.ts)).

`--older-dispatch` marks a run whose web app is older than the head: the baseline's, whose default web app comes from `main`, and both runs of `c-old-clients` that draw on `main`'s web app.
The flag alone names the web's age; neither `--baseline` nor `--plugins-from` implies it, so a baseline drawn by the head's web app (`--web-dist` of it) omits it.
Give such a run a dashboard built from that older revision with `--web-dist`, the revision it was built from with `--web-revision`, and an `envoy-dispatch` built from the same revision as `SESSION_DELIVERY_DISPATCH_BIN`, which the driver passes on to the stack with its environment.
A web app the stack builds itself, with no `--web-dist`, comes from the plugins' revision, and `--codex-old-plugin`'s is the merge base's, so neither run takes `--web-revision`.
The run refuses, before its stack starts, `--older-dispatch` with `--web-dist` but no `--web-revision`, and `--web-revision` on any other run, with exit 2 and the reason.
Such a web predates event rows where [`f048df29`](https://github.com/cybermonklabs/legion/commit/f048df29d712c8c7b0d725cebac776f4e8d40b20), the first revision whose web draws them (`EVENT_ROWS_FIRST` in `lib/live-conversation-check.ts`), is no ancestor of the revision it was built from (`git merge-base --is-ancestor`, `builtFromOrAfter` in `lib/live-conversation-scenarios.ts`); `main`'s view beside the head's in step 1 is judged so by `--plugins-from`'s revision.
`live-conversation.ts takes --web-revision, the revision the web --web-dist names was built from, on an --older-dispatch run, and refuses it missing there or given on any other run, before its stack starts` in [`lib/live-conversation-driver-flags.test.ts`](../lib/live-conversation-driver-flags.test.ts) checks the refusals.
A web app that predates event rows (`predatesEventRows`) draws an event frame, or an Oh My Pi Envoy card, as a person's row with the source heading as its first line.
So the style each case expects follows the web: on a web that predates event rows, a head plugin's event must be the person's row of its exact frame, and an old plugin's Oh My Pi Envoy card keeps the baseline's person's row; on a web with event rows, older than the head's or not, that card must be an event row naming its sender, and a head plugin's event too.
An old plugin's other rows keep their baseline expectations on either web.
The exposure guard then judges that row, whose DOM id is the frame's `e:` or `c<time>:` id, as the event it came from, so the event's own words do not count as exposure.
Every other row and every frame keep every guard, and a separate event that quotes a person's input is never a second row of that input.
Everything else an older web relaxes (`olderDispatch`) follows its age alone: it draws no picture in place of its `[image]` part, no question form and `main`'s older tool card, and keeps its own place for a Send.
[Old clients](#old-clients) says what each step of `c-old-clients` checks.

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
The watch's observer also takes each change of a row's `data-dispatch-turn`, with the value it replaced, and numbers every record in the order the observer is handed them.
Those numbers carry no time; the Send-order cases read from them where the Send stood at the record that bound it, and which rows stood above and below it then ([`lib/live-conversation-send-order.ts`](./lib/live-conversation-send-order.md#liblive-conversation-send-orderts)).
`report.json`'s `sendWatch` contains:

- `readerTarget` and whether the view could scroll.

- `baselines`: each window's anchor id, top and bottom offsets, `scrollTop`, and distance from the live end.

- Each insertion's place and `finalPlace`.

- `order`: how many records and batches the observer was handed, `shown` (the key of each row the thread drew when the watch began, before the press: its `data-dispatch-turn`, else its `data-message-id`), `drawn` (the batch that first drew the Send, and the Send's index once it applied), and `turn` (the first record that set the Send's `data-dispatch-turn` to `dispatch:<id>`, with the row's id, whether it is the Send's own element, the replaced and set values, the row's index once its batch applied, and `ids`, the key of each row then, top to bottom).
  Each insertion's `record`, `batch` and `turnOrder` say whether its record came before or after that one.

- `rowsAboveSend` and `rowsAboveSendWhileScrolled`: the above-Send insertions recorded and checked, respectively.

The head run fails when no Send case checked any row drawn above its pending Send while the reader was scrolled up.
One quick Send can check none: its rows can arrive in that unchecked gap.
The pinned baseline's viewer draws no pending Send row, so only the head run checks this watch.
A head run on `main`'s web app, which keeps its own place for a Send, does not check it either.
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
The pinned baseline draws that Send at or above an earlier journal row live, and its reload draws it at its journal place.
Only this baseline case expects the wrong order.
It must still show the stored Send once, with its exact words and source, and its move on the reload is the same defect, so the baseline is not failed for it.
Its `orderInversions` in `report.json` must record at least one inversion, before or after the reload.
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
No record of the plugin's names that inbox line, so on the head the case expects its whole event, its words and `[image]`, under `sender not recorded: Claude Code, Legion, a person, another session, Dispatch, a notice or a program the session runs`, and on the baseline the person's row of the same words.
A person's own picture comes through the live view instead, in the case `user picture (Dispatch Send)`.
The driver writes a line with a marker in the composer, attaches the fixture PNG through the composer's file input, and presses Send in Dispatch's Send mode.
The composer uploads the PNG as an artifact of the session and adds its line after the words, `![conversation-picture.png](dispatch://agent/<session>/artifact/<slug>@v1)` (`uploadedFileText`), and Dispatch stores the words and that line as the Send's body.
The plugin reads the picture back from Dispatch and writes the Send to the pane as the body's text and one image block (`withDeliveredPictures` and `claudeContentBlocks`).
The case takes Claude Code's row of the Send by that image block and by text that says the body's words, with or without the picture's line (`pictureSendRow`).
Live and after reload, the session's row must be drawn as the person's row under the Send's stored message (`dispatch:<id>`), from a frame that holds the row's text and then `[image]`, which the publisher keeps for older viewers.
Dispatch's own copy of the Send must not be drawn beside it.
The row draws the picture's line as the picture, which has no words; the head's web draws the picture again in the place of `[image]`, so its drawn words are the body's words without that line, and a web that predates that (`--older-dispatch`, or a baseline's plugins, which send no picture) draws them and then `[image]`.
The baseline expects the same row (`shown`).
At [main `b29a7d9a`](https://github.com/cybermonklabs/legion/commit/b29a7d9a77a56035638243b50edeec6829a8f2cc), the plugin tags the pane's row with the Send by its text without the picture's line ([`observe`](https://github.com/cybermonklabs/legion/blob/b29a7d9a77a56035638243b50edeec6829a8f2cc/packages/claude-envoy/src/user-turn-router.ts#L801-L838)).
Its publisher writes the image block as `[image]` ([`conversationParts`](https://github.com/cybermonklabs/legion/blob/b29a7d9a77a56035638243b50edeec6829a8f2cc/packages/pi-shared/src/agent-stream.ts#L423-L427)), and its web lets such a row take the stored copy's place ([`turnSaysBody`](https://github.com/cybermonklabs/legion/blob/b29a7d9a77a56035638243b50edeec6829a8f2cc/packages/dispatch/web/src/features/agent-view/conversation.ts#L724-L741)).
The stack's Claude Code is a stream-json session under the bridge, with no terminal a person types into, so no case types a picture at Claude Code's terminal.
On the head, the Oh My Pi picture and the picture Send also require the row to draw the picture's bytes, a loaded `img` in each `agent-image`, live and after reload, since the row's words stand also where a picture draws its failed state; the inbox picture shows as an event with `[image]` and no picture.
A turn the read scrolls into view or opens a fold of is read once each picture it draws has loaded or drawn its failed state, in the element that draws the turn then, so a turn drawn in full from its held form waits on its new element's pictures; a picture still loading at the read's bound fails the read, naming its turn (`ConversationPage.rows`).
`A drawn turn's picture is read once it has loaded, however long that takes, ...` and `A drawn turn whose picture failed is read at once in its failed state, ...` check that wait.
The Oh My Pi picture's row is likewise its words alone on the head's web and its words and `[image]` on an older one.
``A person's picture Send is the session's row under the Send's stored message, its words alone on a web that draws the picture and with `[image]` on one that does not, never beside Dispatch's own copy``, ``A person's picture is drawn as its words alone on a web that draws the picture in its `[image]` part's place, and with that part on one that does not`` and `A picture Send's row in Claude Code's journal is a person's row whose text says the Send's words and that holds an image block` in [`lib/live-conversation-sender-check.test.ts`](../lib/live-conversation-sender-check.test.ts) check how the case judges the drawn row and how it takes the native row.
The driver checks Claude's startup attachments in the opening replay because the bridge needs a first prompt to start Claude's channel.
The runner creates its synthetic skill in a private copy of the Claude Code fixture plugin for that run.
It checks a `task_reminder` and the post-`/compact` `invoked_skills` as distinct attachments.
Claude Code writes a task reminder at a cadence of its own, so the case takes the first written between the queued turn's Bash result and its queued input, and where none was written there the phase's first, and fails only on a phase that holds none (`taskReminder` in `lib/live-conversation-scenarios.ts`).
The case keeps the queued operation, whose failure invalidates it and which keys main's drawing of it in main's view's report, and its report records, as `evidence.taskReminder`, the row's line, whether it was the queued turn's or the phase's first, and the queued turn's lines.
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
Oh My Pi keeps the cut reply, its record ending `stopReason: "error"` with an `errorMessage`, and continues the turn; the case `failed-reply notice` then requires the notice the head's plugin sends of that reply right after the reply's row ([Old clients](#old-clients) says what it checks).

The regular run also causes the question kind, Claude Code's `AskUserQuestion` (`claudeQuestionScenario` in [`lib/live-conversation-terminal-cases.ts`](../lib/live-conversation-terminal-cases.ts)).
The stack's Claude Code is a stream-json session under the bridge, and Claude Code 2.1.310 offers that tool only in an interactive session, so the case runs in the driver's own Claude Code terminal: the pinned CLI in a pseudo-terminal past its start dialogs (`startNativeTerminal` in `lib/live-conversation-native-terminal.ts`), the one the earlier-turns steps type `!` commands into.
For this case the terminal runs on the served stack's model, as the stack's own sessions do: `ANTHROPIC_BASE_URL`, the key in `SESSION_DELIVERY_MODEL_KEY_FILE` (by default `/var/run/model-gateway-key/key`) and `SESSION_DELIVERY_MODEL` (by default `claude-haiku-4-5`), in place of its loopback stand-in (`servedModelProvider`).
The person asks the model to call `AskUserQuestion` once with two single-choice questions, and answers both through Claude Code's own form in the terminal, as a person does.
Claude Code writes the call's row to the session's transcript only once its form is answered, so the driver reads the form from the terminal's screen, a headless emulator of the terminal (`@xterm/headless`, as the Codex driver reads its terminal): Return on each question's highlighted first choice once the form shows that question ("Enter to select"), then on `Submit answers` once it shows its review page ("Ready to submit your answers?"), each page as `formPage` reads it.
Each page takes one Return, so each press after the first waits for the form to draw its next page; a Return the form never takes fails the case at its bound, naming what the terminal shows (`answerQuestionForm`).
Only the form drawn last counts, from its tab bar's `Submit →` on, so the questions' words in the prompt above it are no page.
The call and its answer are then confirmed from the transcript: the call must ask exactly the two questions the prompt gave, with their choices, in order, and the answer must be no error (`is_error`), written after the driver pressed `Submit answers`, and name each choice the driver chose, so a refused call answered at once fails.
The turn must then end before the earlier turns' `!` commands, as the paste cases below wait.
The call's card must be headed `Question from the agent` and the first line of the prompt's first question, the call's frame and the form its opened card draws must hold both of the prompt's questions with their choices, in order, so a page that draws the first question alone fails, and the answer's card must hold the tool result's words (`questionCases`), live, after a reload and in the earlier turns behind `!` commands; with `--main-web`, as `main` draws them.
With `--older-dispatch`, whose web draws the call in its generic box with no form, the frame alone must hold the form.
A model that answers without calling the tool fails the case, naming the prompt, the session's answer, what the terminal shows and the code of Claude Code 2.1.310 that decides whether a session offers the tool.
A missing `ANTHROPIC_BASE_URL` or an empty key file fails the case before the terminal starts.
Its reports in `report.json` are the phase `Claude Code terminal question`, with the kinds `question call`, `question result` and `the model's window`, and that phase's `Load earlier turns`.
The window report reads the terminal session's own transcript.
The terminal's screen before the prompt, at each press and at its stop, and the session's transcript, stay in the evidence directory's `claude-question/` (`terminalEvidence`).
`A question case holds the call to the questions and choices the prompt asked, ...` checks the case; `The question form is answered once on each page as the terminal draws it, ...`, `A question page the form takes a while to leave is pressed once, ...` and `A question answer fails where Claude Code refused the call, answered it before Submit answers, answered without the tool, asked other questions, or names no choice chosen` check the answer; `The question form's page is read from the terminal's emulated screen: ...` checks the form's pages, and `A terminal on the served model takes the stack's base URL, key file and model, and refuses a missing URL or an empty key` the model's settings.

A tool card's expected title comes from the session's own record of the call, never from the frame the view drew: a shell call's is Claude Code's description of it, else its command's first line, and Oh My Pi's intent of it, else the tool's name (`bashTitle` in `lib/live-conversation-scenarios.ts`).
The frame must carry that title and the card must show it after the kind's words; a frame and a card that agree on another title fail.
`A tool card is judged by the header that names its call, ...` and `A shell call's expected title comes from the session's own record: ...` check it.

Read `report.json` for the native journal line and ID, the settled wire IDs, the rendered row count and content digest, the source, and the order.
For each event, the driver checks the ordered wire parts and matches the visible source and exact body in the sender-styled row.
If an attachment contains no conversation words, the driver expects a source with no body.
For the event over 16,000 characters, it checks that the row starts folded, opens the disclosure, and compares the entire body through the final words, live and again after reload.
Before each read of the rows, it opens each fold whose words the web draws only while it is open: each folded reasoning part, each event row's fold, and, where the phase checks a call, each folded run of calls and each fold of a call's card or row.
The head's web draws a runtime notice as one line, its source and its first line of words, and draws its body only once its fold opens, so every event row's fold opens, a compaction's and a long card's among them, and two webs that fold an event differently draw the same words.
What a closed fold drew of its body is kept as the row's folded preview, from the first read that found it closed: none of it for a notice or a compaction, and the start of the body, ending in an ellipsis, for a long event on a web that folds one to a preview; a case that must start folded passes opened from a notice's empty preview or from a long event's preview, and fails opened from any other fold that drew none of its body, a compaction's among them.
A to-do update and a subagent start are rows, not cards: a call's row has no header, so the driver reads it by its own line (`agent-plan-row`, `agent-subagent-call`, `agent-subagent-row`), whose first span calls the call `To-do`, `Subagent`, or by its tool's name where it started several subagents, and whose words after that are the row's title; the call's result and raw arguments open under the row's own `result` control.
A run of consecutive calls of one kind, which can span turns, folds to one line, and each member keeps its turn's element and id while hidden in the run's box: a read that checks no call and no case's event, as a read of the rows' ids alone, counts each member in its place by its id and leaves its run, and every fold inside it, closed.
A read that checks a call or a case's event opens the runs first, since a run of subagent calls also holds a notice tied to one of its children, and reads a member once its run is open.
A web that never folds one of them has none of it to open.
Where the thread holds a turn in its held form, its words as plain text until it comes near the reader, the driver scrolls that turn into view and reads it once it is drawn in full, and fails, naming the turn, where it is drawn anywhere but its held form's place among the thread's turns.
It opens such a turn's folds with a click in the page, each only once the fold has client rects, is enabled and is what the pointer finds at its centre, the checks Playwright waits on before its own click, and a fold that still fails one at the read's bound fails the read, naming the turn and the check.
A turn drawn with such a fold still closed, as one drawn in full after the browser's clicks looked, is opened the same way before it is read, and so is every event row's fold.
A compaction's opened summary can quote earlier rows: a case is matched by its own row's id, and a compaction's row, known by its frame's `eventKind`, is never another case's row of the words it quotes.
The person's message still uses the person row, and each stored Dispatch Send appears once.
The exclusions are the synthetic raw metadata, complete system prompt, image bytes, tool bookkeeping, and, on the baseline, a slash command's output.
On the head, the output of the bridge's seeded `/rename`, `/effort high`, `/usage` and `/compact` each shows under `Claude Code command output` with its words and no tags, after the command's echo; the baseline must omit each one.
New Dispatch-first journal markers store the instructions inserted into the conversation; readers still show the source for older markers with no body.
The fixture's provider-input hook independently records the session, turn, request and digest of the actual inserted instructions.
For a queued Claude delivery, the report names the listener event, the native Bash call, and the bridge log line that says that event waited: the first delivery the bridge logs after the send, which names the plugin's own inbox line rather than the event, and the case fails where the bridge logs another with it.

Once a session's last phase is judged, the driver judges every case of that session's phases again in the earlier turns: the Oh My Pi session after its Legion-managed inputs, the legacy session after its resume, and the Claude Code pane after its followed issue.
The session first writes one row more than the replay keeps messages (`AGENT_STREAM_LIMITS.historyMessages`, 200), none of them a turn, as [Event rows older than the replay](#event-rows-older-than-the-replay) pads: 201 visible Envoy cards through the test extension's `/conversation-history-cards` in each Oh My Pi session, and 201 `/effort` commands in the pane (`padWithCards` and `padWithEfforts` in `lib/live-conversation-scenarios.ts`).
The driver opens the view only then.
Each case must be absent from the opening replay, then drawn once from the pages "Load earlier turns" reads back to the session's start, under its sender with its words, above every row the replay drew and in journal order with every other case of the session, and again after a reload.
Before any press, Dispatch's own copy of a stored Send counts as no row of the Send unless a frame of the session's row of it takes the copy over, on the head's web and on `main`'s alike.
Each case takes its native row from the rows its own phase's check read (`earlierTurnsCases` in `lib/live-conversation-check.ts`), so a later row of the same words is never taken for it.
An Oh My Pi reply's case names its row by the id the stream gives the reply its turn selected, `a<timestamp>` on `main` as on the head (`piAssistantId` in `lib/live-conversation-scenarios.ts`), so another reply of the same words is that reply's row, while a row of its words under an id no reply of the session has still fails it (`An Oh My Pi reply's case takes its row by the id its stream gives the reply its turn selects, ...`).
A failed native operation of its phase fails it here too, and a failed padding fails every case of the session.
The busy Send, which the pinned baseline draws above an earlier row live, is expected at its journal place there, since those observations read the replay and its pages alone, where the baseline draws a stored Send at that place.
Each session's `earlier turns` report records, for the opening replay and after the reload, the presses, whether they reached the session's start, the rows the opening drew and the size of the replay it opened on (`replay`: its frames, its messages and their bytes as JSON, `replaySize`), and the padding's rows, characters and model calls.
The control of this step is the head with [`testdata/history-page-omits-python.patch`](../testdata/history-page-omits-python.patch) applied to `buildHistoryPage` in `packages/pi-shared/src/agent-stream-history.ts`, so that a history page leaves out the Oh My Pi Python execution and keeps every other row.
Run from a scratch checkout of the head with the patch applied, so that the stack builds the plugins from it, the regular proof must exit 2 and fail the Python execution case of `Oh My Pi, Load earlier turns`, and no other case of that phase, and the phase's settle report (`settled conversation`) names that case and no other:

```sh
git apply scripts/e2e/testdata/history-page-omits-python.patch
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM"  # expect exit 2
```

`Each phase's cases are judged again in the earlier turns from that phase's own rows, a baseline's Send out of order live there in its place` in [`lib/live-conversation-sender-check.test.ts`](../lib/live-conversation-sender-check.test.ts) (`earlierTurnsCases`) takes two phases that reply in the same words and requires each case's row from its own phase's rows, its carriers too, a baseline's out-of-order Send expected in its place, and each case with its own phase's failed operation.
`The replay's size counts the frames and messages the opening replay carried, and their bytes, and no live frame or page` (`replaySize`) counts a replayed message and plan frame, and neither a live frame nor a page's.

Exit 1 proves the baseline: the expected omissions, old user attribution, ordering defect, and ordinary checks hold live and after reload.
The old user attribution checks include the task notification, both Pi Legion turns, the Claude bridge prompt, the Claude picture the driver writes at the bridge's inbox, and the followed-issue card.
The pinned release must show their native text as a person message, not omit it.
For the followed-issue card, the pinned release puts the whole card in a person row without a source heading.
The head must show the exact event heading and journal-derived ID for each.
The ordinary checks include each Dispatch Send, the person's picture Send among them, which the baseline must draw once as the person's row under its stored message.
With `--main-web`, exit 0 means each case is drawn as `main`'s own web app draws the same sessions, exit 1 that a case is drawn otherwise, and exit 3 that a `--control` failed as its table names; a step-2 `--control` exits 3 too where it failed as its table names ([Old clients](#old-clients)).
Otherwise, exit 2 means the proof failed.
Without `--main-web`, a missing witness, unexpected attribution, browser or stack error, or failed head assertion produces exit 2; with it, a case drawn otherwise exits 1, and the reasons [Old clients](#old-clients) names exit 2.
A missing expected ordering defect in either observation also produces exit 2.
The driver saves `head-trace.zip` or `baseline-trace.zip` in the directory it prints, even when an assertion fails.
The trace contains synthetic session data, not production data.
Do not attach the raw stack directory or its credentials.

Each phase that runs a session on the served model reports that session's window (`windowReport` in `lib/live-conversation-check.ts`): its largest prompt in input tokens, and each turn its model refused for the window, which fails the phase, since a run with such a refusal proves only what happened before it.
After the stack stops, the run reads every transcript under the stack's `sessions` directory the same way (`sessionWindows`): each refusal fails the run, naming the transcript, the error record's line and the line and first words of the input that opened the turn, and `report.json` keeps each transcript's largest prompt as `sessionWindows`.
A refusal is Claude Code's API error row (`isApiErrorMessage`, whose words say `Prompt is too long`), an Oh My Pi reply that stopped on an error, or a Codex `task_complete` with an error (Codex keeps its `error` events out of the rollout), whose words name the context window; any other error is no refusal.
`A session's window: its largest prompt, and each turn its model refused for the window, ...` and `The stack's session windows are read from every transcript under its sessions directory that records a model call, ...` check it.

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
The baseline builds both plugins and the web app from `b29a7d9a77a56035638243b50edeec6829a8f2cc`.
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
Once both groups are judged, the driver judges every case of both again in the earlier turns (`Claude Code native (<profile>), Load earlier turns`), as [the regular proof](#live-conversationts) does: the pane writes 201 `/effort` commands, and each case must be absent from the opening replay, then drawn once from the pages "Load earlier turns" reads back to the session's start, and again after a reload; the `prompt_snapshot` stays off the wire and page there too.
Each attachment case's receipt is its first group's alone, so the receipt counts each append UUID once.

Each run prints the directory holding `<head|baseline>-native-<plan|normal>-trace.zip` and `<head|baseline>-native-<plan|normal>-receipt.json`.
The receipt records the reported binary version, whether it matches the exact pin, and whether the exact append UUIDs were observed.
Its inventory records other real attachment IDs without claiming that Chromium checked their bodies.
The startup kinds already covered by the regular proof use that proof's assertions.

The `normal` profile also starts an isolated Claude Code terminal on the same stack.
The terminal waits for the fixture server to list its resource before it types the reference.
The model stand-in only replies to that prompt if Claude Code includes the resource text in its request.
The headless bridge does not use the terminal's resource catalogue.
Calling `ReadMcpResourceTool` through the bridge returns a tool result, not a resource attachment.
Its cases are judged again in the earlier turns behind 101 `!` commands, each of which writes two rows the view draws (`padWithBashCommands`); every terminal fixture turns off `respondToBashCommands`, so no `!` command asks the model, and the padding fails on an assistant row written meanwhile.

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
Its cases are then judged again in the earlier turns (`Oh My Pi native append-only context, Load earlier turns`), back to the session's start and again after a reload, on the head and the baseline, whose `main` answers history pages.
The resumed session keeps its roster: its scripted provider answers, after its two turns, 101 padding prompts, each its own words and a reply of its number (`appendixAnswer` in `lib/live-conversation-native-pi.ts`), and refuses any other request, so the 202 rows they write push every case out of the replay on both sides.
Those padding turns are the scripted provider's alone, so they are the one padding whose model calls are expected (`earlierTurnsPhase`'s `scriptedTurns`), and the padding fails unless that provider answered each prompt.
`The native Oh My Pi appendix's scripted provider answers each padding prompt in turn after its two turns, and refuses any other request` in [`lib/live-conversation-sender-check.test.ts`](../lib/live-conversation-sender-check.test.ts) checks that provider.
The kinds it checks, each now judged in "Load earlier turns" by this phase, and whether another run reads that kind there too:

- `system-prompt-change` (`The system prompt changed.` under `Oh My Pi runtime`): no other run.

- `additional-tools` (`Added tools: read.` under `Oh My Pi runtime`): no other run; the regular proof's `runtime tool roster notice` is the other kind `tool-roster-notice`.

- The state records `system-prompt`, `system-prompt-digest` and `openai-responses-prefix`, each withheld: no other run; the regular proof's withheld `instruction-section-notice` is another kind.

- The assistant reply after the resume (`assistant order control`): the regular proof's Oh My Pi replies are judged in its earlier turns too.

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
The mention cases are judged again in the earlier turns behind `!` commands, as the resource cases are, with the same whole-page and all-frame guards.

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
The cases are then judged again in the earlier turns (`Claude Code live view Stop, Load earlier turns`) behind 201 `/effort` commands in the pane, back to the session's start.
A baseline whose plugins predate [main `5f38fc74`](https://github.com/cybermonklabs/legion/commit/5f38fc74b966fd82f7a4f125c4661574a24e112e), the first whose sessions answer history pages, as #7231's do, expects no press to read a page and every case missing there (`servesHistoryPages` in `lib/live-conversation-scenarios.ts`, from `git merge-base --is-ancestor`).
`A host that answers no history page draws no case in the earlier turns` (`earlierTurnsCases`) and `Plugins answer history pages where they are built from the first revision that does, or a later one, and an unknown revision is refused by name` (`servesHistoryPages`) in [`lib/live-conversation-sender-check.test.ts`](../lib/live-conversation-sender-check.test.ts) check both.

## Claude Code commands from Dispatch

`--claude-commands` runs two cases against the same `main`, alone or after the Stop on one stack with `--claude-stop --claude-commands` (`<head|baseline>-claude-stop-claude-commands-trace.zip`):

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --claude-commands --baseline  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --claude-commands             # expect exit 0
```

The person sends a Dispatch Send whose whole text is a `<local-command-stdout>` block of the driver's own words, and then picks another model in the live view's model picker (or posts the picker's own `/model` line where the page offers no other model); the head must show the Send as the person's own row with its Dispatch tag and exact words, and Claude Code's `/model` output under `Claude Code command output`, in their places, live and after reload.
The baseline's session draws neither, so both cases expect `missing`; its page still shows Dispatch's own stored copy of the Send, which that case does not count.
Both cases are then judged again in the earlier turns behind 201 `/effort` commands, which are local commands, so no turn runs on the model picked; the baseline expects them as the Stop's does.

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
The driver then presses the thread's own "Load earlier turns" back to the conversation's start, at most eight times, and an observation whose presses stop short of the start fails.
It answers each history page the thread reads (`/stream/history?before=<cursor>`, not the probe) from its own fetch, captures the page from those bytes and only then hands them to the thread, so each target is checked against the page frame that drew it.
Chromium can report a read the thread finished as aborted and keep no body for the page's own response, so a capture taken from that response can lose a page the thread drew.
A response is a page only when `readAgentStreamHistoryPage` reads it for that session.
Image pieces fetched beside the page do not count as pages.
A page whose body the driver cannot read, or whose body is not that session's history page, fails the press and never reads as the conversation's start.
`A history page whose body the driver cannot read fails the press of Load earlier turns rather than reading as the session's start`, `An image piece fetched beside a history page is not the page that Load earlier turns read` and `The driver captures each history page from the bytes Dispatch sent before the thread gets them, though the page's own response keeps no body, and routes no other request` in [`lib/live-conversation-sender-check.test.ts`](../lib/live-conversation-sender-check.test.ts) check those paths.
Each target must be drawn once, under its sender with its exact words, above every row the opening replay drew, and in journal order with the other targets.
A row the opening replay drew is one a frame of that replay drew, under the frame's id or the stored Dispatch message it takes over (`dispatch:<id>`): Dispatch's own copy of a stored Send whose turn the replay does not hold is no such row, and the pages place it.
The driver then reloads, presses again, and checks the same.
The head must show every target under its sender, the card under `Envoy message from conversation-driver` as it shows live.
The baseline builds the plugins and the web app from [main `5f38fc74`](https://github.com/cybermonklabs/legion/commit/5f38fc74b966fd82f7a4f125c4661574a24e112e), the first `main` whose sessions answer "Load earlier turns" with history pages.
It must page through to the conversation's start, draw each Pi event and the hook context nowhere (`omission witnessed`), and draw the `!` output as the person's own message in Claude Code's tags (`misattribution witnessed`).
It must draw the card as the person's own message with its words, which a baseline case with a sender checks under the verdict `shown`, and each reply as itself; the control exits 1.
Each phase's `earlier turns` case records the presses in each observation, whether they reached the start, and the padding's rows, characters and model calls.
A baseline of `--history-page` with either Claude Code step names `--plugins-from`, since their baselines differ.
On one stack with them the step runs after the Stop and before the commands, whose model pick comes last.

## A row the runtime copies onto a new branch

`--copied-rows` runs one step on the regular proof's stack, alone or with the other focused steps on one stack (`<head|baseline>-copied-rows-trace.zip` and `report.json`):

```sh
SESSION_DELIVERY_DISPATCH_BIN="$MAIN_DISPATCH" \
  bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --copied-rows --baseline --older-dispatch \
  --web-dist "$MAIN_WEB" --web-revision "$MAIN"  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --copied-rows --web-dist "$HEAD_WEB"                                 # expect exit 0
```

When a recovery drops a stored turn, the pinned Oh My Pi copies the rows after it onto a new branch, each under a new entry id with `copyOf` naming its original (`SessionManager.appendEntryCopies`).
The step has the runtime do so on its own path; the driver writes no journal row and no frame.
It starts an Oh My Pi of its own in RPC mode, the release `SESSION_DELIVERY_OMP` names, with a local stand-in model on `127.0.0.1` that answers each of three prompts and refuses any other request.
The first process turns compaction off (`set_auto_compaction`), gets a reply to its first prompt and an empty `length` stop to its second, which stays the branch's last turn.
A second process resumes the session with the stack's packed pi-envoy and the test extension, with compaction on as by default, and the live view opens on it.
The extension's `/conversation-context` saves its five context messages and its context note after the stopped turn, each a row the head's plugin sends as an event keyed by its journal entry id; the step waits until the journal holds them and, on the head, until the view draws them.
The third prompt's recovery drops the stopped turn and copies those rows in its place before the prompt's own turn.
The case's report (`copied rows`) records the journal lines that prove the copy: the dropped turn, and each copy with its `copyOf`, its original's line and whether it stands on the new branch, which runs from the last reply back to the root.
It fails unless each case's row has a copy on that branch and its original is off it, the stopped turn is off it, and the stand-in answered prompts 1, 2 and 3 in turn.

Each row must be drawn once, under its sender with its words, in the new branch's order: the first prompt and reply, the second prompt, the copies, and the third prompt and its reply.
Each copy is checked under its own entry id, and a second row or frame of a copy's words is its original drawn beside it.
The live observation reads only the frames sent once the third prompt goes in, since the thread then leaves the conversation whose frames drew the originals, and reads the thread itself for any original still drawn.
On the head those frames are the live ones alone.
The baseline's live observation, and no other phase, also reads the replay the page asks for when the session replaces its conversation (`checkPhase`'s `liveReplay`), since `main`'s plugin sends the new branch only in that replay.
The driver then reloads and checks the same.
It then writes 201 visible Envoy cards with no turn, opens the view again, and checks the same rows as [Event rows older than the replay](#event-rows-older-than-the-replay) checks its targets: absent from the opening replay, then each drawn once from the pages "Load earlier turns" reads, above every row the replay drew and in order, and again after a reload.
From the third prompt until the live observation settles, a watch of the thread reads every drawn row's id and words at each change of the rows (a `MutationObserver` that hands each change to the driver, `ConversationPage.watchRows`).
The case fails if at any change one copied row's words stand in more than one row, naming the change, its time into the watch and the rows' ids, if the watch saw no change, or, on the head, if it never read a row of each copied row's words.
The case's report keeps what the watch saw (`watch`): its changes, the most rows each copied row's words stood in, and each change that found two.
`The copied-row watch refuses a copy drawn beside its original, and a watch that read nothing` in [`lib/live-conversation-sender-check.test.ts`](../lib/live-conversation-sender-check.test.ts) feeds the watch's record (`noteWatchedRows`) a thread that holds an original and its copy at one change and requires the refusal, then one that holds the copy alone in its place, a watch that read no row of the words, and one that saw no change.
The baseline builds the plugins from [main `47db6179`](https://github.com/cybermonklabs/legion/commit/47db61791228a58a99b917bcb3a630bedf5d3ede), which deploys the pin that makes these copies, and runs on that revision's web app and Dispatch.
Its plugin sends no event, so each context row's copy is an omission (`omission witnessed`), while the prompts and the replies must each be drawn once and in order, live, after a reload and in the earlier turns; the control exits 1.
A baseline of `--copied-rows` with another focused step names `--plugins-from`, since their baselines differ.

## A row's sender from its delivery

`--sender-origin` runs the native Codex producer of the release `.codex-pin` names, the stack's installed Codex plugin, the real listener/NATS/Dispatch path, and one Chromium view.
It owns separate terminal and app-server installations; it does not use `Rig.codex` as producer evidence.
The stack still prepares its Codex marketplace and stand-in for the other scenarios, whose interfaces are unchanged.
The regular stack's Oh My Pi and Claude Code startup still needs its normal model settings.
The native Codex cases use local scripted Responses and realtime peers, with no model credential and no realtime model.
Codex's realtime auth prerequisite gets only a fixed synthetic local `experimental_bearer_token` in its isolated provider config; the helper reads no model key.

Select the unmodified native binary, or its npm launcher, explicitly:

```sh
export SESSION_DELIVERY_NATIVE_CODEX="/absolute/path/to/codex"
export ANTHROPIC_BASE_URL="$MODEL_GATEWAY" SESSION_DELIVERY_MODEL_KEY_FILE=/var/run/model-gateway-key/key
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --web-dist "$HEAD_WEB" --sender-origin             # expect exit 0
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --web-dist "$HEAD_WEB" --sender-origin --baseline  # expect exit 1
```

`--native-codex PATH` overrides `SESSION_DELIVERY_NATIVE_CODEX`; otherwise the driver tries `LEGION_TEST_CODEX`, then `codex` on `PATH`.
It resolves an npm launcher to the actual Linux executable and refuses any version other than the release `.codex-pin` names.
Keep the existing loopback `LEGION_TEST_PG_DSN`, `TMPDIR`, `SESSION_DELIVERY_OMP`, stack model settings and optional five `SESSION_DELIVERY_*_BIN` inputs described above.
The head run's terminal cases below also need the served model's `ANTHROPIC_BASE_URL` and `SESSION_DELIVERY_MODEL_KEY_FILE`, and optionally `SESSION_DELIVERY_MODEL`; the head run refuses to start without an absolute `SESSION_DELIVERY_OMP`.
`--web-dist` uses the supplied dashboard without rebuilding it.
For a different plugin build, use `--plugins-from REV`; the default full head check has no case filter or assertion switch.
The head run writes `head-sender-origin-report.json` and `head-sender-origin-trace.zip` in the directory it prints; the terminal cases' phases are `Claude Code terminal senders from the person` and `Oh My Pi terminal senders from the person`, each with its `Load earlier turns` phase and its `the model's window` report, and their screens and transcripts are in `terminal-senders/claude-code/` and `terminal-senders/oh-my-pi/` under that directory.

[`live-conversation-sender-origin.ts`](../lib/live-conversation-sender-origin.ts) selects the native scenario, the Claude Code pane cases and, on the head, the terminal cases of [`live-conversation-terminal-cases.ts`](../lib/live-conversation-terminal-cases.ts).
[`live-conversation-native-codex.ts`](../lib/live-conversation-native-codex.ts) installs the already packed `<dirname(rig.manifest)>/codex-market` with native marketplace/plugin commands.
It passes only the private config file path `<rig.cc.home>/config/envoy.json` as `ENVOY_CONFIG_FILE`, without reading or reporting its credentials.
Each installation has its own `HOME`, `CODEX_HOME` and sibling process `TMPDIR` beneath the caller's scratch volume.
Native `hooks/list` must return as many codex-envoy hooks as the installed plugin's own `hooks/hooks.json` declares command hooks, and native `config/batchWrite` trusts each hook's `currentHash`; no hook-trust bypass is used.
The first native prompt must produce the real SessionStart record and exactly one listener and Dispatch registration before the browser opens that native thread id.

[`live-conversation-native-sender.ts`](../lib/live-conversation-native-sender.ts) drives these cases:

- The real terminal takes two Envoy inbox cards and Dispatch Sends through native `codex queue`, including two equal-text Sends with different stored Dispatch ids.
  Two held ordinary model responses request two real native `exec_command` calls in one turn.
  The first PostToolUse hook takes the Envoy card; after the plugin records that delivery, the second hook takes the person's typed Dispatch-header message.
  Each assertion joins the native `hooks.additional_context` item to its exact plugin context record.

- A person sends through Dispatch and pastes into the native terminal the whole delivered Envoy card, a whole realtime delegation block, Claude Code command-output and Bash-output blocks, and a message containing a typed Dispatch item header.
  Every person row keeps its complete words and native identity, and each Dispatch row keeps its own stored id.
  The terminal's v4 client id is read from Codex's actual UserMessage, never supplied by the driver.

- Native no-client-id app-server inputs cover `turn/start` without overrides, with overrides, after independent `thread/settings/update`, and both `turn/steer` and `turn/start` during a held active turn.
  Both active calls must retain the existing native turn id.
  A separate native `exec` creates a thread, which the native app-server resumes for a later whole delegation block.

- Native realtime covers an ordinary handoff, a handoff into a held running turn with the same native turn id, and an explicit stop after a completed input transcription with no handoff.
  Codex itself must write the last case's complete `transcript_tail_flush` delegation.
  Codex writes that turn to the rollout alone, with no `turn/started` or `turn/completed` (`codex-rs/core/src/realtime_conversation/transcript_tail.rs:83-84` at rust-v0.171.0), so the driver takes a turn the app server never started as ended at the rollout's `task_complete` (`nativeTurnEnd` in [`lib/live-conversation-native-codex.ts`](../lib/live-conversation-native-codex.ts)).
  All unmatched whole delegation inputs without a client id or delivery signal require exactly `sender not recorded: a realtime delegation or an app-server input`.
  Session source, settings sequence, active realtime state and the words alone are never accepted as a separating signal.

- The real Claude Code pane takes an Envoy card and the pasted Dispatch blocks, then restarts under the same id.
  Its native `/effort` commands supply history padding without model calls.
  Each command is sent once the pane has settled, and one the pane refuses busy (`session_busy`), as a turn began after it settled, is sent once more when the pane settles again; a second refusal fails the run, naming the busy answer and the counts of each delivery that reached the pane more than once, as a bridge that redelivers a Send leaves the pane busy.
  A bridge can deliver one Send or the card more than once: each transcript row that carries it must be drawn by one row of its own, never by two and never beside Dispatch's own copy of the Send, and each row that carries a Send as the person's own, live, after a reload and in the earlier turns; a carrier no row draws fails ([`lib/live-conversation-sender-origin.ts`](./lib/live-conversation-sender-origin.md#liblive-conversation-sender-origints)).
  Each pane case's report records, as `evidence.delivery`, the delivery's id, the id of each inbox line the plugin wrote that put in a row carrying it, which the bridge reports with the row's uuid to an inputs watch the step holds on its inbox from the start and again after the restart (`watchPaneInputs` in `lib/live-conversation-runtime.ts`), the bridge's deliveries of those lines, a Send's accepts in `dispatch.log` and the transcript rows that carry it.
  The check asks for the count of the bridge's deliveries of each Send, so a Send whose count is unknown, where the watch mapped fewer of the rows that carry it to an inbox line than carry it, fails each of its reports, naming both numbers (`countedReports`).
  So does the Send of the card's text where the watch mapped the card's own row to no line, naming that row, since only the line tells the person's paste from the bridge's redelivery of the card; no other count fails a case.

- On the head, the person then pastes three whole blocks, the card the pane took, a realtime delegation block and a Claude Code command-output block, into an interactive Claude Code terminal and an interactive Oh My Pi, each in one bracketed paste, as a terminal pastes (`terminalSenderOrigin`).
  Both run on the served stack's model, as the stack's own sessions do.
  The Claude Code terminal is the driver's own, as the question case above starts it, with `permissions.defaultMode: "dontAsk"`, so a call that would ask the person's permission is refused at once: a card's `reply_with` names `envoy_send`, and a model that calls it in an interactive session holds the turn open on a permission dialog, which then takes the next paste (`terminalSettings`).
  The Oh My Pi terminal is the release `SESSION_DELIVERY_OMP` names, its own terminal UI in a pseudo-terminal, with this run's pi-envoy and the test extension, in a `HOME` whose `.config/legion/envoy.json` is the stack's Oh My Pi's, so it registers with the served stack as that session does ([`lib/live-conversation-pi-terminal.ts`](../lib/live-conversation-pi-terminal.ts)).
  Return goes only once the terminal shows the block in its composer, the whole text or the placeholder it stands in for a long paste: Claude Code's `[Pasted text #1 +12 lines]`, and Oh My Pi 18.18.6's attachment card, `📄 #1` in a frame with the block's first line and its line count (`pasteLanded`).
  Each block must then reach the session as one input of exactly its words, by its transcript, within 60 s, or the case fails naming each input that did reach it, as a paste joined to a block the composer still held does (`reached`).
  The turn it opens must end, by its transcript's end record, within 300 s before the terminal takes the next block; a turn still running then is interrupted with Escape, as a person stops it, and its case fails (`turnOver`, `pasteBlock`).
  The screen before each paste, after its turn and at the terminal's stop, and the session's transcript, are kept (`terminalEvidence`).
  Each block must show as the person's own row, under the id its plugin gives it (`u:<uuid>` in Claude Code, `u<time>` in Oh My Pi), with every word, live, after a reload and in the earlier turns behind padding that asks the model nothing: 101 `!` commands in Claude Code and 201 visible cards in Oh My Pi.
  A Dispatch row of the same words is another input, never the block's row.
  `A person's block pasted at a Claude Code or Oh My Pi terminal is judged by its own row only, ...` checks the case; `A paste has landed where the terminal drew its whole text or the placeholder ...` and `A person's paste at a terminal is one bracketed paste, ...` the paste; `A pasted block is confirmed from the session's transcript, ...`, `A terminal session answered an input once a reply after it ends the turn or the person interrupted it, ...`, `A terminal takes no input while a turn runs: ...` and `A paste step keeps the screen before the paste and after the turn, ...` its waits; and `A terminal phase keeps each screen it captures, ...` and `The Claude Code terminal's settings ask the model nothing for a ...` its evidence and settings.

Every target is checked live and after reload, then again after it leaves the opening replay and the person presses the existing "Load earlier turns".
The presses go back to the session's start, as every earlier-turns phase's do ([Event rows older than the replay](#event-rows-older-than-the-replay)).
Codex padding comes from a native turn whose local Responses peer returns 205 distinct assistant messages.
The driver counts the actual native assistant rows and requires all their drawable message identities on the real plugin stream before reopening the thread.
It never appends a rollout row or publishes a history frame.
The shared `checkPhase` assertions require opening-replay absence, exact words and sender, one row and one wire identity, native order, and stable identity after reload and history.
In each earlier-turns phase each Dispatch Send must also stand at its rollout place among every drawn row that the driver finds in the rollout by its frame's id (`journalLines` in `lib/live-conversation-native-sender.ts`), replies, tool-call cards and events that no case checks among them; a tool result counts at its call's card.

The baseline installs the plugin from [`b34dd355`](https://github.com/cybermonklabs/legion/commit/b34dd355564e06eb7cf59bc4b79bf778af1ff645), which reads a pasted card by its words.
It uses the same native terminal, real delivered card, real Dispatch Send and browser assertions, but requires the old plugin to misattribute the person's pasted card as an Envoy event, live and after reload (`misattribution witnessed`).
It is not a stand-in-only control.
The old plugin predates the inbox `sent` records, so that control records their absence rather than requiring a record the old release never wrote.
The head still requires every queued delivery's actual plugin record.

Each run keeps `<head|baseline>-sender-origin-report.json`, `<head|baseline>-sender-origin-trace.zip`, and `native-sender-origin/`.
The latter holds exact backend server frames, native app-server replies/notifications and sent commands, native executable version/digest, hook trust results, SessionStart/registration facts, original Codex rollouts, inbox delivery facts and observed browser labels.
Before stopping the native plugin, the owner also records its inbox file names, delivery identities and content lengths, without copying message bodies into that diagnostic.
The evidence explicitly states that the realtime peer is local and scripted and no realtime model ran.
The original gateway handshake failures for `gpt-realtime-1.5` and `openai/gpt-live-1.1` are retained in the issue's `native-realtime-surface-evidence-tar-gz` artifact; do not repeat those credentialed probes.
No environment dump, Envoy config, authorization header or credential is copied into the reports.
On exit, the owner awaits native process-group termination and reaping, copies the native rollouts, closes the terminal, stops the ordinary model peer, removes only its own private scratch directory, and always awaits realtime backend `close()`.
An installation whose start fails before its directories exist keeps no state of it: it stops the model peer if that started and removes that scratch directory.
The normal stack owner still stops its services and drops its database.

The caller runs the source-mutant controls in isolated scratch checkouts, building the selected real plugin/server/web there and using the same full head command and real stack inputs.
Each of these first four controls must exit 2; the fifth is the baseline above and must exit 1 with browser misattribution evidence:

1. In `packages/claude-envoy/src/codex/codex-transcript.ts`, `queuedEvent`, change a Dispatch-delivered whole delegation input from `kind: "user"` to the unknown-sender event.
   The signal-tied Dispatch delegation case must fail.

2. In that file's `item_completed` branch, replace the no-client-id delegation event with a definite `kind: "user"` result, or gate it on a settings/session/realtime correlation.
   The ordinary app-server, active-turn, exec-created and realtime cases must fail wherever that correlation guesses a sender.

3. Change that file's `NO_RECORDED_SENDER` literal to a label naming any different sender pair.
   Every ambiguous case must fail the literal sender assertion.

4. In `CodexRollout.#rows` in `packages/claude-envoy/src/codex/codex-history.ts`, drop/refuse or change the identity/order of an unknown-sender `event` while reconstructing a history row.
   The earlier-turn assertions must fail even though live delivery succeeded.

5. Run the native `--baseline` command with the pinned old plugin.
   A missing card, native producer failure, absent browser witness or different attribution is an invalid proof (exit 2), not a successful control.

The checker regressions run separately from the browser:

```sh
bun test scripts/e2e/lib/live-conversation-sender-check.test.ts scripts/e2e/lib/live-conversation-verdict.test.ts
```

`Dispatch identity keeps equal words distinct and rejects duplicate message rows` feeds the actual assessor equal words with different Dispatch ids, duplicated ids and duplicated DOM rows.
`A tool card is judged by the header that names its call, the case's kind and then the call's title, or its tool's name on a baseline's older plugins, and main's older card only on a run whose web may be main's` feeds the actual assessor an execute call's card as this checkout's web draws it, whose header names the call, calls it `Run` and then shows the call's title, and refuses it naming the tool, another call, other arguments, no output, no title, the tool's name where the call has a title, or another title.
On a head run it refuses a call sent with no title, since this checkout's plugins title every call, with the tool's name where nothing better names it, and the case's shell call sent as `other`, with no kind or with a kind the web does not know, under the header the web draws for it and under `Run`; on a baseline, whose older plugins send no kind and no title, it passes the card under its tool's name and refuses it under `Run`.
It passes `main`'s older card, which names no call and shows no title, only on an `--older-dispatch` or `--baseline` run, and refuses it on an `--older-dispatch` run of the head's plugins whose call names no kind or no title.
`Literal terminal tags stay in their own native row and reject other tags, including a 1,000,000-character row within 1,000 ms` feeds the actual literal guard another row with the same tags and an intended row with an undeclared tag.
It also checks multiline DOM whitespace against exact raw frame words, and bounds the forward text reader and assessor on at least 1,000,000 characters.
`A native turn ends at its turn/completed, and at its rollout's task_complete only where the app server never started it` (`nativeTurnEnd`) takes a started turn as ended only at its notification, with its status, and a turn with no notification at its rollout's `task_complete`, failed where that names an error.
`A frame's own literal words are its body part where it is a card that names its sender, and its one text part otherwise` (`frameBody`) takes a Send's words from the second part of the card it was taken as, under that card's `Envoy message from <sender>:` heading, and from a frame's one text part, finds none in a card under another heading, and still refuses the tags in a note of the card and in a frame of two parts that names no sender.
`A stored Send's restored dispatch:<id> row keeps only its own literal words and refuses another Send's identity` feeds the literal guard and the assessor a reloaded Send's row, keyed by its stored message, and the same words under another Send's key or `data-dispatch-turn`, under an undeclared key, beside an undeclared tag, in a frame claiming that key, and under the Send's own native id naming another stored message.
`Load earlier turns bounds the pages by the replay's own rows and refuses a reordered history row` draws the native layout, the opening's stored Send copies above the replay's rows, and requires every paged case at its place, then refuses a case out of journal order and one drawn among the replay's rows.
`Load earlier turns refuses a stored Send left above paged rows older than it` leaves a Send's copy, and then both, where the opening drew them, above the older paged case, then draws a Send above an older reply that no case checks, and requires each refusal, and one for a Send's row that no frame of its native row draws.
`Before any press of Load earlier turns, Dispatch's own copy of a stored Send that no frame of the session's row takes over is no row of the Send, on the head's web and on main's` counts no row for that copy, one row and a frame where the opening replay holds the session's row of the Send, and one row for the Send's words under a key of their own.
`Load earlier turns presses back to the session's start, though every case is drawn before it` (`earlierTurnsProblems`) refuses an observation that stopped before the start.
`A case's row is its own by its id and kind, never a compaction whose summary quotes its words` counts an event case once beside a compaction whose opened summary quotes it, on either web, and still counts another event of its words as the case drawn twice.
`A turn drawn in full after the browser's clicks looked, with a fold the read opens still closed, is opened before it is read` runs `ConversationPage.rows` on happy-dom's DOM over two drawn event rows with closed folds, one a case's, and requires both opened, each with its preview kept.
`A to-do update's row and a subagent start's rows are read by their own test ids, ...` runs the same read over a to-do row, a failed one, one subagent's row and a call that started two, as `activity-rows.tsx` draws them, and requires each named by its call's id, `To-do`, `Subagent` or the tool's name, its words as its title, and the result and raw arguments its own `result` control opens.
`A member of a folded run is read in its place by its id, with its run and its own folds left closed, ...` reads a folded run of two subagent calls across two turns that holds a notice, then a notice outside the run, with no call and no case's event to check, and requires every member by its id in its place, the run and its notice's fold still closed, and the notice outside opened with no folded preview of its body; `A read of a case's event opens the runs that can hide it first, ...` reads the same thread for the notice the run holds and requires the run opened, its members' rows read and that notice read whole.
`A case that starts folded passes opened from a notice's fold, which drew none of its body, or from a long event's preview, ...` requires the case's own check to pass on either and to fail where the read never found the row folded, it stayed folded, or a fold that is no notice's drew none of the body.
`A subagent call's case is judged by the row of the one subagent it started, ...` feeds the assessor that row as the read takes it, named `Subagent` with the subagent's title, and refuses it under the old view's `Subagents` or with no result.
`Transcript order compares every pair of cases, and a bundle's items on their one line by their place in it` (`journalOrderInversions`) refuses an item of a bundled entry drawn below a later case, which a comparison of neighbours alone never makes, the entry's items drawn in each other's place, and a case drawn below every later case against each of them, and passes two cases of one line that name no item of it in either order.
`Load earlier turns requires the session's replay rows of a baseline that answers no page too` (`earlierTurnsProblems`) refuses a baseline's view that drew only Dispatch's copy of a Send and none of the session's replay, and passes one that drew the replay and read no page.
`A legacy Oh My Pi Envoy card takes the style of the web under test, not of its plugin` requires an old plugin's card as an event row naming its sender on the head's web and as the person's row on an older one, and refuses each other style and another sender.
`A head event on an older web is its exact frame's row, heading first` takes that event's row with its words rendered as markdown, and refuses it without its source heading as its first line, with the heading after the words or run into them, from a frame without that heading, and in the other web's style.
`An older web's exact-frame comparison reads 1,000,000 characters within 1,000 ms` refuses, within that bound, a frame whose last character is not the session's own.
`A person's input quoted by a separate event, which an older web draws as a person's row, is drawn once` counts the input's own row once beside that event, and still counts its own row drawn twice and a second native row of its words.
`Against main's drawing, a case is drawn once in main's style and words` judges a bridge prompt on the head's web, under another run's id, against `main`'s drawing of it, and refuses it lost, drawn twice, in other words, in another style, and drawn or sent where `main` drew none.
It also requires a task notification whose words differ between the runs to show its own frame's words, as `main`'s row shows its own.
`Against main's drawing, a row not the person's may be an event row` takes an old plugin's Envoy card drawn as an event row where the head's web restyles it on purpose, and refuses the person's row there and the event row where no decided change restyles it.
`A post-mode case's journal keeps as many display-only mode records as main's view kept, where it records them` (`displayRecordsWanted`) wants `main`'s view's count, and without one none on a baseline and three on the head.
`Beside main's view, each observation reads main's page, then the head's, judged against it, before either page reloads, so every row pairs by order and an unpaired row fails` runs `checkPhase` on a page with `main`'s view beside it and requires no failure, `main`'s reports on that view (`recorded`), and the order of the reads: `main`'s page, the head's, `main`'s again, both reloads, then the same three reads of the replays.
It refuses a row the head draws that `main`'s view does not.
Where `main`'s page draws a row once the head's has been read, it requires a report of its own (`main's view held still`) that names that row and what it drew otherwise, and no failure of the head's; where the session writes the row between `main`'s read and the head's, so that the head's page draws it too, it requires that report, keeps the head's failures of that observation as not judged (`notJudged`) and gives their report no verdict, so its log line reads `FAIL` above `not judged, main's view held still: <failure>`.
It requires the same of the replays' reads, where a case's count the row changes across the head's reload (`reload changed its rows from 1 to 2, where main's web kept 1`) is not judged either, and no report where `main`'s page draws its rows again from a newer frame.
It keeps as not judged an order check's failure of a held live read too, `before reload: native message_end order reversed against …`, of a mode the session wrote in the gap that the head draws below the other mode.
`A held read leaves not judged each failure its check recorded of the observation main's view drew otherwise, whatever its words, and each change across the reload` (`heldApart`) keeps not judged a failure of the live read in any words where the live read was held, one of the reload's where that was, and a change across the reload where either was, and judges a failure worded as the live read's that its check recorded of no observation.
`A held read names the first row main's view drew otherwise by what its page draws, Send rows apart, and not by the frames it reads them against` (`heldChange`) names a row in other words, under another id, lost, and a Send row added, and nothing for a newer frame of the same row.
`Beside main's view, each row of the page is drawn from the frame main's row of the same order is, so a row drawn in another's place, or two rows of one time swapped, fail` runs `checkPhase` beside `main`'s view on two notices no case takes written in one millisecond, and refuses the second drawn twice in place of the first, and the two swapped, live and after the reload.
`Beside main's view, a reply of an earlier phase, whose frame the live capture no longer holds, is paired by the frame id its row is drawn under, so a head that moves an untaken reply above it fails` runs `checkPhase` beside `main`'s view on a page whose live capture holds this phase's reply alone, and refuses the head's live page that draws that reply above a reply of an earlier phase, each row named beside `main`'s.
`Beside main's view, each Send row of an earlier phase, whose frame the live capture no longer holds, is compared by its drawn words, so two Sends of other words swapped fail and two of the same words pass` runs `checkPhase` beside `main`'s view with two Sends of an earlier phase drawn in each other's places live, and requires `in other words than main's web draws` for each where their words differ, and no failure where their words are the same.
`Beside main's view, main's observation waits for each frame it captured to be drawn, so a row whose frame came before it is in its drawing` runs `checkPhase` beside a `main`'s view that captures a row's frame 400 ms into its first read and draws the row 1,200 ms in, and requires no failure of the head that draws it.
`Beside main's view, the head's page reloads after main's, and its navigation leaves main's capture, so main's replay is read from the frames main's own document took` runs `checkPhase` on two real pages (`ConversationPage`) whose reload navigates, as the browser's does, and requires no failure of either view (`mainViewFailures`) and both captures cleared at the phase's end.
`Beside main's view, main's observation settles only once its page drew the same rows for 900 ms, whatever the baseline expects, so a row its page draws from its third read is in its drawing` runs `checkPhase` on a case the baseline expects shown, beside a `main`'s view that draws one more row from its third read, as the head's does from its first, and requires no failure.
The next six tests, of the run's verdict, are in [`lib/live-conversation-verdict.test.ts`](../lib/live-conversation-verdict.test.ts).
`main's view cannot stand as the drawing the head's is judged against where its page logged an error, its Dispatch refused what was asked of it, or its own reports say it saw nothing to draw` (`mainViewFailures`) names an error of `main`'s page, a 500 in its Dispatch's log, and its reports' `no matching frame`, unsettled observation, `no observation` and `no native journal witness`, each of the class its check recorded, and passes a 101 and a failure of the baseline's expectation of what `main` drew; it names a failure of class `unseen` in other words, and none in those words that its check recorded with no class.
`A run beside main's view whose main view drew no frame of a case, or never settled, ends an invalid proof with exit 2 and that reason among its failures` (`runVerdict`, which `live-conversation.ts` calls at the end of its run) requires `drawn as main draws` and exit 0 beside a clean `main`'s view, and `invalid proof`, exit 2 and the reason named beside one whose report says `reload replay: no matching frame` or `the live observation did not settle`, of the class its check recorded.
`Beside main's view, a head whose cases fail where the run saw all it judged is drawn otherwise than main, exit 1, apart from a run that cannot stand, exit 2` requires `drawn otherwise than main` and exit 1 of a head that draws a case otherwise, and `invalid proof` beside a `main's view held still` report, a case with a failure of class `unseen` (no matching frame, no native journal witness, or other words), and an error of `main`'s page where the run stopped before it read `main`'s Dispatch's log; a case whose failure says `no matching frame` with no class is drawn otherwise than main.
`A control run passes, exit 3, only where it is drawn otherwise than main with the failure of the case its table names` (`readControl`, `runVerdict`'s `control`) reads both controls of `testdata/old-clients-step1-controls.json`, whose patches exist, refuses a name the table does not hold and a table that gives a control another verdict than `drawn otherwise than main`, and requires `control failed as expected` and exit 3 of a run with the named case's failure, and `invalid proof`, exit 2 and the table's line of a run whose `main`'s view logged an error, one that fails for another reason, and one that passes.
`A step-2 controls table names each control's patch, the verdict invalid proof and exit 2, and each report that must fail with the failures it must hold, ...` (`readStepTwoControl`) reads the control of `testdata/old-clients-step2-controls.json`, whose patch exists, and refuses a name the table does not hold, a row whose verdict and exit are not `invalid proof` and 2 (`head passed`, `drawn otherwise than main`, `control failed as expected`, exit 3, or the exit as words), and a row that names no report, a report with no failure, or a failure that is no string.
`A step-2 control run passes, exit 3, only where it ends invalid proof, exit 2, by each failure its table names and no other report's, ...` (`runVerdict`'s `control`, `controlMisses`) requires `control failed as expected` and exit 3 of a run whose named reports fail with their named failures beside failures of their own, and `invalid proof`, exit 2 and the control's lines of a run where a named report lacks one of its failures, another report fails too, the run failed on its own, its page logged an error, its reports are drawn otherwise than main beside `main`'s view, or nothing failed.
`Beside main's view, a failure of a check the records decide that main's report of the case holds identically is set apart and printed, and any other failure is judged` (`sharedRecordFailures`) sets apart a failure of class `records` of the same journal rows in the same order, in other words too, and none of other rows, none `main`'s report lacks, none in those words of no class on either side, and no place or transcript order failure beside it; beside `main`'s view it sets apart a Vibe mode drawn below its input in both views, with the line `main fails this check too: main: <failure> | head: <failure>`, and still refuses that mode drawn one place lower.
`Against main's drawing, a case's own check that main's row fails too holds the head's row to failing only the conditions main's fails, and both lists are printed` (`mainFailsToo`) passes a typed prompt whose own check fails on its person text in both views, with its line (`reportLines`), refuses that prompt drawn in other words, and refuses it drawn without its marker, a condition `main`'s row passes.
`Against main's drawing, a row both views draw in another style is still held to its case's own content, so a head row without the words main's row holds fails and one in main's words passes` draws a typed prompt as `agent-message-other` in both views, each from a frame of its own words, so no word rule compares the rows, and refuses the head's row without the marker `main`'s row holds.
`live-conversation.ts refuses --main-web without --baseline --plugins-from --web-dist and main's envoy-dispatch, or beside --older-dispatch, a focused step, a native profile or a Codex step, and --control of a baseline without --main-web, before its stack starts` runs the driver with each of those missing, or with each of those added, and with `--control` on a baseline with no `--main-web`, and requires exit 2, the refusal, no verdict and nothing written.
`Against main's drawing, the rows main drew of a case's heading are drawn as main draws them, row by row` judges an old plugin's hidden Envoy card, whose omission guard also takes the runtime's notice of the same heading, in both views.
It refuses one of `main`'s rows dropped, one more row drawn, a row moved, reworded or under another heading, two rows of the heading swapped and a row drawn in place of another of the heading, each named by both frames, and a frame identity beyond `main`'s, there and where `main` carried one.
It passes a Send drawn above the rows, stored (`dispatch:`) or still under the view's own key (`send:`), which moves no row's place.
`Against main's drawing, a compaction's row is its own case's alone, paired there by count and place but not by the words the model wrote` (`mainCompactions`) names the compaction from `main`'s own row of the compaction's case, never from a second row `main` drew of another case.
It keeps that row out of the bridge prompt's case though its summary quotes the prompt, still counts another row that quotes it, and passes the compaction's row in other words; it refuses that row dropped or moved, and a prompt row that only starts with the compaction's heading in other words.
`Against main's drawing, a case stands where main's rows stand and keeps across the reload what main's rows kept, out of journal order as main drew them` runs `checkPhase` on two Claude Code event cases drawn out of journal order, one of them live without the frame of a row the opening replay drew, and requires no failure.
`Against main's drawing, a slash command's output that main draws is no excluded fixture data` (`excludedRowIds`) runs `checkPhase` on `/compact`'s output drawn as `main` draws it and requires no guarded-content report.
`Against main's drawing, a Send stands at its journal place, as at the head, wherever main drew it, and is held to that place against each case's own row` passes the Send at its journal place where `main` drew it above the rows written before it, though another row of a later case's heading stands above the Send, and refuses the Send at `main`'s place.
`Against main's drawing, a post-mode case's journal keeps as many display-only mode records as main's run kept` runs `checkPhase` on a post-mode case whose journal kept the three records `main`'s run kept and requires no failure.
`Against main's drawing, each pair whose words are not compared is listed with each view's frame id and drawn words, and a compared pair is not` (`unjudgedWords`) lists a Dispatch answers context pair whose frame's words changed between the two views' reads where neither row holds its frame's words, a model's pair whose frames differ, and a pair whose frame the observation does not hold, each with each view's frame id and drawn words.
It lists no pair of frames of the same words, none where a row holds its frame's words and the words are no model's, and none the head's web restyles; it refuses a row that holds its frame's words where `main`'s did not, and one that does not where `main`'s did; it keeps 600 characters of a longer row's words, the cut marked.
`Against main's drawing, a row keeps across the reload what main's row kept there, and only what main's web changed may change` (`reloadChanges`) refuses a row whose drawn words, place, style or source heading changed across the reload where `main`'s stayed the same, and one more row after the reload where `main`'s count stayed the same, and passes each where `main`'s web itself changed it.
`Against main's drawing, a reply main drew whole live and after its reload is drawn so in both, though the model's words differ between the runs` runs `checkPhase` on an old plugin's reply drawn whole live and only its marker after the reload, and requires that refusal.
`Against main's drawing, a compaction's pair is kept in its case's report and in a line of the run's log, each run's words beside its frame's id` runs `checkPhase` on a compaction whose summaries differ beside a date row drawn in the same words, requires no failure and the compaction's pair live and after the reload in `wordsNotCompared`, and requires the log's lines of the phase (`reportLines`): each case's verdict, its own check's `marker` and `style` that both views fail, and one line for each uncompared pair (`unjudgedLine`), none for the date's.
The driver prints those lines only after its stack has run, so the test reads them from `reportLines`.
`Against main's drawing, every row of the page is paired with main's row of the same order, taken by a case or not, and an extra or missing row fails` (`pageProblems`) runs `checkPhase` on a page of a case's row and two replies no case takes, and refuses a row added among them, one lost, one added below every case's row, and one more Send row, each named by its id and first words.
It adds no report of the page to a run that neither records `main`'s drawing nor reads one, and adds it, failing nothing, to `main`'s view, which records it (`recordsReference`).
`Against main's drawing, an observation waits for the head's page to draw main's rows, so a row drawn late fails nothing` runs `checkPhase` on a page whose second reply the head draws only from its third read, and requires no failure.
`Against main's drawing, a row of the page no case takes keeps main's words, so a reworded row fails` refuses a notice no case takes drawn in other words than its frame's, live and after the reload.
`Against main's drawing, a row the head's web restyles on purpose, an old plugin's Envoy card, keeps its place on the page and is judged by its case's event check alone` runs `checkPhase` on an old plugin's visible Envoy card that `main`'s web draws as the person's row and the head's as an event row, and requires no failure.
`Against main's drawing, a pair of page rows whose words no rule compares, as a reply no case takes, is kept on the page's report and printed for a person to judge` (`pageUnjudgedWords`) runs `checkPhase` on a reply whose second paragraph the head leaves out, requires no failure, and requires the pair live and after the reload in the page report's `wordsNotCompared` and its lines (`reportLines`).
`Against main's drawing, a compaction's row is its own case's alone in the run that records main's drawing too, so a summary of main's that quotes a case's words counts there as the head's does not` (`frameCompactions`) records `main`'s drawing with `checkPhase` from a page whose summary quotes the prompt whole, judges a head whose summary does not quote it against that record, and requires no failure.
`Against a recording of main's view beside the head's of one session, the head's drawing passes where the run saw it differ from main's, and a head that drops, rewords or swaps one of main's rows fails` reads [`testdata/old-clients/step1-native-inputs.json`](../lib/testdata/old-clients/step1-native-inputs.json), one c-old-clients step 1 run's drawing of the phase `Oh My Pi native inputs` by `main`'s view and the head's, which read one set of sessions, and runs `checkPhase` with `main`'s view beside the head's on the cases `hidden Envoy card` and `Dispatch Send`.
[`testdata/old-clients/record-step1-native-inputs.ts`](../lib/testdata/old-clients/record-step1-native-inputs.ts) writes the file from that run's evidence directory: each view's rows live and after its reload, read from the last snapshot of its page in its trace that draws the rows the run's report of the page recorded, the frames of the cases' rows its page's socket carried before it, and the journal rows of the cases; it checks each row against that report, keeps each page's first 12 rows and the rows the cases take, and keeps the words of the cases' rows and the Send rows alone.
The run drew the live Send under the head's own key (`send:`) and under its stored message on `main`'s view (`dispatch:`), and both views fail the card's own check alike; the test passes that drawing, with the card's `mainFailsToo` lines, and refuses the second notice dropped, with a settle report that names the case and the page's report, that notice reworded, the two notices in each other's places, each named by both frames, and the live Send row reworded.
`On a web that predates event rows, a head event is drawn once under its id, heading first` takes a compaction summary whose words that web renders as markdown, and refuses it drawn twice, its frame or its row under another id, and a first line that is not the heading alone.
`On a web older than the head's that draws event rows, a head event is held to the event row's conditions, so it passes drawn as an event row and fails drawn as the person's row` judges the same summary on a web of `olderDispatch` without `predatesEventRows`, as `main`'s from f048df29 on, where the event row passes and the person's row fails, and on a web that predates event rows, where the person's row passes and the event row fails.
`A head that drops an event row fails on a web that predates event rows and on one that has them, and beside main's view where main drew it` requires `0 matching rendered rows, expected one` of a head plugin's event with no row on an older web either way, and `0 matching rendered rows, where main's web draws 1` of an old plugin's Oh My Pi Envoy card the head's web draws as an event row on purpose (`restyled`) where `main` drew it as the person's row.
`The failed-reply notice's case takes the phase's reply whose record says it ended on an error, ...` (`failedReplyNotice`, `endedOnError` in `lib/live-conversation-scenarios.ts`) takes the failed reply of the turn the proxy cut in c-old-clients step 1's run at 85f52678, as its session file recorded it, and none where that reply ended `stop` or `aborted` or names no error, names the notice `e:omp:failed:a<time>` and its place after the reply's row `a<time>` by the reply's own time, and reads the error from the reply's `errorDisplayMessage` where the record has one, else from its `errorMessage`.
`On main's web a failed reply's notice is an event row under Oh My Pi right after the reply's row, ...` passes that turn's page with the head's notice in it on `main`'s web and on the head's, and refuses the notice unsent, undrawn, drawn below the continued-turn reminder, above the reply or first, drawn in other words than its frame's, sent in words that do not say the recorded error, and sent under another sender.
`The failed-reply notice is judged on main's web live, after a reload and in the earlier turns, ...` runs `checkPhase` on that page live and after a reload, and in the earlier turns behind a card the replay draws, requires no failure of either, the notice drawn below the reminder failing both observations of the earlier turns, and a phase whose reply ended `stop` failing the case unseen, naming why.
`The step-2 control's row in its table is what the checker reports of a head whose plugin sends no failed-reply notice, ...` runs `checkPhase` on that turn's page with no notice sent, live, after a reload and in the earlier turns, requires each observation's `no matching frame` to be `unseen` and each settle report's two lines `unsettled`, the classes the verdict reads, and requires `control failed as expected` and exit 3 of `runVerdict` with the row of `testdata/old-clients-step2-controls.json`, so the row's reports and failures are the checker's own.
`A phase whose reload never drew fails its case and its earlier turns unseen, with no observation, and its settle report unsettled` runs the earlier turns of that page on a view whose reload never draws, and requires `reload replay and its pages: no observation` of the case and `reload replay: no observation` of the earlier turns, each `unseen`, and `the reload observation did not settle`, `unsettled`.
`Beside main's view, a case whose frame never reached the head's page fails unseen, so the run is invalid proof, exit 2, and not drawn otherwise than main` runs `checkPhase` beside a `main`'s view that draws a case the head's page never took a frame of, and requires its `no matching frame` to be `unseen` and `invalid proof`, exit 2, of `runVerdict`.
`Dispatch's log refuses errors, agent warnings and 4xx or 5xx answers` passes a 200, a 101 and unrelated warnings, and refuses a 409, a 400, a 503, an error and a warning about a frame.
`The older Codex host's step refuses each 4xx or 5xx answer in its part of Dispatch's log, and excuses a reference run's probe answers only as the driver excuses them` (`oldPluginRefusals`) refuses a 409 that Dispatch logs at INFO in the head run, even the probe's, and in the reference run excuses as many of its session's history 409s as the page saw the probe answered 409, and none where a page error, a probe answered 500, a failed probe or no probe answer stands beside them.
`The older Codex host's step reads Dispatch's log only once the page's document recorded every history probe it sent, and names a probe still owed at its bound` (`settledOldPluginRefusals`) drives the real page with the events of a Playwright page of its own: each probe's request, its answer and the answer's console error, and the main frame's navigation of a reload between two documents' probes.
It excuses the reloaded document's 409 once the page records its answer and then its console error, and reports a refusal Dispatch writes only by then, so a step that read the log before its wait would miss it; it excuses the 409 where both came before the read.
At a bound already past, it names a probe with no answer and counts an answer with no console error, and keeps the 409 refused.
It owes nothing of the first document's probe, neither while it has no answer nor once it is answered 409 after the reload, and that answer, with no console error, excuses no line.
`A turn read from its held form must be drawn in full where its held form stood among the thread's turns, or the read fails naming it` runs `ConversationPage.rows` on happy-dom's DOM over a thread whose second turn stands in its held form, which is drawn in full once scrolled into view: in its held form's place the read takes it there with its fold open, and drawn below the third turn the read fails naming it.
`A held turn's fold opens only once a person could click it, or the read fails at its bound naming the turn and the check` runs the same read on a fold with no client rects, one `disabled`, one `aria-disabled="true"` and one whose centre another turn covers, and requires a failure at the read's bound naming the turn and the check it fails, then opens the fold where the pointer finds the fold itself, and one hidden at its first check and shown at the next.
`A pending Send binds below the rows taken before it and above its own turn's rows` feeds the binding check (`bindingProblems`) an Oh My Pi Send bound below the context row the session wrote as it took the Send, then with the Send's reply below it, a Claude Code Send bound below the held turn's reply and above its own hook context and reply, and a Send the session never took bound below every row, and requires no refusal for any of them.
`A binding refuses a replaced Send, a later turn above it and an older row below it` requires a refusal for another element bound in the Send's place or standing for it at the poll, a replacement with no record of the Send's own element binding it, a row written after the take above the Send, a row written before the take or drawn before the press below it, a row of the next turn below it, any row below a Send the session never took, a row that names no row of the journal, the Send's own take drawn again below it, and a focus that moved before the Send bound.
`A waiting Send stands above a pending Send only if both wait and it was drawn first` passes an earlier Send, bound and still waiting, drawn above an Aside when the Aside binds, and refuses it once the session had taken the Aside by that binding, once the earlier Send was not drawn before the Aside's press, and once it stands below the Aside.
It passes a Send of the view whose stored message the page had not yet named, which waits too, and refuses it once the Aside was taken.
`A reloaded Send stands below each row the session wrote before its take and above each later row` places a Send at its take, at its stored time, waiting again, in the replay alone and not drawn, and requires, for each, the names of the earlier rows drawn below the Send and of the later rows drawn above it.
`The Codex host's revision is the checkout's merge base with origin/main, which a clone without it fetches by name` (`codexMergeBase`) clones an issue branch alone from a repository whose `main` moved past the branch's start, and requires that start and the fetched `origin/main`, then, for a checkout with no origin, a refusal that says the merge base is derived from origin's `main` and that the fetch failed.
`The Codex host's revision is the merge base with origin's main of now, not with a stale origin/main` clones while `main` is older, moves `main` on and starts the issue branch from it, and requires the newer commit.
`The driver derives the merge base for the older Codex host and an unnamed c-codex-history baseline, and only the baseline's failure names --plugins-from` (`driverMergeBase`) refuses a checkout with no origin, and one whose fetch succeeds but whose `HEAD` shares no history with origin's `main`, naming `--plugins-from` as the way round the fetch for a c-codex-history baseline and not for the older Codex host, which derives it whatever `--plugins-from` names, and derives none for a baseline the flag names, a head run or a run without c-codex-history.
`A pasted card's case reads the pane's row written after the Send, never the card's own row or a row the card's inbox line put in, ...` (`paneSendRow`, `paneCardRow`) finds no row of the Send before the pane writes the paste, refuses a row of its words written before the Send, the card's own row written again after it and a row the card's inbox line put in again, which counts as the card's, and, where the watch mapped the card's own row to no line, every row of the card's words, a redelivery the watch mapped and a paste it mapped among them.
`The Send of a card's text fails its reports, naming the card's own row, where the inputs watch mapped that row to no line, ...` (`paneDelivery`, `countedReports`) counts that Send's rows where the watch mapped the bridge's redelivery of the card and the person's paste but not the card's own row, records its bridge deliveries `unknown` with that row's uuid, and fails its report naming the row; with the card's own row mapped, it counts the paste alone and passes.
`A pane Send's deliveries are counted from the bridge's logs of the plugin's inbox lines that carried it, Dispatch's accepts and the transcript` (`paneDelivery`) reads the two inbox lines of a Send the plugin wrote twice, a `starts a turn` line before the restart and a `waits for the next step` line after it, beside another delivery's line, with a second accept attempt and two rows of the Send's exact words, and counts 2 of each; it counts 1 for a Send written once, beside a line logged under the Send's Dispatch message, which names no line of the plugin's, records `unknown` bridge deliveries where a row that carries the Send has no line the watch mapped, and records no accepts for a card.
`Each report of a pane Send whose bridge deliveries are unknown fails, ...` (`countedReports`, which the step calls on its reports) fails a Send's reports before and after the restart where two rows carry it and its watch mapped one line, naming both numbers, passes a Send carried by one row and a card whose count is unknown, and keeps each report's delivery as its evidence.
`An inputs watch on the bridge's inbox maps each row an inbox line put in to that line's id` (`watchPaneInputs`) opens the watch on a socket that accepts it and reports an inbox line's row, a bridge prompt's row, a row of another watch and a card's row, and requires the two inbox lines' rows alone; `An inputs watch the bridge refuses fails, naming the refusal` requires that failure.
`Each transcript row that carries a pane Send is drawn by one row of its own, as the person's` (`carrierProblems`) passes two carriers each drawn once as the person's row, and one drawn by the Send's own row under the view's key, and refuses a carrier drawn nowhere, one drawn twice, one drawn beside Dispatch's own copy, Dispatch's copy standing in for a second carrier the view hides, and one drawn as an event row.
`A pane left busy after the bridge's deliveries fails naming each Send it redelivered and the busy answer` (`busyPaneFailure`) names the busy answer and the redelivered Send's id, bridge deliveries, accepts and transcript rows, and every delivery's counts where none was redelivered.
`Case 4 counts a card that delivers the withdrawn Send as the Send entering the conversation` (`enteredConversation`) counts Oh My Pi's own row of the Send, its card naming the stored message or holding its words, and the pane's card holding its words, and not the later prompt, another Send's card or the handled attempt.
`The driver's own live socket names a page build, as Dispatch requires of a person's socket` (`personLiveSocket`) requires `web_build=dev` on the socket the driver opens as the rig's person, and none on an agent's.
`After a reload, case 2's Send stands below the peer's Envoy message, at its card` (`cardTakeOrder`, `namedOrder`) passes the Send drawn below the peer's message and above the reply to the card's turn and the row the driver wrote after it, and refuses it drawn at its press time, above the peer's message.
`Case 2's Send stands above the first row the session wrote after its card, live and after a reload` (`cardTakeOrder`) refuses, live and after a reload, a Send drawn below the reply to the card's turn though above the driver's row, and one drawn as the last row, and judges the live order with no peer row where the peer's landing did not pass.
`Case 2's Send stands below the last row the session wrote before its card, live and after a reload` (`cardTakeOrder`, `cardBounds`) takes a pane's rows with two event rows and the reply to the peer between the peer's message and the card, passes the Send below them, and refuses it drawn just below the peer's message, live, under the key the page gave its press, and after a reload.
`Where the driver's row is the first the session wrote after the card, case 2 names it once` (`cardTakeOrder`) takes a pane's rows with no row of the card's turn drawn, where Claude Code's `/effort` echo is both the first row after the card and the driver's row, passes the live Send above it and refuses it below.
`Case 2 fails where the thread draws a row near the card that no journal line keys, rather than drop a bound` (`cardBounds`, `cardBoundProblems`) draws the reply to the card's turn under an id `nativeLines` does not give, and refuses it by its id, with the Send above it and below it, live, where no journal line names the Send's own key either, and after a reload.
`Case 2 records both of the Send's bounds, naming the peer's message, the held turn's prompt or the driver's row where one bounds it` (`cardBounds`) records, on Oh My Pi, the peer's card above the Send and the reply to the card's turn below it, and the held turn's prompt above it where the peer's landing did not pass and the driver's card below it where no row of the card's turn is drawn, and on the pane the reply to the peer above it and the driver's `/effort` echo below it, each by its drawn id and its journal line where it has one.
`Case 2's peer message must land in the journal between the press and the card, or the run is invalid` (`peerLanding`) takes a peer row between the two, and refuses, naming its line, one after the card and one before the press.
`Case 2 reads the Send's take from its card in the journal and waits on no reply, whichever message the model answers` (`cardTakeJournal`) finds the Send's card and the peer's message in an Oh My Pi journal where the session took both in one turn, woke itself to read them and answered only the peer's message, and finds no take before the card is written after the restart.
`Claude Code's pane holds case 2's Send once Dispatch has its accept, while the bridge logs only the peer's card ahead of it` (`paneHolds`, `bridgeWaiting`) takes a pane's log where the bridge logged the peer's card and no line of the accepted Send, refuses it before the accept and before the peer's line, and reads the Send's line after the peer's once the held call ends, and no waiting delivery in a started turn or in Claude Code's own stderr.
`The task reminder case takes the queued turn's reminder, else the phase's first, says which, and fails only on a phase with none` (`taskReminder`) takes the phase's first reminder, as the phase's first, where Claude Code wrote none between the Bash result and the queued input, takes one written there over it, as the queued turn's, and finds none in a phase without one.
`Each reply a held turn asked for and the session never gave is owed before the next case's hold` (`unansweredReplies`) finds case 1's held reply, which the session never gave, past the prompt that asked for it and a reply written before the call, and finds none owed once a later reply gives it.
`The older Codex host's step counts frames with a tool call that names no kind or a result that names no status, which the merge base's host writes and the head's never does, from a host built from the merge base` (`oldHostWitness`) takes a tool call and its result from the merge base's own committed frames, refuses a run of every frame the head's host publishes for the same rollout (`codexFixtureFrames`), and refuses one whose host was built from another revision.
`The session's SessionStart contexts are a JSON hook's additionalContext word for word and a plain hook's output trimmed, in their order, and none of a hook that failed or printed nothing` (`sessionStartContexts`) reads a hook log in the stand-in's form, and takes the context of the plugin's plain `session-start` hook trimmed and the `additionalContext` of its JSON `dispatch-first` hook as it was printed, and none of a hook that printed nothing, a hook that exited 1 or a `PostToolUse` hook.
These cases expose no assertion switch and leave the private-path, attachment, whole-DOM and all-frame guards in place.

### Local realtime backend

[`lib/live-conversation-realtime-backend.ts`](../lib/live-conversation-realtime-backend.ts) supplies a loopback WebSocket peer for the native Codex realtime producer proof.
No realtime model runs.
Use the unmodified Codex release that `.codex-pin` names with `features.realtime_conversation = true`.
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
  Codex records the remaining transcript with `source: transcript_tail_flush` after the stop, as a turn of the rollout alone.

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

### Step 6's driver

[`lib/live-conversation-codex-stages.ts`](../lib/live-conversation-codex-stages.ts) drives step 6 as the `--codex-stages` mode of this driver, on a stack already served with `envoy-session-delivery.sh --serve --real-sessions --codex-plugins-from <first parent of #6995's merge>,<#6995's merge>`, whose banner names each input:

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --codex-stages "$STACK_EVIDENCE" \
  --dispatch "$DISPATCH_URL" --listener "$LISTENER_URL" --codex-thread "$THREAD" \
  --codex-tmux "$TMUX -S $SOCKET" --codex-bin "$CODEX"  # expect exit 0
```

`$STACK_EVIDENCE` is the served stack's evidence directory, where the mode finds the thread's rollout, the plugin's state directory and inbox (`<PLUGIN_DATA>/codex-inbox/<thread id, URI-encoded>`), and writes `codex-next` and `codex-resume`; it takes no other step, starts no stack, and signs in as `--person`, `live-delivery` by default.
On `main`'s plugin it sends an agent's card, hand-runs `codex queue` of words W and, once that line's turn ended, sends a person's Dispatch message of W, recording the `.queued` records' `afterByte` and both lines' byte offsets.
Each line it makes while no turn runs is the first user message past the byte the rollout ended at just before it, taken once that line's turn ended (`putIn`), so the step finds no line by its words.

No plugin puts two deliveries in one hook context, since each writes a line only once a hook took the one before, so the step delivers pairs, each delivery in a hook context of its own.
Codex 0.171.0 runs a call's PostToolUse hook when the call returns with its result, and none for an `exec_command` that yields while its command still runs (`core/src/tools/context.rs:493-496`, `unified_exec.rs:141` and `registry.rs:1025-1042` at rust-v0.171.0; a later `write_stdin` poll runs it once the command ends, `write_stdin.rs:148-153`).
So a pair (`deliverPair`) types a prompt of six commands, `sleep 20; echo <label>-<n>`, each to run as its own `exec_command` with `yield_time_ms: 30000`, so that each ends inside its call.
That is the most Codex allows (`MAX_YIELD_TIME_MS`, `core/src/unified_exec/mod.rs:72` at rust-v0.171.0), and a call that names none yields at 10 s (`default_exec_yield_time_ms`, `core/src/tools/handlers/unified_exec.rs:113-115`), with its command still running and no hook until a `write_stdin` poll, which the prompt does not allow.
Each prompt the step types goes with Return only once Codex's terminal shows it, read by its letters and digits as the composer wraps and frames it (`typePrompt`).
Once the turn's first command is in the rollout, the pair sends the agent's card, waits until the inbox holds it waiting and then until a hook took it into `<inbox>/taken/`, and only then sends the person's Dispatch message and waits the same way; a run of the step so put card A, message A, card B and message B in hook contexts one each, at bytes 91186, 96040, 100658 and 105515.
Each delivery is named by its id, the card by its listener event id and the message by its Dispatch message id, and its report records, in ms from the pair's prompt, when it was made, seen waiting and taken.
Each part of a row that Codex marks as a hook's `additionalContext` is a hook context of its own (`pairContexts`), as the head's host names it.
Of the hook contexts Codex records in the pair's turn, exactly one must carry each delivery's words and none the other's (`pairContextProblems`); otherwise that delivery fails, naming its id, the contexts that carry it and its timings.
There are two pairs on `main`'s plugin; before the next plugin runs, `removeTaken(inbox, { card, message }, destination)` moves out of `<inbox>/taken/` the files of the second pair only, chosen by its deliveries' ids, never by their words.
Each pair keeps, for each delivery, the one hook context part that carries it, by its row's byte and its place among the row's parts, and the hook contexts Codex wrote at the pair's prompt, ahead of it, as it writes the SessionStart contexts of a plugin that just started.

It moves the thread to #6995's plugin (`codex-next`, then `codex-resume`, then Codex's prompt again), hand-runs `codex queue` and sends a card while idle.
After each move it reads `codex-plugins.json`, which the stack writes after each install ([lib/session-delivery-codex.sh](./lib/session-delivery-codex.md#libsession-delivery-codexsh)), and the move fails, naming the commit the installed copy was built from and the stage's own, where those differ or the install failed (`installedPluginProblem`); the installed copy is a stage's build only where it holds every file of that build, byte for byte (`real_codex_holds_build`).
Before the move to the head's plugin it drops the frames it captured: the head's host replays the whole thread once it starts, and the live view draws the thread from that replay, while the earlier plugins' frames name the same lines under ids of their own.
On the head's plugin it delivers one pair and removes that pair's `taken/` files before the reading, so the head plugin's own records name them; then it types a line, hand-runs `codex queue`, sends a card and a person's message, and hand-runs that message's words before and after it, each within 30 s of it.
Each line the step names is then a case (`stepSixCases`), under the sender the step expects; a pair's delivery that no one hook context carries has no line to build its case on, and a failed report stands for that case among the step's own reports.
The card `main`'s plugin queued, the hand-run line of words W, and the hand-run line and the card of #6995's plugin each show their whole event under `sender not recorded: a person, another session, Dispatch or a notice`, and each hook context of `main`'s second pair under `senders not recorded: a hook, a person, another session, Dispatch or a notice`.
Each SessionStart context of the head's plugin shows under `Codex hook`, each other card under `Envoy message from live-delivery-tester` with the card's words, and each other person's message as the person's Send (`dispatch:<id>`).
The head's typed line and its three hand-run lines, the two of words X among them, show as the person's own rows of their words.
A case names its line by the id the head's host gives it: a user message's item id, a hook context's row id and, for a delivery that context carries, the delivery's place in it.
The cases are judged live and after a reload (`judgeLive`, which reads the head host's replay beside the live frames, `checkPhase`'s `liveReplay`): each drawn once, under its sender, with its words, and in rollout order.
Then it pads past one replay with a typed prompt of 110 `exec_command` calls, each asked for `max_output_tokens` of 1, since each call's output enters the model's next prompt, and keeps the rows live, after a reload and from "Load earlier turns" back to the session's start (`s1-live.json` to `s6-earlier.json`, with screenshots, and `step6.jsonl`) for the step's reading of each row's sender.
Last it opens the view anew and judges the cases again (`judgeEarlier`): no case may have a frame or a row in the opening replay, where a copy Dispatch draws of a stored Send counts once a frame of the session's row takes it over; a press of "Load earlier turns" must read a page, the presses must reach the session's start, and each case must be drawn from the pages above every row the replay drew; and the same after a reload.
The size of each replay is recorded, in the `earlier turns` report and in each snapshot, and not judged: the step requires that its lines left the replay, which these absences show.
The mode then reports the thread's window (`windowReport`), as the regular run reports each session's above; in a run where the model chose that bound for 106 of the 110 calls, the thread's largest prompt was 33,168 input tokens.
The mode exits 0 where each delivery of the three pairs landed in a hook context of its own, each case passed live, after a reload and in the earlier turns, the model refused no turn for its window, every operation passed and the page logged no error, and 2 otherwise.
It writes `codex-stages-report.json`, which lists each case with its failures, and `codex-stages-trace.zip` in the directory it prints after `Evidence:`, and prints each case's verdict and failures.
The step's thread and the ways it puts a line in are in [`lib/live-conversation-codex-stage-thread.ts`](../lib/live-conversation-codex-stage-thread.ts), the moves to the next plugin in [`lib/live-conversation-codex-stage-install.ts`](../lib/live-conversation-codex-stage-install.ts), the pairs in [`lib/live-conversation-codex-stage-pairs.ts`](../lib/live-conversation-codex-stage-pairs.ts), and the cases and their judging in [`lib/live-conversation-codex-stage-cases.ts`](../lib/live-conversation-codex-stage-cases.ts).
`Each delivery of a step-6 pair lands in a hook context of its own`, `A pair's hook contexts are counted by part, ...` and `A pair's taken files are removed by its deliveries' ids` in [`lib/live-conversation-sender-check.test.ts`](../lib/live-conversation-sender-check.test.ts) check the pairs' verdict, that a row with two parts that each carry a delivery fails it and builds no case of it, and the removal.
`Step 6's cases of a recorded run pass on its rows, live, after a reload and in the earlier turns, each line under the sender the step names` builds that run's cases from what its operations knew and its rollout's lines of them ([`testdata/codex-stages/`](../lib/testdata/codex-stages)), and judges them with `judgeLive` and `judgeEarlier` on its snapshots' rows and frames of those lines, through a view that draws the snapshots one document after another.
`Step 6's cases refuse a fact whose byte starts no line, a hook context's fact at a user message and a line's at a hook context, naming the case` (`stepSixCases`) requires each refusal by the case's name and the byte, and `A pair's delivery that no one hook context carries leaves its case unbuilt, and that case's report among the step's reports fails the step` the failed report in the reports the step judges.
`Step 6's judgement fails a line drawn under another sender live, one lost after the reload, one drawn twice in the earlier turns and lines the opening replay holds, each under its case's name` requires those failures of `main`'s queued card drawn under the card's sender live, of the head pair's card gone from the reload, of the typed line drawn twice from the page, and of the last person's message and the hand-run line after it left in the opening replay, and no other case's.
`A prompt typed at Codex's terminal goes with Return only once the terminal shows it, ...` checks the typed prompt.
`A move whose plugin install fails leaves the earlier stage's build installed, and the stage fails naming both commits` runs the library's install and two moves over three builds, the second move's `plugin add` failing, and requires the record to name the second stage's commit as installed and the move to the third stage to fail naming both; `An installed copy is a stage's build only where it holds every file of it, ...` requires the same of a move whose `plugin add` leaves an earlier build that differs from the stage's only in its hook script.

## The order of a person's Send

`--send-order` runs c-send-order's four cases on the Oh My Pi session and then the Claude Code pane, on the same kind of stack:

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --send-order             # expect exit 0
# In a scratch checkout of the head with the case-1 patch applied, its web built:
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --send-order --baseline --send-order-case 1 \
  --plugins-from "$HEAD" --web-dist "$PATCHED_WEB"  # expect exit 1
# In a scratch checkout of the head with the case-3 patch applied, its web built:
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --send-order --baseline --send-order-case 3 \
  --plugins-from "$HEAD" --web-dist "$PATCHED_WEB"  # expect exit 1
```

[`lib/live-conversation-send-order.ts`](./lib/live-conversation-send-order.md#liblive-conversation-send-orderts) says how each case holds the session and what it reads.
Case 2 kills and resumes each session under the same id, through the stack's SIGUSR2 and SIGUSR1, and runs last for each.
Claude Code's pane takes the Send and the Aside in the order they came, so its case 1 reports `runtime cannot produce` with the journal lines that show it.
Oh My Pi runs case 1 on `anthropic/claude-sonnet-4-6`, on the head and its control alike.
Each control runs only the case its build must fail (`--send-order-case`).
Case 1's control is the head with [`testdata/send-order-case1-press-place.patch`](../testdata/send-order-case1-press-place.patch) applied to `sendRow`, so that each accepted Send the tab pressed keeps its press place until a reload, and nothing else changes.
While live, that control must draw the earlier Send above the later Aside (`ordering defect witnessed`).
Case 3's control is the head with [`testdata/send-order-case3-stored-time.patch`](../testdata/send-order-case3-stored-time.patch) applied to `mergeTranscript`, so that a Send whose take the tab kept stands at its stored `created_at`, ignoring that cached take and every paged take, and nothing else changes.
Once "Load earlier turns" brings back the session's row written between the press and the take, that control must draw the Send above it (`ordering defect witnessed`).
Each run writes `<head|baseline>-send-order-report.json` and `<head|baseline>-send-order-trace.zip`.

## Codex rows older than the replay

`--codex-history` runs c-codex-history on the same kind of stack:

```sh
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --codex-history --baseline  # expect exit 1
bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --codex-history             # expect exit 0
```

[`lib/live-conversation-codex.ts`](./lib/live-conversation-codex.md#liblive-conversation-codexts) says what the rollout holds and how its deliveries are made.
Before it writes the rows that push the targets out of the replay, the driver waits until the host has published the hook's person's message: a frame naming its Dispatch id, which Dispatch relays to an agent view of the driver's own.
The merge base's host places a message the hook took once it sees the hook take it, so without the wait the message could come after those rows, inside the replay; with it, the message is older than the replay window on every run.
Each target must be absent from the opening replay, then drawn once from the pages "Load earlier turns" reads, under its sender with its exact words, above every row the replay drew, live and after a reload.
Each pair of targets must stand in the rollout's order, and the items of one bundled entry, which its one line draws, in their order in it (`journalOrderInversions`).
The baseline builds the plugins and the web app from the merge base, which the driver derives at run time as `git merge-base origin/main HEAD` once it has fetched `main` from `origin` by name, and prints after `Merge base:` and records in the report as `mergeBase`; `--plugins-from` names another revision instead and skips the fetch, as a failed fetch's refusal says.
That host answers no history page: no press reads one, and every target is an omission (`omission witnessed`), while the view must still draw rows of the session's replay, so the baseline fails only on the missing pages.
A baseline of `--codex-history` with `--sender-origin` or `--send-order` names `--plugins-from`, since their baselines differ; on one head stack the three run in the order `--sender-origin`, `--send-order`, `--codex-history`, and write `head-sender-origin-send-order-codex-history-report.json` and its trace.
Each run writes `<head|baseline>-codex-history-report.json` and `<head|baseline>-codex-history-trace.zip`.

## An older Codex host

`--codex-old-plugin` runs c-codex-old-plugin alone, on the Codex host built from the merge base, which the driver derives and records as [Codex rows older than the replay](#codex-rows-older-than-the-replay) says and `--plugins-from` may also name, with the web app `--web-dist` names, in two runs.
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
Both require, in `dispatch.log` from the step's start, no error, no warning that names an agent, a frame or a stream, and no request answered 4xx or 5xx (`dispatchLogRefusals`), and both require some fixture row as a live frame.
Both also require frames in the shape the merge base's Codex host writes and the head's does not, which the report names as `shape`: a message frame with a tool-call part that names no `kind`, or a tool-result frame that names no `status`, since the head's host names each call's kind and each result's status through the shared publisher's `describeTools` and the merge base's names neither.
`transport` counts those frames of the live and the replay observations, and the run fails where none crossed.
The driver derives the merge base for both runs, fetching `main` from `origin` even where `--plugins-from` names the revision, and each fails unless the stack built the host from it: the report records, as `host`, the revision the stack built the plugins from, the merge base, and the SHA-256 of the host's `dist/envoy-channel.js`.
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
Where all four hold, the reference run also excuses that Dispatch's log lines of the answers: Dispatch logs a request's path without its query, so as many lines of the session's `/stream/history` answered 409 as the probe's 409 answers are excused, and no other line; the head run excuses none.
The control is the second command against a Dispatch or a web app built to refuse or throw on a frame in that shape, through `SESSION_DELIVERY_DISPATCH_BIN` or `--web-dist`; it must exit 2.
Each run writes `<reference|head>-codex-old-plugin-report.json` and `<reference|head>-codex-old-plugin-trace.zip`, whose case records the host's revision, version and digests, the merge base, the fixture's digest, the shape, what the transport carried, the refusals and the rows drawn.

## Old clients

`c-old-clients` runs two steps on the loopback stack, each against `main`, whose revision `MAIN` names below.

Step 1 runs `main`'s plugins on one stack whose sessions both views read: `main`'s Dispatch and web app beside this checkout's.
`main`'s `envoy-dispatch` (`SESSION_DELIVERY_MAIN_DISPATCH_BIN`) starts first on the run's one database, NATS and listener and migrates the database; this checkout's Dispatch then migrates it forward, as a rolling release does, and serves this checkout's web app.
A session's frames reach every Dispatch that subscribes to them, and each Dispatch asks a session for its replay and its history pages on a reply subject of its own, which the session answers each time (`agentstream.NATS` in `packages/envoy/internal/dispatch/agentstream/agentstream.go`).
The browser opens `main`'s view of each session once this checkout's view of it has opened (`ConversationPage.beside`), and each Send, answer or other act of the run goes through this checkout's view alone.
Each phase reads both views at each observation in turn (`checkPhase`): `main`'s live page, then this checkout's, judged against it; then both pages reload; then `main`'s replay, then this checkout's.
`main`'s observation settles once its page drew the same rows, and its capture took no new frame, for 900 ms, whatever the baseline expects, and this checkout's waits for its page to draw `main`'s rows, so both read one set of sessions and every row pairs by order.
After each of this checkout's reads, `main`'s still-open page is read again; a page that drew otherwise meanwhile fails the phase in a report of its own, `main's view held still`, which names the first row that differs and what of it differs (`heldChange`): its id, style, source heading or drawn words, or a row more or fewer, never the frames the rows are read against, as a timing failure of the two reads rather than this checkout's.
Each failure of this checkout's view that its check records as one of that observation (`Failure`'s `observation`), the case's, its order checks' and its settle report's among them, and each change across the reload where either read was held, is kept as not judged (`notJudged`, `heldApart`) and printed under its case as `not judged, main's view held still: <failure>`; a report with a failure not judged has no verdict.
Each decision of the run that reads a failure, as this one, `main`'s view's standing and the verdict below, reads the class its check records on the failure where it pushes it (`Failure`, `FailureClass`), never the failure's words, so a failure reworded moves no verdict.
A page's navigation clears its own capture alone, so `main`'s replay is read from the frames its own document took though this checkout's page reloads after it:

```sh
SESSION_DELIVERY_MAIN_DISPATCH_BIN="$MAIN_DISPATCH" \
  bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --baseline --plugins-from "$MAIN" \
  --web-dist "$HEAD_WEB" --main-web "$MAIN_WEB"  # expect exit 0
```

`main`'s view is judged as a web older than the head's (`olderDispatch`), whose event rows `--plugins-from`'s revision decides (`predatesEventRows`), and each phase's report of it keeps every row its page drew (`recordsReference`).
It stands as the drawing this checkout's view is judged against only where it and its server saw what they drew (`mainViewFailures`): an error of its page, a line of `main-dispatch.log` in the stack's logs that refuses or fails what was asked of it, read as step 2 reads `dispatch.log`, and a failure of its own reports that its check records as saying it saw nothing to draw or never settled (`FailureClass` `unseen` and `unsettled`: no matching frame, no native journal witness, no observation, an observation that did not settle) each fail the run, printed under `main's view` or `main's Dispatch's log`, though the run stopped before it read `main-dispatch.log`.
The run writes what `main`'s view recorded to `main-view.json` beside `report.json`, readable by its owner alone: the plugins' tree (`plugins`) and the full commit `--plugins-from` resolved to (`pluginsRevision`), the SHA-256 of `main`'s `envoy-dispatch` and of its web app's tree as the stack took them (`dispatchSha256`, `webSha256`, the stack's own `note` lines), and, for each case and observation, each row the case takes, in the order the page draws them (`rows`).
Each row records its index among the drawn rows, its place among those that are no Send's (`place`), the style it is drawn in (`style`), the source heading an event row names (`source`), whether it is the case's own native row (`native`), its drawn words (`drawnWords`), the id of the frame they are read against (`frameId`), and digests of its drawn words and of that frame's words, with whether those are the frame's (`words`).
A post-mode case's record also keeps the display-only mode records its journal kept (`hook`).
The run does not check that `--plugins-from`, `SESSION_DELIVERY_MAIN_DISPATCH_BIN` and `--main-web` come from one revision: the caller builds all three from `MAIN`, matches `pluginsRevision` against `MAIN`, and matches the two hashes in `main-view.json` against its own builds.

Step 1's controls are this checkout's web app built with one of four patches applied, named by `--web-dist` with the same flags and `--control <name>`, which names the control in [`testdata/old-clients-step1-controls.json`](../testdata/old-clients-step1-controls.json): its patch, the verdict and the failure of one case the run must end with.
A row that names `piAsk` is a control of the Oh My Pi `ask` below and runs with `--pi-ask`, and every other row runs without it; the run refuses a control with the wrong one before its stack starts, with exit 2 and the reason (`readControl` in `lib/live-conversation-verdict.ts`).
A control's run prints `Conversation proof: control failed as expected` and exits 3 only where it ends `drawn otherwise than main` with that case's failure; otherwise it prints `invalid proof`, the table's line among its failures, and exits 2, as where `main`'s view could not stand:

```sh
SESSION_DELIVERY_MAIN_DISPATCH_BIN="$MAIN_DISPATCH" \
  bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --baseline --plugins-from "$MAIN" \
  --web-dist "$CONTROL_WEB" --main-web "$MAIN_WEB" \
  --control old-clients-step1-drops-envoy-notice  # expect exit 3
```

- [`testdata/old-clients-step1-drops-envoy-notice.patch`](../testdata/old-clients-step1-drops-envoy-notice.patch) leaves the second `Envoy notice:` message out of the thread, so `Oh My Pi native inputs / hidden Envoy card` fails with `live: 1 matching rendered rows, where main's web draws 2` and the same on `reload replay`, and the page's report names the rows the lost one shifts, each paired by order with another of `main`'s rows, and `main`'s last row, which this checkout's page no longer draws.

- [`testdata/old-clients-step1-goal-mode-twice.patch`](../testdata/old-clients-step1-goal-mode-twice.patch) draws each `Oh My Pi goal mode:` row a second time, under `<id>:copy`, so each case of that heading fails with twice `main`'s count of matching rendered rows, live and on `reload replay`, as `Oh My Pi custom senders and typed skill / goal-mode-context` does with `live: 4 matching rendered rows, where main's web draws 2`, and the page's report names each copy and the rows it shifts, each paired by order with another of `main`'s rows, and the rows past `main`'s last.

- [`testdata/old-clients-step1-ask-drops-question-notice.patch`](../testdata/old-clients-step1-ask-drops-question-notice.patch) draws no question notice for a call that waits for the person, so the `--pi-ask` run's `Oh My Pi terminal ask, main's plugin / page reading, form open, as checked` fails with `no question notice on the head's page holds the open ask's questions and choices`, and the reading after the reload the same.

- [`testdata/old-clients-step1-ask-failed-call-completed.patch`](../testdata/old-clients-step1-ask-failed-call-completed.patch) draws a call whose result names no status `completed` whatever its error flag, as `main`'s plugin sends a failed call's result, so the same case fails with `the failing bash call is drawn completed, not failed`, and each later reading the same.

Step 1's `ask` in an interactive Oh My Pi runs as a step of its own, `--pi-ask`, with the same flags, since the stack's Oh My Pi session runs in RPC mode, not in a terminal:

```sh
SESSION_DELIVERY_MAIN_DISPATCH_BIN="$MAIN_DISPATCH" SESSION_DELIVERY_OMP="$OMP" \
  bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --baseline --plugins-from "$MAIN" \
  --web-dist "$HEAD_WEB" --main-web "$MAIN_WEB" --pi-ask  # expect exit 0
```

Its controls are the two rows of the table above that name `piAsk`, each run with `--pi-ask --control <name>` on this checkout's web app with its patch applied:

```sh
SESSION_DELIVERY_MAIN_DISPATCH_BIN="$MAIN_DISPATCH" SESSION_DELIVERY_OMP="$OMP" \
  bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --baseline --plugins-from "$MAIN" \
  --web-dist "$CONTROL_WEB" --main-web "$MAIN_WEB" --pi-ask \
  --control old-clients-step1-ask-drops-question-notice  # expect exit 3
```

The run starts an interactive Oh My Pi as the terminal of c-sender-origin's step 2 does (`startPiTerminal` in `lib/live-conversation-pi-terminal.ts`), on `main`'s pi-envoy and the served model, but with its built-in tools, and keeps its screens and transcript under `pi-ask/` in the evidence directory.
The person asks it for a bash call that fails, then for an `ask` with two questions, each with two choices, and leaves the form open.
The phase `Oh My Pi terminal ask, main's plugin, form open` judges the failing call, its result and the `ask` call as `main` draws them, live and after a reload.
The person then answers the form at the terminal, Return on each page's first choice, and the phase `Oh My Pi terminal ask, main's plugin, form answered` judges the calls and the `ask` result the same way.
The head's page is also read after each phase and after one more reload, each reading waiting up to 30 s for the page to draw what it judges (`askPageProblems` in `lib/live-conversation-pi-ask.ts`): the failing call drawn `failed`; while the form is open, a question notice that holds each question and choice, and the `ask` drawn neither completed nor failed; once answered, the `ask` drawn completed.
A reading taken while the session does not hold what it reads for, the failing call's failed result or, while the form is open, an unanswered form, fails as `unseen` (`askPageReport`), since the session failed it and not the page, so the run ends `invalid proof`, exit 2, and not `drawn otherwise than main`.
`main`'s view must hold a case of those two phases, the page's own report (`rows of the page`) aside, and draw each such case with no failure, or the run prints the reason among its failures as `main's view holds no case of …` or `main's view of the ask fails: …` and ends `invalid proof` with exit 2 (`askMainViewFailures`), since a head drawn as a `main` that fails the ask proves nothing of it.
`main`'s view of every other phase is judged as in any step-1 run.
The run writes `report.json` and `main-view.json` as step 1 does, and its traces as `baseline-pi-ask-trace.zip` and `baseline-pi-ask-main-trace.zip`.
`A --pi-ask run whose main's view holds no case of the ask is invalid proof: ...`, `A --pi-ask run whose main's view fails a case of the ask is invalid proof, ...` and `A --pi-ask run whose main's view draws every case of the ask cleanly is judged as any run beside main's, ...` in [`lib/live-conversation-pi-ask.test.ts`](../lib/live-conversation-pi-ask.test.ts) check that judgement, `The head's page reading of the ask fails where ...` the page readings, and `A page reading of the ask that fails on what the session holds is unseen, ...` their classes and the verdict they give.

The comparison is `lib/live-conversation-reference.ts` (`referenceProblems`, `pageProblems`, `unjudgedWords`); `lib/live-conversation-check.ts` reads each row it compares (`assess`, `pageRecord`), and `lib/live-conversation-verdict.ts` prints each case's lines of the run's log (`reportLines`) and gives the run's verdict (`runVerdict`).
Each case is joined to `main`'s view's case of the same check, which both views read in turn.
A case the baseline expects missing takes every row of its source heading in both runs, so the other events of that heading are among its rows wherever `main` drew them.
A case `main` drew must be drawn as many times as `main` drew it, and each of its rows is paired with `main`'s row of the same order: at the same place, in the same style, under the same source heading, with its words, and from the same frame wherever both observations hold the two rows' frames, since both views draw the same sessions' frames.
A frame identity of the case beyond those `main`'s stack carried fails.
Where both rows' frames hold the same words, the drawn words must be the same; elsewhere, as where a frame changed between the two views' reads, each row must hold its own frame's words exactly where `main`'s row held its own, so a row that holds them where `main`'s did not fails, as one that does not where `main`'s did.
A row whose frame an observation does not hold, as one the opening replay drew before the live frames began, is compared where the reload's replay holds it.
These rules leave some pairs' words uncompared: a pair one of whose frames the observation does not hold, a pair whose frames differ where neither row holds its own frame's words, a model's pair whose frames differ, and a compaction's pair.
Step 1 prints every such pair, so a person judges its words by eye (below).
Where `main`'s row passed the case's own check, this web app's row must pass it too; where it failed it, this web app's row may fail only the conditions `main`'s failed.
A model's words change from run to run, so a reply or a tool card is judged by its case's own check, and by its drawn words only where both frames hold the same words.
A compaction's summary is a model's words too: a row paired with a row of `main`'s that names a compaction's heading is not compared on its words.
That compaction's row is its own case's alone, in both runs, so no other case takes it by the words its summary quotes.
The run judged against `main`'s drawing finds that row by the id its journal gives the compaction case's own row, where `main` drew that case's own row under a compaction's heading, never by a heading, style or words of its own rows, and any other row that quotes a case's words still counts there.
`main`'s view finds it by its own frame instead: the compaction case's own frame, whose first part names a compaction's heading, as an older plugin's compaction frame does in place of a kind.
A case `main` drew no row of must have none, and no frame where `main`'s stack carried none.
Step 1 does not compare the words of these pairs, so it shows each of them for a person to judge, and changes no verdict by it.
The case's report keeps the pairs in `wordsNotCompared`, and the run's log prints each as one line:

```text
Words not compared: <phase> / <kind>, <observation>, row <k> of <N>: main <frame id> "<main's drawn words>" | head <frame id> "<the head's drawn words>"
```

The observation is named as the case's failures name it: `live` and `reload replay`, or `opening replay and its pages` and `reload replay and its pages` where the phase reads earlier turns.
Each side's words are its row's drawn words, whitespace folded and quoted as JSON quotes them, at most 600 characters of them, a longer row's cut at 600 and marked `… [<n> more characters]`; a row read against no frame names `no frame`.
A case `main` drew stands where `main`'s rows stand, so that pairing, live and after the reload, judges the order of its rows.
Across the reload its rows are paired by order: wherever `main`'s count, or a row's place, style, source heading or drawn words, stayed the same from the live observation to the reload's, the head's must stay the same too, and only what `main`'s web itself changed may change.
Every row the page draws, taken by a case or not, is paired too: in step 1 alone, each phase adds a report of every row each view's page drew in each observation (`rows of the page`).
Step 1 pairs each row with `main`'s row of the same order, each that is no Send's in its style and under its source heading, and every row, Send rows too, in its words as a case's row is: where both frames hold the same words, the drawn words must be the same, elsewhere each row must hold its own frame's words exactly where `main`'s did, and a model's row whose frames differ is not compared on its words.
A Send row is not compared on its style; where an observation holds no frame of it, it is compared by the digest of its drawn words with `main`'s Send row of the same order, so two Sends of different words swapped fail, and two of the same words pass, since nothing visible differs.
A row a case takes that this web app draws in another style on purpose, as below, keeps its place and order on the page and is judged by that case's event check alone.
Each row that is no Send's is drawn from the frame `main`'s row of the same order is, by the id its page draws it under, which is that frame's id whether or not the observation still holds the frame, so a row of an earlier phase, whose frame the capture dropped at that phase's end, is compared in every observation.
A Send row, whose id can be the view's own key, is compared by frame identity where both observations hold its frame, and by its drawn words where one does not.
It fails a row added or lost anywhere, below every case's rows too, naming each row drawn otherwise by its id and first words.
Each pair of rows that are no Send's whose words no rule compares, as a model's reply, is kept on the page's report (`wordsNotCompared`) and printed as a case's is.
A pair of Send rows is never printed: its words are compared by its drawn words where either view holds no frame of it, else as every row's are above, so a pair whose two frames hold different words, where neither row holds its own frame's words, is neither compared nor printed.
An observation does not settle until the page draws `main`'s rows, so a row the head draws late fails nothing.
An observation that does not settle while cases still fail names them, and the page's report where it fails, in the phase's settle report; one that does not settle for a cause of its own names none.
Two changes are this web app's on purpose:

- A row that is not the person's and that this web app draws as an event row, as it does an old plugin's Oh My Pi Envoy card, keeps `main`'s count and place and is judged by this web app's own event check.

- A Send stands at the place its session took it, its journal place, as at the head, and keeps that place after a reload.
  Its place is not paired with `main`'s, and it moves no other row's place; each case's own row holds it to its journal place.

Any other difference from `main`'s drawing fails, and no baseline expectation decides a case.
So a post-mode case's journal must keep as many display-only mode records as `main`'s view recorded, and a slash command's output that `main` draws is a case of its own, not excluded fixture data.
A case's own check (its frame's shape, its source and its rendered content) is a list of named conditions, such as `style`, `marker`, `person text`, `card args` or `dispatch key`, and its result keeps those its row fails (`misses`).
A drawn row of a finished frame is judged on every condition of its kind whatever its style, so a row both views draw in another style is still held to its words and the rest of its content.
Where `main`'s row fails that check too, this web app's row may fail only the conditions `main`'s fails: the case's report keeps each such observation in `mainFailsToo`, and the run's log prints it under the case as `main fails this check too: <observation>: main fails <main's conditions> | head fails <the head's conditions>`.
Beside that rule, a failure of a check the session's records decide, which both views read (`FailureClass` `records` in `lib/live-conversation-check.ts`, which the order check of a Pi mode's `message_end` against its rows' order records on its failure), is set apart in `mainFailsToo` where `main`'s report of the same case holds the identical failure of that class, of the same journal rows in the same order, and printed as `main fails this check too: main: <main's failure> | head: <the head's failure>`; a page-level failure of order or place is never set apart.
A head that fails such a case on a condition `main`'s row passes, or otherwise, in its words, style, place, count or frames, still fails.
The run refuses, before the stack starts, `--main-web` without `--baseline`, `--plugins-from`, `--web-dist` and `SESSION_DELIVERY_MAIN_DISPATCH_BIN`, or beside `--older-dispatch`, a focused step, a native profile or a Codex step, `--control` outside step 1 (`--main-web`) and step 2 (`--older-dispatch --web-dist` with no `--baseline`, Codex step, focused step or native profile), or with a name its step's table does not hold, a control whose row names `piAsk` without `--pi-ask` and any other control with it, and `--pi-ask` without `--main-web` or without `SESSION_DELIVERY_OMP`'s absolute path, with exit 2, the reason and no verdict.
`A step-1 control of the Oh My Pi ask names piAsk in its row, and live-conversation.ts runs it only with --pi-ask, and every other control only without it, before its stack starts` and `The step-1 controls table refuses a row whose piAsk is neither true nor false, naming the row` in [`lib/live-conversation-driver-flags.test.ts`](../lib/live-conversation-driver-flags.test.ts) check the controls' rows and their refusals, and `live-conversation.ts refuses --pi-ask without --main-web, or without SESSION_DELIVERY_OMP's absolute path, before its stack starts` there the `--pi-ask` refusals.
`A step-2 control runs with --older-dispatch --web-dist and no --baseline, from the step-2 table, ...` there takes the step-2 control on step 2's flags and refuses a name the step-2 table does not hold, a step-1 control on step 2's flags, a step-2 control with `--main-web`, and a control on step 2's flags with `--baseline`, a focused step or no `--web-dist`.
A case `main`'s view recorded no drawing of fails.
The run prints `Conversation proof: drawn as main draws` and exits 0 when every case matches, and `Conversation proof: drawn otherwise than main` and exits 1 when a case fails where the run saw all it judged.
It prints `invalid proof` and exits 2 where it proves nothing: `main`'s view could not stand, a read was held, a case saw no frame, journal row or observation (a failure its check records as `unseen`), the page logged an error, or the run failed on its own.

Step 2 runs this checkout's plugins against `main`'s Dispatch and web app, `--older-dispatch` without `--baseline`, with `ANTHROPIC_BASE_URL` set to the model gateway, as the served kit sets it:

```sh
ANTHROPIC_BASE_URL="$MODEL_GATEWAY" SESSION_DELIVERY_DISPATCH_BIN="$MAIN_DISPATCH" \
  bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --older-dispatch --web-dist "$MAIN_WEB" \
  --web-revision "$MAIN"  # expect exit 0
```

Without the gateway no reply ends on an error, so the failed-reply notice's case below fails unseen and the run exits 2.
On a web with event rows, as `main`'s from f048df29 on, each event must be an event row naming its source, under its frame's own id, as at the head.
On a web that predates them, each event must be drawn once, under its frame's own id, from its exact frame, whose parts hold the source heading, and the row's first line must be that heading; that web app renders a row's words as markdown, so the run does not compare the row's words with the frame's raw words.
`main`'s web app keeps its own place for a Send, so the run leaves out the head's Send placement: the pending Send's watch and its reader's place, the busy Send's waits for that place, a Send's journal place among the rows, and its place after a reload.
`c-send-order` and this proof's head run prove that placement at the head.
Every other check of the head run stays, the order of the other rows among them.
The head's Oh My Pi plugin sends a notice of a reply that ended on an error, an event row on `main`'s web: `Oh My Pi continuation / failed-reply notice` (`failedReplyNotice` in `lib/live-conversation-scenarios.ts`) judges it on the reply the proxy cuts.
The case takes the phase's reply whose record says `stopReason: "error"` with an `errorMessage`, and requires its notice once, under `Oh My Pi`, under its frame's id, `e:omp:failed:` and the reply's own id, drawn right after the reply's row, live, after a reload and in `Oh My Pi, Load earlier turns`.
The row must draw its frame's words, and those must say the error as the reply's record names it: its `errorDisplayMessage` where it has one, else its `errorMessage`; the case writes none of those words itself.
A run of the head's plugins on an older web judges the case without a gateway too, where no reply ends on an error and it fails unseen (`no native journal witness: the phase holds no reply that ended on an error for the notice to follow`); any other run judges it where the proxy cuts a reply, and a baseline's plugins send no notice (`omission witnessed`).
Before the stack stops, the run reads the stack's `dispatch.log` from its start: an error, a warning that names an agent, a frame or a stream, or a request answered 4xx or 5xx fails the run, and `report.json` keeps those lines as `dispatchRefusals`.

Step 2's controls are in [`testdata/old-clients-step2-controls.json`](../testdata/old-clients-step2-controls.json), which `--control <name>` on step 2's flags reads (`readStepTwoControl` in `lib/live-conversation-verdict.ts`).
Each row names its patch, the verdict and exit its run must end with, `invalid proof` and 2, as a step-2 run that fails ends, and each report (`<phase> / <kind>`) that must fail, with each failure it must hold.
A step-2 run that fails for any reason ends so, so the run passes as the control only where its named reports fail with those failures, no other report fails, the run fails on nothing of its own and its page logs no error (`controlMisses`).
It then prints `Conversation proof: control failed as expected` and exits 3; otherwise it prints `invalid proof`, the control's lines among its failures, and exits 2.
The one control is the head with [`testdata/old-clients-step2-no-failed-reply-notice.patch`](../testdata/old-clients-step2-no-failed-reply-notice.patch) applied to `failedReplyEvent` in `packages/pi-shared/src/agent-stream-frames.ts`, so that the head's plugin sends no failed-reply notice, live, in a replay or in a history page.
Its row names `Oh My Pi continuation / failed-reply notice` with `live: 0 matching rendered rows, expected one` and the same on `reload replay`, the same case of `Oh My Pi, Load earlier turns` with the same on both its observations, and each phase's `settled conversation` report, which says each observation did not settle while that case failed.
Run it from a scratch checkout of the head with the patch applied, so that the stack builds the plugins from it, and with the gateway set, as step 2 is, since without it the case fails unseen rather than as the row names:

```sh
git apply scripts/e2e/testdata/old-clients-step2-no-failed-reply-notice.patch
SESSION_DELIVERY_DISPATCH_BIN="$MAIN_DISPATCH" \
  bun scripts/e2e/live-conversation.ts --chromium "$CHROMIUM" --older-dispatch --web-dist "$MAIN_WEB" \
  --web-revision "$MAIN" --control old-clients-step2-no-failed-reply-notice  # expect exit 3
```
