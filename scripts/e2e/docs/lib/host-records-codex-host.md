# lib/host-records-codex-host.ts

The real Codex CLI host used by the [relay proof](../host-records-relay.md).
It is independent of `Host` and supports shared app-server, `--no-daemon` and custom `--remote` modes, but no [pod proof](../host-records-pod-kind.md) placement.

`prepareCodex(rig, baseCommit?)` installs the pinned CLI and packs the candidate plugin through the installer helper.
An upgrade also requires the stack's installed `base-source` tree.
The candidate manifest must forward `LEGION_HOST_RECORDS_PROOF_DIR`.
`CodexHost` takes that installation, the relay, scripted Responses model, evidence directory and optional parent host or NATS gate URL.
Its private home must be below a cache outside `/tmp` and `$TMPDIR`, where Codex permits helper links.
Related fork hosts share the parent's home and queue watcher.

Plugin installation uses the real marketplace commands and trusts discovered hooks through Codex's RPC.
Start, resume, fork, `/new`, `/compact` and go back all use the real terminal.
Codex runs there as the foreground job of a small Python parent, in a process group of its own, so that a schedule can stop it.
tmux continues a pane's own process as soon as that one is stopped.
A resume waits for the registration of a new plugin process through the [Claude host's helper](host-records-host.md).
Its `between` step runs once the terminal shows the old conversation, so after Codex has read its history, and before the first prompt starts the plugin's side.
Each registered start checks the serving mode, SHA-256 of the running engine, NATS identity `session/<thread>` and listener `broker_token: true`.
The host builds a private environment that forces broker trades and contains no inherited caller credentials or shared bearer fallback.

`control` and `clearControl` manage the opt-in production seam file.
`queue` runs the pinned CLI apart from the plugin and retains its exit code, signal and streams.
`rollouts`, `shown`, `records` and `events` expose independent evidence; `hideCard` is a same-byte-length negative-control mutation, which also gives the records the new digests of the rows it changed.
`capture` retains terminal, rollout and record evidence before cleanup.
`kill` stops and kills the owned process tree, including engine, plugin and standby processes; `dispose` also stops the owning queue watcher and removes its private home.
