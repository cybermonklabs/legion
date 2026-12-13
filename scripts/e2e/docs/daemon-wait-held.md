# daemon-wait-held.sh

This dispatch-only hosted row selects `^TestR1DaemonWaitHeldLive$`.
Separate register and ready cases stop the daemon for 55 minutes while retaining its listening descriptor without an answering server.
A successful TCP connection therefore cannot masquerade as a serving daemon.
The driver reads completion, original process, charge and watchdog evidence after recovery.

```sh
DAEMON_WAIT_HELD_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-held.sh
```

Use the [shared rig inputs](lib/daemon-wait-row.md).
The full driver guard is 300m and the hosted job guard is 350m.
`--smoke` uses short test outages with a 30m driver guard.
It is not full-duration evidence.
Unknown arguments exit 2.
Evidence includes `w1-core-events.jsonl`, complete daemon logs, actual claims/phase snapshots and pane sessions.
