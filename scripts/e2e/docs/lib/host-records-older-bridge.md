# lib/host-records-older-bridge.ts

`olderBridge` is `upgrade/older-bridge` of the [relay proof](../host-records-relay.md).
A pane of `runtime: tmux` can load a new plugin while its bridge is still an older one.
That bridge does not say that it confirms a message, so the session works as it did before, without records.

```sh
bash scripts/e2e/host-records-relay.sh --host claude --case upgrade --schedule older-bridge \
  --base <40-hex commit> --evidence-dir "$OUT"
```

The base must be a release whose bridge has no `InboxCapabilities`; with a later one the schedule is refused with exit 2.
The schedule builds `legion` from the base and starts Claude Code under its bridge, with the plugin of the head.

It requires:

- the session registers with the listener

- a message of another agent and a message of a person show once each, and end with `done`

- no record file exists

**Control:** a build that does not ask the bridge at its start.
It waits for a bridge that can confirm, so the session does not register and the start fails.

`baseLegion` builds the base release's `legion` for this schedule and for the [return on the database](host-records-return.md).
