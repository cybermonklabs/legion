# stale-plugin-background-limit-controls.sh

- `stale-plugin-background-limit-controls.sh`

  the negative controls of the limit case of [`stale-plugin-background.sh`](./stale-plugin-background.md#the-limit-case): its main run, made once for each of three arms, or for each arm `--arm` names, over a fixed side that lacks one part of the telling of a held refresh, must fail at the check that part holds, and at no check before it.
  Needs what `stale-plugin-background.sh` needs: an Oh My Pi (`LEGION_OMP_PATH`), a loopback PostgreSQL (`LEGION_TEST_PG_DSN`), `go`, `git`, `jj` 0.38 or later, `bun` with this checkout's `node_modules`, `tmux`, `tar`, `jq`, `awk`, `python3` and `sha256sum`

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/stale-plugin-background-limit-controls.sh     # → "stale plugin background limit controls e2e: PASS (m-limit-silent bites m-limit-kill bites m-limit-repeat bites) in <n>s", exit 0
bash scripts/e2e/stale-plugin-background-limit-controls.sh --old-commit <rev>   # exactly this old side, for every arm
bash scripts/e2e/stale-plugin-background-limit-controls.sh --arm m-limit-kill   # that arm alone
```

The main run of `stale-plugin-background.sh` ends with its limit case: a stale-plugin refresh held past `worker_background_hours` tells the held role's owner once for the hold and once more for a waiting task that no telling named, once it has waited past the limit, and the held work goes on.
Each arm here takes one part of that away and runs the main run (`--part main`) over the fixed side it gives.
An arm bites when its run fails at the check named for it below and every check the driver runs before that one passed.
A run that passes, that fails at another check, that is void, or that ends before its first check is no control.
For `m-limit-kill`, the expected first failure must also have a complete limit witness: the driver observed the original child L0 end without its marker before failure and teardown.
A generation move alone, a child still running, a completed marker or a read error is no control.
The arms of the rest of the main run are [`stale-plugin-background-controls.sh`](./stale-plugin-background-controls.md#stale-plugin-background-controlssh)'s; these three, which hold the limit case's checks, are a script of their own, so that a run of every arm of each script has a budget of its own by the 1.5 times rule below (280 minutes for those ten arms, 175 for these three) rather than one of 455 minutes, and with `--arm` each arm of either script can run as an external build Job of its own, so the controls can take the time of their longest arm rather than of all of them.
The unit tests of the telling hold the other mutants of it, each in the focused test that fails it.

Before the first arm the script selects the same pre-repair baseline as the main script through [`lib/stale-plugin-baseline.sh`](./lib/stale-plugin-baseline.md#libstale-plugin-baselinesh).
To select it, the script first fetches the history of `HEAD` and of `main` with no blobs (`fetch_head_and_main` of [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)), since the selection and both stamps read both.
With `--old-commit <rev>` it takes exactly that old side instead, refused as the main script's own `--old-commit` is: an unknown revision, `HEAD` itself, an equal contract, a contract below 48, a commit that already holds the repair's contract entry or one `HEAD`'s history does not hold; an empty value or any other argument but `--arm` is refused with exit 2 before anything runs.
It validates both numeric contracts and both stamps before any build.
It takes the selected tree into its own directory once and builds the driver once, with `HEAD`'s stamp, and every arm's run takes both: `--old-commit <baseline> --old-tree <dir>` and `STALE_PLUGIN_BACKGROUND_DRIVER`.
So the old side is built and packed in that one tree, at one path, and every arm after the first finds Go's build cache and `node_modules` there; each arm builds its own fixed side alone.
The script's own directory is under `TMPDIR`, and the script removes it, the old tree and the driver with it, on any exit.

Each `--arm <arm>` names one arm of the table below, and the run makes only the arms named, in the table's order, so the arms can run at once, each as a run of its own, in separate external build Jobs; with no `--arm` it makes every arm.
An `--arm` that names no arm of the table, one named twice or one with an empty value is refused with exit 2 before anything runs.
Whichever arms run, the `inputs` check checks every arm's control patch, and the old tree and the driver are built as for every arm.

It runs by hand from a checkout with what the main script needs, or in an external build Job.
It runs on a Linux host, since the main script builds and runs the daemon's linux target, and its driver reads the panes' children under `/proc`.
Give a run of every arm 175 minutes: 1.5 times the measured container runtime of a passing run of the first command above, rounded up to the next five minutes; a run of fewer arms takes less.
The passing job of run 49702646624, every arm biting at its own check, took 6,898 seconds, and 1.5 times 6,898 seconds is 10,347 seconds, 172.45 minutes, rounded up to 175.
An arm must fail at its own check, not at a timeout; an arm that runs to the main run's own 80-minute deadline is itself no control.

## The arms

The arms run in this order.

| arm | its fixed side | must fail at |
| :--- | :--- | :--- |
| `m-limit-silent` | the teller builds each telling and queues none: the decision in `internal/daemon`'s `refreshHeld` returns no notice where it returned the telling, so the hold's start is still kept and nothing is told | `limit-told`: no `refresh-held` telling reaches L's owner or B's |
| `m-limit-kill` | a hold that has stood past `worker_background_hours` since its launch was first held lets the replacement through in place of the telling: `supervise.Machine.holdsReplacement` answers no hold for it, keeping each launch's first hold in memory (`limitHeldSince`, a `sync.Map` the change adds to `supervise/plugin.go` with the `sync` and `time` imports it needs) and reading the limit from `supervise.Deps.RefreshHeldLimit`, a field the change adds and `internal/daemon`'s `openSupervision` sets to `worker_background_hours`, so the next sweep's post or the parked wake's recheck replaces L | `limit-child-alive`: L is relaunched after the limit, and the original child L0 is observed ended before its marker and before teardown, with the limit witness below |
| `m-limit-repeat` | a hold past its limit is told at every decision and every sweep: `internal/daemon`'s `heldRefreshDue` answers a mark of its own for each call (the hold's mark and the moment) wherever the hold has stood past the limit, whether it was told or not | `limit-told-once`: L's owner is told more than once over two pass lines |

Why the checks before each arm's own still pass:

- No arm changes what the daemon does before a hold has stood past the limit: each change acts only past the limit, or on a telling, which is due only past it.
  Every hold of W, R, D, H, I and M ends before the limit, and a run in which a wait on pass lines before the limit case ends past it is void.

- `m-limit-silent` and `m-limit-repeat` leave the hold itself and L's replacement alone, so `limit-child-alive` passes.
  `m-limit-repeat` tells L and B their first tellings as the fixed side does, B's before its later task is queued, so `limit-told` passes too.

- `m-limit-kill` replaces B past the limit as well; `limit-child-alive` reads L alone.

## The control patches

Every arm's fixed side is `HEAD` with the arm's one change applied: its control patch, `scripts/e2e/lib/stale-plugin-control-<arm>.patch`, a unified diff of the repository in `git diff`'s form, of files under `packages/daemon/` alone, renaming and copying none.
The main script applies it with `git apply` to its `git archive` of `HEAD` (`--control-patch`), and refuses the run with exit 2, naming the patch and git's words, where it does not apply cleanly.
A patch touches each file its change needs: `m-limit-kill` touches three, and every other arm one.
Each changed block, each declaration a patch adds and each import's trailing comment is marked by a comment that opens `// Control arm <arm>:`.
The `inputs` check refuses the run with exit 2 before anything is built, naming the patch and why, where a patch breaks the rule [`lib/stale-plugin-control-patch.sh`](./lib/stale-plugin-control-patch.md#libstale-plugin-control-patchsh) holds it to, and where it does not apply cleanly to `HEAD`'s tree, read into an index of the run's own (`git apply --cached --check`), so the checkout's own index and working tree are neither read nor written.
A patch that does not apply was made against code `HEAD` has since moved, so the arm cannot be built as its one change.
The remedy is to make the patch again: in a checkout of `HEAD`, make the arm's change as the table above names it, at the points the old patch's `Control arm <arm>:` comments mark, then `git diff -- packages/daemon > scripts/e2e/lib/stale-plugin-control-<arm>.patch`.
The diff is of the daemon alone, so the patch being written is never part of it.

## How an arm is judged

Each arm's run is given its own evidence directory, which the script empties first, and the driver's `main/checks.txt` there holds one line `check <name>: pass|fail|void <detail>` for each check it ran.
The script reads the order the driver runs its checks in from `TestStalePluginBackgroundLive`'s `r.step` calls (`internal/daemon/stale_plugin_background_live_test.go`) and keeps no copy of it; the `inputs` check fails where an arm names a check the driver does not run.
An arm bites when `checks.txt` holds a pass line for each check before the arm's own, in that order, and the arm's own fail line as its last.
When the expected check is `limit-child-alive`, it must also accept `limit-interrupted-work.jsonl` from that same `main/` evidence directory under the contract below.
When it is `limit-told` or `limit-told-once`, it must also read the driver's `tellings.jsonl` there, which records each `refresh-held` telling the driver read with the worker it tells of: `limit-told` bites only where no telling of L is recorded (no file is none), and `limit-told-once` only where two or more are.
So a failure of the check's own harness, such as too few pass lines in its wait, is no control.
A record it cannot read is no bite.
It prints `arm <arm>: bites at <check> in <n>s: <detail>`, `arm <arm>: no control in <n>s: <why>`, or `arm <arm>: void in <n>s: <line>` for a void run, and every arm runs whatever the others gave.
A run the main script refuses (exit 2, before its first check) ends this run at that arm with exit 2, since every later arm would be refused the same way.

Exit 0 is every arm the run made biting.
Exit 2 is an input refused, here or by the main script, or one or more void arms and none that is no control.
Exit 1 is every other failure, an arm that is no control among them.
The last line is `stale plugin background limit controls e2e: PASS (<arm> bites …) in <n>s (evidence: <dir>)`, or `FAIL at <check> (…)`, printed through [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh).

### The limit witness

`limit-interrupted-work.jsonl` must contain exactly one JSON object.
The Go driver (`writeLimitWitness`) writes it only after observing the original child L0, pinned before the fixed daemon's boot, ended and its marker read returned ENOENT, with L's generation moved, before calling the named failure that starts cleanup.
It neither ends the child nor creates its flag to get that observation, and it reads the pinned child as the [interruption witness](./stale-plugin-background-controls.md#the-interruption-witness) of `m-wake` does, whose file and fields it leaves alone.

| field | required value |
| :--- | :--- |
| `check` | string `"limit-child-alive"` |
| `child` | string `"L0"` |
| `pid` | positive integer, L0's PID pinned before the fixed boot |
| `startTicks` | positive integer, L0's birth identity pinned before the fixed boot |
| `fromGeneration` | positive integer, L's generation at the fixed boot |
| `toGeneration` | integer greater than `fromGeneration` |
| `observedAt` | non-empty string, time of the end and marker observation |
| `childEnded` | boolean `true` |
| `markerAbsent` | boolean `true` |

The shell reader, `valid_limit_witness`, checks every required field and type, not the failure's prose.
It rejects missing, empty or unreadable files, invalid JSON, multiple records, missing fields, wrong names or types, non-positive identities, a generation that did not advance, a live child, a present marker, and the `m-wake` witness's file in its place.

## The evidence

`STALE_PLUGIN_BACKGROUND_LIMIT_CONTROLS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps `stale-plugin-background-limit-controls.log`, this run's transcript, and one directory for each arm it makes.
The arm's directory is the main script's `STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR` for its run, so it holds that script's evidence ([`stale-plugin-background.md`](./stale-plugin-background.md#what-stands-in-and-the-evidence)), its `bindings.txt` naming the fixed side's control patch among it, and `output.log`, all the main script printed.
