# daemon-wait-lost-ready-6.sh

This dispatch-only hosted row selects `^TestR1LostReadyAfterReadyThreeHoursLive$` in positive mode only.
The third claim first returns from ready and sends marked contact.
The proxy then refuses every pod for a complete three-hour shared outage before recovery.
The contact lease must exclude the full confirmed episode, preserving the original process without an outage charge.

```sh
DAEMON_WAIT_LOST_READY_6_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-lost-ready-6.sh
```

Use the [shared rig inputs](lib/daemon-wait-row.md).
The full driver guard is 240m and the hosted job guard is 300m.
`--smoke` uses a 100-second test outage and a 30m guard, without shortening production timers.
Unknown arguments exit 2.
The mandatory [capped-credit control](daemon-wait-lost-ready-6-control.md) runs in a separate hosted job.
Evidence retains returned boot, marked reads, actual lease/episode windows, original identities and complete charge logs.
