# lib/live-conversation-send-order.ts

`sendOrderScenario`, the c-send-order step of [`live-conversation.ts`](../live-conversation.md#live-conversationts): four cases of a person's Send, on the Oh My Pi session and then on the Claude Code pane, each on the live view it opens.

Each press goes through `ConversationPage.send`, in Dispatch's Send mode or as an Aside.
Until the stored read draws the message (`waitBound`: the row names `dispatch:<id>`, and no write of it is out), the Send must stay one element with the focus in the composer or the Send row, and the Send watch's reader place held (`sendWatchProblems`).
Its place is read at the record that set its `data-dispatch-turn` (the watch's `order.turn`), not at the poll that found it bound, since rows can come between the two.
It is judged by the session's order, not by when rows came, once the case has read the session's take of the Send (`bindingProblems`).
That record must be of the Send's own element, and the Send must be drawn once.
Each row above the Send must be one the session took before it took the Send, such as the context row the session writes as it takes it, and each row below it one of the Send's own turn, written after that take and before the next input the session took.
The record keeps the key of each row then (`order.turn.ids`: its `data-dispatch-turn`, else its `data-message-id`), and the watch keeps the key of each row drawn before the press (`order.shown`).
A row drawn before the press whose key names no stored message was written before the press, so before the take.
Any other row of the session's stands at its journal line: Oh My Pi's by the ids its stream gives the journal's rows, and Claude Code's by a row's uuid, an assistant row's message id, and the step and stored message the plugin keeps of a row beside the transcript (`.<session>.envoy-stream.jsonl`).
Another stored Send stands at the line of the row that took it, where the journal held that line when the driver found the Send bound.
Else that Send still waited, as did a Send of this view whose stored message the page had not named (`send:<key>`).
Dispatch keeps waiting Sends in the order they were pressed, so such a Send may stand only above a Send that waited too, and only where it was drawn before that Send's press.
A row of any other key fails the case, named.
Order is then read from the drawn rows once they hold still for 900 ms, and each named row must be drawn once and below the one named before it.
A thread that never settles for those 900 ms fails the case, on the head and the baseline.
Before writing a native RPC command, the driver reads the log's size and starts the response reader at that byte offset.
Closing a held turn aborts its unused `prompt_result` waiter, including when the session was killed and resumed.
Before each case the driver asks the session for each reply an earlier held turn asked for and the session never gave, and waits for it (`unansweredReplies`, `answerOwed`): a model that still owes one can give it in place of what the next case asks, and make no call.

- Case 1, a later Aside taken before an earlier Send that waits.

  A foreground Bash call reads a FIFO, so the turn runs until the driver writes a line.
  Oh My Pi runs with the interrupt mode `wait` and the steering mode `one-at-a-time`; an RPC steer asks for a second held call, and for any reply an Aside asks in that same message, the Send queues behind it, and the Aside, once Dispatch records that the session accepted it, lands at the next step with the steer.
  Oh My Pi's Aside asks for one Bash call that prints `CONVERSATION-PI-ORDER-CASE1-ASIDE-ACK`, and that call with its result is the Aside's reply, since a model makes a tool call beside another more reliably than it writes text beside one; Claude Code's Aside asks for its reply in words.
  Oh My Pi runs this case on `anthropic/claude-sonnet-4-6` (`set_model`), since on the stack's default model the session takes the Aside without making the Bash call it asks for.
  The case first reads the session's model from `get_state` and sets it back once the case ends, and its report names the model it ran on (`evidence.model`).
  The Aside and its reply must stand above the Send and its reply, live and after a reload.
  Claude Code's pane takes what waits in the order it came (`deliver` and `sendQueued` in `packages/daemon/internal/claudebridge/bridge.go`), and gives an Aside a Send's handling (`INBOX_CAPABILITIES` in `packages/claude-envoy/src/legion-inbox.ts`): where its journal shows the Send taken first, the case's verdict is `runtime cannot produce`, with the journal lines and those sources.

- Case 2, a Send the session takes as a card after its relay closed.

  Once a held call runs, the driver has the listener deliver a peer's Envoy message to the session, as any peer's message reaches it, and on the pane waits for the bridge's `waits for the next step` line of it, so that message waits ahead of the Send.
  The Send is then pressed, and the session holds it accepted and unwritten: Oh My Pi in its steering queue, with the attempt's `envoy-dispatch-handled-attempt` entry in its journal, and the pane in claude-envoy's delivery queue, with Dispatch's `accepted_at` (`paneHolds`).
  claude-envoy hands the bridge one delivery at a time, each once Claude Code took the one before, so on the pane the Send waits behind the peer's message, which the held call keeps untaken, and the bridge logs no line of the Send before the restart; the report records the deliveries the bridge logged waiting (`evidence.accepted.bridgeWaiting`).
  The session is then killed and resumed under the same id (`restartSession`: SIGUSR2 for Oh My Pi, SIGUSR1 for Claude Code), which closes the relay before the session took the Send.
  The listener sends the frame again, the plugin finds the attempt handled, and the session takes it as a card: Oh My Pi's `envoy-message` with `details.dispatchMessageId`, or the pane's card row holding the Send's words.
  The case reads the take from that card row of the journal (`cardTakeJournal`) and waits on no reply of the model's, since the session can take the peer's message and the card in one turn and answer either of them.
  Once the session has settled, the driver writes a row with no model turn: one visible Envoy card of Oh My Pi's test extension, or the echo of a local `/effort` on the pane (`rowAfterCard`), which the report names (`evidence.afterCard`, `evidence.journal.after`).
  The journal must hold no turn of the Send.
  The peer's row, which the session writes after the restart and ahead of the card, must stand in the journal after the press and before the card, and where it stands anywhere else the run is invalid, naming its line (`peerLanding`).
  Live and after the reload, the Send must stand below the held turn's prompt and, once the peer's row landed there, below that row, since a Send drawn at its press time stands above it, and then at the card's place (`cardTakeOrder`, `cardBounds`): below the last drawn row the session wrote before the card and above the first it wrote after it, each found by the journal lines of the drawn rows (`nativeLines`) and named once where it is the peer's row or the driver's.
  The Send must also stand above the driver's row, since a Send that still waits inside its accept window stays the last row.
  The report records each observation's bounds by drawn id and journal line (`evidence.bounds`).
  A row drawn between the held turn's prompt and the driver's row that no journal line keys, other than the Send and the peer's row, could be the card's neighbour on either side, so it fails the case, naming its id, rather than leave a bound out (`cardBoundProblems`).

- Case 3, a taken Send whose turn the replay no longer holds, then a reload.

  The Send waits behind a held call, so rows the session writes after the press come before its take, and a Send drawn at its stored time stands above them.
  Oh My Pi runs in the steering mode `one-at-a-time`, and an RPC steer that asks for a second held call queues ahead of the Send, so the session takes the steer and that call first; the pane's bridge holds the Send for the turn's next step, after the held turn has replied.
  The page gets no answer to the Send's POST (`holdSendAnswer`), so its write stays out while Dispatch stores the message and the session takes it.
  Once the session has replied, the held turn's rows, the Send and its reply must each be drawn once live, and on the head in that order.
  Oh My Pi's test extension then shows 201 visible Envoy cards, or the pane runs 101 local `/effort` commands, each two rows, and the page reloads with the write still out, within the window a reload makes a held write again on its own.
  A padding row is known by the cards' own marker, or by the ids of each `/effort` command's echo and output, so another command's output, such as the bridge's `/rename` at the session's start, counts as no padding row.
  The driver reads the replay the reload draws, then presses the thread's own "Load earlier turns", at most eight times, until the thread draws the held turn's rows and the Send's reply again, and reads the thread again.
  Oh My Pi's rows are known by the ids its stream gives the journal's rows, and the pane's replies by their words, since the pane's stream names a reply by the bridge's step, which its journal does not hold.
  In each reading the reloaded Send must be drawn once and at least one padding row must be drawn, and once the pages are in each of the held turn's rows and the Send's reply must be drawn once.
  On the head, in each reading, the Send must stand below each row the session wrote before its take, the held turn's rows among them, and above its reply and every padding row, and must not be the thread's last row; once the pages are in, it must show no held controls.
  Its control, the head with the case-3 patch applied, draws the reloaded Send at its stored time, so it must draw it above a row the session wrote before its take.
  Missing or duplicate Sends, missing held-turn rows, missing padding and unsettled rows fail the proof rather than witness the control.

- Case 4, a Send the session never takes.

  The Send queues behind a held call, and the live view's Stop withdraws it: Dispatch must record `withdrawn_at`, and the journal must hold no row of it, neither the session's own row of its words nor a card that delivers it, as case 2 shows a Send can become: one that names its stored message or holds its words (`enteredConversation`).
  Dispatch's accept window (`DELIVERY_ACCEPT_WINDOW_MS`) runs from the latest time the message or an attempt of it opened (`acceptWindowEnd`).
  After a later turn, the Send must still be the thread's last row live if that reading ended inside the window; the report records whether it did (`evidence.order.liveInsideWindow`), since the case cannot hold the turn inside it.
  Five seconds after the window ends, the Send must stand at its stored time live, below the held turn's prompt and above the later turn, and again after a reload.

Each report carries the case's native evidence: journal lines, the steering queue, the bridge's lines, Dispatch's attempt, each binding with the journal's length when the driver found it, each Send watch, and the order it read.
A Send watch's `order` numbers the records its observer took, so a report places the first record that set the Send's `data-dispatch-turn` against each row drawn while the Send was pending ([`live-conversation.ts`](../live-conversation.md#live-conversationts)).
A baseline runs one case, the one `--send-order-case` names, on the head's plugins and the web of the head with that case's patch: case 1's patch keeps each accepted Send at its press place until a reload, so it must draw the earlier Send above the Aside while live, and case 3's must draw the reloaded Send above a row the session wrote before its take, each `ordering defect witnessed`.
