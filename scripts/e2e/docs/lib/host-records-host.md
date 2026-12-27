# lib/host-records-host.ts

`Host` runs Claude sessions locally for the [relay proof](../host-records-relay.md) or through the production launcher for the [pod proof](../host-records-pod-kind.md).
`PiHost` reuses its lifecycle through `agentFile`, `podSetup`, `podEnvironment` and journal overrides.
`Rig` supplies isolated service URLs, executable/plugin paths, private DSN files and optional broker and NATS monitor URLs.

Local starts use a private root and run-marked agent process.
Pod starts require a verified image, the proof's kubeconfig/context and reachable host and PostgreSQL addresses.
They create a gVisor Sandbox with disposable disk, agent/DSN ConfigMap and optional read-only credential Secret.
The launcher handshake must name the run token and a pod UID present in the isolated cluster.
Resume obtains saved transcript or journal state from SQL rather than retaining the previous pod's disk.

Control readiness, registration, startup-row and endpoint waits use 120-second limits.
The launcher server gets ten seconds to listen and 180 seconds for a launcher connection.
`kubectl` defaults to 60 seconds; `kubectlWithin(ms, ...)` also sets a shorter Kubernetes request timeout.
Pod HTTP GET reads allow 30 seconds and POST operations 90 seconds, with 15 seconds of additional subprocess allowance.
Local HTTP requests allow 90 seconds.
SQL commands allow 60 seconds, with a ten-second connection limit and 50-second statement timeout.
The enclosing `until` also bounds a read that never returns.

Command timeouts record output diagnostics and session, generation and pod context in `host-failures.jsonl`.
`podState()` saves pod status in `pod-state-<generation>.json`; failed starts include that state or local agent output and attempt cleanup.
`capture` retains available files, avoids repeating host reads after a timeout, still attempts pod SQL copies and reports every capture failure.

`kill` attempts every cleanup step even when an earlier one fails, then throws the recorded failure or aggregate.
It kills run-marked executables, settles local process streams, and removes the selected Sandbox, pod, ConfigMap and Secret when disk deletion is requested.
Pod logs and cleanup commands are bounded; forced pod deletion has a 140-second command allowance around its 120-second Kubernetes wait.
All launcher sockets are destroyed and server close has a ten-second limit.
Failures remain visible rather than turning incomplete cleanup into success.
