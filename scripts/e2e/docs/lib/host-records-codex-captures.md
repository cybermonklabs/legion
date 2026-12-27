# lib/host-records-codex-captures.ts

Four Codex-specific capture schedules called by `CodexScenarios` in the [relay proof](../host-records-relay.md).
They use the real pinned Codex CLI, rollout rows, observed queue processes and scratch Dispatch, not simulated host responses.
Codex has no [pod proof](../host-records-pod-kind.md) placement.

`delayedPerson` keeps a message queued behind a turn longer than the 30-second queue-run window.
It requires the queue and take timestamps to differ by more than that window; its control substitutes the take time and requires a duplicate.
`firstRowOnly` stops Codex after a complete user row but before its companion row, then compares attribution for equal runs, refused runs, killed runs and typed text.
It fails if the companion row was already written, rather than claiming that the narrow state was captured.
Equal typed words count as the message of a killed run, because nobody can tell whether Codex took it, but not as the message of a refused run, nor where the companion row names a client id of their own.
The newer of two equal messages can show again, because Codex keeps it in its own queue over the kill.

`queueRefused` fills the stopped engine's 100-message queue, records the real CLI refusal and checks durable refusal attribution without a done answer.
After draining the queue, both person mail and a card must show once.
`goBack` drives two real terminal edits and `/compact`, then exercises recovery across `history_base` and record deletion.
Its first-rollout-only control must duplicate a card whose evidence is in a later file.

All rollout mutations are explicit negative controls in isolated Codex homes.
The enclosing scenario owns host cleanup; captures retain the observed rows, process events and control results privately.
