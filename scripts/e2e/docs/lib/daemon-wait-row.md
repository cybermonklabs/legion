# lib/daemon-wait-row.sh

The daemon-wait entries source this helper after [`subreaper.sh`](subreaper.md).
It selects one literal driver root and calls [`live-rig.sh`](live-rig.md), without a second rig implementation.
Every control must pass its specific broken-behavior assertions.
A skip, compiler failure, timeout or arbitrary process failure is not a control result.

## Inputs

Run from an installed checkout with Bash, Go, Git, jj, Bun, Python 3, tar and the package tools that the existing rig requires.
Set `LEGION_OMP_PATH` to the executable pinned Oh My Pi and `LEGION_TEST_PG_DSN` to a loopback test PostgreSQL server.
Never use the sessions database for a test.
The helper uses the scripted model and needs no model credential.

Set `TMPDIR`, or `RUNNER_TEMP` when `TMPDIR` is absent, outside the checkout.
Outside GitHub Actions, scratch must also be outside `/tmp` and home.
Hosted runs use the runner's temporary directory.
The helper removes only its own temporary directory.
Before removal, cleanup makes only directories in that tree owner-writable so Go's read-only module-cache directories can be removed.
It does not follow symlinks or change regular-file modes, so linked checkout dependencies and shared caches stay untouched.
Cleanup keeps a failing proof's exit status and reports its own failures; a cleanup failure makes an otherwise successful run fail.
Unset Go, Bun and XDG cache paths default beneath that directory.
Evidence remains after exit.

Each entry reads its own `DAEMON_WAIT_*_EVIDENCE_DIR` variable.
`DAEMON_WAIT_EVIDENCE_DIR` is the common fallback.
Without either, the helper creates an evidence directory under the scratch root.

The listener age and provenance default to `PinnedSessionAge` and `PinnedSessionAgeSource` in `packages/daemon/internal/testenvoy/pinned.go`.
The helper uses the existing live-rig pin reader, so those inputs stay with the committed listener/grants pin reading.
Explicit `LEGION_E2E_R1_LISTENER_SESSION_AGE` and `LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE` overrides remain accepted and recorded.
Supply both overrides when using a different production-age reading and its matching provenance.
Missing values fail with exit 2 instead of inventing an age or source.
The driver checks the listener's actual health answer.

`LIVE_RIG_TEST_TIMEOUT` overrides the entry's documented driver guard.
A job guard does not replace this driver timeout.
No full mode shortens a production timer or disables a watchdog.

## Parts and controls

All entries accept `--smoke` and reject unknown arguments with exit 2.
Smoke shortens test-only delays and is not a full-duration result.
The seven two-part entries accept `--positive-only` and `--control-only` only together with `--smoke`.
Either flag without `--smoke` fails with exit 2 before staging or starting a rig.
Every full two-part row runs both required parts.
Their default executes positive and mutant serially in separate subshells, writing `positive/` and `control/` evidence.
Each part retains its own rig verdict and teardown.

[`daemon-wait-mutate.py`](daemon-wait-mutate.md) stages each control from the current source tree.
The helper excludes its evidence directory from that copy.
A mutant rebuilds its own driver and plugins instead of consuming a positive build.
For an explicitly prebuilt control, set `DAEMON_WAIT_CONTROL_PREBUILT` and `DAEMON_WAIT_CONTROL_LEGION_BINARY` to the matching mutant artifacts.
Bind those artifacts to the mutation manifest before accepting their result.

The tool/compaction control also stages an unmutated witness tree.
It compares both source inventories before running and writes `witness-source.json` beside `mutation-manifest.json`.
The mutation manifest also binds the witness root, head and working-tree digest.
`LEGION_E2E_R1_WITNESS_ROOT` selects that unmutated profile for the reporters only.

The frozen-base entry installs the base's own dependencies and overlays eight test-only files from the current source checkout.
These include the NATS rig and listener-pin helper, so both parts use the same listener, grants and matching bucket provisioner.
Provisioning uses the rig's separate fixture-only NATS user before the listener starts.
The base's retry, daemon, runtime, supervision, lease and contact production inputs remain frozen.
It writes `overlay-manifest.json` and `base-error-matrix-control.json` before the physical control.
The overlay manifest retains source/base/final hashes and the exact test-only diff.
Its separate, bounded `production_identity` list compares critical production inputs with Git bytes from `49c6a355c8d3758573cd917e23fd7599fdb0198b`, including required absences.
A mismatch fails before the overlay writes any file.
The matrix uses the base's unchanged retry implementation, a real unanswered loopback fetch and four injected network-error codes.
