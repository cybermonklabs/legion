# A new plan slot replaces the issue pod

The driver applies a plan revision that adds `implementer-2` to a task that can start at once.
It checks that the new slot, and at most that agent's start, which waits for the pod, open a pod update round, and that the replacement pod's specification names that slot.
The daemon does not inspect the workspace or wait on a workspace-read budget.

`TestAnUpdateRoundReplacesThePodWithTheNewPlanSlotLive` runs the real daemon, listener and Kubernetes runtime with scratch Dispatch, NATS and PostgreSQL.
It uses a disposable Kind cluster with Agent Sandbox and gVisor.
The model stand-in holds the implementer's first turn through a daemon restart, so the test also checks that the same pod, process generation and turn survive that restart.
Before stopping the daemon, the test reads the active claim's open turn from the database.
After restart it matches that stored start time exactly and still requires the same claim, generation and pod.
It waits for the round's bound and reads the actual replacement PodSpec from Kubernetes.
The issue is created through the scratch Dispatch API; its initial daemon record and plan are seeded.
The second plan version enters at `intake.ApplyFact`, not through the plan registration HTTP route.

## Running it

From an amd64 Linux checkout with Docker, kubectl, curl, jq, Git, Bun, OpenSSL and the head worker image available by digest:

```sh
bun install --frozen-lockfile --ignore-scripts
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/round-read-full-checkout-kind.sh
```

Without `LEGION_E2E_IMAGE`, the script uses the checkout's head worker image.
If the image is absent, run `gh workflow run release.yaml --repo cybermonklabs/legion --ref main -f source_commit=<full-commit-sha>` and wait for its test image publisher.
If `LEGION_E2E_KIND` names another kind binary, the proof uses that binary's default node image.
The script creates and removes its own Kind cluster and PostgreSQL container.
Set `ROUND_READ_FULL_CHECKOUT_EVIDENCE_DIR` to a fresh evidence directory for `report.json` and `transcript.log`.
Set `LEGION_E2E_RACE=1` to build the test with the race detector.

`TestReplacementPodSlotAssertion` is a separate local control in the `e2e` build.
It runs the live test's exact replacement-slot assertion first on a PodSpec missing the new slot, then on that PodSpec with the slot restored.
It does not start Kubernetes.

`TestFullCheckoutRestoredTurnAssertion` runs the restart assertion locally.
It rejects a changed stored start time, a different pod and a closed turn whose start time matches.
