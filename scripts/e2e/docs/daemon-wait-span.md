# daemon-wait-span.sh

This dispatch-only hosted row runs `^TestR1DaemonWaitSpanLive$`, then `^TestR1DaemonWaitSpanClientHourControlLive$` in a separately staged source tree.
The positive includes the shared 55m outage, 2m reporter-only recovery and 15m outage, plus the isolated ordinary-bound case.
The original third claim makes no successful ready attempt in the gap.
The `client-one-hour` mutation must expire that original ready inside the second outage, with its correlated expired wait record.

```sh
DAEMON_WAIT_SPAN_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-span.sh
```

Use the [shared rig inputs and staging contract](lib/daemon-wait-row.md).
The entry runs both parts serially in `positive/` and `control/`.
Use either `--smoke --positive-only` or `--smoke --control-only` to select one part for diagnosis.
Either part flag without `--smoke` exits 2, so a full row always runs both parts.
`--smoke` uses shorter test failures and a 45m driver guard, so its control does not prove hour-bound expiry.
The full driver guard is 300m and the hosted job guard is 350m.
Unknown arguments exit 2.
Retain the control's mutation manifest with both complete evidence bundles.
