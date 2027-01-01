# lib/host-records-codex-hub.ts

Writes private NATS auth-callout inputs for Codex in the [relay proof](../host-records-relay.md).
The stack runs it before `natsd` and the repository's `calloutd`; it does not start either service itself.
Codex is not selected by the [pod proof](../host-records-pod-kind.md).

```sh
bun scripts/e2e/lib/host-records-codex-hub.ts DIRECTORY
```

The directory receives `service.seed`, `issuer.seed`, `xkey.seed` and `nats.conf`, with private file modes.
The configuration admits the callout service on its required subjects and maps clients presenting no credential to a separate listed local user.
Clients presenting broker tokens are not that listed user and must pass the real callout service's decision.

These keys and the open local-user route belong only to the isolated proof server.
A successful no-auth connection therefore proves nothing about a Codex session's broker authentication; the host checks that session's authorized NATS user and listener registration separately.
