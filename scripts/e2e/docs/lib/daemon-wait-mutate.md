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
The overlay contains only `w1_daemon_wait_live_test.go`, `w1_core_evidence_live_test.go`, `rig_live_test.go`, `rig_runtime_live_test.go`, `localruntime_live_test.go` and `w1_contact_proxy_live_test.go` under `packages/daemon/internal/daemon`.
The test-only adaptations remove the rig's Claude-bound assignment, the runtime field and launch assignment, and its final idle-environment merge/import.
They also remove the `appauth.RoleApps` parameter from the rig and local-runtime hooks and from the rig's forwarded call, because the base's runtime hook has no such parameter.
No base production source, plugin source or contract fixture is overlaid.
The manifest records source, base and final overlay SHA-256 values and the exact overlay diff.
