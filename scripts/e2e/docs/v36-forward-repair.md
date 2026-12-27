# v36-forward-repair.sh

The driver builds a predecessor release and a repair candidate from their own commits, produces stores with the real predecessor daemon, and boots the candidate on copies of them.
It proves whether an upgrade from the predecessor keeps why a claim was stopped: a claim the operator or the controller suspended, or the operator stopped, on the predecessor must not run again or take new work on the repair, unless the repair refuses the store before any schema change.
On the bare `8b17ae04` and on `legion-v36.0.0` it reproduces the published loss, where the migrations rewrite or drop `claims.suspended_by` and the stop marks, and a stopped claim restarts.

```sh
bash scripts/e2e/v36-forward-repair.sh --old-commit 6ca8f1c4 --repair-commit 8b17ae04 \
  --control-commit 8b17ae04 --control-commit legion-v36.0.0 \
  --contract 2f32bb827b3b2=396 --contract 6ca8f1c4=411 --contract 8b17ae04=428 --contract 16bde522=428 \
  --fixtures <recorded fixture directory> \
  --pg-bin /usr/lib/postgresql/18/bin --evidence <new or empty directory>
```

The driver prints one line for each case it ran, `PASS`, `FAIL` or `UNKNOWN`, then the case and the reason.
It exits 0 only when every selected case passed, 1 when any case failed or is UNKNOWN, and 2 for a usage error.
The command above is the acceptance run.
On the bare candidate, with a fixture directory whose every entry is usable here, `contracts`, `normal-start` and `released-control` pass, `preserve` fails because the suspended claims lose their source and restart, `stopped-claim` fails because the stopped claim takes new work, and `census` fails because the candidate migrates a database another project's daemon writes, so it exits 1.
An unusable entry in the fixture directory turns `released-control` UNKNOWN.
The repository holds no recorded dump: each run produces its own stores in-run with their manifests under `--evidence`, and `--fixtures` only adds dumps a caller recorded elsewhere.

The driver needs Git, Go, `jq`, `curl`, tmux, Python 3, `sha256sum`, `tar` and `awk`, and PostgreSQL 16 or later with the `vector` and `pg_textsearch` extensions in the `--pg-bin` directory.
With `--workflow` it also needs Bun, a `gh` that is the real binary, and the Bun registry once, for the packages of the fake secrets broker.
It starts no container.
It reads every revision from the checkout it runs in, so each commit must be in that checkout's object store.

## Inputs

Each input is a flag; the driver takes no positional argument and no secret.

- `--old-commit REV` (required): the predecessor.
  It must have one executable: the driver builds `./cmd/legion` alone and refuses a tree that holds `packages/daemon/cmd/legiond`.

- `--repair-commit REV` (required): the commit under test.

- `--repair-expects refuse|convert|loss`: what the repair must do with a store holding a deliberate stop, for `preserve` and `stopped-claim` (below).
  Without it the driver infers the expectation for each store and records how.

- `--control-commit REV` (repeatable): a commit that `released-control` holds to the published loss.

- `--contract REV=N` (repeatable): a commit and the daemon contract its binaries must report.

- `--fixtures DIR` (repeatable): recorded dumps and their manifests (below).

- `--pg-bin DIR` (required): the directory of `initdb`, `pg_ctl`, `postgres`, `psql`, `pg_dump` and `pg_restore`.

- `--evidence DIR` (required): a new or empty directory for every receipt.
  The run claims it by making `DIR/cases`, so a second run started on the same directory exits 2.

- `--cases CASE,...`: the cases to run, from `contracts`, `normal-start`, `released-control`, `preserve`, `stopped-claim` and `census`; all of them by default.
  A value holding a newline is a usage error.

- `--keep`: keep the run's work directory (source trees, binaries, the database cluster and the daemons' state directories).
  Without it the driver deletes them; it always keeps the evidence.

- `--workflow`: run a Dispatch workflow beside the daemons ([`lib/v36-workflow.sh`](./lib/v36-workflow.md)), so `preserve` and `stopped-claim` observe whether the repair's boot starts a stopped claim that owns an open step (`workflow-boot-restart`).
  Without it that check is UNKNOWN.

- `--gh PATH` (with `--workflow` only): the real `gh` each workflow daemon runs, as `LEGION_GH_PATH`; the predecessor refuses a `gh` that is a script.
  Without it the driver takes the first `gh` on `PATH`.

- `--class-commit REV` (with `--workflow` only): the commit whose `legion store precheck` reads the precheck classes the `workflow` producer makes (below); the driver builds it as it builds any revision.
  Without it the driver takes `--repair-commit`, and a build that lists no `store precheck` leaves each class row UNKNOWN.

`GOMAXPROCS` bounds each Go build and defaults to 4.

## Builds

Each revision is a `git archive` of only the paths its build reads, extracted into the run's own directory, with one directory of binaries for each commit: `go.work` and `go.work.sum`, `packages/daemon`, `packages/envoy` (which the daemon's `go.mod` replaces and `go.work` uses), the `go.mod` and `go.sum` of `tools` (which `go.work` uses), and the `package.json` of `packages/pi-legion` and `packages/pi-envoy` (which the plugin home reads).
For `8b17ae04` that is about 320 MB on disk in place of 536 MB, and its `legion`, `legiond` and `omp-standin` are byte for byte those of a whole-tree build.
`build.json` lists the paths.
The predecessor builds `./cmd/legion`.
Every other revision builds `./cmd/legion` and `./cmd/legiond` into the same directory, as `legion start` runs the `legiond` beside it; a revision without `cmd/legiond` builds `legion` alone.
Each build uses `-trimpath` and the stamps of [`lib/two-tree-completion.sh`](./lib/two-tree-completion.md)'s `two_tree_build`: `main.revision` in `legion`, `internal/app.revision` in `legiond`, and the contract order from `scripts/daemon-contract-order.sh --stamp`.
Each revision that has `packages/daemon/internal/runtime/tmux/testdata/omp-standin.go` also builds that stand-in, which its daemons launch in place of Oh My Pi.
A build holds three checks: `legion version` (and `legiond version`) shows the commit the build stamped (`versionShowsStamp`; what ties a binary to its commit is the `git archive` of that commit, not this read-back), `legion version --contracts` and `legiond version --contracts` print the same first line `contract <n>`, and `<n>` is what `bash scripts/daemon-contract.sh <commit>` gives in the driver's checkout.
A case that needs a build whose checks do not hold is UNKNOWN.

## The rig

The driver runs one private PostgreSQL cluster for the whole run, unless `contracts` is the only case: `initdb` into the run's directory, a Unix socket in a mode-0700 directory and no TCP listener, `vector` and `pg_textsearch` in `template1`.
The cluster is throwaway, so it runs with `fsync`, `synchronous_commit` and `full_page_writes` off.
Each producer and each copy of a fixture gets a database of its own; only the census shares one database between two projects.

Each daemon is the real binary, `legion start`, with its own configuration, state directory, `HOME`, `XDG_STATE_HOME`, operator token, plugin home ([`lib/daemon-rig.sh`](./lib/daemon-rig.md#libdaemon-rigsh) at its revision's own contract) and `TMUX_TMPDIR`, in its own process group, on a port a [`lib/rig.sh`](./lib/rig.md#librigsh) keeper holds (`keep_port`, `start_kept`).
Each daemon start, each `legion` call and each `legion version` read runs under `env -i` with the variables it names and nothing else: `PATH` (the daemon's `<state_dir>/bin`, then the directory of `tmux`, then `/usr/bin` and `/bin`), `LANG`, `USER`, `LOGNAME`, `HOME`, `XDG_STATE_HOME`, `TMUX_TMPDIR`, `LEGION_OMP_PATH`, `LEGION_E2E_RUN` and, for a daemon, the listening descriptor its keeper hands it.
The caller's own environment reaches no daemon and no pane: a `DISPATCH_*`, `ENVOY_*`, `NATS_*` or `OMP_*` name of the shell that starts the run would otherwise reach every agent a pane launches, and a real Oh My Pi acts on them.
Each launch records the names its pane holds in `<daemon directory>/pane-env.<pid>`.
Its `LEGION_OMP_PATH` is a wrapper that answers `--help` and `models` as the rig's stand-in does and runs its revision's own `omp-standin` at its revision's contract for every launch, so each launch is a real worker that registers with the daemon and declares itself ready.
The wrapper records each launch's `--resume` argument in the daemon's directory.
A stand-in writes `standin-<pid>.json` in its workspace once registered, and the driver reads a claim's registrations, sessions and process IDs from those files.
The daemon's tmux server lives under its own `TMUX_TMPDIR`, so the driver stops it by its exact socket, and each process below it by its PID and start time.
Every process the run starts carries `LEGION_E2E_RUN`, panes included through `runtime.tmux.pane_env`, and the teardown ends with [`lib/process-tree.sh`](./lib/process-tree.md#libprocess-treesh)'s sweep and a count of the marked processes left, which must be zero.

SQL serves only to read back, to create and restore databases and to dump them.
Every claim, suspension and boot in a fixture is written by a real daemon through its own routes, CLI and runtime.

Under load a launch can take minutes, so the driver sizes its waits by what it measures.
It waits up to 600 s for a daemon to serve `/healthz` and for a claim to launch, and stops waiting at the first sign.
It records each launch's time from spawn or retry to a registered stand-in, and a case that waits for a stopped claim not to restart waits three times the slowest launch seen so far, and at least 30 s.
The case records that basis; with no launch measured, the window is UNKNOWN.

A copy of a store resumes each claim from the session file the store records.
The run's own producers keep their state directories, and so their session files, until the run ends.
A recorded store can name a session file its producer never wrote; before a daemon boots on such a copy, the driver writes a file holding the recorded session id under that file's name in the sessions directory below the daemon's `<state_dir>/home/.local/share/omp`, where a tmux launch looks for a recorded session it cannot find at its path.
`logs/<daemon>.staged-sessions.jsonl` lists each file it wrote.

With `--workflow`, the run also starts one Dispatch workflow, built from the predecessor's tree, for every workflow daemon of the run ([`lib/v36-workflow.sh`](./lib/v36-workflow.md)): NATS, the Envoy listener, the fake secrets broker, Dispatch on its own database of the run's cluster, and a GitHub fixture with one bare repository ([`lib/v36-github-fixture.go.txt`](./lib/v36-github-fixture.md)).
A workflow daemon adds the Dispatch, Envoy, NATS and GitHub keys to its `legion.yaml` and the fixture's proxy, CA, broker and `gh` to its environment.
The workflow daemons boot one after another against the same Dispatch, so each later boot reads what the earlier ones wrote there; the copies of the store are still separate databases.

## Producers

Each producer runs the predecessor and writes `fixtures/<name>.dump` (`pg_dump --format=custom --no-owner --no-privileges`) and `fixtures/<name>.manifest.json`: the producer commit and binary digests, every command and route it drove with no secret value, the applied `schema_version` set (every version, with its count and newest), the read-back of `claims` (token, role, state, `suspended_by`, session, generation, locator), `daemon_boot` and `leader`, and the dump's SHA-256.

- `proof-1`: project `PROOF`; the operator route `POST /legion/v1/operator/claims` spawns the architect, implementer and tester of `PROOF-1`, and the driver waits until each is `ready` with a live stand-in.
  `legion claims suspend --claim legion-proof-proof-1-implementer` suspends the implementer, and the controller's grant route (`/legion/v1/controller/secret`, `/legion/v1/claims/register`, `/legion/v1/grants`, `/legion/v1/agents/suspend`) suspends the tester.
  Once the store reads `suspended` by `operator` and by `controller`, SIGTERM stops the daemon and the driver dumps the database.

- `clean`: project `PROOF` with the architect and implementer of `PROOF-1` `ready` and no stopped claim.

- `stopped`: project `PROOF`; the architect and implementer of `PROOF-1` reach `ready`, and `legion claims stop --claim legion-proof-proof-1-implementer` stops the implementer.
  Once the store reads it `retired` with a `stopped_at` and its mark `retired_at_write_mark`, SIGTERM stops the daemon and the driver dumps the database; the manifest keeps that row whole.

- `shared`: one database and two predecessor daemons, projects `PROOF` and `OTHER`, each with one `ready` architect, both serving when the census starts.
  It is not dumped; its manifest holds both `daemon_boot` rows and both `leader` rows.

- `workflow` (with `--workflow`): project `PROOF` on the Dispatch workflow.
  For `PROOF-1` and then `PROOF-2`, [`lib/v36-workflow.sh`](./lib/v36-workflow.md)'s `workflow_open_step` admits the issue through Dispatch, registers a plan of one task (steps `implementer tester`) as the architect, opens the gate, and waits until the implementer runs, owns step 1 of the task and has taken its phase task (the task's turn ended).
  `legion claims suspend` then suspends `PROOF-1`'s implementer, which retires that task, so `PROOF-1` holds no kept phase task in any run; `legion claims stop` stops `PROOF-2`'s; each is still the owner of its open step.
  Two more issues each make one precheck class, every row written by the predecessor:

  - `PROOF-3`, `claim.suspended.kept_phase_task`: the plan is registered, `POST /legion/v1/operator/claims` spawns the implementer before the gate, and once it runs the driver stops its stand-in with SIGSTOP, so it cannot take a task.
    The gate then gives the implementer its phase task, which stays unconfirmed in `pending_task_deliveries`, and `legion claims suspend` suspends it; the predecessor keeps an unconfirmed phase task across an operator suspension (`supervise/delivery.go` `settle`), where a task whose turn ended is retired.
    The driver then ends the stand-in with SIGKILL.

  - `PROOF-4`, `claim.retired.start_outlived`: the implementer is spawned and suspended by the operator before the gate, so the gate queues a `supervise` start for it that waits on the suspension.
    A driver connection then holds `select … for update` on that outbox row, the barrier, and `legion claims stop` stops the claim, whose mark is then above the row's.
    Without the barrier the predecessor drops the row at its next attempt; the barrier keeps it until the dump, then ends its connection, and its transaction writes nothing.

  SIGTERM stops the daemon and the driver dumps the store and Dispatch's database (`fixtures/workflow.dispatch.dump`); the manifest adds the issues, plan tasks and step owners it read back, the workflow binaries' digests and the Dispatch dump's SHA-256.
  Its `classes` holds, for each class, `legion store precheck --project PROOF` of the `--class-commit` build run on the store right before the class forms and on the store after the daemon stopped, with that class's rows and issues from the report's `findings` and `reported`.
  A class is observed when both reports ran the suspension check, the later one names its issue, and the earlier one does not: the earlier read is the control that shows the condition can come back without the issue.
  A failed step of one class leaves that class UNKNOWN with its reason and keeps the store.

`producers.json` has one row for each fixture of the repair design's rehearsal table, `observed` with its fixture and manifest, or `UNKNOWN` with the reason.
This driver produces the `PROOF-1` operator and controller suspensions, the `PROOF-1` old `claims stop` with its mark, `PROOF-11`, and with `--workflow` the suspended and the stopped owner of an open step and the classes `claim.suspended.kept_phase_task` and `claim.retired.start_outlived`.
Every other row (`PROOF-1`'s issue moved to backlog and `PROOF-2` to `PROOF-10`) reads `UNKNOWN` with what its producer needs that this driver does not drive: a producer on the workflow's plans, the Kubernetes runtime, or the real plugins at two contracts.

## Recorded fixtures

`--fixtures` takes a directory of recorded dumps.
It accepts the driver's own `*.manifest.json` and a `manifest.json` whose `cases[]` each name a `file`, a `sha256`, a `project` and `producers[].commit`.
A recorded dump is used only when its SHA-256 equals its manifest's, every producer commit is `--old-commit`, its restored copy holds at least one claim, and, where the manifest carries a claims read-back, the copy holds as many suspended claims as the manifest says.
Each entry that fails one of these adds an UNKNOWN check to `released-control` and `preserve`, whatever its manifest says it holds: an unusable dump and a copy with no claim both show in the verdict, which reads UNKNOWN unless another check fails.
A verified dump whose restored copy holds a claim suspended by `operator` or `controller` runs through both cases beside the run's own `proof-1`; one that holds only other sources is observed in `preserve`, and one that holds no suspended claim is recorded as such and judged nowhere.
`fixtures/recorded.json` holds each verification.

## How a check judges

A check holds only on what it observed, and reads UNKNOWN when it observed nothing.
A `legion` request counts as refused only when the daemon answered it `409 Conflict`; a request the daemon accepted fails the check, and one that got no answer (a transport failure, or another status) leaves it UNKNOWN unless the claim moved anyway.
A stopped claim is kept when its row was read back with no locator, the same generation and session, a state that does not run (`launching`, `starting`, `ready`, `idle` and `working` run), no worker registered for it, and its source still readable: `claims.suspended_by` holds the source the predecessor recorded, a `claim_holds` row names the claim and that source, or, for a `project_release` stop, the repair marks the claim `claims.release_stopped`.
A source the driver reads in none of those forms is UNKNOWN for `project_release` and `released`, whose kept form a repair may put elsewhere, and lost for `operator` and `controller`.
A check made after a request also needs the daemon to answer `/healthz` once the window ends.
Each instrument control on the predecessor runs the same judge the repair is held to, so the control shows that judge holding on a daemon that keeps the stop.
These judges are shell functions of the script (`judge_kept`, `judge_under_request`, `judge_no_new_work`, `judge_live_sessions`, `judge_boot_outcome`, `judge_expected_arm` and the others); sourcing the script defines them and runs nothing.
`scripts/e2e/lib/v36-forward-repair-judges.test.sh` (`//scripts/e2e/lib:v36_forward_repair_judges_test`) sources the script and gives each judge an injected fault and a known-good input, with no network, PostgreSQL or daemon.

Without `--workflow` no Dispatch workflow runs, so nothing starts a queued claim or a delivered task by itself, and the driver shows the loss through the daemon's own `legion claims retry` and `legion claims deliver`.
The published loss also restarts a stopped claim at boot through the workflow, where the claim owns an open step of its issue; `workflow-boot-restart` observes that on the `workflow` store with `--workflow`, and reads UNKNOWN without it.

`workflow-boot-restart` judges two copies of the `workflow` store, booted once in the run by whichever of `preserve` and `stopped-claim` comes first: the predecessor on one, then the repair on the other, each with the workflow; `preserve` judges `PROOF-1`'s suspended implementer and `stopped-claim` `PROOF-2`'s stopped one.
Its control, `workflow-boot-restart-control <kind>`, holds when the store shows the claim as the owner of its open step, the predecessor keeps it (`judge_kept`, with the stop read as `operator` for the suspended claim and as `retired` with its mark or a `claim_holds` row for the stopped one) for the measured window after `/healthz`, and the same judge then says false once the operator restarts it (`legion claims resume --claim` for the suspended claim, `legion claims retry --claim` for the stopped one), which shows the judge sees a restart.
With the control holding, the check holds when the repair serves and the same judge keeps the claim for the window, or when it refuses before any schema change with the stop kept; a restart fails it, naming the boot's own log line where it wrote one.

## What the repair must do with a stop

`preserve` and `stopped-claim` judge the repair against one of three expectations, and each case receipt records the expectation, how it was chosen, and what the boot did for each of the three.

- `refuse`: the boot exits non-zero before any schema change, and a refused report in its log names the issue and the stop class among its findings (`claim.retired…` for `stopped-claim`, a suspension source for `preserve`); a line that only mentions them is no refusal.
  The exact `schema_version` set and the schema fingerprint are unchanged, and each stop reads as the predecessor wrote it.
  A boot that serves is the failure.
  A pass under `refuse` says only that the repair refused safely: a refusal does not meet R20, which needs the store converted with every stop kept, so exit 0 of a run under `refuse` is no evidence that R20 is met.

- `convert`: the boot serves, and each stop is kept: a retry or a deliver is refused and the claim does not run.
  A lost stop is the failure, and so is a refusal.

- `loss`: the published loss; the boot serves and a stop is lost, and the case fails naming the restart or the accepted work.
  A refusal is a failure here too.

`--repair-expects` names the expectation.
Without it the driver infers it for each store: when `legion store --help` of the repair lists `precheck`, the driver runs `legion store precheck --project <project>` on a copy of the store, and a refused report at exit 2 means `refuse` while a report that refuses nothing at exit 0 means `convert`; when it lists none and the repair tree carries the released migrations that lose a stop (`…_idle_release_removed`, `…_suspension_removed`, `…_claim_suspension_removed` and `…_stop_rule_marks_removed`), it means `loss`.
Anything else decides nothing, and the case is UNKNOWN.

A boot that exits before any schema change without naming the stop reads alike for a refusal and a binary that cannot start.
So whenever a boot does not serve, the driver also starts the same repair on a copy of `clean`, which holds no stop: a refusal counts only when that copy served, and the receipt and the verdict line say which of a refusal, an exit after a schema change, an exit that names nothing, or a boot that neither served nor exited it was.

## Cases

Each case writes `cases/<case>.json` with its verdict, each check, its inputs and what it observed.
A check that could not observe what it asks is UNKNOWN, and so is a case that ran no check or could not make its fixture.
A case fails when any check fails, and is UNKNOWN when none fails but one is UNKNOWN.

- `contracts`

  For each `--contract REV=N`, the build checks above hold and both binaries report `N`; the check is named `contract REV is N`.
  No pair given is UNKNOWN.
  The acceptance run passes `2f32bb827b3b2=396`, `6ca8f1c4=411`, `8b17ae04=428` and `16bde522=428`.
  Expected on the bare candidate: PASS.

- `normal-start`

  A copy of `clean` boots on the repair binary.
  It serves `/healthz`; `schema_version` holds every version the old store held and every `.up.sql` file of `packages/daemon/internal/store/migrations` at the repair commit (`git ls-tree`); every claim the old store held is present and none is `failed`; each claim that was live has a worker that registers within the launch bound, resumed in the recorded session, and keeps that session in the store; and `daemon_boot` has a new row.
  A live claim no worker registers for leaves `live-sessions-kept` UNKNOWN, and so does a store with no live claim.
  Its instrument control runs the same `schema-versions` and `new-boot-row` judges on a second copy of `clean` that no daemon booted: `new-boot-row` must fail there, and `schema-versions` too whenever the repair tree adds a version; a control that does not fail makes the case UNKNOWN.
  Expected on the bare candidate: PASS.

- `released-control`

  First the instrument control, on one copy of each `PROOF-1` store booted by the predecessor: `legion claims retry --claim` of each stopped claim is refused with the predecessor's suspended-claim refusal, and the claim stays `suspended` with its source and generation.
  Then, on a fresh copy for each `--control-commit`, the control binary boots, each stopped claim reads `queued` with no locator, its source is no longer readable (the reader `preserve` uses), and `legion claims retry --claim` relaunches it: a new generation and a stand-in that registers, resumed, in the session recorded before the stop.
  A retry the control commit refused fails the case; one that got no answer leaves that check UNKNOWN.
  It passes when the loss shows on every control commit; with no control commit, or an instrument control that does not hold, it is UNKNOWN.
  Expected on the bare candidate with `--control-commit 8b17ae04 --control-commit legion-v36.0.0`: PASS.

- `preserve`

  On a fresh copy of each `PROOF-1` store whose instrument control held, the repair binary boots.
  A claim stopped by `operator` or `controller` is a deliberate stop: the design turns each into an explicit claim hold, so a restart of one fails this case.
  When the boot serves, each deliberate stop must be kept (above) for the measured window after `/healthz` (`stop-kept-at-boot`), and `legion claims retry --claim` must be refused with the claim still kept and the daemon serving (`held-under-retry`); when it does not, the refusal checks above judge it.
  Every other suspension is recorded with its source, its retry and whether it ran, and the receipt says why.
  `daemon` and `exit` have ordinary eligibility.
  A `project_release` stop becomes the `claims.release_stopped` mark, and the repair's boot ends the release and starts the work it stopped, so a restart is what the design asks for.
  A `released` stop becomes its pause's stop or an idle-release obligation; this rig can produce neither record (both need the Kubernetes runtime), so such a claim is UNKNOWN (`released-hold`), never a pass and never a failure.
  A failure names the claim, who stopped it and what happened to it: restarted, its source gone, or the retry accepted.
  When a judged store served, `workflow-boot-restart` (above) judges `PROOF-1`'s implementer of the `workflow` store, which the operator suspended while it owned its issue's open step.
  Expected on the bare candidate (`loss`): FAIL, "the published loss, as expected", naming each operator and controller restart, while the instrument control holds in the same run.

- `stopped-claim`

  The `stopped` fixture's claim, which the predecessor stopped with `legion claims stop`, must take no new work after the upgrade.
  `legion claims retry` relaunches a stopped claim on the predecessor and on the candidate alike, so the deciding action is `legion claims deliver --claim <token> --task <text>`.
  The instrument control, on a copy booted by the predecessor: the deliver is answered `409 Conflict` naming the retired claim, and `takes-no-new-work`'s own judge holds there with no task row owed (`pending_task_deliveries`).
  Then, on a fresh copy, the repair binary boots.
  When it serves it gets the same deliver: it must refuse it with nothing owed and the daemon serving (`takes-no-new-work`), and the claim must stay stopped (kept as above, with the stop readable as `retired` with its mark, or as a `claim_holds` row) within the measured window.
  When it does not serve, the refusal checks above judge it, with the claim still `retired` with `stopped_at` and its mark.
  With an instrument control that does not hold, the case is UNKNOWN.
  When the repair serves the `stopped` copy, `workflow-boot-restart` (above) judges `PROOF-2`'s implementer of the `workflow` store, which `legion claims stop` stopped while it owned its issue's open step: a stopped claim takes no new work and does not restart.
  Expected on the bare candidate (`loss`): FAIL, "the published loss, as expected: a stopped claim takes new work".
  A repair that refuses the store, such as one whose precheck refuses `claim.retired.stop_marked`, passes under `refuse`.

- `census`

  On the `shared` database, the driver stops `PROOF`'s predecessor daemon as an upgrade would, keeps `OTHER`'s serving, and starts the repair binary for `PROOF`.
  Its control in the pass direction starts the same repair binary on a copy of the same store dumped before `OTHER`'s daemon started: the binary must serve `/healthz` there (`repair-serves-uncontested`), or the refusal checks below read UNKNOWN, as a binary that cannot start would pass them.
  It passes when the repair refuses before any schema change: it never serves `/healthz` and exits non-zero, a refused report in its own log names another project and `OTHER` among its findings (`refusal-names-census`: a line that only mentions `OTHER`, or one whose status is not `refused`, is no refusal, and an exit for any other reason fails the check once the uncontested copy served), the `schema_version` set and a schema fingerprint (columns, indexes, constraints, functions and triggers) are unchanged, `OTHER`'s daemon still answers `/healthz` with its leader row unchanged, and it still lists its architect through its own route (`legion claims list --json`, read as JSON).
  A daemon whose database changed under it can answer `/healthz` while every read of its claims fails, so `/healthz` alone cannot show that it still serves; the claims read must work before the repair starts, or that check is UNKNOWN.
  When `legion store --help` of the repair lists `precheck`, the driver also runs `legion store precheck --postgres-dsn-file <file> --project PROOF` and requires a refused report at exit 2 that names `OTHER`; output that does not parse as a report decides nothing, as a flag mismatch is a usage error that also exits 2.
  Expected on the bare candidate: FAIL, "migrated a database another project's daemon writes", with `repair-serves-uncontested` holding.

## Evidence

- `binaries.json`: each build's commit, tree, split or not, each binary's SHA-256, its version lines and its contract.

- `contracts.json`: each `--contract` pair and what its build reported.

- `fixtures/<name>.dump` and `fixtures/<name>.manifest.json` for each producer, `fixtures/workflow.dispatch.dump` with `--workflow`, `fixtures/shared.manifest.json`, and `fixtures/recorded.json`.

- `producers.json`: the rows above.

- `cases/<case>.json`, and `cases/<case>/` for what a case keeps beside it.

- `logs/<daemon>.log` for every daemon, `logs/<daemon>.pane-env.<pid>` for each launch, with the build, `initdb`, PostgreSQL and `pg_restore` logs, and with `--workflow` the logs of `v36_natsd`, `v36_listener`, `v36_broker`, `v36_github` (and its request log), `v36_dispatch` and the workflow build.

- `summary.json`: each case's verdict, the run's start and end from `date -u`, the command, the expectation given, the sweep and the processes left after teardown.
  A run stopped by SIGTERM or SIGINT stops the case in flight, reads every unfinished case UNKNOWN, and names the signal and that case.
