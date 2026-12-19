# lib/daemon-wait-mutate.py

This Python standard-library helper stages daemon-wait controls without editing the caller's checkout.
The [row runner](daemon-wait-row.md) owns the temporary directory and removes it on exit.
Set `TMPDIR` or `RUNNER_TEMP` before staging.
Outside GitHub Actions, that directory must be outside `/tmp` and home.
GitHub Actions can use its runner's temporary directory beneath home.

```sh
python3 scripts/e2e/lib/daemon-wait-mutate.py stage "$PWD" "$TMPDIR/control/source" --exclude "$EVIDENCE_DIR"
python3 scripts/e2e/lib/daemon-wait-mutate.py mutate "$TMPDIR/control/source" no-lease "$EVIDENCE_DIR/mutation-manifest.json"
```

`stage` creates a private Git checkout at the same HEAD and copies tracked working-tree changes and nonignored untracked sources.
It preserves deletions, executable modes and source symlinks.
Dependency entries link to the installed modules without reinstalling them.
Workspace-package links point into the staged tree, so a mutant bundle cannot silently import the original source.
The sibling `source-source.json` in this example records the source head, file hashes and aggregate working-tree digest.

`mutate` accepts exactly one named rule.
Every replacement requires one exact production-source anchor.
A missing or repeated anchor fails nonzero before any mutation file is written.
`mutation-manifest.json` records the source inventory, base head, mutation name, exact unified diff and before/after SHA-256 values.
The `turn-end-only` mutation also requires `--witness-root` naming a separately staged, unmutated copy with the identical source inventory and head.
Its manifest binds that witness root, head and working-tree digest.

| Mutation | Changed rule |
| --- | --- |
| `client-one-hour` | Bounds shared worker startup at 3,600,000ms. |
| `no-lease` | Makes `startContactLease` return immediately. |
| `reready-resets-lease` | Starts the lease again before `finishReady`. |
| `count-inside-episodes` | Omits lease overlap credit and lease open/pending deferral only. |
| `no-boot-lease` | Omits both boot lease creation and the empty-window restored fallback. |
| `capped-credit` | Caps each episode before clipping and stops open-episode deferral after that episode's hour. |
| `nonrenewing-read` | Omits marked-read renewal without removing authenticated contact. |
| `every-owed-renews` | Marks every validated owed read as renewing, without changing contact from ready or other routes. |
| `turn-end-only` | Replaces the worker's periodic installation with one bounded marked read at host turn end. |

## Frozen-base overlay

```sh
python3 scripts/e2e/lib/daemon-wait-mutate.py overlay "$PWD" "$BASE_CHECKOUT" "$EVIDENCE_DIR/overlay-manifest.json"
```

The destination must name frozen base `49c6a355c8d3758573cd917e23fd7599fdb0198b` under the scratch root.
The overlay contains eight files: seven test files under `packages/daemon/internal/daemon` and `packages/daemon/internal/testenvoy/pinned.go`.
The test files are `w1_daemon_wait_live_test.go`, `w1_core_evidence_live_test.go`, `rig_live_test.go`, `rig_runtime_live_test.go`, `localruntime_live_test.go`, `w1_contact_proxy_live_test.go` and `rig_nats_live_test.go`.
All eight come from the source checkout's files, including its working-tree changes.
The base uses the same listener pin, grants pin and matching bucket provisioner as the positive run, not its historical listener.
The overlay retains `startRig`'s provisioning branch, `rigNATS.provisionBuckets`, its separate fixture-only NATS user and `testenvoy.PinnedFixtureBuckets`.
The frozen base already supplies `testbuild.EnvoyBinary`, which the head-listener branch uses, so provisioning needs no further helper files.
The test-only adaptations remove the rig's Claude-bound assignment, the runtime field and launch assignment, and its final idle-environment merge/import.
They also remove the `appauth.RoleApps` parameter from the rig and local-runtime hooks and from the rig's forwarded call, because the base's runtime hook has no such parameter.
The base keeps the loopback helpers in `testnats`, so the rig, its front, its NATS server and the daemon API proxy call `testnats.ListenLoopback` and `testnats.LoopbackIP` in place of `testport`'s.
The base's `testenvoy.Options` has no `Env` field, so the rig's listener start drops `opts.listenerEnv`, which no base control sets.
The base has no `seedIssueAt`, so the rig seeds each issue with the base's own `PutIssue`, as the base's rig does.
The base's other live tests call the local runtime's one-argument `workDir`, so the overlaid runtime keeps the base's `workspaces/<issue>` directory under its state directory for every pane, and the W1 driver's two reads of that directory take the same one argument.
No base production source, plugin source or contract fixture is overlaid.
The manifest retains `source_head`, `base_head`, each file's source/base/final SHA-256 values (`source_sha256`, `base_sha256`, `overlay_sha256`) and the exact overlay diff.
Its separate `production_identity` list compares the destination's critical production inputs with Git bytes from the frozen base.
The bounded list covers the retry client, claim startup, periodic contact, plugin, daemon assembly (`daemon.go`, `daemon_launch.go` and `daemon_supervision.go`), supervisor, contact-health assembly, claim API, owed API, request types, supervision machine, transition table, rebuild, owed decisions, contact leases, health accounting, runtime interface and spawn specification.
Each entry records `base_sha256` and `final_sha256`.
Files absent from the base, including its missing contact-lease and health-accounting implementations and the two later assembly files, must remain absent and record `null` hashes.
A production mismatch fails before any overlay file is written.
The `stage` source inventory, its sibling location and the `mutate` manifest schema are unchanged.
