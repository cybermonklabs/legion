# Live proofs

Live proof pages are in [`scripts/e2e/docs/`](docs/), and each new script or shared helper adds only its own page there.

See the [overview](docs/overview.md) for runtime requirements and [Running end-to-end proofs](docs/running-proofs.md) for build-cluster and local commands.

The [native ask proof](docs/no-native-ask.md) exercises the pinned Oh My Pi, Claude Code and Codex runtimes against local Dispatch.

The entry scripts [`lib/proofs.bzl`](lib/proofs.bzl) lists also run as Bazel tests on declared inputs; see [its page](docs/lib/proofs.md).
