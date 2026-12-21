# daemon-wait-control.sh

This dispatch-only hosted entry runs the physical and response-matrix controls against frozen base `49c6a355c8d3758573cd917e23fd7599fdb0198b`.
It fetches that exact commit from the checkout when available, otherwise from the public repository, into private scratch.
The base installs its own locked dependencies with `bun install --frozen-lockfile --ignore-scripts`.
Only the eight files that [the overlay helper](lib/daemon-wait-mutate.md#frozen-base-overlay) lists are copied: seven test files and the listener-pin helper, with the test-only adaptations it lists for names the base lacks.
No production retry, lease, plugin or contract changes are overlaid.

```sh
DAEMON_WAIT_CONTROL_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-control.sh
```

Use the [shared rig inputs](lib/daemon-wait-row.md).
The focused Bun matrix imports the base's unchanged `retryWhileDaemonRestarts`.
It requires one attempt and no retry for a real unanswered loopback request and injected `ENOTFOUND`, `EAI_AGAIN`, `EHOSTUNREACH` and `ENETUNREACH` errors.
It writes `base-error-matrix-control.json` with the source hash and each observed result.

The physical driver is `^TestR1DaemonWaitBaseControlLive$` with `LEGION_E2E_W1_ROW=daemon-wait-control`, mode `full` and control `base`.
The full outage must produce the old approximately ten-minute tool error and an explicit launch-failure event for the second claim.
The driver guard is 180m and the hosted job guard is 230m.
`--smoke` selects mode `smoke` with a 30m guard and an 11-minute outage so the real old ten-minute limit still acts.
Unknown arguments exit 2.
Retain `overlay-manifest.json`, matrix results and the complete physical rig evidence, including every boot's charges.
