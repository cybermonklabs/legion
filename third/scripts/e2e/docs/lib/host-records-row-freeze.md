# lib/host-records-row-freeze.ts

A standalone watcher that stops a process at the first row with given words.
The [kill at the row](host-records-kill-at-the-row.md) starts it for Oh My Pi, and the Codex capture schedules of the [relay proof](../host-records-relay.md) for a first row.
It has no [pod proof](../host-records-pod-kind.md) placement.

```sh
bun scripts/e2e/lib/host-records-row-freeze.ts FILE OFFSET WORDS PID
```

The caller supplies the conversation's existing file, its starting byte offset, a unique message marker and the exact process id, never a name.
The helper reports `ready`, reads newly appended bytes synchronously, and sends `SIGSTOP` when a complete newline-terminated portion contains the marker.
It then reports `stopped`, the time and the observed offset.
An incomplete last line cannot trigger the signal.

The tight read loop targets the interval between a row and what follows it, about 2 ms for the companion row of Codex, which is too short for a timer or a file watch.
It has no independent deadline.
The caller owns its process, timeout and cleanup, and must inspect the file afterwards to prove that what follows the row is absent.
The helper's stopped report alone is not evidence of that absence.
