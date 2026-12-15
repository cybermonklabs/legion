# lib/subreaper.sh and lib/subreaper.py

A stage proof's shell, made a child subreaper, so every process its run starts stays below it for its whole life and the run's walk can tell another session's process from one of its own when it cannot read its environment (`run_descendant`, [`lib/process-tree.sh`](./process-tree.md#libprocess-treesh)).
Each stage proof that walks its run's processes (`claude-backend-tmux.sh`, `clean-session-stop-tmux.sh`, `envoy-session-states.sh`, `live-rig-smoke.sh`, `live-rig-cleanup-order.sh` and the Legion section's cast recorder) sources `lib/subreaper.sh` as its first command after its `set` line, with no arguments:

```sh
set -Eeuo pipefail
. "$(dirname "$0")/lib/subreaper.sh"
```

`lib/subreaper.sh` runs the proof again in its own process through `lib/subreaper.py CMD [ARG]...`, with the same pid, the same arguments and its xtrace, and `lib/subreaper.py` marks the process a child subreaper (`prctl PR_SET_CHILD_SUBREAPER`, which an exec keeps), sets `LEGION_E2E_SUBREAPER` to `PID START` (its pid and its start, field 22 of its stat) and executes CMD.
The walk takes a shell for the subreaper only when both its pid and its start match, so a process that took the pid later is none.
`lib/subreaper.sh` takes any value that names its own pid as `lib/subreaper.py`'s answer for it and never runs the proof a second time, so no answer of `lib/subreaper.py`'s (a start it could not read among them) can loop.
Python ignores SIGPIPE and SIGXFSZ at its start, and an exec keeps an ignored signal ignored, so `lib/subreaper.py` puts both back to their defaults before the exec: a pipeline whose reader exits first still ends 141 under it, and a write past `ulimit -f` still ends with SIGXFSZ.
A process the run starts whose parent ends then goes to the proof's shell, or to a subreaper below it, never to pid 1 or a reaper above the shell, and bash reaps it when it exits.
Where the mark cannot be set (the kernel refuses it, the Python has no `ctypes` or the libc no `prctl`, or there is no `/proc` to read its own start from), `lib/subreaper.py` says why on stderr, sets `LEGION_E2E_SUBREAPER` to `PID START refused` (START empty where it could not be read) and runs CMD all the same; where `python3` does not answer (none on the box, or a test's stand-in), `lib/subreaper.sh` runs the proof on as it is.
Either way the walk judges by `unread_may_carry`, as from any shell that is no subreaper.
Of the proofs that source it, `claude-backend-tmux.sh`, `clean-session-stop-tmux.sh`, `envoy-session-states.sh` and the cast recorder (`docs/site/media/walkthroughs/legion-operator/record-casts.sh`) call `stop_marked_processes` in their cleanups, and `live-rig-smoke.sh` and `live-rig-cleanup-order.sh` call `marked_processes` in their `teardown` check (`live_rig_leftovers`) and `stop_marked_processes` in that check and in their `EXIT` trap (`live_rig_cleanup`), through [`lib/live-rig.sh`](./live-rig.md#liblive-rigsh); `packages/pi-legion/scripts/skill-scenarios/rig.sh` sources it too, for its `run`, `batch`, `batch-scored` and `live-read` commands, each a shell of its own that sweeps its processes at its exit (`stop_run`, `stop_batch`).
The rig sources it after resolving its root and before starting any process of a run; its other commands walk no run's processes and run as they are.
T37 of `packages/pi-legion/scripts/skill-scenarios/controller-p0-run.test.ts` runs the rig's functions from a script of its own, not through `rig.sh`, and sweeps its processes at its exit with `stop_run` and `stop_batch`, so that script sources it too, after resolving its root, and fails when its shell is no child subreaper.
