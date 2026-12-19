# daemon-wait-lost-ready-4.sh

This dispatch-only hosted row selects `^TestR1LostReadyRestartLive$`.
After an applied ready loses its answer, the rig restarts the daemon and isolates the original claim.
The positive must start a fresh lease at the restarted supervisor's actual boot and stop/charge the original at its bound.
The staged `no-boot-lease` control removes both boot creation and the empty-window restored fallback, so the original remains alive at 70 minutes after boot.

```sh
DAEMON_WAIT_LOST_READY_4_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-lost-ready-4.sh
```

Use the [shared rig inputs and staging contract](lib/daemon-wait-row.md).
Both parts run serially in `positive/` and `control/`.
Use either `--smoke --positive-only` or `--smoke --control-only` to select one part.
Either part flag without `--smoke` exits 2, so a full row always runs both parts.
`--smoke` uses short test faults and a 30m driver guard, without shortening the lease.
The full driver guard is 180m and the hosted job guard is 230m.
Unknown arguments exit 2.
Evidence keeps actual boot time, lease origin, original process identity, every charge and the same-session relaunch.
