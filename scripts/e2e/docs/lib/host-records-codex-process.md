# lib/host-records-codex-process.ts

Linux process observation and fault control for the real Codex sessions in the [relay proof](../host-records-relay.md).
It reads `/proc` rather than trusting plugin records, and has no [pod proof](../host-records-pod-kind.md) placement.

`inspect(pid)` returns identity, start time, state, arguments and executable for a live non-zombie process.
`owned(matches)` selects processes by the caller's environment predicate and includes their descendants.
Disappeared or unreadable processes are omitted; other read failures propagate.
`freeze(pid)` sends `SIGSTOP` and requires stopped state within five seconds.
A process that tmux started itself never gets there, because tmux continues it at once.
`killOwned(matches, evidence)` repeatedly stops every selected process before killing any, requires the tree to end within 20 seconds, and records captured identities.

`QueueWatch(root, evidence)` watches queue children of plugin processes belonging to `<root>/c`.
It records each queue run once by PID and process start time, including its message and whether it was stopped before execution.
A child that shows no arguments, or still the plugin's own, is looked at again, since it has not finished its exec.
It leaves out the threads of a run, which gVisor lists as children too.
`freezeNext` reserves how many subsequent runs to stop; `of`, `next` and `ended` expose marker-based runs and bounded waits.
`ended` treats a reused PID with a different start time as the original run having ended.
The owning host must call `stop()` to clear the watch timer.
