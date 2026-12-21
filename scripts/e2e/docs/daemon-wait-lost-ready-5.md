# daemon-wait-lost-ready-5.sh

This dispatch-only hosted row selects `^TestR1LostReadyBeforeReadyThreeHoursLive$` in positive mode only.
The third claim's ready stays pending before any ready reaches the daemon during a complete three-hour shared path outage.
Confirmed episode overlap must protect its ordinary registration deadline without an hour cap.
The original process reaches ready after recovery with no outage charge.

```sh
DAEMON_WAIT_LOST_READY_5_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-lost-ready-5.sh
```

Use the [shared rig inputs](lib/daemon-wait-row.md).
The full driver guard is 240m and the hosted job guard is 300m.
`--smoke` uses a 100-second test outage with real detector timing and a 30m guard.
Unknown arguments exit 2.
The mandatory [capped-credit control](daemon-wait-lost-ready-5-control.md) has a separate hosted row so both complete timelines fit their job guards.
Retain the actual episode/deadline snapshots, proxy ready gate, original identities and complete charge logs.
