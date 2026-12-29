# owner-steps-client.sh

```sh
bazel test //scripts:owner_steps_client_test
```

Running `bash scripts/e2e/owner-steps-client.sh` also invokes this target.
Bazel supplies PostgreSQL, NATS, the current Dispatch binary, the current daemon test binary, and both plugin source trees with their Bun dependencies installed.
The test uses a Git repository and a local GitHub fixture.

`TestOwnerStepsClientLive` boots the current daemon with an admitted issue and a real Dispatch server.
Its tasks use Dispatch's native plan, launch and report routes.
The test loads each build's own daemon client, request schemas and contract number through `owner-steps-client.ts`.
It verifies the API contract each client sends and the route each call reaches.

- The earlier plugin's architect selects a three-task plan in Dispatch. A version Dispatch does not hold is refused.
- Both plugins read project state and the issue record with the worker's registered claim and again as the architect after the stop.
  Each plugin receives HTTP 403 for both routes when the credential is missing, the secret is invalid, the claim is unknown, or a registered claim is paired with the other session's secret.
- A worker's grant cannot select a published newer plan version or stop a task.
  The earlier plugin gets instructions for replacing a positional plan and for requesting a child restart.
  Stopping an unknown task is refused.
  Dispatch's workflow snapshot, including the plan, custody, all task slots, attempts and their launches, is identical immediately before and after each refused write.
- The current plugin's architect stops a running task.
  Dispatch records a closed release for the same task, attempt and team.
  The daemon records the exact worker process end, and the fixture runtime confirms that process is gone.
  The earlier plugin uses the worker's pre-stop grant for legacy completion and receives `403 GRANT_REVOKED`.
- The native report route refuses the same launch and binding when the signed daemon forwards the report under another worker's session.
  Both refused reports leave the target launch's receipt store empty.
  The correct session's late report creates the only receipt for that launch, with the same revision and body.
  The stopped task gains no standing report.
  The completed sibling keeps the same current slot and its original accepted result stands after the stop and both late report paths.
  The active sibling keeps its original custody, process and open turn, then completes through its original launch.

The `dispatch_owner_source` release repository in `MODULE.bazel` pins the first main build containing the runtime floor entry, `20261218082828_one-call-completion`.
The floor is contract 365, and the pinned plugin speaks contract 371.
The daemon driver checks both values against its stamped contract order.
If the floor advances, select the first main commit containing the new entry, and update the pin and driver expectations together. [Contract discipline](../../../docs/kubernetes/contract-discipline.md)

The client uses claims registered with the daemon under test.
The test pairs both plugin builds with that same current daemon.
`OWNER_STEPS_CLIENT_EVIDENCE_DIR` keeps the script transcript, driver output and NATS and daemon logs.
If unset, the script prints the temporary directory it chose.
