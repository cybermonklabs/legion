# Delivery rank proof

```sh
bazel test //scripts:delivery_rank_test
```

The suite runs three independent parts against real Dispatch, with test-owned PostgreSQL and NATS JetStream.
It builds the daemon test driver, Dispatch, Legion's command-line interface and the Bun bundles before the tests that use them.
It needs no agent, live GitHub App, deployed Dispatch, archived builds or installed Bun workspace at test time.

| Target under `//scripts` | Step | What it checks |
| --- | --- | --- |
| `delivery_rank_admission_test` | `c-one-order-admission` | With one full slot, a lower-priority issue above its rival on the board is first in `legion state` text and JSON, with no priority band. The text names the committed revision of Dispatch's order, and so does the JSON unless that revision is 0, when it has no `revision` key. When the slot frees, the issue appears in `admission.active` and Dispatch reports it `in_progress`. |
| `delivery_rank_cross_project_test` | `c-dependencies-other-project` | One project's daemon holds its issue on a prerequisite in another project and names that prerequisite under `admission.blocked`. When the other project's slot frees, its daemon admits the prerequisite ahead of its independent issue, which remains waiting. |
| `delivery_rank_clients_test` | `c-clients` | The actual Codex server's `dispatch` tool and a session's own `dispatch` command each send `next-issue`, project `delivery-rank`, and keys-only `delivery-rank`. All six sends exit zero, report no error, and return the order that Dispatch gives across projects. |

The fixtures place issues through Dispatch's board moves and read their rank, creation time and key back before checking the consumers.
The admission cases use a fake claim runtime, not a fake Dispatch or rank answer.
The client case takes `dist/envoy-channel.js` and `dist/dispatch.js` from `//packages/claude-envoy:built` and the session command from `//plugins/pi-dispatch:dispatch_cli_bundle`.
The two clients have separate homes and state directories.
The Codex tool tests run separately in `//packages/claude-envoy:bun_test_codex_dispatch_tool_hook` and `//packages/claude-envoy:bun_test_codex_dispatch_tool_rest`.

## Direct shell invocation

Outside Bazel, give the script a loopback PostgreSQL with pgvector and permission to create and drop databases.
It starts a NATS server with JetStream; set `LEGION_E2E_NATS_BIN` to use an existing binary.
The admission cases need Go, Git, Jujutsu and tmux.

```sh
DELIVERY_RANK_STEPS=c-one-order-admission,c-dependencies-other-project \
  LEGION_TEST_PG_DSN='<loopback PostgreSQL DSN>' bash scripts/e2e/delivery-rank.sh
```

To run `c-clients` outside Bazel, put Bun on `PATH` and provide absolute paths in `DELIVERY_RANK_CLIENT_DRIVER` and `DELIVERY_RANK_CLI` to the JavaScript outputs of `//packages/claude-envoy:delivery_rank_clients_bundle` and `//plugins/pi-dispatch:dispatch_cli_bundle`.
Set `DELIVERY_RANK_CODEX_ROOT` to a directory with `dist/envoy-channel.js` and `dist/dispatch.js` extracted from `claude-envoy-built.tar` of `//packages/claude-envoy:built`.
The test never builds or downloads the clients.
If `DELIVERY_RANK_STEPS` is unset, the script runs all three live steps.
For a direct invocation, set `DELIVERY_RANK_EVIDENCE_DIR` to retain the transcript and logs at a named path; otherwise the script prints their temporary directory.
The Bazel targets save their logs under `TEST_UNDECLARED_OUTPUTS_DIR`.

## Manual rollback and release checks

```sh
DELIVERY_RANK_STEPS=c-no-setting-reader \
  LEGION_TEST_PG_DSN='<loopback PostgreSQL DSN>' bash scripts/e2e/delivery-rank.sh --rollback
```

`--rollback` selects the manual group instead of the live group.
Within either group, `DELIVERY_RANK_STEPS` selects comma-separated step names or prefixes ending at a hyphen boundary; an unset filter runs the selected group in full.
The manual group runs archived `legion` builds beside this checkout's daemon, against this checkout's Dispatch.
It is not in the Bazel suite, because it builds the archives from the repository's history.
Each step owns its Dispatch and daemon databases; except in `c-rollback`, the archived daemon first boots on its own empty database.

| Steps | What the manual group exercises |
| --- | --- |
| `c-no-setting-reader` | The reader-release daemon follows the one board order while its project's row of `project_rank_orders` holds `priority_first`. It has no committed revision, so its `legion state` gives the time it read the order. |
| `c-rollback` | The daemon of the commit of `main` that this checkout starts from, its merge base with `origin/main`, starts on a database that this checkout's daemon wrote, once for each form of the stored order. It orders the line and gives the free slot to the first issue, and this checkout's daemon then goes on from there. |
| `c-event-upgrade` | This checkout's daemon takes over the Dispatch durable of a pre-reader daemon, neither replaces nor rewinds it, and adds the project subject to it. |
| `c-compat-mixed` | On one Dispatch, a pre-reader daemon orders its line by priority and stores no rank, while this checkout's daemon reads its rank decision. |
| `c-release-read-mixed`, `c-release-read-omitted`, `c-release-read-stale`, `c-release-read-clear`, `c-release-read-no-list` | `legion rank-readers` verdicts against live stored admission blocks. It names a pre-reader daemon, a daemon that never ran and a stopped daemon, prints `CLEAR` when every daemon reads the rank, and prints `UNKNOWN` when Dispatch lists no project or refuses the token. Dispatch stores the rank's setting and unread reason but not its committed revision, so these steps wait for a stored rank with a setting and no unread reason. |

Every step needs the loopback PostgreSQL above, Go, Git, Jujutsu, tmux, Python 3 and libpq.
`c-no-setting-reader`, `c-rollback`, `c-event-upgrade`, `c-compat-mixed`, `c-release-read-mixed` and `c-release-read-omitted` also build and start an archived daemon, so they need jq, tar and the history of the archived commit.
The driver fetches missing history from `origin`.

`--base-commit <rev>` implies `--rollback` and selects the pre-reader release for `c-event-upgrade`, `c-compat-mixed`, `c-release-read-mixed` and `c-release-read-omitted`.
By default the driver takes the merge base with `origin/main`, or the newest first-parent ancestor of main without the reader if that merge base already has it.
The reader daemon of `c-no-setting-reader` is pinned to `47a8e01774cf45e16632cd7156c2213f4b5af4bb`.

The manual driver has a 45-minute deadline including the archived builds.
To run a negative control, use a separate checkout of the exact revision, apply only the fault the control needs, then run the same step.
