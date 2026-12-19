# daemon-wait-lease-plugin-2.sh

This dispatch-only hosted row selects `^TestR1LeasePluginToolCompactionLive$`.
A real foreground tool runs `sleep 7200` on an implementer claim with its ordinary four-hour call allowance and enabled watchdog.
The driver then requests actual compaction and reads its persisted nonempty handoff entry.
Independent marked reads must continue through both operations.
The staged `turn-end-only` control must lapse the fourth claim near one hour inside that real tool call.

```sh
DAEMON_WAIT_LEASE_PLUGIN_2_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-lease-plugin-2.sh
```

Use the [shared rig inputs and staging contract](lib/daemon-wait-row.md).
Both parts run serially in `positive/` and `control/`.
The control stages a separate unmutated same-head witness tree and sets `LEGION_E2E_R1_WITNESS_ROOT` for reporter profiles.
Their marked cadence must stay healthy and open no shared episode.
The source inventories must match before mutation, and evidence retains both source and bundle hashes.

Use either `--smoke --positive-only` or `--smoke --control-only` to select one part.
Either part flag without `--smoke` exits 2, so a full row always runs both parts.
`--smoke` shortens only the foreground tool to 70 seconds and uses a 30m driver guard.
It does not prove two-hour survival or hourly control failure.
The full driver guard is 240m and the hosted job guard is 300m.
Unknown arguments exit 2.
Keep the real child argv/PID/start ticks, tool result, compaction entry, actual lease records and mutation/witness manifests.
