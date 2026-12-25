# stale-plugin-background-controls.sh

- `stale-plugin-background-controls.sh`

  the negative controls of [`stale-plugin-background.sh`](./stale-plugin-background.md#stale-plugin-backgroundsh): its main run, made once for each of ten arms, or for each arm `--arm` names, over a fixed side that lacks one part of the fix, must fail at the check that part holds, and at no check before it.
  Needs what `stale-plugin-background.sh` needs: an Oh My Pi (`LEGION_OMP_PATH`), a loopback PostgreSQL (`LEGION_TEST_PG_DSN`), `go`, `git`, `jj` 0.38 or later, `bun` with this checkout's `node_modules`, `tmux`, `tar`, `jq`, `awk`, `python3` and `sha256sum`

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/stale-plugin-background-controls.sh     # → "stale plugin background controls e2e: PASS (unfixed bites m-sweep bites … d-generation bites) in <n>s", exit 0
bash scripts/e2e/stale-plugin-background-controls.sh --old-commit <rev>   # exactly this old side, for every arm
bash scripts/e2e/stale-plugin-background-controls.sh --arm m-wake --arm d-bypass   # those two arms alone
```

The main run of `stale-plugin-background.sh` holds that an automatic plugin-contract refresh waits for the background work a worker's process reported, that the project controller keeps its immediate refresh, and that an old plugin is served its re-registration, its ready and its activity reports while its refresh waits.
Each arm here takes one part of that away and runs the main run (`--part main`) over the fixed side it gives.
An arm bites when its run fails at the check named for it below and every check the driver runs before that one passed.
A run that passes, that fails at another check, whose race is void, or that ends before its first check is no control.
For `m-wake`, `m-final` and `unfixed`, the expected first failure must also have a complete interruption witness of that check: the driver observed the original child end without its marker before failure and teardown, child R at R's wake, and at the boot the child of the claim the boot relaunched.
A generation move alone, a child still running, a completed marker or a read error is no control.
For `d-generation`, the expected failure must also carry H's row, read after the old generation's report, at H's current generation with no running work; the answer 204 alone is no control.
These arms test background-work survival and the service an old plugin receives while its refresh waits.
The unit mutants remove the same parts from production code, and the unit tests must fail each mutant.

Before the first arm the script selects the same pre-repair baseline as the main script through [`lib/stale-plugin-baseline.sh`](./lib/stale-plugin-baseline.md#libstale-plugin-baselinesh).
With `--old-commit <rev>` it takes exactly that old side instead, refused as the main script's own `--old-commit` is: an unknown revision, `HEAD` itself, an equal contract, a contract below 48, a commit that already holds the repair's contract entry or one `HEAD`'s history does not hold; an empty value or any other argument but `--arm` is refused with exit 2 before anything runs.
A head built on a merge train's base names that base: `main` takes the train's groups as squash commits, so such a head's merge base with `main` predates them, and the unfixed tree would take in the groups' contract entries as well as the repair's.
It validates both numeric contracts and both stamps before any build.
It takes the selected tree into its own directory once and builds the driver once, with `HEAD`'s stamp, and every arm's run takes both: `--old-commit <baseline> --old-tree <dir>` and `STALE_PLUGIN_BACKGROUND_DRIVER`.
So the old side is built and packed in that one tree, at one path, and every arm after the first finds Go's build cache and `node_modules` there; each arm builds its own fixed side alone.

Each `--arm <arm>` names one arm of the table below, and the run makes only the arms named, in the table's order, so the arms can run at once, each as a run of its own, in separate external build Jobs; with no `--arm` it makes every arm.
An `--arm` that names no arm of the table, one named twice or one with an empty value is refused with exit 2 before anything runs.
Whichever arms run, the `inputs` check checks every arm's control patch, and the old tree and the driver are built as for every arm.

It runs by hand from a checkout with what the main script needs, or in an external build Job.
It runs on a Linux host: the main script builds each side's `legion` for this host's linux target and runs it.
Give a run of every arm 280 minutes: 1.5 times the expected container runtime of a passing run of the first command above, rounded up to the next five minutes; a run of fewer arms takes less.
The reference run took 10,409 seconds of container runtime (173 minutes 29 seconds) over ten passing arms, with a script runtime of 10,291 seconds; the budget uses the whole container runtime.
The reference run seeded no worker L; L, the limit case's role, adds one launch to the old daemon's boot wave of each arm, a minute at one wake a minute, so the expected runtime is 11,009 seconds.
1.5 times 11,009 seconds is 16,513.5 seconds, 275.2 minutes, rounded up to 280.
An arm must fail at its own check, not at a timeout; an arm that runs to the main run's own 80-minute deadline is itself no control.

## The arms

The arms run in this order.

| arm | its fixed side | must fail at |
| :--- | :--- | :--- |
| `unfixed` | the selected pre-repair tree with only the contract entries `HEAD` adds (`--fixed-tree`, below): the code from before the fix at `HEAD`'s contract | `boot-hold`: no hold line is written, and the claim that takes the free credit at boot, B, the first claim the boot pass reads in the store's token order, is relaunched at once, its child B0 observed ended before its marker, with the interruption witness below |
| `m-sweep` | the lane's decision (`supervise.Machine.refreshPlugin`) reads no replacement hold and holds a stale claim for its turn alone, as before the fix; the re-registration's hold and the wake's recheck are kept | `boot-hold`: no hold line with `trigger=boot` is written, and the claim that takes the free credit is relaunched at once, where no wake's recheck reaches it |
| `m-register` | a stale re-registration (`staleRegistration` from `reregister`) reads no hold and is refused and relaunched as before the fix; the wake that relaunch parks still reads the hold | `host-register`: the old bundles' re-registration is answered 409, and the host exits with status 1 |
| `m-wake` | a parked wake's recheck (`staleReplacementOverturned`) overturns a replacement for a current contract or a turn alone, and reads no activity | `race-child-alive`: R's parked wake replaces R, and the original child R is observed ended before its marker and before teardown, with the interruption witness below |
| `m-final` | `staleReplacementOverturned` returns false, so nothing overturns a parked replacement at its wake's turn; the lane's decision and the re-registration's hold are kept | `race-child-alive`, with the same observed interruption and witness as `m-wake` |
| `m-resume` | no refresh owed after a hold is raised: the activity route raises no refresh after a settled report (`api.Options.RaiseStaleRefresh`'s call in `api/activity.go` removed), and the lane's decision relaunches nothing for a claim whose machine once held its replacement (`heldOnce`, a `sync.Map` the change adds to `supervise/plugin.go`), so neither the turn-end retry, the sweep nor the boot pass raises it | `paced-take`: D, held at the boot, is never relaunched after D0's marker |
| `m-controller` | step 1 of the hold rule, the controller's own claim, is removed from `supervise.claimHold`, which `supervise.ReplacementHold` and the machine's read of it both begin with, so the project controller is held as a worker is | `controller-relaunch`: the controller, in its turn at the fixed daemon's boot, is held for that turn and not relaunched at once |
| `d-activity` | `claims/activity` (`api/activity.go`) refuses a stale claim again, with the claim routes' 409 (`api.server.refuseIfStaleClaim`) | `host-activity`: the host's report, sent while H is idle, is refused 409 |
| `d-bypass` | `api.server.staleClaim` answers that no claim is stale, so every route serves an old client; the machine's own reading of `supervise.StaleRefusesCalls` is kept | `host-grant-refused`: the grant `request_backward_move` asks for is minted |
| `d-generation` | `claims/activity` also takes a secret the claim was issued at an earlier launch, and writes that report onto the launch the claim records now; the daemon keeps each secret's hash beside the generation it was issued at, in its memory (`issuedSecrets` and `rememberSecret`, which `register` calls, and `authenticatedEarlier`, all added to `api/claims.go` with the `sync` import they need, and tried by the route in `api/activity.go` where the claim's own secret does not match) | `host-old-generation`: the old bundle's zero-work report, sent with the secret of H's old launch, is answered 204, and H's row, read after that answer, holds no running work at its new launch, which the fail line's `row-after-old-report` fields show |

Why the checks before each arm's own still pass:

- `d-activity`'s refusal reads `staleClaim`, which serves a claim in a turn.
  Each report a check reads before the host part is sent while its claim works: the turn-end reports of the job-result turns of `paced-take`, `paced-park` and `w-refresh-once`, which end with nothing running, and in `race` the report of the held race turn, so `race-report` passes.
  A report that a 5 s reading sends between a child's end and its job-result turn can be refused, and no check reads it.

- `d-generation` takes only a secret this daemon issued at an earlier launch than the claim's current one.
  The secret H's re-registration replaced was issued at H's same generation, since a re-registration moves no generation (`supervise/table.go`'s `reregister`), and the panes' own secrets were issued by the old daemon, so `host-fences` still answers each of them 403.

- `m-final` and `m-wake` change only the turn of a parked wake.
  At boot W, R, D and H are held by the lane's decision, which parks no wake, and the race counts only where R read idle before its wake's due time, so `race` and `race-report` run as on the fixed side.

- `m-resume` changes nothing before a held claim's refresh is owed: the boot's holds, the controller's immediate relaunch and M's unreported hold are the fixed side's.

## The unfixed tree

The script fetches the history of `HEAD` and of `main` with no blobs, as the main script does, and uses their shared selector, or the revision `--old-commit` names, which must not hold the repair's contract entry yet and must be one `HEAD`'s history holds.
The selector keeps a distinct supported lower-contract merge base only when it precedes the repair.
Otherwise the baseline is the first parent of the stale-plugin-drain entry's introduction on main's first-parent history held by `HEAD`, not the entry's parent on its feature branch and not a later unrelated contract's parent.
The script takes the selected commit's tree with `git archive` into its own directory under `TMPDIR`, and copies in from `HEAD` each daemon API contract entry `HEAD` adds over that baseline, `packages/daemon/internal/api/contract_<id>_<slug>.go`, with its fixture `packages/contracts/fixtures/daemon-api/contracts/<id>_<slug>.json`.
An entry with no fixture at `HEAD`, no entry at all or a failed Git diff fails the `history` check.
The script reads the Git diff of the entries `HEAD` adds into a variable before its loop reads it, since a loop fed by a process substitution never sees that command fail.
The shared old tree and the unfixed tree use that same selected SHA; no arm selects its own baseline.
The tree then speaks `HEAD`'s contract (`scripts/daemon-contract.sh` counts the fixtures, and `HEAD`'s stamp names the entries), so the old plugin is stale on it, with the code from before the fix.
The main script builds and packs it as it stands (`--fixed-tree`), with `HEAD`'s stamp, which numbers `HEAD`'s entries, and the script removes it once the arm has run.

## The control patches

Every other arm's fixed side is `HEAD` with the arm's one change applied: its control patch, `scripts/e2e/lib/stale-plugin-control-<arm>.patch`, a unified diff of the repository in `git diff`'s form, of files under `packages/daemon/` alone, renaming and copying none.
The main script applies it with `git apply` to its `git archive` of `HEAD` (`--control-patch`), and refuses the run with exit 2, naming the patch and git's words, where it does not apply cleanly.
A patch touches each file its change needs: `m-resume` and `d-generation` touch two, and every other arm one.
Each changed block is marked by a comment that opens `// Control arm <arm>:`, an import's trailing comment among them, and so is each declaration a change adds (the table names each).
The `inputs` check refuses the run with exit 2 before anything is built, naming the patch and why, where a patch breaks that rule, which [`lib/stale-plugin-control-patch.sh`](./lib/stale-plugin-control-patch.md#libstale-plugin-control-patchsh) holds for this script and the main script both (the fixed side's plugins are packed from the checkout, not from the patched tree, so a hunk anywhere else would never reach the run), and where it does not apply cleanly to `HEAD`'s tree, read into an index of the run's own (`git apply --cached --check`), so the checkout's own index and working tree are neither read nor written.
A patch that does not apply was made against code `HEAD` has since moved, so the arm cannot be built as its one change.
The remedy is to make the patch again: in a checkout of `HEAD`, make the arm's change as the table above names it, at the points the old patch's `Control arm <arm>:` comments mark, then `git diff -- packages/daemon > scripts/e2e/lib/stale-plugin-control-<arm>.patch`.
The diff is of the daemon alone, so the patch being written is never part of it.

## How an arm is judged

Each arm's run is given its own evidence directory, which the script empties first, and the driver's `main/checks.txt` there holds one line `check <name>: pass|fail|void <detail>` for each check it ran.
The script reads the order the driver runs its checks in from `TestStalePluginBackgroundLive`'s `r.step` calls (`internal/daemon/stale_plugin_background_live_test.go`) and keeps no copy of it; the `inputs` check fails where an arm names a check the driver does not run.
An arm bites when `checks.txt` holds a pass line for each check before the arm's own, in that order, and the arm's own fail line as its last.
When the expected check is `race-child-alive`, and for `unfixed` at `boot-hold`, it must also accept `interrupted-work.jsonl` from that same `main/` evidence directory under the contract below, naming that check.
`m-sweep` fails at `boot-hold` too and needs no witness: its fixed side posts every held claim with no credit, so the claim whose machine asks the refresh gate first takes the free credit, and that can be M, which has no child.
For `d-generation`, the fail line's detail must hold the driver's field form `row-after-old-report answered=<status> current=<generation> generation=<generation> state=<state> running=false`, followed by the report's time and kinds, with the row's generation equal to the current one.
The route answers 204 for a report it drops as for one it writes, so the answer alone shows nothing of the row.
It prints `arm <arm>: bites at <check> in <n>s: <detail>`, `arm <arm>: no control in <n>s: <why>`, or `arm <arm>: void in <n>s: <line>` for a race the pacing did not give, and every arm runs whatever the others gave.
A run the main script refuses (exit 2, before its first check) ends this run at that arm with exit 2, since every later arm would be refused the same way.

Exit 0 is every arm the run made biting.
Exit 2 is an input refused, here or by the main script, or one or more void arms and none that is no control.
Exit 1 is every other failure, an arm that is no control among them.
The last line is `stale plugin background controls e2e: PASS (<arm> bites …) in <n>s (evidence: <dir>)`, or `FAIL at <check> (…)`, printed through [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh).

### The interruption witness

`interrupted-work.jsonl` must contain exactly one JSON object.
It names the check whose failure follows: `race-child-alive` for child R at R's wake, pinned before the wake, or `boot-hold` for the child of a claim the boot relaunched, pinned before the fixed daemon's boot.
The Go driver writes it only after observing the pinned original child ended and its marker read returned ENOENT, before calling the named failure that starts cleanup.
It neither ends the child nor creates its flag to get that observation.
The [driver's decision table](./stale-plugin-background.md#unexpected-generation-at-the-final-wake) distinguishes observed termination from read errors and completion.

| field | required value |
| :--- | :--- |
| `check` | string `"race-child-alive"` for `m-wake` and `m-final`, `"boot-hold"` for `unfixed` |
| `child` | string `"R"` for `race-child-alive`; for `boot-hold` any non-empty string, the name of the relaunched claim's child (`"B0"` where the boot relaunches B) |
| `pid` | positive integer, original child's PID captured before the wake or the fixed daemon's boot |
| `startTicks` | positive integer, original child's birth identity captured before the wake or the fixed daemon's boot |
| `fromGeneration` | positive integer, the claim's generation before the move |
| `toGeneration` | integer greater than `fromGeneration` |
| `observedAt` | non-empty string, time of the end and marker observation |
| `childEnded` | boolean `true` |
| `markerAbsent` | boolean `true` |

The shell reader checks every required field and type, not the failure's prose.
It rejects missing, empty or unreadable files, invalid JSON, multiple records, missing fields, a witness of another check, wrong names or types, non-positive identities, a generation that did not advance, a live child and a present marker.
There is no self-certified teardown field: the driver's observation and write must precede its failure call.
An error during the bounded observation never authorizes a witness; a later valid end observation may.
Every other arm needs no interruption witness.
The Go writer test compares its actual output with `scripts/e2e/lib/stale-plugin-interruption.fixture.json`, the `race-child-alive` record, and with that record's `check` and `child` replaced by `"boot-hold"` and `"B0"`.
`TestObservedChildEndNeverCreditsAReadFailure` exercises capture and end observations with fake file reads.
Both Go regression tests run from untagged `stale_plugin_interruption_test.go` in the normal `daemon_test` target.
The real process-lifecycle adapter uses the `e2e` build tag.

## The evidence

`STALE_PLUGIN_BACKGROUND_CONTROLS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps `stale-plugin-background-controls.log`, this run's transcript, and one directory for each arm it makes.
The arm's directory is the main script's `STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR` for its run, so it holds that script's evidence ([`stale-plugin-background.md`](./stale-plugin-background.md#stale-plugin-backgroundsh), "What stands in, and the evidence"), its `bindings.txt` naming the fixed side's tree or control patch among it, and `output.log`, all the main script printed.
The old tree, the driver and the unfixed tree are made in a directory of the run's own under `TMPDIR`, which the script removes on any exit; the evidence directory is kept.
