# daemon-wait-health-witness.sh

This dispatch-only hosted row selects `^TestR1DaemonWaitHealthWitnessLive$`.
It covers a previously successful probe protecting a lone start without reporters, an unqualified probe that cannot protect a start, and one-pod loss invisible to a healthy probe.
The positive holds a 55-minute shared path failure.
The bounded controls keep their ordinary startup deadlines.

```sh
DAEMON_WAIT_HEALTH_WITNESS_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-health-witness.sh
```

Use the [shared rig inputs](lib/daemon-wait-row.md).
The full driver guard is 240m and the hosted job guard is 300m.
`--smoke` shortens test-only failure intervals and uses a 45m driver guard.
Unknown arguments exit 2.
Evidence identifies the actual confirming witness and retains proxy exchanges, deadline credit, original process identity and every charge.
A healthy `/healthz` identifies the project and route, not SQL health.
