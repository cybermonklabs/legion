# dispatch-identifier-refusals-merge-bot-runtime.sh

- `dispatch-identifier-refusals-merge-bot-runtime.sh`

  when GitHub refuses a squash merge or fails a stack merge with a reason that holds a lone carriage return, the merge bot of the head `H` keeps the same records as the merge bot of the main control `B` and sends GitHub and the merge-window worker the same requests, except that `H` stores each lone CR as a line feed:
  the run drives `TestMergeBotStagingRuntime/land/refused-squash` and `TestMergeBotStagingRuntime/land/failed-stack` (`packages/envoy/cmd/dispatch/merge_bot_runtime_test.go`) twice against a Dispatch server built from `B` and twice against one built from `H`, then compares those four runs with `TestMergeBotRuntimeBToHComparison` (`packages/envoy/cmd/dispatch/merge_bot_runtime_compare_e2e_test.go`, build tag `e2e`), then runs the existing merge bot runtime cases on `H`

```sh
DISPATCH_TEST_DATABASE_URL=postgres://<user>@<host>:<port>/<database>?sslmode=disable \
  bash scripts/e2e/dispatch-identifier-refusals-merge-bot-runtime.sh \
  --base-commit <40-hex> --base-root <checkout of that commit> --out <absent or empty directory>
# → "RUNTIME_RUNS_DONE rc=0", exit 0
```

`H` is the checkout that holds the script.
The run installs its packages (`bun install --frozen-lockfile`), builds `B`'s `./cmd/dispatch` from `--base-root` with `-tags testhooks`, as every launcher of a Dispatch server for a test builds it, and `B`'s commit stamped (`-X main.buildCommit`), runs `go vet` on `H`'s `./cmd/dispatch` with and without the `e2e` tag, and builds that package's test binary twice, once with the tag.
The test binaries run each case on `H`'s server unless `MERGE_BOT_RUNTIME_SERVER_BIN` names `B`'s.
The builds go to a work directory under `TMPDIR`, which the run removes on any exit.

Each item below names an input, then what it means.
All four are required, and the run refuses a missing or malformed one before it builds anything.

- `--base-commit`

  `B`'s commit in 40 lower-case hex characters: the commit of `main` that `H` incorporates.
  `B`'s server is stamped with it, and each run on `B` names it (`MERGE_BOT_RUNTIME_SERVER_COMMIT`)

- `--base-root`

  a checkout whose `HEAD` is `--base-commit`, which the run builds `B`'s server from.
  A CI checkout is shallow and holds no commit but its own head, so `B` comes from a checkout of its own

- `--out`

  a directory that is absent or empty, since the comparison reads every run's files under it.
  Each go test writes its outputs there (`TEST_UNDECLARED_OUTPUTS_DIR`): each runtime run under `runs/<B|H>/<1|2>/`, the comparison's result of each case and pair under `compare/`, and the existing cases under `existing/`

- `DISPATCH_TEST_DATABASE_URL`, in the environment, since a URL can hold a password

  a PostgreSQL 18 server with pgvector, btree_gin and a preloaded pg_textsearch, whose login creates databases: each runtime case makes a database of its own there (`storetest.Open`), and without the variable every case skips and writes nothing to compare

## What the comparison holds

Each run names its case, its role and its run id (`MERGE_BOT_RUNTIME_RUN_ID`, `<host name>-<role><n>`) in its `run.json`, beside its database dump (`tables.json`), its GitHub stand-in's requests (`github.json`) and its merge-window worker's requests (`worker-http.json`).
A run's dump is read once the outbox has published every event of its log, which each event's insert wakes it to do, within two of its batches (`runtimeAwaitPublished`, `runtimePublishBound`); an event still unpublished then fails the run naming it.
Before its server starts, a compared run holds every background pass it does not need, and holds the CI intake's hold (`delivery-intake-dispatch-ci`) with a row no process can take over (`placeIdleHolds`), so the intake never binds its durable and writes no `ci_event_positions` or `ci_event_projections` row; both trees compare those tables empty (`TestMergeBotRuntimeIdleHoldsKeepTheCIIntakeIdle`).
For each case, the comparison holds `B`'s first run to `H`'s first and `B`'s second to `H`'s second, with each value a run generates bound to the code that generates it, and each of the eight columns where `H` keeps GitHub's text or a build log line with each lone CR a line feed (`identifierTreeOwnerLoneCRColumns`) held to that one change.
Each `merge_bot.group_recorded` and `merge_window.stack_lending_changed` event, whose count follows timing as the group rows' does, must match one of the other run's by its payload apart from its group id, judgement or pass number and `pass_at`, which must lie in its run's window (`runtime_recorded_events`, `projectRecordedEvents`); the owner sequence such an event advances, each later event's `seq` of its project, the `owed_seq` the outbox recorded from it and the project's `last_seq`, is recorded only.
It also holds each tree's two runs to each other, so a content that timing gives one run and not the other fails as variation within a tree, apart from a difference of the builds.
Its controls change copies of `H`'s runs, never the runs: each of nine changes (`runtimeComparisonControls`), such as one more refusal post, one more merge attempt or a group record of another mode, must add a difference in the table it names, and one more pass that repeats what both trees hold, with its group record, must add none.
So must one more pass inserted before the pass that stored the run's last lending change, which stores that change first: from that pass up to the change each judgement number, group record judgement and lending pass is two higher, and each one past it one higher (`runtimeAddPassStoringLendingFirst`), and numbers otherwise fail the control by name (`runtimeLendingFirstNumbering`).

## Output and exit

- A refused argument, or an empty `DISPATCH_TEST_DATABASE_URL`, prints what is wrong and the usage on standard error, and exits 2.

- `SECOND_ROOT_NOT_B`, exit 3: `--base-root`'s `HEAD` is not `--base-commit`.

- `BUN_INSTALL_FAILED`, `B_BUILD_FAILED`, `TEST_BUILD_FAILED` or `E2E_TEST_BUILD_FAILED`, exit 3: that step failed, and no test ran after it.

- The SHA-256 of `B`'s server, as `sha256sum` prints it.

- Each step's output, each line prefixed with its step (`VET`, `VET-E2E`, `RUN-B1`, `RUN-B2`, `RUN-H1`, `RUN-H2`, `COMPARE` or `EXISTING`), then that step's exit as `<step> EXIT=<code>`.

- `RUNTIME_RUNS_DONE rc=<0|1>`, the last line: 0 when every step exited 0, and 1 otherwise; the run exits with it.

## Running it

Run it in a build Job, never in an issue pod: it builds `B`'s server and two test binaries, and starts a Dispatch server, the merge-window worker and their stand-ins for each runtime case.
With the remote test runner `legion-remote-test.sh` as `$REMOTE`, `--second-ref` checks `B` out beside the head and names it `RT_SECOND_ROOT`, the Job's own PostgreSQL is `DISPATCH_TEST_DATABASE_URL`, and `--artifacts` stores `--out` once the run ends:

```sh
bash "$REMOTE" --ref <H> --second-ref <B> \
  --namespace builds-linux --project linux --artifacts /work/out \
  --sh 'bash scripts/e2e/dispatch-identifier-refusals-merge-bot-runtime.sh --base-commit <B> --base-root "$RT_SECOND_ROOT" --out /work/out' \
  --out "$TMPDIR/merge-bot-runtime.log"
```
