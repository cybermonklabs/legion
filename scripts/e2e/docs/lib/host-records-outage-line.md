# lib/host-records-outage-line.ts

`outageLine` stops the isolated listener until the session says that Envoy inbound is unavailable, and starts it again until the session says that it is restored.
The `outage-line` schedule of the [relay proof](../host-records-relay.md) runs it on each host.

A message is handled before the outage, one after it, and one after the host has restarted.
The schedule requires:

- the message after the outage shows once, also after the restart

- no model request holds a line of the outage without the message after it, so no line started a turn

- the session's records gain one completion for each of the two later messages, and none for a line

The caller gives the way its host restarts, where its lines are read, and its records and model requests.
Claude Code and Oh My Pi write a line in the conversation, and Codex keeps it in the thread's inbox for the next tool call.
