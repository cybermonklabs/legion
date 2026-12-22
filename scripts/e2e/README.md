# Live proofs

Live proof pages are in [`scripts/e2e/docs/`](docs/), and each new script or shared helper adds only its own page there.

See the [overview](docs/overview.md) for local runtime requirements and the [hosted runner guide](docs/github-hosted-runner.md) to run a proof in GitHub Actions.

The [metrics serving proof](docs/metrics-route.md) checks the daemon's unauthenticated `/metrics` route and loopback-only profiler.

The [unreadable outbox proof](docs/outbox-unreadable-two-builds.md) checks that an unreadable row holds only its own lane and that an earlier daemon build can read the migrated database.

The [two-daemon leader epoch proof](docs/epoch-gate-two-daemons.md) uses the [daemon setup helper](docs/lib/daemon-rig.md).
