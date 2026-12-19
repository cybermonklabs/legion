# daemon-wait-lost-ready-1.sh

This dispatch-only hosted row selects `^TestR1LostReadyFirstAnswerLive$`.
The proxy applies the first ready, drops its answer and then refuses only that claim's path.
The positive must stop and charge the original process at its unrenewed contact lease, then relaunch on the same session.
The separately staged `no-lease` control must retain the original process at 70 minutes.

```sh
DAEMON_WAIT_LOST_READY_1_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-lost-ready-1.sh
```

Use the [shared rig inputs and control contract](lib/daemon-wait-row.md).
Both parts run serially in `positive/` and `control/` with separate verdicts.
Use either `--smoke --positive-only` or `--smoke --control-only` to select one part.
Either part flag without `--smoke` exits 2, so a full row always runs both parts.
`--smoke` shortens test faults without shortening the lease and uses a 30m driver guard.
The full driver guard is 180m and the hosted job guard is 230m.
Unknown arguments exit 2.
Keep mutation, original-process, actual ready, lease-stop, death-charge and same-session relaunch evidence together.
