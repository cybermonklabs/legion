# lib/host-records-access.ts

`scopedAccess(rig, relay)` supplies the `PiAccess` fixture for the access-change schedules in the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
It requires the isolated broker at `rig.accessBroker` and the proof's JetStream connection; it uses no production credentials.

For each session it writes two P-256 keys and DPoP token files under `<rig.work>/access/<session>/`, with private directory and file modes.
The two credentials name that session and different project lists with one shared project.
Both `ownTopic` and `roleTopic` belong to the shared project, so a scope change does not itself revoke either topic.
Each token is checked through the fixture broker's `/v1/oauth/introspect` before its phase is returned.

`before` and `after` contain the listener URL, expected projects and token-file environment for each start.
The pod host mounts those files read-only as a Kubernetes Secret; the local host reads their original paths.
`recordedProjects(session)` reads the listener's `envoy_sessions` KV entry, requires `broker_token: true`, and returns the stored projects rather than the fixture's expected list.
Credential paths and registration revisions are retained as private evidence without recording the tokens or private keys in those evidence rows.
The generated token and key files remain in the isolated work directory, so that directory must stay private.
