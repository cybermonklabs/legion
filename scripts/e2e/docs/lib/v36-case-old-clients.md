# lib/v36-case-old-clients.sh

The case `old-clients` of [`v36-forward-repair.sh`](../v36-forward-repair.md): the unchanged predecessor daemon reports to the rollout's Dispatch, and the Envoy client the predecessor's workers carry talks to the rollout's Envoy listener.
Sourced by the driver, never run; it uses the driver's `check`, `observe`, `require_build`, `daemon_start`, `next_db`, `next_name` and readers, [`lib/v36-workflow.sh`](./v36-workflow.md) and [`lib/rig.sh`](./rig.md#librigsh)'s process starts.
It needs `--workflow`.

`case_old_clients` builds the rollout's services once per commit with `workflow_rollout_build` (shared with the other cases that build from `--repair-commit`), then runs `workflow_up` with `--repair-commit` in a second world of its own (`workflow_home=$work/workflow-old-clients`, `workflow_tag=v36oc`): Dispatch, the listener, NATS, the fake broker and the GitHub fixture of the rollout commit, with Dispatch on a fresh database `v36oc_dispatch`.
The `--old-commit` daemon starts on a new store with that world's Dispatch and listener, under project `OLDC`.

| Check | Holds when |
| --- | --- |
| `rollout-services-built` | the world's `build.json` names the rollout commit, which is not the old one, and the daemon's build names the old commit |
| `old-report-control` | the report judge says false on Dispatch's read of the newest `implement` handoff of `OLDC-1` taken before the report (`404 HANDOFF_NOT_FOUND`) |
| `old-daemon-report` | the implementer of `OLDC-1` pushes, opens its pull request and calls `POST /legion/v1/handoff/complete` with a JSON report (`workflow_report`); the daemon answers 200, and the rollout's Dispatch then holds one `implement` handoff by `legion-daemon:OLDC`, with the claim's session as `step_session`, the report as its body, and the id the daemon logged |
| `old-envoy-client-control` | a `@sjawhar/pi-envoy` 14.0.2 registration with no `delivery` field is refused `409 not_requested` and not listed, and the old-client judge says false on it |
| `old-envoy-client` | the old commit's `@sjawhar/pi-envoy`, run by its own driver `packages/pi-envoy/scripts/role-takeover/omp-client.ts` through its `listener-proxy.ts`, registers as the implementer's session and is answered `consumer`; `/v1/sessions` lists it with its plugin version and `delivery: consumer`; after `envoy_role_set` of the claim token, a publish to `notifications.role.<token>` names it the holder and reaches it |

A judge reads UNKNOWN (null) when its read failed or when its control did not hold.
A completion the daemon refused before any Dispatch write (anything but `DISPATCH_WRITE_FAILED` or `HANDOFF_RETRY_CHANGED`) is UNKNOWN, not a failure of the rollout.
The two legs run in guarded subshells, so a rig failure in one still lets the other judge.
The client's config file holds the listener token in a mode-0600 file; the proxy's log holds bodies, not headers.

The judges have known-good inputs and planted faults in `v36-case-old-clients.test.sh`.
