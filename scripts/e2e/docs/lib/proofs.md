# lib/proofs.bzl

The live proofs of `scripts/e2e` as Bazel tests: each entry script runs whole, as it runs by hand, on inputs its target declares.
`scripts/BUILD.bazel` calls `live_proofs()`, which declares one test in `//scripts` for each entry script the file lists, named for the script (`conflict-retro.sh` is `//scripts:conflict_retro_test`).

The live Oh My Pi tests install the release archives built by `//packages/pi-envoy:live_plugin` and `//packages/pi-legion:live_plugin`. Each package runs `pack-plugin.sh` once as a Bazel action. Manual runs use the same script from the checkout.

The first-message tests start the checkout's listener so it can authenticate Dispatch. `live-rig-smoke` and `message-refused-rig` use the Linux amd64 listener from `legion-envoy-v36.7.0`. When the production pin changes, update the archive digest in `MODULE.bazel` from GitHub's release metadata and the extracted binary's SHA-256 in `testenvoy/pinned.go`.

All fourteen use `scripts/e2e/testdata/live-rig-grants.json`. To refresh it, copy `scripts/e2e/lib/live-rig-grants.go` into `packages/envoy/infra` at `testenvoy.PinnedGrantsRevision`. In that directory run `GOWORK=off go run -mod=mod ./live-rig-grants.go legion-rig` and add the full revision as the top-level `revision` field. The driver checks that revision before starting NATS.

```sh
bazel test //scripts:conflict_retro_test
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
| jj | the pinned jj (the `jj` tool), which the daemon's boot requires |

`//bazel/sh:harness.sh` runs the script from a copy of the target's runfiles under `TEST_TMPDIR`.
A script that names that copy as `LEGION_E2E_REPO_ROOT` (`left-issue-reads.sh`, `task-copies.sh`) names the test's own tree, which testbuild takes beside the declared commands; it refuses any other checkout.
The script still makes each of its own checks and prints its own PASS or FAIL line.

`DAEMON_PROOFS` lists the entry scripts whose proof needs the daemon, its broker and its database alone, each with its size: each boots the daemon over the fake runtime, with GitHub and every agent the driver's own stand-ins.
A proof is `medium`, under a 280-second deadline, unless its uncached run on the build cluster took over 120 seconds; then it is `large`, under 840 seconds.

`CLI_PROOFS` lists the entry scripts whose driver also runs a program of the checkout under bun: the `dispatch` command, as a person or a session runs it, and for some a driver of a plugin's own code (`handoff-records.sh`'s `completion-head.ts`, `register-gate-basis.sh`'s driver of the legion tool, `forward-count-control.sh`'s count).
Such a target names the `source_tree` and `bun_checkout` tools, and `//bazel/sh:checkout.sh` runs the script from the tree of its declared files that with-tools.sh copies under `TEST_TMPDIR`, with the declared Bun install published into it; its data names the CLI's sources and what else each driver runs.
A driver that runs the operator's `legion` is handed Bazel's build of it in `LEGION_E2E_LEGION_BINARY` (`legion = True`).
Each is `medium`, as no uncached run of one on the build cluster took over 120 seconds.

`fixture_proof_test` makes a test of an entry script that judges committed fixtures (`consumer-lag-judge-fixtures.sh`, `trees-in-flight-judge-fixtures.sh`): the judges it runs and its directory of `scripts/e2e/testdata`, with `jq`.
