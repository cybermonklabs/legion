# lib/live-rig.sh

The run a live proof on the daemon's rig (`startRig`, [`rig_live_test.go`](../../../../packages/daemon/internal/daemon/rig_live_test.go)) makes around its driver: the run [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh) makes, but with an Envoy listener, the NATS grants production renders, and the panes' model the proof asks for.
The listener is the release production pins, built from its own commit, unless the caller sets `LIVE_RIG_LISTENER=checkout` (below), which builds the checkout's own; `controller-inbound-rig.sh` and `controller-feeds.sh` set it.
[`live-rig-smoke.sh`](../live-rig-smoke.md#live-rig-smokesh), [`message-refused-rig.sh`](../message-refused-rig.md#message-refused-rigsh), [`goal-check-live.sh`](../goal-check-live.md), [`controller-inbound-rig.sh`](../controller-inbound-rig.md#controller-inbound-rigsh) and [`controller-feeds.sh`](../controller-feeds.md#controller-feedssh) make it.
It sources `lib/live-daemon-proof.sh`, for `begin`, `note`, `pass`, `refuse`, `fail`, `build_daemon_driver`, the two parts of its `prerequisites` that `live_daemon_proof` makes too (`require_test_pg_dsn` and `require_nats_server`), and `go_tests_passed`, which that file sources, and [`lib/process-tree.sh`](./process-tree.md#libprocess-treesh), for `marked_processes`, `stop_marked_processes` and `proc_describe`.

```sh
. "$root/scripts/e2e/lib/live-rig.sh"     # sourced, never run
live_rig_proof LABEL SLUG PATTERN EVIDENCE [EXPECT [MODEL]]    # the script's last command
```

The caller sets `set -euo pipefail` and `root`, the checkout, and calls `live_rig_proof` as its last command ([`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh) says why).

| argument | is |
| :--- | :--- |
| `LABEL` | the run's name in its last line: `live rig smoke` |
| `SLUG` | the name of the run's own directories under `TMPDIR` (or `/tmp` when unset): `legion-e2e-SLUG.<pid>.*` for scratch and `legion-e2e-SLUG-evidence.*` for evidence when `EVIDENCE` is empty |
| `PATTERN` | the driver's `-test.run`; the top-level test it names is the one `proof` reads |
| `EVIDENCE` | the evidence directory the script's own variable names (`LIVE_RIG_SMOKE_EVIDENCE_DIR`), or empty for a fresh one; kept and printed, it holds `transcript.log`, the driver's `proof.log`, `model.txt`, `listener.txt` (both pins, the image, where each commit was fetched from and the binary's build information), `listener-build.log` (every fetch and build of `pinned-listener`), `work-removal.log` (each removal attempt), `grants.json`, and what the driver writes beside `daemon.log`: the daemon's log, the nats-server's `nats.log` and each pane's log under `panes/` |
| `EXPECT` | `pass`, the default, holds that the driver exited 0 and printed the test's own `--- PASS` line; `fail` only that it ran the test |
| `MODEL` | the model the proof's panes take their turns from, `standin`, `gateway` or `either`, the default (`live_rig_model`) |

Each of its five checks, and `checkout-dispatch` where the run builds the checkout's Dispatch server (below), prints `== <check>`, what it observed and `ok <check> (<s>s)`, and the first that fails prints `FAIL <check>: <why>` and ends the run, with exit 2 for an input of the caller's and exit 1 otherwise.
`proof` is the one exception: its failure is printed, `teardown` still runs, and the run then exits 1, so a driver that failed is read for the processes it left too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `go`, `git`, `bun`, `awk` and `python3` on PATH; `LEGION_TEST_PG_DSN` set and on a loopback host (`require_test_pg_dsn`, exit 2 otherwise), with `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` unset first; the checkout's `node_modules`, which the driver packs the panes' two plugins through; an executable `LEGION_OMP_PATH` (exit 2 otherwise); `EXPECT` `pass` or `fail` (exit 2 otherwise); the model (`live_rig_model`), which it exports as `LEGION_E2E_RIG_MODEL` and writes to `model.txt`, with a gateway run's key file readable; and the nats-server `LEGION_E2E_NATS_BIN` names, or `nats_version`, the version `packages/envoy` pins, built into a directory of the run's own (`require_nats_server`); it notes `go version`, `$LEGION_OMP_PATH --version` and `nats-server --version` |
| `pinned-listener` | the five pins of `packages/daemon/internal/testenvoy/pinned.go` (`live_rig_pin`), each revision a full commit; each pinned commit fetched into a git repository of the run's own (`live_rig_fetch`) and checked out detached in a directory of its own; in the listener's tree, `bun install --frozen-lockfile --ignore-scripts --filter './' --filter './packages/contracts'` at its root and `bun run gen:go` in its `packages/contracts`, the image's order, which must leave its tracked files as they were, then `CGO_ENABLED=0 go build` of `./cmd/listener` in `packages/envoy`, stamped with its commit (`testenvoy.PinnedBuild`), each go command of a pinned tree with `GOWORK` unset; `listener.txt`; the binary's build information held to `vcs.revision=<PinnedRevision>` and `vcs.modified=false`, as `testenvoy.CheckPinned` holds the driver's listener, since Go reads `vcs.modified` from the tree's whole status, its untracked files among them; and `lib/live-rig-grants.go.txt` copied as `live-rig-grants.go` into the grants tree's `packages/envoy/infra` and run there for the machine `legion-rig`, with the flags of that tree's `packages/envoy/scripts/nats-server-stamp.sh` where it holds one, into `grants.json` with its `revision` added |
| `driver` | the daemon package's `-tags e2e` test binary (`build_daemon_driver`), or `LIVE_RIG_PREBUILT/driver` when supplied; `LEGION_E2E_RACE=1` requires either driver's build information to record the race detector in `driver-buildinfo.txt` |
| `proof` | the driver, with `-test.run PATTERN`, `-test.timeout` `LIVE_RIG_TEST_TIMEOUT` (`90m` when it is unset), and an environment that holds none of the caller's own Envoy, Dispatch, NATS or Oh My Pi session variables, since the run may be inside an agent's session; it fails when the pattern matched no test or the test skipped, and with `EXPECT` `pass` when the driver exited non-zero or printed no `--- PASS` line for the test (`go_tests_passed`) |
| `teardown` | after the driver exits, whatever its status: no process of the run is left (`live_rig_leftovers`); it waits up to 10 s for one the driver's cleanup has just signalled, and one still there then fails the check, each named, and is ended (`stop_marked_processes`), that sweep run with SIGHUP ignored (`live_rig_cleanup`'s comment in [`lib/live-rig.sh`](../../lib/live-rig.sh) says why) |

`LIVE_RIG_LISTENER`, `LIVE_RIG_DISPATCH` and `LIVE_RIG_GRANTS` choose where the listener, the scratch Dispatch server and the NATS grants come from.
`LIVE_RIG_LISTENER` is `pinned`, the default, or `checkout`, and `LIVE_RIG_DISPATCH` is unset or `checkout`; `prerequisites` refuses any other value with exit 2.
With either set to `checkout`, `prerequisites` also reads the checkout's revision, `HEAD` of `root`, or `LIVE_RIG_SOURCE_REVISION` for a source copy that holds no `.git`, and refuses with exit 2 a revision that is not a full commit.
With `LIVE_RIG_LISTENER=checkout`, the check `checkout-listener` takes the place of `pinned-listener`: it builds `./cmd/listener` of the checkout's `packages/envoy` (`live_rig_checkout_envoy`), or takes `LIVE_RIG_PREBUILT/envoy-listener`, and writes the revision and the binary's Go build information to `listener.txt`.
The grants still come from the pinned grants commit, or from `LIVE_RIG_PREBUILT/grants.json`, unless `LIVE_RIG_GRANTS=checkout` (below), and the driver, which gets `LIVE_RIG_LISTENER=checkout`, starts the checkout's binary as its listener.
With `LIVE_RIG_DISPATCH=checkout`, the check `checkout-dispatch` runs after it: it builds the checkout's `./cmd/dispatch` with `-tags testhooks`, or takes `LIVE_RIG_PREBUILT/dispatch`, and writes the same information to `dispatch.txt`.
The driver gets that binary as `LEGION_E2E_RIG_DISPATCH_BINARY`, starts it as the scratch Dispatch server of each test that asks for one, and writes its log to `dispatch.log` in the evidence directory.
In a checkout that holds `.git`, and for a prebuilt binary, each of the two checks fails when the binary's `vcs.revision` is not the checkout's revision.
`LIVE_RIG_GRANTS` is `pinned`, the default, or `checkout`; the listener's check refuses any other value with exit 2.
With `LIVE_RIG_GRANTS=checkout`, for a checkout whose Dispatch needs a right no released grants hold, that check renders the grants from the checkout's own revision instead of the pinned grants commit, and refuses with exit 2 when neither `LIVE_RIG_LISTENER` nor `LIVE_RIG_DISPATCH` is `checkout`, so no checkout revision was read.
The driver gets that revision as `LEGION_E2E_RIG_GRANTS_REVISION` and holds `grants.json` to it (`rigGrantsWant` in [`rig_grants_test.go`](../../../../packages/daemon/internal/daemon/rig_grants_test.go)); `controller-inbound-rig.sh` and `controller-feeds.sh` set it unless the caller does.
`LIVE_RIG_CHECKOUT_GIT` names the checkout whose git the pinned commits are fetched from, for a source copy with no git of its own, as the controls of `controller-inbound-rig.sh` and `controller-feeds.sh` run.

Once its transcript runs, the run exports `LEGION_E2E_RUN`, its work directory, so every program it execs after carries the run's mark ([`lib/process-tree.sh`](./process-tree.md#libprocess-treesh)'s `run_marks`): the driver and, through it, the listener, the nats-server and every pane.
The EXIT trap (`live_rig_cleanup`) ends every marked process still alive (`stop_marked_processes`) before attempting to remove the work directory.
The driver leaves its packed plugins, Oh My Pi home, pane state and JetStream store under that directory, which the wrapper names to it as `LEGION_E2E_RIG_WORK`; the driver refuses any other value, and without it owns and removes its own scratch.
If a long work path would prevent binding the worker socket, the driver instead owns a short state directory under `/tmp` and gives its removal a separate five-second budget.
The wrapper makes up to three removal attempts, logs them to `work-removal.log` and waits at most 20 seconds for a result.
If it cannot confirm removal, the warning names the directory that may remain.
This does not change the proof's status.
The trap prints the last line through [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh): `LABEL e2e: PASS in <n>s (evidence: <dir>)` only for a run that reached `run_end` and exited successfully, and `LABEL e2e: FAIL at <check> after <n>s (evidence: <dir>)` otherwise.
If that final sweep fails, it diagnoses the failure while the remaining cleanup still runs.
An otherwise passing run then prints `FAIL at process-sweep` and exits 1.
An existing non-zero status is preserved.
That sweep runs with SIGHUP ignored, for the reason `live_rig_cleanup`'s comment in [`lib/live-rig.sh`](../../lib/live-rig.sh) gives.

- `live_rig_model MODEL`

  prints the model a run of a proof that asks for MODEL takes, `standin` or `gateway`.
  `either` is the gateway when `LEGION_E2E_MODEL_KEY_FILE` or `LEGION_E2E_MODEL_KEY_COMMAND` is set, and the stand-in when neither is.
  It refuses with exit 2, the reason on stderr, a gateway run that names no base URL (`LEGION_E2E_MODEL_BASE_URL`, else `ANTHROPIC_BASE_URL`) or no key, a stand-in run that names a key, which nothing would read, and any MODEL but the three.
  `prerequisites` unsets both key variables for a stand-in run.

- `live_rig_fetch_source ROOT SHA`

  prints where the run fetches the commit SHA from: `checkout` when the git of ROOT, the checkout, holds it, else the public repository, `https://github.com/cybermonklabs/legion.git` (`live_rig_repository`).
  A hosted checkout is one commit deep, so there it is the public repository.

- `live_rig_fetch REPO ROOT SHA DIR`

  fetches SHA, one commit deep, into REPO, a git repository of the run's own, from where `live_rig_fetch_source` says, checks it out detached at DIR, a worktree of REPO, and prints that source.
  A fetch from the checkout names its git directory by path, so it only reads it, and asks protocol v2, whose upload-pack hands over a commit that no ref names.
  No credential helper runs and no prompt is shown, and REPO runs no background gc or maintenance, so no process of the run outlives the fetch.

- `live_rig_leftovers DIR`

  prints one `proc_describe` line for each process of the run under DIR still alive (`marked_processes`), nothing when none is, and fails with 2, saying why on stderr, when the machine's processes could not be read, which is never the same as none.

- `live_rig_pin NAME`

  prints the value `pinned.go` gives the constant NAME, read from its line of a const block.

`live_rig_render_grants`, `yes` as this file sets it, is `no` for a caller that sets it after sourcing this file and before `live_rig_proof`, as `live-rig-smoke.sh --leave-out grants` does: `pinned-listener` then writes no `grants.json` and still names its path to the driver, which refuses it.
Either way, `pinned-listener` first removes any `grants.json` an earlier run left in the evidence directory, and fails with `rm`'s reason where it cannot, so the driver reads this run's own or none.
