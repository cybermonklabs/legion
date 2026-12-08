# lib/scratch-world.sh

The run of [`one-provider.sh`](../one-provider.md#one-providersh) around the rig ([`lib/live-rig.sh`](./live-rig.md#liblive-rigsh)).
The entry script sets its name, evidence variable prefix, driver test and mutating controls.
Each run captures the search output for the person or agent who runs the check to inspect, and runs the default-model-role comparison; no real model or model reader runs.
A control runs from a scratch copy of the checkout carrying its mutation (`scripts/e2e/scratch-world/mutate.mjs`), whose driver the run builds there or takes from a build Job's `driver-<control>`.
`<NAME>_PREBUILT` (or `LIVE_RIG_PREBUILT`) names a build Job's directory of `driver`, `legion`, `dispatch`, `envoy-listener` and `grants.json`, and `driver-<control>` for each mutating control; `<NAME>_EVIDENCE_DIR` is the evidence directory.
The last line says `CAPTURED`, never a verdict on the flagged lines.
