# daemon-wait-lease-plugin-1.sh

This dispatch-only hosted row selects `^TestR1LeasePluginRemindersLive$`.
A real daemon task is queued before ready, whose every answer the proxy drops.
Oh My Pi releases the task after its startup-handler wait, and ordinary five-minute phase reminders send unmarked owed reads.
No marked read may run before the boot returns.
The positive must lapse at the first-ready lease bound despite those reminders.
The staged `every-owed-renews` control must retain the original process at 70 minutes because those unmarked reads incorrectly renew it.

```sh
DAEMON_WAIT_LEASE_PLUGIN_1_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-lease-plugin-1.sh
```

Use the [shared rig inputs and control contract](lib/daemon-wait-row.md).
Both parts run serially in `positive/` and `control/`.
Use either `--smoke --positive-only` or `--smoke --control-only` to select one part.
Either part flag without `--smoke` exits 2, so a full row always runs both parts.
`--smoke` shortens test observations with a 30m guard, not production reminder or lease timers.
The full driver guard is 180m and the hosted job guard is 230m.
Unknown arguments exit 2.
Evidence retains actual turns, owed lease-bit presence, pending readies, first-process identity and the specific lease/charge outcome.
