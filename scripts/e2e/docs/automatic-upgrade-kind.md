# automatic-upgrade-kind.sh

This scratch version carries the c-sandbox Kind arm set of INFRA-9487 Task E (verification v27).
It is the #12276 (a8896e69) automatic upgrade proof, ported onto the Task E composition.
It runs the whole daemon on a disposable kind cluster with Agent Sandbox and gVisor, restarts it on a new worker image, and requires the daemon to replace, close and release pods with no read of their checkouts.

```sh
bash scripts/e2e/automatic-upgrade-kind.sh                          # K-C1..K-C5, then K-S1..K-S3 (dirty) and K-S4 (stale)
bash scripts/e2e/automatic-upgrade-kind.sh --control close-guard    # one control alone
bash scripts/e2e/automatic-upgrade-kind.sh --case dirty             # one subject alone
bash scripts/e2e/automatic-upgrade-kind.sh --build /path/new-dir    # only the Go binaries and plugins, for AUTOMATIC_UPGRADE_KIND_PREBUILT
```

The driver is `packages/daemon/internal/daemon/automatic_upgrade_live_test.go` (`-tags e2e`), with its world in `automatic_upgrade_world_live_test.go`, the stale-UID fence in `automatic_upgrade_fences_live_test.go` and the step plan in `automatic_upgrade_verdict_test.go`.
The `dirty` fixture gives the first pod a tracked `README.md` edit and a commit on no origin branch, and the driver reads both before the replacement is authorized (`requireLocalOnlyWork`).

|arm|run|fixture|it must|
|:---|:---|:---|:---|
|K-C1|`replacement-dirty-old-hold`|dirty|fail at `replace-the-dirty-pod: the old checkout-dependent hold kept`, with the patched guard's log line; its `published` companion must pass|
|K-C2|`fixture-reachable-parent`|dirty-reachable|fail at `prepare-the-first-pod: the checkout parent` (the fixture check sees a parent on origin)|
|K-C3|`close-guard`|dirty|fail at `close-the-child-pod: the closed child pod`, with the patched close guard's log line|
|K-C4|`release-read`|dirty|fail at `release-the-project: daemon pod exec`, with the patched release read's log line|
|K-C5|`replacement-stale-uid`|stale|fail at `replace-the-stale-pod: the stale replacement deleted the newer pod`|
|K-S1..K-S3|`dirty`|dirty|pass: replace the dirty pod, resume the task, close the dirty child pod, prepare, dry-run and release the project, no controller turn, no checkout records|
|K-S4|`stale`|stale|pass: a replacement aimed at an older pod UID leaves the newer pod|

Each control patch is in `automatic-upgrade-kind/controls/<run>.patch`; the script applies it to an exact copy of `HEAD` and builds that arm's driver and release CLI from it.
The run starts from `LEGION_E2E_IMAGE` (default the worker image `b201109f`) with this checkout's legion, pi-envoy, pi-legion, claude-envoy and codex-envoy copied in, and upgrades to the same image with one label more.
A failed arm is recorded in `arms.tsv` (arm, run, fixture, control, binaries, driver exit, tee exit, seconds, verdict) and the next arm runs; the `arms` step then fails the run.
The cluster, containers, images and work directory are deleted on any exit.

The stale arms need a test seam in production code: `daemon_configuration.go` and `daemon_supervision.go` let a test wrap the runtime (`wrapRuntime`, nil outside tests), and `kubernetes.go` probes through an interface instead of `*sandbox.Runtime`.
This seam is scaffolding of this scratch branch only.
