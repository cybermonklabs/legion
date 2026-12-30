# lib/host-records-codex-model.ts

`CodexModel` serves a scripted Responses backend to the real pinned Codex CLI in the [relay proof](../host-records-relay.md).
It replaces only the model endpoint and has no [pod proof](../host-records-pod-kind.md) role.
The constructor takes an evidence path and listens on a kernel-selected loopback port.

Requests retain their thread header, latest user input and full input in memory; the evidence file records request summaries and selected response/tool types.
The backend serves Responses streams and compaction responses, supplies schema-shaped title replies, and otherwise acknowledges the input.
`HOST-RECORDS-FOLLOW` requests the offered Envoy subscribe tool, and `HOST-RECORDS-UNFOLLOW` the unsubscribe tool.
`HOST-RECORDS-TOOL` requests a sleep probe through the offered `exec_command` tool for busy-turn schedules.
Tool discovery handles namespaced tools and tool-search results, and call IDs prevent repeating a requested call that has completed since the newest user message.
An earlier call does not count, because a fork's conversation holds the calls of its source.
Side-question markers receive distinct answer text for counting executions.

`hold(marker)` delays completion for a matching latest user message, `release(marker)` ends that hold, and `stop()` releases all holds and stops the server.
The caller owns the server lifetime and keeps its model-input evidence private.
