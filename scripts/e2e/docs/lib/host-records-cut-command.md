# lib/host-records-cut-command.ts

`cutCommand` cuts off a running command by a return to the base release, and then brings the head back.
The `upgrade/cut-command` schedule of the [relay proof](../host-records-relay.md) runs it on Claude Code and on Oh My Pi.
Codex runs no command from Dispatch.

The session starts on the base release and moves to the head.
A person then sends a command that appends one line to `command-runs` and waits.
On Oh My Pi it is a `!` command, and on Claude Code a custom `/` command with inline shell.
The schedule kills the host while the command waits, and starts the base release on the same session.

Under the base release, the schedule requires:

- the base release settles the message that Envoy brings again

- the command has run once

- the conversation holds no new row for it, so the agent did not get it as a card

- on Oh My Pi, Dispatch says once that the result is not known; on Claude Code it says nothing, since that base release settles a started command without an answer

Under the head again, the schedule first requires that the counts stay as they are, so on Claude Code nobody has been told yet.
The message then comes twice more, straight to the host.
The command must still have run once and have no new row, and Dispatch must say exactly once in all that the result is not known.
`cut-command.jsonl` holds the counts of runs, rows and answers of each step.

A head that does not write its mark before the start fails at the row count under the base release, while the command has still run once.
The mark is `startedReceipt` on Oh My Pi and `markCommandStarted` on Claude Code.

The schedule runs only locally, where one directory holds the session through all four starts.
Claude Code's mark stands in `turns/<session>.json` in the plugin's data.
Each start of the [pod proof](../host-records-pod-kind.md) gets an empty disk, and the launcher restores no such file.
