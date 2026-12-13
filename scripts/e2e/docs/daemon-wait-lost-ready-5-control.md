# daemon-wait-lost-ready-5-control.sh

This dispatch-only hosted control selects `^TestR1LostReadyBeforeReadyThreeHoursControlLive$`.
It stages only `capped-credit` and runs lease mode `control`.
Each confirmed interval is capped at its own start plus one hour before clipping, and an open episode no longer defers expiry after its cap.
The driver must observe the original pending claim retired and charged during the shared outage.
It continues through the complete three-hour outage before recovery.

```sh
DAEMON_WAIT_LOST_READY_5_CONTROL_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-lost-ready-5-control.sh
```

Use the [shared rig inputs and mutation contract](lib/daemon-wait-row.md).
The full driver guard is 240m and the hosted job guard is 300m.
`--smoke` and `--control-smoke` select `control-smoke` with a 30m guard.
These short runs do not prove the in-outage hour-cap failure.
Unknown arguments exit 2.
The [positive row](daemon-wait-lost-ready-5.md) remains separately required.
Evidence includes the exact mutation manifest, actual retirement/charge and the complete outage timeline.
