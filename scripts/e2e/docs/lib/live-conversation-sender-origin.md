# lib/live-conversation-sender-origin.ts

`senderOriginScenario`, the c-sender-origin step of [`live-conversation.ts`](../live-conversation.md#live-conversationts): a row's sender comes from what the plugin knew when it delivered the row, never from the row's words.

On the Codex session, through [`lib/live-conversation-codex.ts`](./live-conversation-codex.md#liblive-conversation-codexts), the plugin delivers two Envoy cards at once, so it runs `codex queue` for one right after the other, and each must be its own row under `Envoy message from conversation-driver`.
Concurrent reads of their shared journal share one byte read, decode and append, so each native line is added once.
The person then sends, from the live view's composer, the first card's whole text as Codex got it, a whole `<realtime_delegation>` block, a Claude Code `<local-command-stdout>` block, a `<bash-stdout>` block, a message with a typed Dispatch item header inside it, and twice one message in the same words.
Each must be the person's own row, in its exact words, tagged with its own Dispatch message alone, and in one piece.
A hook turn then takes an Envoy card and the person's typed header together, and the card must be its own row under its sender and the person's message one row of theirs.
Every case is checked live and after a reload.

On the Claude Code pane, the listener delivers a card, which the pane's inbox claims and the view draws under its sender.
The card's case is the row the pane wrote of it, found by its own `id:` line as the pane takes it, and is judged by that row's native id alone, as a Codex card is: the person's paste of the card and the resumed session's start context hold the card's words too.
The person sends the card's whole text and each block above, and each must be the person's own row with its Dispatch tag and exact words.
The pane is then restarted under the same id (SIGUSR1 to the stack), and every case is checked again in the opening replay and after a reload.

The baseline runs only the Codex control: one card, then the person's message of its whole text.
It reads the session's own frame of that message, by the user message's id, live and after a reload, and must find an event row under an Envoy sender in both, which a host that reads a row's sender from its words draws.
That report's verdict is `misattribution witnessed`.
