# Live proofs

Live proof pages are in [`scripts/e2e/docs/`](docs/), and each new script or shared helper adds only its own page there.

See the [overview](docs/overview.md) for local runtime requirements and the [hosted runner guide](docs/github-hosted-runner.md) to run a proof in GitHub Actions.

The entry scripts [`lib/proofs.bzl`](lib/proofs.bzl) lists also run as Bazel tests on declared inputs; see [its page](docs/lib/proofs.md).

- [`architect-a2-e3`](docs/architect-a2-e3.md): two architect-directed tasks on the single-node rig.
- [`own-worktree-kind`](docs/own-worktree-kind.md): issue-pod placement, concurrent attaches, and exact checkout refusals in Agent Sandbox.
