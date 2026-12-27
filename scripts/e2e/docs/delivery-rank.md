# Delivery rank proof

```sh
bazel test //scripts:delivery_rank_test
```

The suite runs three independent parts against real Dispatch, with test-owned PostgreSQL and NATS JetStream.
It builds the daemon test driver, Dispatch, Legion's command-line interface and the Bun bundles before the tests that use them.
It needs no agent, live GitHub App, deployed Dispatch, archived builds or installed Bun workspace at test time.

| Target under `//scripts` | Step | What it checks |
| --- | --- | --- |
| `delivery_rank_admission_test` | `c-one-order-admission` | With one full slot, a lower-priority issue above its rival on the board is first in `legion state` text and JSON, with no priority band. When the slot frees, the issue appears in `admission.active` and Dispatch reports it `in_progress`. |
| `delivery_rank_cross_project_test` | `c-dependencies-other-project` | One project's daemon holds its issue on a prerequisite in another project. When the other project's slot frees, its daemon admits the prerequisite ahead of its independent issue, which remains waiting. |
| `delivery_rank_clients_test` | `c-clients` | The actual Codex server's `dispatch` tool and a session's own `dispatch` command each send `next-issue`, project `delivery-rank`, and keys-only `delivery-rank`. All six sends exit zero, report no error, and return the order that Dispatch gives across projects. |

The fixtures place issues through Dispatch's board moves and read their rank, creation time and key back before checking the consumers.
The admission cases use a fake claim runtime, not a fake Dispatch or rank answer.
The client case takes `dist/envoy-channel.js` and `dist/dispatch.js` from `//packages/claude-envoy:built` and the session command from `//packages/envoy-client:dispatch_cli_bundle`.
The two clients have separate homes and state directories.
The Codex tool tests run separately in `//packages/claude-envoy:bun_test_codex`.

## Direct shell invocation

Outside Bazel, give the script a loopback PostgreSQL with pgvector and permission to create and drop databases.
It starts a NATS server with JetStream; set `LEGION_E2E_NATS_BIN` to use an existing binary.
The admission cases need Go, Git, Jujutsu and tmux.

```sh
DELIVERY_RANK_STEPS=c-one-order-admission,c-dependencies-other-project \
  LEGION_TEST_PG_DSN='<loopback PostgreSQL DSN>' bash scripts/e2e/delivery-rank.sh
```

To run `c-clients` outside Bazel, put Bun on `PATH` and provide absolute paths in `DELIVERY_RANK_CLIENT_DRIVER` and `DELIVERY_RANK_CLI` to the JavaScript outputs of `//packages/claude-envoy:delivery_rank_clients_bundle` and `//packages/envoy-client:dispatch_cli_bundle`.
Set `DELIVERY_RANK_CODEX_ROOT` to a directory with `dist/envoy-channel.js` and `dist/dispatch.js` extracted from `claude-envoy-built.tar` of `//packages/claude-envoy:built`.
The test never builds or downloads the clients.
If `DELIVERY_RANK_STEPS` is unset, the script runs all three live steps.
For a direct invocation, set `DELIVERY_RANK_EVIDENCE_DIR` to retain the transcript and logs at a named path; otherwise the script prints their temporary directory.
The Bazel targets save their logs under `TEST_UNDECLARED_OUTPUTS_DIR`.

## Manual rollback and release checks

```sh
DELIVERY_RANK_STEPS=c-no-setting-two-builds \
  LEGION_TEST_PG_DSN='<loopback PostgreSQL DSN>' bash scripts/e2e/delivery-rank.sh --rollback
```

`--rollback` selects the manual group instead of the live group.
Within either group, `DELIVERY_RANK_STEPS` selects comma-separated step names or prefixes ending at a hyphen boundary; an unset filter runs the selected group in full.
The manual group is not in the Bazel suite: it builds archived releases and needs a checkout with their history, Go, Git, Jujutsu, tmux, jq, tar, Python 3, libpq, and the Bun version pinned by each archived checkout.
The earlier Dispatch build installs its own Bun dependencies.
Each step owns its Dispatch and daemon databases; the archived daemon first boots on its own empty database.

The staging command accepts exactly one of `--database-url <dsn>` and `--database-url-env <name>`.
The environment form reads the complete DSN from the named variable without changing it; it refuses an empty name, an unset variable or a whitespace-only value.
Supplying both flags is refused even when either argument is empty, and omitting both never selects an inherited `DATABASE_URL`.
Use the environment form for a password-bearing DSN: the rollback driver puts its selected database URL in a dedicated child environment variable, so neither the URL nor its credentials enter the migration process's arguments.
Help and refusals print no environment value.

| Steps | What the manual group exercises |
| --- | --- |
| `c-no-setting-reader` | Reader-release daemon on the one board order without relying on the stored setting. |
| `c-no-setting-upgrade`, `c-no-setting-rolling`, `c-no-setting-no-legion-setting`, `c-no-setting-early-read`, `c-no-setting-commit-read`, `c-no-setting-lapse` | The earlier Dispatch and reader daemon across a cutover, including a live older process, a project without a Legion setting, and rank reads held before or during the cutover commit. |
| `c-no-setting-new-project-earlier`, `c-no-setting-new-project-of-this-change`, `c-no-setting-old-project` | Rows of `project_rank_orders` and the earlier Dispatch's refusal to rank a project after the cutover. |
| `c-no-setting-window-stand-down`, `c-no-setting-window-in-flight` | The earlier Dispatch's merge window stops posting after the cutover; it may finish the verdicts computed before it. The current window reconciles and posts the new order. These cases can wait for the next five-minute reconcile period. |
| `c-no-setting-two-builds` | The pending forward migrations finish with another session holding the `projects` lock. Before the step snapshots the full `projects` schema, the branch's `dispatch-migrate --versions-file` applies to the earlier release's database every ordinary migration of the branch except the two delivery-rank forward files, `20261207062052_project_rank_orders_one_board_order.up.sql` and `20261208135834_merge_window_stack_lending.up.sql`; it applies no baseline dump. Before the branch starts, the step checks that `schema_migrations` records every version that run selected and neither delivery-rank version. The schema must be unchanged after the branch's startup applies the two delivery-rank files and makes the cutover, so the comparison covers only the delivery-rank migrations and the cutover. The two-build cutover and the real down migration leave the earlier Dispatch serving board rank alone, with no reader restart. The step also runs the migration runner and forward-SQL controls. |
| `c-event-upgrade`, `c-event-legacy-during-read` | The daemon reuses a pre-reader durable; an event written by Dispatch without a rank revision invalidates a held decision by its sequence. |
| `c-compat-mixed`, `c-release-read-mixed`, `c-release-read-omitted`, `c-release-read-stale`, `c-release-read-clear`, `c-release-read-no-list` | The pre-reader and current daemons side by side, plus `legion rank-readers` verdicts against live stored admission blocks. |
| `c-scope-expiry` | The current daemon rereads an earlier server's `hidden_inputs` answer after 55–75 seconds and does not reread the comparison answer without hidden inputs. |

`--base-commit <rev>` implies `--rollback` and selects the pre-reader release for the mixed, durable-upgrade and release-read cases.
By default the driver takes the merge base with `origin/main`, or the newest first-parent ancestor of main without the reader if that merge base already has it.
The separate Dispatch before rank revisions is pinned to `7a913c8d36643612665aa5bfd7969b87892a30bb`, and the reader daemon to `47a8e01774cf45e16632cd7156c2213f4b5af4bb`.
`DELIVERY_RANK_EARLIER_DISPATCH_COMMIT` defaults to `18d523222b3c71b95ad8f762eb41b08d54f19fa0`.
It must be an ancestor with the per-project rank route, the `project_rank_orders` table and the merge window's stand-down rule, at or above the release tag `legion-envoy-v30.11.0`.
Use `DELIVERY_RANK_EARLIER_DISPATCH_BUILD` to reuse the matching output of `packages/envoy/scripts/build-dispatch-build.sh --commit <rev>`.

The manual driver has a 45-minute deadline including the archived builds.
To run a negative control, use a separate checkout of the exact revision, apply only the fault the control needs, then run the same step.
For the migration control, add `ALTER TABLE projects ADD COLUMN delivery_rank_lock_control boolean;` to a delivery-rank `.up.sql` file.
For the forward-file controls, use the conditional write or zero-row foreign-key write in `TestTheDeliveryRankForwardReadFindsAConditionalProjectsWrite` and `TestTheDeliveryRankForwardReadFindsAZeroRowForeignKeyWrite`.
The modified two-build step must fail at the typed projects lock timeout or at the forward-file check, respectively.
