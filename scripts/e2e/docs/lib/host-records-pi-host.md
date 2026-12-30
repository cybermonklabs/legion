# lib/host-records-pi-host.ts

`PiHost extends Host` supplies the real Oh My Pi process and journal operations for the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
`PiRig` adds the pinned omp executable, its native-library directory and its version to the shared rig.
`PiStart` optionally selects file or SQL storage, credential environment, listener URL and the tools of omp itself that the agent has; pods always use SQL.
`extensionsBefore` names extensions that omp loads before the plugin, from the next start on.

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
By default it holds the save at its insert, and a program that dies there loses it.
With `"commit"` it holds the save inside its commit, which PostgreSQL ends without the program.
Its `isHeld` tells whether such a save waits, and its `release` lets it go and removes the trigger.
`programLog` reads what omp and the plugin wrote into the log of the program below the private home, over all starts.
`savesGivenUp` takes from it how long each wait for a save lasted that the plugin gave up.
omp can write an information line up to a second late.

`appendStopped` and `truncateStopped` require a stopped file-backed host, and `rewriteStopped` a stopped host with either storage.
In PostgreSQL it changes each stored piece in place, so a changed piece must keep its length, and it fails otherwise.
They create only the explicit load, interrupted-state, older-time and negative-control journal inputs of their callers.
`capture` retains the raw journal and available proof/output files; shared host code owns process and pod cleanup.
