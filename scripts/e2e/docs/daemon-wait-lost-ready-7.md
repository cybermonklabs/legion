# daemon-wait-lost-ready-7.sh

This dispatch-only hosted row selects `^TestR1LostReadyHealthyIdleLive$`.
A fourth claim reaches ready and stays healthy and idle for two hours while every pod is served.
Marked reads must renew its lease every 30 seconds without changing activity or idle-release timestamps.
The separately staged `nonrenewing-read` control preserves marked HTTP contact but must stop/charge the original at its first-ready lease bound.

```sh
DAEMON_WAIT_LOST_READY_7_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-lost-ready-7.sh
```

Use the [shared rig inputs and control contract](lib/daemon-wait-row.md).
The default runs both parts serially in `positive/` and `control/`.
Use either `--smoke --positive-only` or `--smoke --control-only` to select one part.
Either part flag without `--smoke` exits 2, so a full row always runs both parts.
`--smoke` shortens the idle observation to 70 seconds with a 30m driver guard.
It is not a two-hour survival or lease-lapse result.
The full driver guard is 240m and the hosted job guard is 300m.
Unknown arguments exit 2.
Evidence pairs successful marked traffic with actual renewal records and preserves original identities and complete charge logs.
