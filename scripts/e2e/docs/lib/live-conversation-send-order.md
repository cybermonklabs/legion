# lib/live-conversation-send-order.ts

`sendOrderScenario`, the c-send-order step of [`live-conversation.ts`](../live-conversation.md#live-conversationts): four cases of a person's Send, on the Oh My Pi session and then on the Claude Code pane, each on the live view it opens.

Each press goes through `ConversationPage.send`, in Dispatch's Send mode or as an Aside.
Until the stored read draws the message (`waitBound`: the row names `dispatch:<id>`, and no write of it is out), the Send must stay one element with the focus in the composer or the Send row, and the Send watch's reader place held (`sendWatchProblems`).
Its place is read at the record that set its `data-dispatch-turn` (the watch's `order.turn`), not at the poll that found it bound, since rows can come between the two: that record must be of the Send's own element, at the index it was drawn at (`order.drawn`), or the case fails (`bindingProblems`).
Order is then read from the drawn rows once they hold still for 900 ms, and each named row must be drawn once and below the one named before it.
A thread that never settles for those 900 ms fails the case, on the head and the baseline.
Before writing a native RPC command, the driver reads the log's size and starts the response reader at that byte offset.
Closing a held turn aborts its unused `prompt_result` waiter, including when the session was killed and resumed.

- Case 1, a later Aside taken before an earlier Send that waits.

  A foreground Bash call reads a FIFO, so the turn runs until the driver writes a line.
  Oh My Pi runs with the interrupt mode `wait` and the steering mode `one-at-a-time`; an RPC steer asks for a second held call, and for any reply an Aside asks in that same message, the Send queues behind it, and the Aside, once Dispatch records that the session accepted it, lands at the next step with the steer.
  The Aside and its reply must stand above the Send and its reply, live and after a reload.
  Claude Code's pane takes what waits in the order it came (`deliver` and `sendQueued` in `packages/daemon/internal/claudebridge/bridge.go`), and gives an Aside a Send's handling (`INBOX_CAPABILITIES` in `packages/claude-envoy/src/legion-inbox.ts`): where its journal shows the Send taken first, the case's verdict is `runtime cannot produce`, with the journal lines and those sources.

- Case 2, a Send the session takes as a card after its relay closed.

  The Send is pressed while a held call runs, and the session holds it accepted and unwritten: Oh My Pi in its steering queue, with the attempt's `envoy-dispatch-handled-attempt` entry in its journal, and the pane in the bridge's queue, with the bridge's `waits for the next step` line and Dispatch's `accepted_at`.
  The session is then killed and resumed under the same id (`restartSession`: SIGUSR2 for Oh My Pi, SIGUSR1 for Claude Code), which closes the relay before the session took the Send.
  The listener sends the frame again, the plugin finds the attempt handled, and the session takes it as a card: Oh My Pi's `envoy-message` with `details.dispatchMessageId`, or the pane's card row holding the Send's words.
  Oh My Pi's held-call prompt asks it to answer first a newer request delivered after the call is interrupted, as the card is.
  The journal must hold no turn of the Send, and the Send must stand below the held turn's prompt and above the card's reply, live and after a reload.

- Case 3, a taken Send whose turn the replay no longer holds, then a reload.

  The page gets no answer to the Send's POST (`holdSendAnswer`), so its write stays out while Dispatch stores the message and the session takes it.
  Oh My Pi's test extension then shows 201 visible Envoy cards, or the pane runs 101 local `/effort` commands, each two rows, and the page reloads with the write still out, within the window a reload makes a held write again on its own.
  The reloaded Send must be drawn once, and at least one padding row must be drawn.
  On the head, the Send must stand above every padding row and not be the thread's last row.
  The baseline, whose restored Send waits again, must draw it below every padding row.
  Missing or duplicate Sends, missing padding and unsettled rows fail the proof rather than witness the control.

- Case 4, a Send the session never takes.

  The Send queues behind a held call, and the live view's Stop withdraws it: Dispatch must record `withdrawn_at`, and the journal must hold no row of it.
  After a later turn, the Send must still be the thread's last row live, and after a reload it must stand at its stored time, below the held turn's prompt and above the later turn.

Each report carries the case's native evidence: journal lines, the steering queue, the bridge's lines, Dispatch's attempt, each binding and Send watch, and the order it read.
A Send watch's `order` numbers the records its observer took, so a report places the first record that set the Send's `data-dispatch-turn` against each row drawn while the Send was pending ([`live-conversation.ts`](../live-conversation.md#live-conversationts)).
The baseline runs cases 1 and 3 only: case 1 must draw the earlier Send above the Aside while live, and case 3 must draw the reloaded Send below the padding, each `ordering defect witnessed`.
