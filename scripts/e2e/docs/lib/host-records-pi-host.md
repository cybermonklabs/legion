# lib/host-records-pi-host.ts

`PiHost extends Host` supplies the real Oh My Pi process and journal operations for the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
`PiRig` adds the pinned omp executable, its native-library directory and its version to the shared rig.
`PiStart` optionally selects file or SQL storage, credential environment and listener URL; pods always use SQL.

The host overrides the agent source, removes Claude npm setup and supplies no Claude-specific launcher environment.
`launch` describes real omp RPC and omits the candidate version check when a rollback runs an earlier image with its own pin.
The program reports its version without the build's suffix, so only that short form is checked.
`journal` reads a local session file or the isolated SQL base row and parts; `stored` projects its conversation or host-record entries into the shared assertion format.
Those projections do not create durable evidence.
`saveJournal` and `saveStored` stream the journal and the same projections to files, and `capture` uses them when `receiptEvidence` is set.

`control` refuses operations that the packed plugin does not expose.
`omp` forwards real RPC and requires success; `nats` controls only this session's TCP gate.
`holdDatabase` requires SQL storage, locks the session's row in a transaction, and returns a release function that rolls it back and requires a clean psql exit.
`holdSave` holds only a save whose piece of the journal has all the given parts, by a trigger that waits for a lock of the driver.
Its `isHeld` tells whether such a save waits, and its `release` lets it go and removes the trigger.

`appendStopped`, `rewriteStopped` and `truncateStopped` require a stopped file-backed host.
They create only the explicit load, interrupted-state and negative-control journal inputs of their callers.
`capture` retains the raw journal and available proof/output files; shared host code owns process and pod cleanup.
