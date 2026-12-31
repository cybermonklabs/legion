# lib/host-records-claude-held-card.ts

`heldCard` is `handled/held-card` of the [relay proof](../host-records-relay.md), on Claude Code from 2.1.326 on, in a terminal.
Such a version [stores a plugin's note late](host-records-claude-version.md): at the end of a turn it writes a line that keeps the note back, and the words follow with the next model request.

1. Another session's message comes during a turn, and the turn ends.

2. A hook of the project keeps the next prompt from its request, so the transcript has the held line alone.

3. The host is killed there, and the session is resumed.

4. Envoy brings the message again, and 20 seconds later the person types a prompt.

The request with that prompt must hold the card once.
Claude Code sends its held line by itself after a resume, so a host that hands the message over once more shows it twice.
The message must then be settled and stand in the conversation once, also after a restart and a copy.

`promptGate` writes the hook, and `timesRead` counts the words in a request without the plugin's own prompts that quote them.
`held-card.jsonl` holds that count, and the requests that came before the person's prompt.
