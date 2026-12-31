# lib/host-records-released-plugin-stop.ts

`releasedPluginStop` is `stop/released-plugin-stop` of the [relay proof](../host-records-relay.md): a bridge of this build keeps a stopped message away also under the released plugin.
A pod pairs the two from the release of the daemon until its plugin changes too.

It runs Claude Code behind the bridge of the commit under test, with the plugin of the base release:

```sh
bash scripts/e2e/host-records-relay.sh --host claude --case stop --schedule released-plugin-stop \
  --base <main commit> --evidence-dir "$OUT"
```

1. A `UserPromptSubmit` hook of the session waits as long as a file exists, so Claude Code has the prompt and does not confirm it.

2. A person's message comes, and the schedule waits until the hook runs.

3. A Stop ends the turn, and the hook goes on.

It does this three times, and gives Envoy 45 seconds each time to bring the message again.

It passes when the message's delivery does not fail, no second copy comes, the message neither shows nor runs, and the person is told that it did not run.
It refuses when Claude Code confirmed the message before the Stop, since it would then prove nothing.

Control: a bridge that answers `not_known` to the released plugin.
The plugin fails the delivery, Envoy brings the message again, and it runs after the Stop.
The bridge of the base release passes: put its `legion` into `HOST_RECORDS_PREBUILT_DIR`, beside the other programs of the commit under test.
