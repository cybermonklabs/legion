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
The pane is then restarted under the same id (SIGUSR1 to the stack), and every case is checked again in the opening replay and after a reload.

The baseline runs only the Codex control: one card, then the person's message of its whole text.
It reads the session's own frame of that message, by the user message's id, live and after a reload, and must find an event row under an Envoy sender in both, which a host that reads a row's sender from its words draws.
That report's verdict is `misattribution witnessed`.
