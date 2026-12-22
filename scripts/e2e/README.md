# Live proofs

Live proof pages are in [`scripts/e2e/docs/`](docs/), and each new script or shared helper adds only its own page there.

See the [overview](docs/overview.md) for local runtime requirements and the [hosted runner guide](docs/github-hosted-runner.md) to run a proof in GitHub Actions.

The entry scripts [`lib/proofs.bzl`](lib/proofs.bzl) lists also run as Bazel tests on declared inputs; see [its page](docs/lib/proofs.md).

## On-demand proofs

These entry scripts never run in CI: each needs a Kubernetes cluster of its own or a live outside source, which a sealed Bazel test cannot hold, as named below.
Run one from the repository root, on a machine its header names, with the prerequisites its header lists; its last line is its verdict.

| script | why it runs on demand | run |
| :--- | :--- | :--- |
| `automatic-upgrade-kind.sh`, `cache-remake-kind.sh`, `claude-plugin-layout-kind.sh`, `first-message-pod-kind.sh`, `gateway-class-kind.sh`, `issue-pod-start-kind.sh`, `issue-pod-start-small-kind.sh`, `role-profile-kind.sh`, `shared-clone-kind.sh`, `shared-review-kind.sh` | a Kubernetes cluster of its own (kind, with gVisor and, for some, Agent Sandbox), and the worker image of the head (and, for the two issue-pod-start scripts, of its base) | `bash scripts/e2e/<script>` on an amd64 Linux VM with Docker, kubectl and kind |
| `sandbox-patch-answers-kind.sh` | it captures the API server's answers that the daemon's mark-write tests read as fixtures, on a kind cluster of its own | `SANDBOX_PATCH_ANSWERS_EVIDENCE_DIR=<dir> bash scripts/e2e/sandbox-patch-answers-kind.sh` on an amd64 Linux VM with Docker |
| `tar-pin.sh` | a report on Ubuntu's live security archive, whose answer changes with no commit | `bash scripts/e2e/tar-pin.sh` on an amd64 Linux host with Docker |
