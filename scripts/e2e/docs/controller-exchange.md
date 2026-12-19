# controller-exchange.sh

`bash scripts/e2e/controller-exchange.sh` runs the complete controller-only exchange proof on a throwaway kind cluster.
The default includes all five configurations, a base comparison, controller resume and fresh-session replacement, both configuration refusals and all four independent source-mutation controls.
It needs no production account, credential, broker, Dispatch server or model endpoint.

## Run it

Use the existing E2E workflow on the exact pushed branch:

```sh
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=controller-exchange
```

Its registry row sets `dispatch_only: true` and `head_worker_image: true`.
The workflow builds or reuses the worker image of that branch's exact head before the proof starts.
Record the resulting run's full `head_sha` with its result.

To run on an execution host instead:

```sh
TMPDIR=<absolute scratch directory outside /tmp> \
  CONTROLLER_EXCHANGE_EVIDENCE_DIR=<directory to retain> \
  bash scripts/e2e/controller-exchange.sh
```

The host must be amd64 Linux with Docker able to run kind's privileged node, Go, git, jq, kubectl, curl, zstd, GNU tar with `--zstd`, sha256sum, sha512sum, patch and Python 3.
Do not run it in a Legion issue pod or an ordinary build Job.
`LEGION_E2E_KIND` may name an installed kind binary; otherwise the shared harness installs its pinned release under the run's scratch directory.
`LEGION_E2E_IMAGE` may name a worker image by digest; otherwise the harness resolves the checkout head's published image.
For before-merge evidence, use the image of that same head.
`CONTROLLER_EXCHANGE_BASE` defaults to `9e78cb990a2efe948a5a6f99921e11fcb0d1f243`, the main revision this change is built on.
The base daemon starts on the head's worker image, and its boot gate takes only a plugin of its own daemon API contract, so the base must speak the same contract as the head.
Changing that input changes the base being compared and must be recorded with the result.

The script copies build inputs, installs binaries and places Go caches, home directories, private files and work under `TMPDIR`.
It creates its own PostgreSQL container and databases, not the caller's `LEGION_TEST_PG_DSN` or a sessions database from a deployed environment.
The cluster, containers and private work are removed on exit.
The evidence directory remains.

## What runs

The driver is `packages/daemon/internal/daemon/controller_exchange_live_test.go`, built with `-tags e2e`.
It boots the whole daemon through the same `run` path as `legion start`.
The production Kubernetes runtime, image probe, controller keeper, worker shim, supervisor and pod-session registrar are not replaced.
An issue tester starts through the normal operator claim route.
The route opens a tree's lifecycle only for the tree's architect, so the driver first opens the tester's tree on the configuration's store under the workflow's authority, as admission opens a root's tree.
The controller starts through the daemon's controller keeper.
Both run real Oh My Pi processes from the selected worker image and call `dispatch api --path /api/v1/whoami` through their actual bash tools.
The model endpoint scripts that command; it does not implement any credential or identity response.
GitHub and the scratch repository transport are fixture-local because this proof changes no real repository.
The GitHub stand-in answers the launch's reads of the repository's role file and the controller's skills, its contents, trees and blobs, from the run's own origin repository.

A real `cipherd` runs in the kind node's network with the cluster's discovery document and JWKS.
It trusts the actual kind issuer and the cluster CA, not a fixture signing key.
The broker reads the issuer's discovery document and JWKS with no credential, and Kubernetes serves both only to ServiceAccounts by default.
So the script binds the ClusterRole `system:service-account-issuer-discovery` to the group `system:unauthenticated` once it creates the cluster, as Kubernetes documents for an issuer whose tokens others verify.
The driver starts no daemon until the broker has verified a kind token.
It sends a token login of the daemon's own enrollment token with no request object, which the broker answers `400 REQUEST_INVALID` only once the token verified, and which writes nothing.
The controller and issue roles present their actual projected ServiceAccount tokens and their shim-created keys.
The daemon and Dispatch use cluster-issued tokens bound to real fixture identity-holder pods; those pods carry the enrollment projection too.
The daemon's global-broker entry fixes only its existing daemon session.
Controller and issue entries fix no session and require the production registrar's writes.
The TLS front passes broker requests unchanged and logs no credential.
The real Dispatch process uses its own database and the real broker's introspection endpoint.
NATS, the Envoy listener and the session database are also the run's own.
The listener creates none of the key-value buckets it copies, so the script builds `fixturebuckets` from this checkout beside the listener, and the driver provisions its fresh NATS server through `127.0.0.1` before the listener starts.
Both arms use that one provisioner, since the base revision's own test helpers predate it; the pods and the listener still reach NATS at the driver's kind-network address.

The driver retains only the seven selected fields of Dispatch's real answer: `kind`, `owner`, `service`, `session`, `project`, `project_scope` and `scopes`.
For the daemon's broker mode, its actual boot whoami response is observed at the pass-through front.
A shared-token boot has no whoami probe, so the front reads whoami using the exact bearer on its first actual daemon request, without retaining that bearer.
It does not reconstruct a credential from config or infer missing fields from the daemon client's reduced `Caller` type.
The equal-scope mutation uses the same selected transport for its whoami and subsequent daemon calls.

## Configurations

| Configuration | Exchange audience | Global broker | Controller-only | Required result |
| --- | --- | --- | --- | --- |
| 1 | empty | off | off | Both supervised pods retain enrollment, neither projects A, and all three callers use the configured shared credential. |
| 2 | A | off | off | Actual accounts, projections and all seven credential fields match the base binary with this same configuration. |
| 3 | A | off | on | Only the controller projects A and trades for its actual session; issue and daemon identities remain configuration 1's. |
| 4 | A | on | off | Existing global-broker behavior. |
| 5 | A | on | on | Same accounts, projections, pod UIDs, actual sessions and credential fields as configuration 4. |

Configurations 1 through 4 use fresh daemon stores and supervised pods.
The transition from 4 to 5 instead keeps the same store and pods and resumes the same sessions after a daemon restart, so that the comparison does not normalize away a session change.
The base comparison omits only pod names, pod UIDs and the agents' independently allocated host sessions; their shared credentials prove no session, and all seven credential fields are compared literally.
The base binary is built from the base revision with this checkout's `controller_exchange_live_test.go`, `automatic_upgrade_world_live_test.go` and `cipher_serving_database_live_test.go`, so both arms run one driver and one GitHub stand-in, and both migrate the broker's database with this checkout's role bootstrap.

In configuration 3, suspend/resume must preserve the controller's actual recorded session and its credential must prove that session again.
Fresh replacement uses suspend, waits for the suspended state, forgets exactly the recorded session and resumes.
The new credential must prove a different actual session.
The controller's `retry --fresh-session` route is not used because it refuses controller claims.
The driver separately loads files missing `controller_service_account` and `exchange_audience` and requires each refusal to name both the controller-only setting and the missing key.

## Four behavior controls

Each control is one patch in a private source copy, compiled into the driver that boots the daemon.
The worker image and the driver's assertions remain unchanged.
The patch is reversed before the next control, and every arm gets its own namespace and broker database.
A build failure, skip, missing test name, unrelated setup failure or arbitrary nonzero exit does not count as a caught mutation.
Each control must first pass a real service check and configuration 1, then produce the live test's failure line at its intended assertion.
A pull request that changes a patch, this driver or the code a patch applies to applies and builds that patch in the build graph, with no run ([control patches](control-patches.md)).

| Patch | Mutation | Required first failure |
| --- | --- | --- |
| `controller-exchange-all-pods.patch` | Give every supervised pod A while controller-only exchange is on. | `projection-selection` on configuration 3's actual issue pod. |
| `controller-exchange-controller-shared.patch` | Keep the controller's shared Dispatch credential without removing its projection. | `controller-own-session`. |
| `controller-exchange-no-account-accepted.patch` | Accept the setting with no controller ServiceAccount. | `load-refusal-controller_service_account`. |
| `controller-exchange-daemon-broker.patch` | Replace the daemon's shared credential with a real broker credential with the same scopes but a different service/session. | `daemon-identity-preserved`, after the separate scope-equality assertion. |

The fourth control uses a no-person, no-project exchange entry whose fixed session is `controller-exchange-control`.
It holds no Dispatch scopes, as the configured shared fixture credential does.
The check therefore cannot pass it by comparing scopes alone.
Under it, Dispatch refuses each daemon write with `403 ACTOR_SESSION_MISMATCH`, since the write names the daemon's own session while the token proves another.
Each such write is an outbox row that nothing in configuration 3 waits on, and every read the daemon makes still succeeds, so the control's first failure is `daemon-identity-preserved`.
This is a fixture mapping and not a production account declaration.

## Evidence and verdict

Each arm writes `observations.json`, its daemon/service logs, `github.log` and `proof.log` under the evidence directory.
After the driver exits, whether it passed or failed, and before the namespace is deleted, the script also saves `pods.json` and the broker pod's own log and description as `broker.log` and `broker-describe.txt`.
`pods.json` contains only names, UIDs, ServiceAccounts and projected-token declarations read from the actual API server.
The broker pod's spec names its database through a Secret reference alone, so its description holds no credential.
The default generic kind failure dump is deliberately disabled because full pod specs and launch logs can carry credentials.
No token file, key, Authorization or DPoP header, DSN, raw broker token response, role pod spec or Secret is retained in the evidence.

The wrapper requires `TestControllerOnlyExchangeLive`'s own `--- PASS` line for each positive arm.
For each negative arm it requires that test's `--- FAIL` line and the intended first behavior failure.
The run reaches `run_end` only after the base comparison and all four controls pass their verdict checks.
A signal, an empty test selection or a skipped test cannot produce the final PASS verdict.
