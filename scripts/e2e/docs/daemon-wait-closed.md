# daemon-wait-closed.sh

This dispatch-only hosted row selects `^TestR1DaemonWaitClosedLive$`.
Separate rigs interrupt register and ready for 55 minutes with the daemon's actual listening port closed.
The register case also exercises controller startup.
The driver checks the real completion, late-loaded Legion tool, original processes, whole-run charges and watchdog behavior after recovery.

```sh
DAEMON_WAIT_CLOSED_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-closed.sh
```

Use the [shared rig inputs](lib/daemon-wait-row.md).
The full driver guard is 300m and the hosted job guard is 350m.
`--smoke` uses short physical outages with a 30m driver guard and is not a 55-minute proof.
Unknown arguments exit 2.
Evidence retains complete boot-tagged daemon logs, claims/phase reads, pane sessions and `w1-core-events.jsonl`.
The separate [frozen-base row](daemon-wait-control.md) supplies the required historical negative control.
