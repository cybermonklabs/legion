# lib/live-conversation-sender-origin.ts

`senderOriginScenario`, the c-sender-origin step of [`live-conversation.ts`](../live-conversation.md#live-conversationts): a row's sender comes from what the plugin knew when it delivered the row, never from the row's words.

On native Codex, `lib/live-conversation-native-sender.ts` runs a private installation of the real Codex binary with the stack's packed plugin, as [A row's sender from its delivery](../live-conversation.md#a-rows-sender-from-its-delivery) says.
The listener delivers two Envoy cards at once, Codex takes each through native `codex queue`, and each must be its own row under `Envoy message from conversation-driver`.
Concurrent reads of their shared rollout share one byte read, decode and append, so each native line is added once.
The person then sends, from the live view's composer, the first card's whole text as Codex got it, a whole `<realtime_delegation>` block, a Claude Code `<local-command-stdout>` block, a `<bash-stdout>` block, a message with a typed Dispatch item header inside it, and twice one message in the same words, and pastes the first five into the native terminal.
Each must be the person's own row, in its exact words and in one piece: a Send tagged with its own Dispatch message alone, and a paste under the v4 client id Codex itself recorded.
A held turn then runs two real `exec_command` calls, and their two PostToolUse hooks take one delivery each: the first an Envoy card, and the second, once the plugin recorded that delivery, the person's Send of a message with a typed header.
The card must be its own row under its sender and the person's message one row of theirs, each joined to Codex's own `hooks.additional_context` item and the plugin's record of it.
An input from the app-server or from native realtime that carries no client id and no delivery must name `sender not recorded: a realtime delegation or an app-server input`.
Every case is checked live and after a reload, then again once it has left the opening replay and the person presses "Load earlier turns".

On the Claude Code pane, the listener delivers a card, which the pane's inbox claims and the view draws under its sender.
The card's case is the row the pane wrote of it, found by its own `id:` line as the pane takes it, and is judged by that row's native id alone, as a Codex card is: the person's paste of the card and the resumed session's start context hold the card's words too.
The person sends the card's whole text and each block above, and each must be the person's own row with its Dispatch tag and exact words.
Each such case's row is one the pane wrote after that Send was made, and never the card's: not the card's own row, whose words the Send of the card's text repeats, nor a row that holds the card's `id:` line unless the inputs watch mapped it to an inbox line other than the card's, since only that line tells the person's paste from the bridge's redelivery of the card (`paneSendRow`).
A bridge can deliver one Send more than once, and each user row of its exact words written after the press, no meta row and no tool result, carries it; the card is carried by each row that holds its `id:` line before the person's paste of it.
Each row that carries a case must be drawn by one row of its own, live, after a reload and in the earlier turns (`carrierProblems` in `lib/live-conversation-check.ts`): a carrier no row draws fails, as does one drawn by two rows or, for a Send, beside Dispatch's own copy of it, and each that carries a Send must be drawn as the person's own row.
Two carriers each drawn once are no duplicate, and the Send's own row, under the view's key, can draw only the first carrier whose frame names the Send's stored message, where that carrier has no row of its own.
Every report of a pane case records in its evidence, as `delivery`, what the step's end holds of it (`paneDelivery`): its `deliveryId`, the Send's stored message or the card's listener event; `lines`, the id of each inbox line the plugin wrote that put in a row carrying it, as the bridge reports each input with the uuid of the row it becomes to an inputs watch the step holds on the pane's inbox from the start, and on the new inbox after the restart (`watchPaneInputs`); `bridgeDeliveries`, the bridge's lines naming those ids in the log of each launch of the pane (`stderr-<n>.log` under its home), `Envoy delivery <line> starts a turn` where the pane was idle and `Envoy delivery <line> waits for the next step` where a turn ran, since the bridge logs a delivery under the id its client wrote the line with, never under the Send's Dispatch message; for a Send, `accepts`, each `POST /api/v1/messages/<id>/deliveries/<attempt>/accept` line of `dispatch.log` as `[attempt, status]`; and `transcriptRows`, the rows that carry it.
The check asks for the count of the bridge's deliveries of each Send, so where fewer of the rows that carry a Send came in by an inbox line the watch mapped than carry it, its count is `unknown` and each of its reports fails, naming both numbers (`bridgeCountProblem`); no other count fails a case.
A watch the bridge does not accept fails the step under its own operation.
The pane is then restarted under the same id (SIGUSR1 to the stack), and every case is checked again in the opening replay and after a reload.
Its native `/effort` padding gives up when the pane answers busy twice, and then fails the earlier turns naming the busy answer and the counts of each delivery that reached the pane more than once, or of every delivery where none did (`busyPaneFailure`).

On the head, the person then pastes the card's text the pane took, a `<realtime_delegation>` block and a `<local-command-stdout>` block into an interactive Claude Code terminal and an interactive Oh My Pi, both on the served stack's model (`terminalSenderOrigin` in `lib/live-conversation-terminal-cases.ts`).
Each block must be the person's own row in that session, under the id its plugin gives it, live, after a reload and in the earlier turns, and a Dispatch row of the same words is another input.

The baseline runs only the Codex control: one card, then the person's message of its whole text.
It reads the session's own frame of that message, by the user message's id, live and after a reload, and must find an event row under an Envoy sender in both, which a host that reads a row's sender from its words draws.
That report's verdict is `misattribution witnessed`.
