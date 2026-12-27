# lib/proofs.bzl

The live proofs of `scripts/e2e` as Bazel tests: each entry script runs whole, as it runs by hand, on inputs its target declares.
`scripts/BUILD.bazel` calls `live_proofs()`.
The targets are named for the scripts (`conflict-merger.sh` is `//scripts:conflict_merger_test`).

```sh
bazel test //scripts:conflict_merger_test
```

`daemon_proof_test` makes such a test of an entry script that ends in [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh)'s run.
By hand, that run builds the daemon package's `-tags e2e` test binary, a `nats-server` and loopbackhost with the host `go`, and reads the PostgreSQL that `LEGION_TEST_PG_DSN` names.
The target hands the script each of these instead, so the run builds nothing and reaches no network, and Bazel reuses a pass until one of its inputs changes:

| input | how the target hands it |
| :--- | :--- |
| the driver | `//packages/daemon/internal/daemon:rig_binary`, in `LEGION_E2E_DRIVER` |
| the broker | `nats-server` 2.15.4, the release `packages/envoy` pins (`//bazel/tools:nats_server_2_15_4`), in `LEGION_E2E_NATS_BIN` |
| the broker's address | `//packages/envoy/internal/testnats/cmd/loopbackhost`, in `LEGION_E2E_LOOPBACKHOST` |
| the Envoy commands its driver starts | Bazel's test builds of only the commands that proof's driver starts (`_DAEMON_PROOF_ENVOY`: Dispatch, the listener, fixturebuckets), in testbuild's `LEGION_TEST_BUILD_*`; testbuild refuses any other it starts |
| the database | a PostgreSQL server of the target's own (the `postgres` service), in `LEGION_TEST_PG_DSN` |
| the loopback guard's PostgreSQL client library | the `loopback_libpq` tool, in `LOOPBACK_LIBPQ` |
| jj | the pinned jj (the `jj` tool), which the daemon's boot requires |

`//bazel/sh:harness.sh` runs the script from a copy of the target's runfiles under `TEST_TMPDIR`.
A script that names that copy as `LEGION_E2E_REPO_ROOT` (`left-issue-reads.sh`, `task-copies.sh`) names the test's own tree, which testbuild takes beside the declared commands; it refuses any other checkout.
The script still makes each of its own checks and prints its own PASS or FAIL line.

`DAEMON_PROOFS` lists the entry scripts whose proof needs the daemon, its broker and its database alone, each with its size: each boots the daemon over the fake runtime, with GitHub and every agent the driver's own stand-ins.
The size selects the deadline: `small` has 60 seconds, `medium` 280 seconds, and `large` 840 seconds.

`IN_PLACE_PROOFS` lists `small` proofs that run from the target's runfiles themselves (`in_place = True`), as a part of `parent-waits.sh` does, each with its inputs.
The copy that `harness.sh` makes holds the driver and every server the run starts, about 400 MB with Dispatch, and on a busy machine that copy alone can take most of a minute.

A proof that runs this checkout's `dispatch` CLI takes it as `//packages/envoy-client:dispatch_cli_bundle`, in `LEGION_E2E_DISPATCH_CLI` (`built_cli = True`).
Three of these targets use no `dispatch` CLI: `//scripts:failure_on_main_stands_test`, `//scripts:plan_guidance_control_test` and `//scripts:plan_guidance_guided_test`.
`//scripts:daemon_proof_programs` bundles the programs of `scripts/e2e` that call the plugin's code, `completion-head.ts` and `issue-branch-after-merge.ts`, and `LEGION_E2E_PROOF_PROGRAMS` names it.
Both variables are paths from the checkout's root.
A bundle needs no Bun install, where `cli = True` gives a run the CLI's source and a copy of the whole install.

Two of these scripts have one target for each part, since a whole run does not reliably fit in 60 seconds:

- [`tasks.sh`](../tasks.md#taskssh): `//scripts:tasks_four_issues_test`, and for the joined case one target for each of its four restarts: `//scripts:tasks_joined_while_running_test`, `//scripts:tasks_joined_after_failure_test`, `//scripts:tasks_joined_after_test_pass_test` and `//scripts:tasks_joined_after_approval_test`.
  Its controls, some of which edit source files, run by hand alone.

- [`plan-guidance.sh`](../plan-guidance.md#plan-guidancesh): `//scripts:plan_guidance_control_test` and `//scripts:plan_guidance_guided_test`.
  They also take the pinned Oh My Pi (the `omp` tool, in `LEGION_TEST_OMP`), and `//packages/daemon/cmd/legion` and `//packages/daemon/cmd/legiond`, in `LEGION_TEST_BUILD_LEGION` and `LEGION_TEST_BUILD_LEGIOND`.

`fixture_proof_test` makes a test of an entry script that judges committed fixtures (`consumer-lag-judge-fixtures.sh`, `trees-in-flight-judge-fixtures.sh`): the judges it runs and its directory of `scripts/e2e/testdata`, with `jq`.

`live_proofs()` also makes `//scripts:pane_environment_tmux_test` of [`pane-environment-tmux.sh`](../pane-environment-tmux.md#pane-environment-tmuxsh), the one pane proof that needs no root, small with the 60-second deadline.
By hand, its run ([`lib/pane-rig.sh`](./pane-rig.md#libpane-rigsh)) builds `legion`, `legiond` and a `nats-server` with the host `go`, and reads the PostgreSQL that `LEGION_E2E_PG_DSN` names.
The target hands the script each of these instead, so this run too builds nothing and reaches no network:

| input | how the target hands it |
| :--- | :--- |
| `legion` and `legiond` | `//packages/daemon/cmd/legion` and `//packages/daemon/cmd/legiond`, in `LEGION_TEST_BUILD_LEGION` and `LEGION_TEST_BUILD_LEGIOND` |
| the broker | `//bazel/tools:nats_server_2_15_4`, in `LEGION_E2E_NATS_BIN` |
| the database | a PostgreSQL server of the target's own (the `postgres` service), in `LEGION_TEST_PG_DSN`, which the rig takes as `LEGION_E2E_PG_DSN` |
| the loopback guard's PostgreSQL client library | the `loopback_libpq` tool, in `LOOPBACK_LIBPQ` |
| jq, psql and tmux | the pinned tools of those names (`jq`, `postgresql`, `tmux`) |

Its `legion.yaml` names no project, so the daemon's boot resolves no git, jj or gh, and the target declares none.
