# pod-update-round-kind.sh

Run the daemon's update-round sweep on real issue pods in a private kind cluster:

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=pod-update-round-kind
```

The hosted entry is `dispatch_only` and sets `head_worker_image`.
The workflow first obtains the worker image of the branch's head, not a pull-request merge commit.
A local run needs an amd64 Linux host with Docker, Go, Git, kubectl, curl, jq, Python 3, zstd, sha256sum, sha512sum and tar with `--zstd`:

```sh
bash scripts/e2e/pod-update-round-kind.sh
```

The script installs the pinned kind release unless `LEGION_E2E_KIND` names one.
It uses `lib/kind-sandbox.sh` to install Agent Sandbox and gVisor and load the checkout commit's worker image by digest.
It starts its own Postgres container from the `pgvector-textsearch` digest in `.github/ci-images.yaml` and its own `nats-server`.
No deployed database, model credential or write to a GitHub repository is needed.
The workspace and repository cache clone the public `octocat/Hello-World` repository.

## What runs

`TestADriftedIssuePodsUpdateRoundLive` builds each supervision with `openSupervision` and starts it with `supervision.start`.
The runtime is the real Sandbox runtime, backed by the run's migrated Postgres store.
Runtime observations reach the real claim machines through the production observation pump.
The agent stub registers through the daemon's real claim API, reports no background work and ends turns through the real worker shim.
It never calls `ready_for_update`.
Transcript rows and Envoy's role-holder service are test stand-ins; the outbox publishes to the run's NATS, where a subscription records every role-topic message.
The fixture supplies placeholder GitHub App bundles and the same public leak-check stand-in as the other kind proofs.

Each case launches one issue pod with an architect and an implementer.
After both have completed a turn, it reads the workspace through the pod's real launcher.
The clean case requires no work absent from origin.
The unpushed case creates one commit through the image's `jj` and requires that the launcher finds exactly one commit absent from origin.
Neither case pushes anything.

The driver reloads a configuration that names another Kubernetes ServiceAccount.
It stops supervision without stopping the agents, then reopens it on the same stream address and store, so the new runtime re-adopts the existing pod.
The real sweep must open an update round over that pod with breaking drift.
The run sets `pod_update_grace_minutes: 2`.
With no answer from either role, the pod must keep its UID until the bound in both cases.
The runtime's replacement suspends the Sandbox; the supervisor's observation and resume path must then bring both roles into one new pod.
The test never calls `ReplacePod`, `Resume` or the round sweep itself.

| Check | Required evidence |
| --- | --- |
| Real workspace fixtures | The launcher's read names the original pod UID and the expected work count. |
| Round opened | A durable claim records `pod:<original UID>`, an opening time and breaking drift within 90 seconds. |
| Answers absent | Both roles receive an ask, but neither claim records an answer. |
| Bound kept | The Kubernetes pod retains its original UID and is not deleting before the recorded opening plus two minutes. |
| Replacement and resume | The Kubernetes pod UID changes and both real claims become ready in that same new pod on the new ServiceAccount. |
| One replacement | The new UID and cleared rounds remain unchanged for two more sweep periods. |
| Positive publication | The same NATS subscription records a publish to each role's topic. |

A missing round fails with `UNKNOWN: no round opened by the daemon's own sweep`.
Missing publication evidence also fails as UNKNOWN.
A skipped test or an unmatched test name is not a pass: the script requires the test's own `--- PASS` line and both cases' result files.

## Controls

The script first builds a second driver with a Go overlay of a scratch copy of `daemon.go`.
The overlay removes only `reconcileOrphans`' call to `reconcilePodUpdates`; runtime observations and the rest of the sweep still run.
That driver must fail specifically at the no-round assertion and must not print a passing test verdict.
The script then removes its own cluster namespace and recreates it before it runs the unmodified driver.
Both arms use the same cluster and worker-image digest.
A build failure or a driver failure before the no-round assertion does not satisfy the control.

The disabled-sweep arm is the behavioral negative control for this tooling-only change: the merge-base daemon already has the round behavior.
Changes to the answer wait or the bound can be checked by applying the same driver to a scratch daemon with that guard removed; either case must fail if the pod is replaced before the bound.

## Evidence and cleanup

Set `POD_UPDATE_ROUND_EVIDENCE_DIR` to choose the evidence directory; the default is a fresh private directory under `/tmp`.
The transcript, each driver's output, daemon logs, configurations, result JSON, role-topic JSON Lines and Kubernetes manifests stay there.
Each case's result names the old and new UIDs, the recorded opening and bound, the workspace read and the role count.
The compiled binaries and source overlay stay in the private work directory the final line prints.
On every exit the script removes its driver, broker and Postgres containers and deletes the kind cluster.
A failed run also captures the cluster's pods, events and logs through `kind_sandbox_teardown`.
The final verdict is `pod update round kind e2e: PASS` only after the control and both real-sweep cases pass.
