# lib/host-records-claude-waiting.ts

A Claude Code schedule of the [relay proof](../host-records-relay.md) for a person's message that waits until the running turn reads it.
Claude Code lets a plugin's prompt wait from 2.1.333 on, so it needs [that version or a newer one](host-records-claude-version.md).
It runs in a terminal.

`waitingAtTheUpgrade` is `upgrade/waiting-message`.
The base release is killed while a person's message waits for its busy turn.
That release then counts the message as handled in `turns/<session>.json`, and lists it there as waiting too.
After the upgrade the message must show once, as the person's own words and not as a card.
It must stay one row when it comes again, before and after a restart.
A base release that keeps no waiting message is refused, because the run would prove nothing.
