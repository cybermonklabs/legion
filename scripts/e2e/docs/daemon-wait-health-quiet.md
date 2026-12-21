# daemon-wait-health-quiet.sh

This dispatch-only hosted row selects `^TestR1DaemonWaitHealthQuietLive$`.
It runs healthy-quiet never-ready, lone never-registering and no-progress/no-outage cases sequentially.
Each full case retains its ordinary startup bound instead of treating quiet as shared-outage evidence.
The driver reads the original process and explicit launch-failure event across the full log.

```sh
DAEMON_WAIT_HEALTH_QUIET_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-health-quiet.sh
```

Use the [shared rig inputs](lib/daemon-wait-row.md).
The full driver guard is 240m and the hosted job guard is 300m.
`--smoke` holds and recovers short pending starts with a 45m guard.
It does not prove expiry at the ordinary deadline.
Unknown arguments exit 2.
Evidence includes session manifests for starts that never register, actual claims/state snapshots and complete boot-tagged charge records.
