# Run or carry at 7d289647, Verification v45, spec v38

Head `7d2896470a1e544a7077fdd81acd8518618c5db4`, tree `65d90a451425c5aeda3e83f6447e440c430e74de`. One commit after `6e3a8637`. The whole diff is `diffs/last-7d28.diff`. No test of this list has run at this head.

Product files changed since 6e3a8637: `internal/bus/reply_path.go` (Ready follows the first confirmation; one Error line for each change to refused), `internal/bus/window_batch.go` (a stopped batch goes straight to finishClose), `internal/dispatch/outbox/lease.go` (comments), `cmd/dispatch/doc.go` (comments), `infra/aws/dispatch_service.go` (an alarm's text). The outbox's scene fixture now waits on a fake acknowledgement clock.

| Check | Decision | Why |
|---|---|---|
| c-order, every part | run | No qualifying pass: aced53b6 failed, and at 6e3a8637 the outbox group failed on a fixture that this commit replaces. All case groups, controls 1 to 31, my own controls, the two-build roll, the old-server label, my two whole-Dispatch cases, the drives with the variable unset and with NATS down |
| c-burst, pod test and window of 1 | run | `reply_path.go`, `window_batch.go` and the scene fixture are under it. Its feedback pair stays open, for INFRA-7159 |
| c-import | run | It reads the imports of every Go file, and Go files changed |
| c-stream | carry from aced53b6 (result 3129ca56, carried from the run at 565b5de3, result 0ee1d02b) | As at 6e3a8637, where a reader agreed: no file of the stream writer, its keeper or `legacycap` changed. In `internal/bus` this commit changes `reply_path.go` and its test and `window_batch.go`, which no c-stream case calls |

An independent reader (Carry7d28) challenged the carry: it stands. c-stream's words are the same in v43 and v45.
