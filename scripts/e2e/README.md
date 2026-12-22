# Live proofs

Live proof pages are in [`scripts/e2e/docs/`](docs/), and each new script or shared helper adds only its own page there.

See the [overview](docs/overview.md) for local runtime requirements and the [hosted runner guide](docs/github-hosted-runner.md) to run a proof in GitHub Actions.

The [outbox unreadable-row proof](docs/outbox-unreadable-two-builds.md) runs the current daemon and an earlier build against the same database. It uses the [two-builds helper](docs/lib/outbox-unreadable-two-builds.md) and the [outbox overlay](docs/lib/outbox-unreadable-overlay.md).

The [two-daemon leader epoch proof](docs/epoch-gate-two-daemons.md) uses the [daemon setup helper](docs/lib/daemon-rig.md).
