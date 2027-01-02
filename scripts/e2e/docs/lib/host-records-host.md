# lib/host-records-host.ts

`Host` runs Claude sessions locally for the [relay proof](../host-records-relay.md), directly or through the production launcher for the SQL-backed schedules.
`PiHost` reuses its lifecycle through `agentFile` and journal overrides.
`Rig` supplies isolated service URLs, executable/plugin paths, private DSN files and optional broker and NATS monitor URLs.

Local starts use a private root and run-marked agent process.
`recordsFile` is the path of the session's record file; its ending, `.ndjson` or `.jsonl`, is the one that the packed plugin names.
`removeRoot` deletes that root, which holds the launcher's token; `Scenarios.close` calls it once every host on the root has stopped, after `kill` has copied the host's logs to the evidence directory.
`startup/keeper-message`, `receipt-time/database-save` and the local `receipt-time/periodic-save-control` set `localKeeper` before `start`.
It starts the production launcher on loopback with a private token and directory.
The launcher start uses the real hello acknowledgement and `Rpc` protocol.
The local launcher receives only the isolated rig's SQL DSN and opens its production keeper before starting the agent.
Other local schedules keep file-backed confirmation.
`pluginData` names the plugin's data directory below Claude Code's configuration directory.
`files` holds files that each start writes below the host's root, and `environment` what a start adds to the host's own environment.
`reachDispatchBy` gives the host a [route of its own](host-records-dispatch-gate.md) to Dispatch from its next start on.
`requireProofHook` refuses a schedule that holds or refuses a step of a plugin without the proof hook.
It reads the packed plugin.

A start waits until the listener lists another plugin process for the session than before it (`registeredProcess`, `newRegistration`), by the registration's `client_instance_id`.
The listener goes on listing a killed process, so its answer alone does not say that the new one runs.
A listener that has just started answers 503 for the registry at first, so `registeredProcess` waits for a 200 or a 404.
Each plugin subscribes to the session's relay subject before it registers, so a frame sent after this wait reaches the new process.
Control readiness, registration, startup-row and endpoint waits use 120-second limits.
`prompt` fails at once when the host has ended, with its exit code and the last lines of `host-stderr.log`.
The launcher server gets ten seconds to listen and 180 seconds for a launcher connection.
Local HTTP requests allow 90 seconds.
SQL commands allow 60 seconds, with a ten-second connection limit and 50-second statement timeout.
`sqlFile` gives `psql` its statement on stdin, because one argument of a command holds at most 128 KiB and a statement can carry a whole transcript.
The enclosing `until` also bounds a read that never returns.

Command timeouts record output diagnostics and session and generation context in `host-failures.jsonl`.
Failed starts include the local agent output and attempt cleanup.
`StartupFailure` records `child-exited`, `endpoint-timeout` or `start-failed` and the saved process log path when startup fails before the control endpoint opens.
The endpoint wait checks the current generation's launcher `lastExit` rather than waiting out 120 seconds on a dead child.
The launcher saves the transcript every two seconds, so a read of the stored transcript waits up to 30 seconds for the first save.
`capture` retains available files, avoids repeating host reads after a timeout, still attempts SQL copies and reports every capture failure.

`saveFile`, `saveSqlStored` and `saveStored` stream a host file or its stored SQL copy to disk, each within ten minutes.
A local file keeps the 90-second limit of a local HTTP request.
`receiptEvidence` makes `capture` use them, because the files of a [receipt replay](host-records-receipt-workload.md) are too large to hold in memory.
With `localKeeper`, `stored`, `saveStored` and SQL captures read the isolated database, never the local transcript or records.

`kill` attempts every cleanup step even when an earlier one fails, then throws the recorded failure or aggregate.
It kills run-marked executables and settles local process streams.
A process whose environment the driver may not read is not one of its own.
All launcher sockets are destroyed and server close has a ten-second limit.
Local cleanup copies `host-stderr.log`, and with `localKeeper` also `host-output.log`, into `launch-<generation>`.
Failures remain visible rather than turning incomplete cleanup into success.
