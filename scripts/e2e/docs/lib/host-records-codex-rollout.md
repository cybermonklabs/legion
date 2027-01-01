# lib/host-records-codex-rollout.ts

An independent rollout reader for Codex assertions in the [relay proof](../host-records-relay.md), not the plugin's production reader.
Codex has no [pod proof](../host-records-pod-kind.md) placement.
It reads complete newline-terminated rows and retains exact byte ranges for attribution and cutoff checks.

`readRollouts(codexHome, wanted?)` scans `sessions` and `archived_sessions`, accepts rollout filenames with valid session metadata, and returns files in filename order.
It opens only the files of threads that `wanted` accepts.
`rolloutThreads(codexHome)` names the threads by their filenames and opens no file, so it also works while one cannot be read.
A suffixed filename's rollout ID is kept separately from its thread ID.
`shownRows` accepts only response messages whose internal metadata identifies user text or hook additional context.
It leaves out the plugin's own list of what people wrote in the last 72 hours, which a session's start prints for reference and which also names messages that the session took.
`companionRows` finds completed `UserMessage` items and exposes their optional `client_id`.

`conversation(all, thread)` follows `history_base` from the newest file and includes only user rows up to each ancestor's byte cutoff.
A missing referenced ancestor throws instead of appearing as empty history.
`turnEnded` reads task-start, task-complete and turn-aborted events in the newest file.
`v7Time` extracts a timestamp only from a version-7 identifier, with an optional `msg_` prefix.
Malformed complete JSON rows propagate as errors; a partially written last line is not a row.
