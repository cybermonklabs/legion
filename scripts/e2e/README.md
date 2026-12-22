# Live proofs

Live proof pages are in [`scripts/e2e/docs/`](docs/), and each new script or shared helper adds only its own page there.

See the [overview](docs/overview.md) for local runtime requirements and the [hosted runner guide](docs/github-hosted-runner.md) to run a proof in GitHub Actions.

The entry scripts [`lib/proofs.bzl`](lib/proofs.bzl) lists also run as Bazel tests on declared inputs; see [its page](docs/lib/proofs.md).

## On-demand proofs

These entry scripts never run in CI: each needs something a sealed Bazel test cannot hold, named below.
Run one from the repository root, on a machine its header names, with the prerequisites its header lists; its last line is its verdict.

| script | why it runs on demand | run |
| :--- | :--- | :--- |
| `automatic-upgrade-kind.sh`, `cache-remake-kind.sh`, `claude-plugin-layout-kind.sh`, `first-message-pod-kind.sh`, `gateway-class-kind.sh`, `issue-pod-start-kind.sh`, `issue-pod-start-small-kind.sh`, `role-profile-kind.sh`, `shared-clone-kind.sh`, `shared-review-kind.sh` | a Kubernetes cluster of its own (kind, with gVisor and, for some, Agent Sandbox), and the worker image of the head (and, for the two issue-pod-start scripts, of its base) | `bash scripts/e2e/<script>` on an amd64 Linux VM with Docker, kubectl and kind |
| `sandbox-patch-answers-kind.sh` | it captures the API server's answers that the daemon's mark-write tests read as fixtures, on a kind cluster of its own | `SANDBOX_PATCH_ANSWERS_EVIDENCE_DIR=<dir> bash scripts/e2e/sandbox-patch-answers-kind.sh` on an amd64 Linux VM with Docker |
| `prepush-strace-experiment.sh`, `prepush-strace-control.sh` | a measurement of the prepush strace recorder's recipe, not a merge test, on native ptrace and seccomp user notification | `bash scripts/e2e/<script>` on a native Ubuntu 24.04 VM, by the author of a change to the recipe |
| `broker-boot-recovery.sh` | it compares a branch with its actual merge base, runs privileged Docker sidecars and observes for hours | `LEGION_TEST_PG_DSN=... bash scripts/e2e/broker-boot-recovery.sh` from a full-history checkout of the branch, on a Linux VM with Docker |
| `dispatch-openapi-document.sh` | it compares this head's Dispatch with its merge base on main, which only a branch has | `LEGION_TEST_PG_DSN=... bash scripts/e2e/dispatch-openapi-document.sh` from a full-history checkout of the branch |
| `results-many-heads.sh` | a one-time comparison with a frozen baseline commit and released clients, whose answer main may change on purpose | `DATABASE_URL=... bash scripts/e2e/results-many-heads.sh` at the head whose results answer it proves |
| `pod-airlock.sh` | root: it edits /etc/hosts, binds port 443 and adds an authority to the system's trust store | `LEGION_TEST_PG_DSN=... bash scripts/e2e/pod-airlock.sh` on a throwaway Linux VM with sudo |
| `tar-pin.sh` | a report on Ubuntu's live security archive, whose answer changes with no commit | `bash scripts/e2e/tar-pin.sh` on an amd64 Linux host with Docker |
