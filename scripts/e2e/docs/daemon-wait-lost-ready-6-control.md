# daemon-wait-lost-ready-6-control.sh

This dispatch-only hosted control selects `^TestR1LostReadyAfterReadyThreeHoursControlLive$`.
It stages only `capped-credit` and runs lease mode `control`.
The actual ready claim must stop and incur its normal death-path charge inside the shared outage once that episode's hour cap is exhausted.
The driver still observes the complete three-hour outage and recovery.
A compiler failure, skip or unrelated stop cannot satisfy the control.

```sh
DAEMON_WAIT_LOST_READY_6_CONTROL_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-lost-ready-6-control.sh
```

Use the [shared rig inputs and mutation contract](lib/daemon-wait-row.md).
The full driver guard is 240m and the hosted job guard is 300m.
`--smoke` and `--control-smoke` select short `control-smoke` mode with a 30m guard.
Unknown arguments exit 2.
The [positive row](daemon-wait-lost-ready-6.md) remains separately required.
Retain the exact mutation diff/hashes, actual first-process stop, lease lapse, charge and full episode timeline.
