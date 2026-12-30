# lib/host-records-codex-host.ts

The real Codex CLI host used by the [relay proof](../host-records-relay.md).
It is independent of `Host` and supports shared app-server, `--no-daemon` and custom `--remote` modes, but no [pod proof](../host-records-pod-kind.md) placement.

`prepareCodex(rig, baseCommit?)` installs the pinned CLI and packs the candidate plugin through the installer helper.
An upgrade also requires the stack's installed `base-source` tree.
A schedule that holds or refuses a step is refused unless the candidate manifest forwards `LEGION_HOST_RECORDS_PROOF_DIR`, which only a build with the control patch does.
`CodexHost` takes that installation, the relay, scripted Responses model, evidence directory and optional parent host, NATS gate URL or session id of a pod.
Its private home must be below a cache outside `/tmp` and `$TMPDIR`, where Codex permits helper links.
Related fork hosts share the parent's home and queue watcher.
The home turns off the updater of Codex's managed daemon, which otherwise replaces itself with the latest release after five minutes.

`id` is the session's id at Envoy, and `thread` the Codex thread that the terminal shows.
The two differ only where a [pod gives the session's id](host-records-codex-pod.md).
The process that serves the threads then starts as a shell, which puts its own process id into `CODEX_ENVOY_POD_REGISTRATION_PID` and becomes Codex.
In the `--no-daemon` mode that is the terminal's process.
In the shared mode the host starts the app server itself, on the socket where the terminal and `codex queue` look for it, because nobody can name the process of a server that Codex starts.

Plugin installation uses the real marketplace commands and trusts discovered hooks through Codex's RPC.
Start, resume, fork, `/new`, `/compact` and go back all use the real terminal.
Codex runs there as the foreground job of a small Python parent, in a process group of its own, so that a schedule can stop it.
tmux continues a pane's own process as soon as that one is stopped.
The parent stays outside that group, because gVisor hangs up a stopped group that has no parent outside it in the session.
`type` waits before it presses Enter, because Codex takes an Enter that follows text at once as part of a paste.
A resume waits for the registration of a new plugin process through the [Claude host's helper](host-records-host.md).
Its `between` step runs once the terminal shows the old conversation, so after Codex has read its history, and before the first prompt starts the plugin's side.
`newSession` types `/new`, and runs what its caller gives before the new thread's first prompt.
`interrupt` presses Esc and waits until the conversation holds the turn that it ended.
`leaveThread` lets Codex archive or delete a thread through an app server of its own, while the host is down.
Each registered start checks the serving mode, SHA-256 of the running engine, NATS identity `session/<id>` and listener `broker_token: true`.
It compares the engine's bytes and not its path, because Codex can run its shared server from a copy.
The host builds a private environment that forces broker trades and contains no inherited caller credentials or shared bearer fallback.
`reachDispatchBy` gives the host a [route of its own](host-records-dispatch-gate.md) to Dispatch from its next start on.

`control` and `clearControl` manage the opt-in production seam file.
`queue` runs the pinned CLI apart from the plugin and retains its exit code, signal and streams.
`rollouts`, `shown`, `records` and `events` expose independent evidence; `hideCard` is a same-byte-length negative-control mutation, which also gives the records the new digests of the rows it changed.
The plugin takes no mail while a row that a record names is gone, so the records must name a changed row by its new digest.
`capture` retains terminal, rollout and record evidence before cleanup.
`kill` stops and kills the owned process tree, including engine, plugin and standby processes; `dispose` also stops the owning queue watcher and removes its private home.
A standby leaves its Codex process, so `kill` finds it by the home, and only while no other running host shares that home.

`dispatchDatabase` derives credentials only from the stack's private scratch Dispatch DSN file, and `deleteRecords` requires a stopped host.
