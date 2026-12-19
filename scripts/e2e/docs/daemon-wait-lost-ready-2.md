# daemon-wait-lost-ready-2.sh

This dispatch-only hosted row selects `^TestR1LostReadyEveryAnswerLive$`.
The proxy forwards every ready but drops every answer and refuses the claim's other requests.
The positive lease starts at the first ready and does not reset on reready.
The separately staged `reready-resets-lease` control must keep the original process alive at 70 minutes while repeated readies are actually applied.

```sh
DAEMON_WAIT_LOST_READY_2_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-lost-ready-2.sh
```

Use the [shared rig inputs and control contract](lib/daemon-wait-row.md).
The default runs both parts serially in `positive/` and `control/`.
Use either `--smoke --positive-only` or `--smoke --control-only` to select one part.
Either part flag without `--smoke` exits 2, so a full row always runs both parts.
`--smoke` uses short test faults with a 30m driver guard, not an hourly lease result.
The full driver guard is 180m and the hosted job guard is 230m.
Unknown arguments exit 2.
Evidence retains every applied/dropped ready, original identities, actual lease windows and complete charge logs.
