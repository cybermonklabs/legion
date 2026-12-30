# lib/host-records-claude-saved-cards.ts

`savedCards` runs the three `handled/saved-cards-*` schedules of the [relay proof](../host-records-relay.md), on a terminal of Claude Code.

Ten messages of other sessions come while one tool call of the agent runs.
The newest eight stay open, and Envoy keeps them.
For each of the two before them the plugin saves the text in the session's records, and only then answers `done`.
Such a saved card is still owed to the agent: Envoy never brings it again.

Every schedule first requires this state: the two are answered, their text was in the record file when the `done` came, and none of the eight is answered.

- `saved-cards-kill`: the host is killed during the call and resumes the session.
  Each of the ten shows once, the two saved ones first and in their order.

- `saved-cards-clear`: the person ends the turn by Esc and types `/clear`, in two sessions.
  With a role held, the listener hands the eight over, so each of the ten shows once in the new conversation, the saved ones first.
  Without a role, the two saved cards show once in the new conversation, and the eight show once when the person resumes the old one.
  Claude Code 2.1.358 keeps each waiting card at the Esc in a row of the old conversation, and gives it to the agent at the next turn there.
  So the two show once in the old conversation too when that Claude Code kept them, and otherwise not at all.

- `saved-cards-resume`: the person ends the turn by Esc, goes to another conversation with `/resume`, and comes back.
  None of the ten shows in the other conversation, and each shows once after the return, the saved ones first.

"Shows once" means one row in the conversation, one record of the handled message, and one place in the model request with the person's next prompt.
In the end the host restarts, every message comes again straight to the host, and each still has one row.

A run in which the agent read a card before the person left the conversation proves nothing, and is refused with exit 2.

**Controls:** a build that answers without saving the text fails each of the three.
A build that leaves the saved cards behind at a `/clear` fails `saved-cards-clear`, and one that takes them along at a `/resume` fails `saved-cards-resume`.
