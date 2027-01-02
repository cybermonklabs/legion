# lib/proofs.bzl

The live proofs of `scripts/e2e` run as Bazel tests on inputs their targets declare.
`scripts/BUILD.bazel` calls `live_proofs()`.
The targets are named for the scripts (`child-adoption.sh` is `//scripts:child_adoption_test`).

```sh
bazel test //scripts:child_adoption_test
```

`daemon_proof_test` makes such a test of an entry script that ends in [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh)'s run.
By hand, that run builds the daemon package's `-tags e2e` test binary, a `nats-server` and loopbackhost with the host `go`, and reads the PostgreSQL that `LEGION_TEST_PG_DSN` names.
The target hands the script each of these instead, so the run builds nothing and reaches no network, and Bazel reuses a pass until one of its inputs changes:

| input | how the target hands it |
| :--- | :--- |
| the driver | `//packages/daemon/internal/daemon:rig_binary`, in `LEGION_E2E_DRIVER`; it is linked with an order of the API contract entries: those of `owner_order.txt` in the order `main` merged them, then the others by id (`packages/daemon/internal/daemon/owner_order.bzl`) |
| the broker | `nats-server` 2.15.4, the release `packages/envoy` pins (`//bazel/tools:nats_server_2_15_4`), in `LEGION_E2E_NATS_BIN` |
| the broker's address | `//packages/envoy/internal/testnats/cmd/loopbackhost`, in `LEGION_E2E_LOOPBACKHOST` |
| the Envoy commands its driver starts | Bazel's builds of the commands the proof declares, in testbuild's `LEGION_TEST_BUILD_*`; testbuild refuses any other command the driver starts |
| the database | a PostgreSQL server of the target's own, in `LEGION_TEST_PG_DSN`: the `postgres` service, or for the five parts of `owner-steps-client.sh` the `postgres_dispatch_daemon` service, which also holds Dispatch's migrated template and the daemon's, so their scratch Dispatch starts on a copy of the one, the driver clones the other, and the run migrates neither |
| the loopback guard's PostgreSQL client library | the `loopback_libpq` tool, in `LOOPBACK_LIBPQ` |
| jj | the pinned jj (the `jj` tool), which the daemon's boot requires |

`//bazel/sh:harness.sh` runs the script from a copy of the target's runfiles under `TEST_TMPDIR`.
A script that names that copy as `LEGION_E2E_REPO_ROOT` (`task-copies.sh`) names the test's own tree, which testbuild takes beside the declared commands; it refuses any other checkout.
The script still makes each of its own checks and prints its own PASS or FAIL line.

`DAEMON_PROOFS` lists the entry scripts whose proof needs the daemon, its broker and its database alone, each with its size: each boots the daemon over the fake runtime, with GitHub and every agent the driver's own stand-ins.
The size selects the deadline: `small` has 60 seconds, `medium` 280 seconds, and `large` 840 seconds.

`//scripts:proof_selection_test` reads each test of a `//go:build e2e` file of the daemon package, its two runtime packages and `packages/envoy/cmd/dispatch`, and each selection of one: a line of a script of `scripts/e2e`, or a string of a Bazel file or a Go test.
It fails when no selection runs a live test, when a Bazel target that `scripts/proof-selection.tsv` names stops selecting its test or composed workflow case, and when a `live_daemon_proof` call or a Bazel string names no test.
`scripts/proof-selection.tsv` gives each live test that nothing runs, and each selection that names no test, with the reason.

`fixture_proof_test` makes Bazel tests for an entry script on its committed fixtures, with its judges and `jq`.
`//scripts:consumer_lag_judge_fixtures_suite` runs the judge fixtures across five small tests and the sampler and window checks in a sixth.
Each test has a 60-second deadline.
Running `consumer-lag-judge-fixtures.sh` by hand with no arguments runs every check.

`live_proofs()` makes the medium `//scripts:composed_workflows_test`, which runs `--cases readers,upgrade`.
A proof that uses the checkout's Dispatch CLI (`cli = True`) takes its script's arguments in `args`.
Its `part`, as each part of `owner-steps-client.sh` has, is the script's first argument, before `args`.
For the `upgrade` case, `composed_upgrade` (`lib/composed-upgrade.bzl`) builds each pinned writer from its release's source and the candidate's client tree, legion and legiond.
The candidate numbers its contract entries in the order of `owner_order.txt`, which holds main's whole merge order up to the newest writer, so the writers and the candidate number those entries alike.
The target runs only on x86_64, where the `omp` tool runs.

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
