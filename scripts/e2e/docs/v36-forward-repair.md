# v36-forward-repair.sh

The driver builds a predecessor release and a repair candidate from their own commits, produces stores with the real predecessor daemon, and boots the candidate on copies of them.
It proves whether an upgrade from the predecessor keeps why a claim was stopped.
A claim the operator or the controller suspended on the predecessor must not run again on the repair, unless the repair refuses the store before any schema change.
A claim the operator stopped with `legion claims stop`, which the predecessor records as `retired` with a nonzero `retired_at_write_mark`, stays stopped through the upgrade, every boot and every delivery; the predecessor's write mark still orders the starts: a start written before the stop never runs, and a start written after it, such as `legion claims retry`, runs once.
On the bare `8b17ae04` and on `legion-v36.0.0` it reproduces the published loss: the migrations rewrite or drop `claims.suspended_by` and the stop marks, queue the stopped claims with no stop record, and a suspended claim restarts.

```sh
bash scripts/e2e/v36-forward-repair.sh --old-commit 6ca8f1c4 --repair-commit 8b17ae04 --repair-expects loss --workflow \
  --control-commit 8b17ae04 --control-commit legion-v36.0.0 \
  --contract 2f32bb827b3b2=396 --contract 6ca8f1c4=411 --contract 8b17ae04=428 --contract 16bde522=428 \
  --fixtures <recorded fixture directory> \
  --pg-bin /usr/lib/postgresql/18/bin --evidence <new or empty directory>
```

Tools: `bash`, `git`, `go`, `jq`, `curl`, `tmux`, `python3`, `bun`, `sha256sum`, `tar`, `find`, `awk`, `basename`, `cat`, `chmod`, `cp`, `cut`, `date`, `dirname`, `env`, `grep`, `head`, `id`, `mkdir`, `mktemp`, `mv`, `od`, `paste`, `pgrep`, `ps`, `rm`, `sed`, `seq`, `sh`, `sleep`, `sort`, `stat`, `tail`, `tee`, `touch`, `tr`, `wc`, `xargs`.
Cases: `contracts`, `normal-start`, `released-control`, `preserve`, `stopped-claim`, `census`, `already-applied`, `old-writer`, `interrupt`, `downgrade-refused`, `old-clients`, `retired-stop-marked`.

The driver prints one line for each case it ran, `PASS`, `FAIL` or `UNKNOWN`, then the case and the reason.
It exits 0 only when every selected case passed, 1 when any case failed or is UNKNOWN, and 2 for a usage error.
The command above is the acceptance run.
On the bare candidate, with a fixture directory whose every entry is usable here, `contracts`, `normal-start` and `released-control` pass, `preserve` fails because the suspended claims lose their source and restart, `stopped-claim` fails because the stopped claim loses its stop record, and `census` fails because the candidate migrates a database another project's daemon writes, so it exits 1.
An unusable entry in the fixture directory turns `released-control` UNKNOWN.
The repository holds no recorded dump: each run produces its own stores in-run with their manifests under `--evidence`, and `--fixtures` only adds dumps a caller recorded elsewhere.

The repair slices run the same command with their own head and `convert`, the expectation that the repair keeps every stop.
Slice 5, the conversion:

```sh
bash scripts/e2e/v36-forward-repair.sh --old-commit 6ca8f1c4 --repair-commit <slice 5 head> --repair-expects convert --workflow \
  --control-commit 8b17ae04 --control-commit legion-v36.0.0 \
  --contract 2f32bb827b3b2=396 --contract 6ca8f1c4=411 --contract 8b17ae04=428 --contract 16bde522=428 \
  --pg-bin /usr/lib/postgresql/18/bin --evidence <new or empty directory>
```

Slice 6, the integrated acceptance:

```sh
bash scripts/e2e/v36-forward-repair.sh --old-commit 6ca8f1c4 --repair-commit <slice 6 head> --repair-expects convert --workflow \
  --control-commit 8b17ae04 --control-commit legion-v36.0.0 \
  --contract 2f32bb827b3b2=396 --contract 6ca8f1c4=411 --contract 8b17ae04=428 --contract 16bde522=428 \
  --pg-bin /usr/lib/postgresql/18/bin --evidence <new or empty directory>
```

`Tools:` names each command that the driver and the libraries it sources run from `PATH`, read from their code; a [`daemon-go-job.sh`](daemon-go-job.md#script-steps) script step looks for each one before the script runs.
`Cases:` names every case the driver reports.
The PostgreSQL programs `initdb`, `pg_ctl`, `postgres`, `psql`, `pg_dump` and `pg_restore` come from the `--pg-bin` directory, not from `PATH`, so `Tools:` does not name them: the driver refuses a directory that lacks one, and needs PostgreSQL 16 or later with the `vector` and `pg_textsearch` extensions there.
With `--workflow` it also runs `bun`, a `gh` that is the real binary, and needs the Bun registry once, for the packages of the fake secrets broker.
That `gh` comes from `--gh` or else from `PATH`, and only with `--workflow`, so `Tools:` does not name it either.
It starts no container.
It reads every revision from the checkout it runs in, so each commit must be in that checkout's object store.

## Inputs

The driver takes no positional argument and no secret.
Each input can come from the environment instead of a flag, because a [`daemon-go-job.sh`](daemon-go-job.md#script-steps) script step passes no argument: `V36_FORWARD_REPAIR_OLD`, `V36_FORWARD_REPAIR_REPAIR`, `V36_FORWARD_REPAIR_REPAIR_EXPECTS`, `V36_FORWARD_REPAIR_CONTROL`, `V36_FORWARD_REPAIR_CONTRACT` and `V36_FORWARD_REPAIR_FIXTURES` (entries separated by `;`), `V36_FORWARD_REPAIR_PG_BIN`, `V36_FORWARD_REPAIR_EVIDENCE`, `V36_FORWARD_REPAIR_CASES`, `V36_FORWARD_REPAIR_KEEP`, `V36_FORWARD_REPAIR_WORKFLOW`, `V36_FORWARD_REPAIR_GH` and `V36_FORWARD_REPAIR_CLASS`, each named beside its flag below.
A flag given wins over its variable, and one repeatable flag given replaces every entry of its variable.
`V36_FORWARD_REPAIR_KEEP` and `V36_FORWARD_REPAIR_WORKFLOW` take `true`, which turns the flag on, or `false` or nothing, which leaves it off.
An input marked required is required from one of the two sources.
A variable read in place of an absent flag is a usage error when it holds a newline, an empty entry between two `;`, or, for a switch, anything but `true`, `false` or nothing.
A usage error over an input names its flag, its variable or both, never the value, and exits 2.

- `--old-commit REV` or `V36_FORWARD_REPAIR_OLD` (required): the predecessor.
  It must have one executable: the driver builds `./cmd/legion` alone and refuses a tree that holds `packages/daemon/cmd/legiond`.

- `--repair-commit REV` or `V36_FORWARD_REPAIR_REPAIR` (required): the commit under test.

- `--repair-expects refuse|convert|loss` or `V36_FORWARD_REPAIR_REPAIR_EXPECTS` (required): what the repair must do with a store holding a deliberate stop, for `preserve` and `stopped-claim` (below).
  The caller sets this bar; the driver reads nothing from the repair to choose it.

- `--control-commit REV` (repeatable) or `V36_FORWARD_REPAIR_CONTROL`: a commit that `released-control` holds to the published loss.

- `--contract REV=N` (repeatable) or `V36_FORWARD_REPAIR_CONTRACT`: a commit and the daemon contract its binaries must report.

- `--fixtures DIR` (repeatable) or `V36_FORWARD_REPAIR_FIXTURES`: recorded dumps and their manifests (below).

- `--pg-bin DIR` or `V36_FORWARD_REPAIR_PG_BIN` (required): the directory of `initdb`, `pg_ctl`, `postgres`, `psql`, `pg_dump` and `pg_restore`.

- `--evidence DIR` or `V36_FORWARD_REPAIR_EVIDENCE`: a new or empty directory for every receipt; by default `v36-forward-repair-evidence` under `TMPDIR`, or under `/tmp` without `TMPDIR`, because a build Job archives what a script step leaves in its `TMPDIR`.
  The run claims it by making `DIR/cases`, so a second run started on the same directory exits 2.

- `--cases CASE,...` or `V36_FORWARD_REPAIR_CASES`: the cases to run, from `contracts`, `normal-start`, `released-control`, `preserve`, `stopped-claim` and `census`; all of them by default.
  A value holding a newline is a usage error.

- `--keep` or `V36_FORWARD_REPAIR_KEEP=true`: keep the run's work directory (source trees, binaries, the database cluster and the daemons' state directories).
  Without it the driver deletes them; it always keeps the evidence.

- `--workflow` or `V36_FORWARD_REPAIR_WORKFLOW=true`: run a Dispatch workflow beside the daemons ([`lib/v36-workflow.sh`](./lib/v36-workflow.md)), so `preserve` and `stopped-claim` judge the stores only a workflow makes: whether the repair's boot starts a stopped claim that owns an open step (`workflow-boot-restart`), whether a start queued before a stop runs (`older-start-never-runs`), and whether a start under no stop still delivers (`ordinary-start-delivers-once`).
  Without it each of those checks is UNKNOWN, so neither case can pass.

- `--gh PATH` or `V36_FORWARD_REPAIR_GH` (with `--workflow` only): the real `gh` each workflow daemon runs, as `LEGION_GH_PATH`; the predecessor refuses a `gh` that is a script.
  Without it the driver takes the first `gh` on `PATH`.

- `--class-commit REV` or `V36_FORWARD_REPAIR_CLASS` (with `--workflow` only): the commit whose `legion store precheck` reads the precheck classes the `workflow` producer makes (below); the driver builds it as it builds any revision.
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
A workflow daemon adds the Dispatch, Envoy, NATS and GitHub keys of its own project to its `legion.yaml` and the fixture's proxy, CA, broker and `gh` to its environment.
The workflow daemons boot one after another against the same Dispatch, so each later boot reads what the earlier ones wrote there; the copies of the store are still separate databases.

## Producers

Each producer runs the predecessor and writes `fixtures/<name>.dump` (`pg_dump --format=custom --no-owner --no-privileges`) and `fixtures/<name>.manifest.json`: the producer commit and binary digests, every command and route it drove with no secret value, the applied `schema_version` set (every version, with its count and newest), the read-back of `claims` (token, role, state, `suspended_by`, session, generation, locator), `daemon_boot` and `leader`, and the dump's SHA-256.

- `proof-1`: project `PROOF`; the operator route `POST /legion/v1/operator/claims` spawns the architect, implementer and tester of `PROOF-1`, and the driver waits until each is `ready` with a live stand-in.
  `legion claims suspend --claim legion-proof-proof-1-implementer` suspends the implementer, and the controller's grant route (`/legion/v1/controller/secret`, `/legion/v1/claims/register`, `/legion/v1/grants`, `/legion/v1/agents/suspend`) suspends the tester.
  Once the store reads `suspended` by `operator` and by `controller`, SIGTERM stops the daemon and the driver dumps the database.
  The claims hold no saved work: the spawn prompt is only a role-prompt file, and the predecessor writes no pending delivery for it.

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
    A backend asleep in `pg_sleep` does not notice that its client ended, so the barrier sets `client_connection_check_interval` to 1 s, and the driver waits up to 30 s for the row to read free (`row_free`), failing only when it never does: the backend ends about 1 s after its client, so a check made at once can still find the row locked.
    The manifest keeps the row's id as `classes.start_outlived.startRow`.

  SIGTERM stops the daemon and the driver dumps the store and Dispatch's database (`fixtures/workflow.dispatch.dump`); the manifest adds the issues, plan tasks and step owners it read back, the workflow binaries' digests and the Dispatch dump's SHA-256.
  Its `classes` holds, for each class, `legion store precheck --project PROOF` of the `--class-commit` build run on the store right before the class forms and on the store after the daemon stopped, with that class's rows and issues from the report's `findings` and `reported`.
  A class is observed when both reports ran the suspension check, the later one names its issue, and the earlier one does not: the earlier read is the control that shows the condition can come back without the issue.
  A failed step of one class leaves that class UNKNOWN with its reason and keeps the store.

- The producers of [`lib/v36-workflow.sh`](./lib/v36-workflow.md) (with `--workflow`): `workflow_producers` names them, and the driver runs each once with `workflow_produce <name> <evidence>/fixtures` in a guarded step of its own, after the cases or earlier when a case needs its store (`preserve` reads `saved-work`; `stopped-claim` reads `ordinary-start` and `backlog`).
  Each writes its dump, its manifest and its class read-back, and its manifest's `rows` are the rows it observed or could not make, with their reasons.
  A producer that fails leaves each row `workflow_rows_of <name>` names UNKNOWN with its reason, and the run goes on.

`producers.json` has one row for each fixture of the repair design's rehearsal table, `observed` with its fixture and manifest, or `UNKNOWN` with the reason.
The driver's own rows are the `PROOF-1` operator and controller suspensions with no saved work, the `PROOF-1` old `claims stop` with its mark, `PROOF-11`, the clean store, and with `--workflow` the suspended and the stopped owner of an open step and the classes `claim.suspended.kept_phase_task` and `claim.retired.start_outlived`.
It adds every row of the workflow producers' manifests, and `workflow_unknown_rows`, the rows no producer can make, each with the source line that blocks it.
`PROOF-2` (pause), `PROOF-3` (release), `PROOF-7` (plugin drift), `PROOF-8` (legacy wait) and a `launch_uncertain` claim (design line 190) read `UNKNOWN` with what their producer needs that this rig does not drive.

## Recorded fixtures

`--fixtures` takes a directory of recorded dumps.
It accepts the driver's own `*.manifest.json` and a `manifest.json` whose `cases[]` each name a `file`, a `sha256`, a `project` and `producers[].commit`.
A recorded dump is used only when its SHA-256 equals its manifest's, every producer commit is `--old-commit`, its restored copy holds at least one claim, and, where the manifest carries a claims read-back, the copy holds as many suspended claims as the manifest says.
Each entry that fails one of these, a manifest that does not read included, adds an UNKNOWN check to `released-control` and `preserve`, whatever its manifest says it holds: an unusable dump and a copy with no claim both show in the verdict, which reads UNKNOWN unless another check fails.
A verified dump whose restored copy holds a claim suspended by `operator` or `controller` runs through both cases beside the run's own `proof-1`; one that holds only other sources is observed in `preserve`, and one that holds no suspended claim is recorded as such and judged nowhere.
`fixtures/recorded.json` holds each verification.

## How a check judges

A check holds only on what it observed, and reads UNKNOWN when it observed nothing.
A `legion` request counts as refused only when the daemon answered it `409 Conflict` with a reason that names the class of the stop as a whole word or phrase, and that is about this claim: the reason names the claim's token or its issue as a whole word, or reads `refused: the claim is`, the predecessor's refusal of the named claim (`6ca8f1c4:packages/daemon/internal/supervise/machine.go:578-583`).
The class of a suspended claim is `suspended`, `suspension` or `held by the operator stop` (or `controller stop`), the repair's refusal while a `claim_holds` row stands; the class of a stopped claim is `the claim is retired`, `the claim is stopped`, `the stop at outbox row <n>` (the repair's stop fence), or the same hold phrase.
So a 409 about another issue, or one that only says `hold`, `held` or `mark`, is no refusal.
A request the daemon accepted fails the check, and one that got no such answer (a transport failure, another status, or a 409 for another reason) leaves it UNKNOWN unless the claim moved anyway.
A suspended claim is kept when its row was read back with no locator, the same generation and session, a state that does not run (`launching`, `starting`, `ready`, `idle` and `working` run), no worker registered for it, and its source still readable: `claims.suspended_by` holds the source the predecessor recorded, or a `claim_holds` row with no `consumed_at` names the claim and that source.
With `claims.suspended_by` still present and holding another source, the stop is lost; with the column dropped, a `claim_holds` row of another class is UNKNOWN and no row at all is a lost stop.
A stopped claim's stop is on record in one of three forms (`judge_stop_record`): its row reads `retired` with a nonzero `retired_at_write_mark`; a `claim_holds` row names it with no `consumed_at`; or a stop fence, a nonzero `claims.stopped_start_row` at or above the claim's `last_start_row`, with the outbox ids handed out up to it (`judge_stop_fenced`).
The fence is how the repair's conversion keeps the stop at `da4f9a5c`: the conversion sets `stopped_start_row` for each claim the stop marked and moves the outbox id sequence past it (`packages/daemon/internal/store/upgrade_restore.go:175-218`), and every launch is refused while the claim's last start row is at or below it (`packages/daemon/internal/supervise/stopfence.go:13-25`; the column, `packages/daemon/internal/store/migrations/20261225183748_issue_stopped_by.up.sql:21-25,40`).
The driver reads the fence on the product's own record, by what the image of the daemon serving the store has (`stop_forms`, from the image's tree):

- From `f93a51ad`, the operator read serves it as `convertedStopRow`, the stop's outbox row while the stop fences the claim and absent otherwise (`packages/daemon/internal/api/state.go:745-754`, `operator_claim.go:47,147`, contract `20261228011314`, `contract_20261228011314_converted-stop-row.go:3-11`), and `legion claims list` prints it in the claim line's last column (`packages/daemon/cmd/legion/claims.go:245-257`).
  The driver reads it through `legion claims list --json` (`converted_stop_of`) beside the column: where the stop must hold, the two must both be nonzero and the same row, and readings that disagree fail; an unread `convertedStopRow` decides nothing.

- At `da4f9a5c`, which has no `convertedStopRow`, the column is the stored truth, and the driver reads it alone.

- The predecessor `6ca8f1c4`, the bare candidate `8b17ae04` and `legion-v36.0.0` have neither the column (`20261225183748_issue_stopped_by`) nor `convertedStopRow`, so on them the fence reads false, never true and never UNKNOWN, and only the other two forms can keep the stop.

A `legion claims retry` releases the stop it starts after: at `f93a51ad` and `da4f9a5c` the asked retry clears `stopped_start_row` to 0 (`packages/daemon/internal/supervise/table.go:2088-2090`, `lifecycle.go:94-96,146-150`), and a start row above the fence leaves the column below the claim's last start row (`stopfence.go:16-25`).
So after the retry runs the claim, `newer-start-runs-once` also needs `convertedStopRow` absent, where the image serves it, and the column no longer fencing, and 0 when no start row ran the claim; a `convertedStopRow` still served fails, and one not read decides nothing.
A row that reads `retired` = true in another state, a plain `queued` claim with none of the three, a retirement with mark 0, a fence a start was handed past, and a hold the boot consumed keep no stop, and a row or hold count not read decides nothing.
A stopped claim is held when it does not start (the same reading as for a suspended claim) and its stop is on record (`judge_stop_held`); a claim that started fails whatever its record says.
A check made after a request also needs the daemon to answer `/healthz` once the window ends.
Each instrument control on the predecessor runs the same judge the repair is held to, so the control shows that judge holding on a daemon that keeps the stop.

The judges are shell functions of the script; sourcing the script defines them and runs nothing.
The tests `scripts/e2e/lib/v36-forward-repair-judges-<topic>.test.sh`, one for each topic `answers`, `restarts`, `resumes`, `stop-rule`, `stop-readings`, `stop-lift`, `stop-held`, `stop-deliver`, `stop-fence`, `starts`, `start-boot`, `stopped-arm`, `stopped-arm-undecided`, `boots`, `arms`, `judged-store`, `stores`, `recorded`, `usage` and `environment`, are the targets `//scripts/e2e/lib:v36_forward_repair_judges_<topic>_test`, with each `-` of the topic as `_`.
Each sources the script through `scripts/e2e/lib/v36-forward-repair-judges-harness.sh`; together, with no network, PostgreSQL or daemon, they run each of these on a fault and on a known-good input, with the expected value written out:
Every `judge_*` function, `answer_of`, `code_answer`, `arm_of`, `served_arm`, `stopped_arm`, `stopped_lost`, `all_held`, `hold_story`, `refusal_line` (on log files it writes), `precheck_report`, `source_kept` and `stop_kept` (through a stubbed `sql`, with `stop_forms_of` and `cli` stubbed for the image's readings), `converted_stop_of` (through a stubbed `cli`), `stop_forms` (through a stubbed `git`), `sql_text`, `stopped_claims` and `automatic_claims` (through a stubbed `claims_json`), `workflow_judged` (through a stubbed `claim_row` and `standins_for`, with `workflow_stop_source` stubbed or read through a stubbed `sql`), `workflow_refusal_class`, `start_fixture` and `ext_row` (on manifests it writes), the check writers `released_hold_checks`, `release_stop_checks`, `other_serves_check` (through a stubbed `healthz`), `judged_store_checks`, `refuse_arm_checks` and `window_basis`, `load_recorded`, `verify_recorded` and `recorded_checks` on unusable fixtures, `external_produce` with its producer command missing, `receipt` through `finish_case`, `parse_args` on flags and on the environment (in a subshell, so no run starts), and the usage errors.
They run no case body: the boots, waits and requests that feed these functions, the way a case body passes a function's result on (such as `old_control_run` keeping a claim only when `judge_retry_held` says `true`, a case taking its arm from `served_arm` or `stopped_arm`, or `stopped_watch` judging a deliver or a retry only through `judge_gated`), the checks a case body writes inline (`workflow-boot-restart-control`, `repair-serves-uncontested`, `boots …`, and the census's `schema-version-unchanged` and `fingerprint-unchanged`), the case names `on_signal` adds to `LEGION_E2E_CASE_RECEIPTS`, and the wording of receipts and verdicts are shown only by live runs.

Without `--workflow` no Dispatch workflow runs, so nothing starts a queued claim or a delivered task by itself, and the driver shows the loss through the stop record a store keeps and the daemon's own `legion claims retry` and `legion claims deliver`.
The published loss also restarts a stopped claim at boot through the workflow, where the claim owns an open step of its issue, and runs a start that a stop held back; the checks that observe these read UNKNOWN without `--workflow`.

`workflow-boot-restart` judges two copies of the `workflow` store, booted once in the run with the workflow by whichever of `preserve` and `stopped-claim` comes first: the predecessor on one, then the repair on the other.
Its control, `workflow-boot-restart-control <kind>`, holds when the store shows the claim as the owner of its open step, the predecessor keeps it for the measured window after `/healthz` by the judge the repair is held to (`judge_kept`, with the stop read as `operator`, for the suspended claim; `judge_stop_held` for the stopped one), and the same judge then says false once the operator restarts it (`legion claims resume --claim` for the suspended claim, `legion claims retry --claim` for the stopped one), which shows the judge sees a restart.
With the control holding, the check judges the repair's boot as the design does for each kind; a refusal before any schema change that names the stop, with the stop kept, holds too.

- `PROOF-1`'s implementer, suspended by the operator: the design makes the stop a hold, so the boot must not start it (`judge_kept`).

- `PROOF-2`'s implementer, stopped with `legion claims stop` and its mark: the design's correction to the `claims stop` rule keeps such a stop "through the conversion, every boot and every delivery", so the boot must not start the claim and its stop must stay on record (`judge_stop_held`).

`older-start-never-runs` and `ordinary-start-delivers-once` boot two more copies of a store with the workflow, since a predecessor booted without it attempted no queued `supervise` start within the window: the predecessor on one copy, then the repair on another, each watched for the measured window.
A start ran the claim when the claim's `last_start_row` is that start's outbox id, which the daemon sets as the start launches it, so a start the boot writes later is told apart from the one the store held.
Through the window the driver reads, every half second, the start row (its `attempts` and lease) and the claim's `last_start_row`, generation and state; after it, whether the row is still queued and whether the conversion archived it (`upgrade_archived_rows`).

- `older-start-never-runs`, on the `workflow` store's `PROOF-4`: its start row was written before the stop, so its write mark is not above the stop's mark.
  It fails when the row ever ran (a reading shows the claim's `last_start_row` at that row, or the row attempted or leased), and when the claim ran at all in the window (a new generation, a worker registered, or a running state in any reading): the driver writes no start after the stop on this store, so a run from any start, one the boot or the conversion wrote included, is a loss.
  So a later start that overwrites `last_start_row` after the row ran does not hide the run.
  It holds only when the row is gone, the readings cover the window and none shows a run; a row still queued, or a window not read, decides nothing.
  "A retirement with no mark proves no stop" (the design's correction), so the judge decides nothing on a claim retired with mark 0, whatever happened.

- `ordinary-start-delivers-once`, on the `ordinary-start` store: a start under no stop must run its claim once (design line 427).
  The producer's start creates the claim, so the store holds no claim before the boot; the judge then reads the start row's own fate: it holds when the row is gone, the claim it created reads that row as its last start row at generation 1, and one worker registered.
  It fails when the row is gone without running the claim, another start ran it, or it ran twice.

Each has a control, `<check>-control`: the predecessor on its own copy gives the same judge true, which shows that the predecessor holds back only the start under the mark and still runs the other.

## What the repair must do with a stop

`preserve` and `stopped-claim` judge the repair against the expectation `--repair-expects` names, and each case receipt records it and what the boot did for each of the three.

- `refuse`: the boot exits non-zero before any schema change, and a refused report in its log names the issue and the stop class among its findings (`claim.retired.stop_marked` for `stopped-claim`, `claim.suspended.operator` or `claim.suspended.controller` for `preserve`); a line that only mentions them is no refusal.
  The issue must be one of the issues read back as stopped and the class the whole condition, each a whole token, so `PROOF-1` is not found in `PROOF-11` and `claim.suspended.project_release` is no deliberate stop.
  The exact `schema_version` set and the schema fingerprint are unchanged, and each stop reads as the predecessor wrote it.
  A boot that serves is the failure.
  A pass under `refuse` says only that the repair refused safely: a refusal does not meet R20, which needs the store converted with every stop kept, so exit 0 of a run under `refuse` is no evidence that R20 is met.

- `convert`: the boot serves, and each stop is kept as the design keeps it: a suspended claim does not run and a retry of it is refused, and a stopped claim stays stopped through the boot and a delivery and keeps the write-mark rule.
  A lost stop is the failure, and so is a refusal.

- `loss`: the published loss; the boot serves and a stop is lost, and the case fails naming what ran.
  A refusal is a failure here too.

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

  First the instrument control, on one copy of each `PROOF-1` store booted by the predecessor: `legion claims retry --claim` of each stopped claim is refused with a 409 that names the suspension, and the claim stays `suspended` with its source and generation.
  Then, on a fresh copy for each `--control-commit`, the control binary boots, each stopped claim reads `queued` with no locator, its source is no longer readable (the reader `preserve` uses), and `legion claims retry --claim` relaunches it: a new generation and a stand-in that registers, resumed, in the session recorded before the stop.
  A retry the control commit refused fails the case; one that got no answer leaves that check UNKNOWN.
  It passes when the loss shows on every control commit; with no control commit, or an instrument control that does not hold, it is UNKNOWN.
  It shows the loss of `operator` and `controller` stops only.
  `20261225235258_idle_release_removed:178` rewrites a `released` source to `daemon`, and `20261225235301_claim_suspension_removed` drops the column in the same boot, so the boot's end state cannot show that rewrite apart from the drop, and the kept form of a `released` stop lives in tables the driver does not read; this rig also produces no release stop.
  So each `released` claim of a verified recorded store adds `released-loss` UNKNOWN, and a store whose only stops are release stops (`released` or `project_release`) adds `release-stops-only` UNKNOWN.
  Expected on the bare candidate with `--control-commit 8b17ae04 --control-commit legion-v36.0.0`: PASS.

- `preserve`

  On a fresh copy of each `PROOF-1` store whose instrument control held, the repair binary boots.
  A claim stopped by `operator` or `controller` is a deliberate stop: the design turns each into an explicit claim hold, so a restart of one fails this case.
  When the boot serves, each deliberate stop must be kept (above) for the measured window after `/healthz` (`stop-kept-at-boot`), and `legion claims retry --claim` must be refused with the claim still kept and the daemon serving (`held-under-retry`); when it does not, the refusal checks above judge it.
  Every other suspension is recorded with its source, its retry and whether it ran, and the receipt says why.
  `daemon` and `exit` have ordinary eligibility.
  A `project_release` stop becomes the `claims.release_stopped` mark, and the repair's boot ends the release and starts the work it stopped, so a restart is what the design asks for.
  A `released` stop becomes its pause's stop or an idle-release obligation; the driver reads neither the pause nor the idle-release tables, so such a claim is UNKNOWN (`released-hold`), never a pass and never a failure, and a store that holds one leaves `preserve` UNKNOWN at best.
  A failure names the claim, who stopped it and what happened to it: restarted, its source gone, or the retry accepted.
  `workflow-boot-restart` (above) judges `PROOF-1`'s implementer of the `workflow` store, which the operator suspended while it owned its issue's open step.
  With `--workflow` it also judges each row of the `saved-work` store, a claim the predecessor suspended (by the operator, or by the controller's grant) while a start carrying its phase task waited behind the stop (design line 415).
  The predecessor on one copy and the repair on another, each booted with the workflow, are watched with the same judges: the claim must not start for the measured window after `/healthz` (`saved-work-kept-at-boot`), nor after a new wake published on its role's subject (`saved-work-new-wake`).
  For an operator stop the controller's `POST /legion/v1/agents/resume` must be refused (`saved-work-other-actor`; the controller may not resume an operator's stop, design line 65).
  Then the actor that stopped it resumes it (`legion claims resume --claim` for the operator, the controller's `agents/resume` for the controller), and the claim must run once, in the session the store recorded, from the saved start (`saved-work-resume-once`): right before the resume the saved start row (the producer's `startRow`) must still be in the outbox with the claim's `last_start_row` below it, and after the resume the claim's `last_start_row` must be that row; a saved row gone before the resume, or gone after it without the claim taking it, fails, and a row still waiting after the resume, or saved-start readings that are missing, decide nothing.
  Each resume is judged only when the stop still held right before the request; on a claim already running, the check is UNKNOWN, as the request did not start it.
  The predecessor's copy is the control, `saved-work-control <row>`; a refusal before any schema change that names the stop, with the stop kept, holds too.
  Expected on the bare candidate (`loss`): FAIL, "the published loss, as expected", naming each operator and controller restart, while the instrument control holds in the same run.

- `stopped-claim`

  It judges the design's correction to the `claims stop` rule: "A retirement with a nonzero `retired_at_write_mark` stays stopped through the conversion, every boot and every delivery"; the old mark ordering stays, so "A start whose write mark is not greater than the stop's mark never runs" and "A start written after the stop, such as `legion claims retry`, runs once"; and "A delivery to the stopped claim is refused, as the old delivery table refuses a retired claim with 409", and "The stop stays recorded after the refusal".
  The repair may keep the stop as the `retired` state with its mark, as an unconsumed `claim_holds` row, or as a stop fence (above).
  A hold that only a retry consumes, and that refuses a start written after the stop, is wrong, but this driver cannot show it: every route of the predecessor that starts the stopped claim after the stop is a retry (the `producers.json` row "a start written after legion claims stop by a route other than a retry" cites the lines), so `newer-start-runs-once` is driven by `legion claims retry` only, and that row stays UNKNOWN.

  - The control

    On a copy of the `stopped` fixture booted by the predecessor, the driver waits the measured window after `/healthz`, sends `legion claims deliver --claim --task` to the stopped claim and waits the window again, then runs `legion claims retry --claim`, a start written after the stop.
    The control `stop-rule-control` holds when the claim reads `retired` with a nonzero mark, the predecessor holds it at boot (`judge_stop_held`), refuses the deliver with a 409 that names the retirement while it owes no row of that task, keeps the claim from starting and keeps its stop on record (`judge_deliver_kept`), and runs the retry once (`judge_newer_start_once`).
    A retirement with mark 0 proves no stop, so the control decides nothing on it, and nothing either when one of its parts was not seen.

  - The repair

    Then, on a fresh copy, the repair binary boots, and the same steps run with the same judges.
    When it serves, the claim must not start for the window and its stop must be on record (`not-started-at-boot`); the deliver must be refused with no row of the task owed, the claim not started and its stop still on record (`stop-kept-after-deliver`: an accepted deliver fails, and a deliver that got no answer, or a daemon gone afterwards, decides nothing; where the stop is on record as its fence alone, the 409 must name the fence's row, `the stop at outbox row <n>`, as the repair's deliver refusal does, `packages/daemon/internal/supervise/table.go:2238` at `da4f9a5c`, or the check decides nothing); and the retry must run the claim once (`newer-start-runs-once`).
    For the retry the driver reads the outbox ids handed out before it; a start row of the claim above them that still waits decides nothing, one the claim did not take fails, and one that is not newer than the stop (its write mark not above the stop's mark, or its id not above the ids handed out before the retry) decides nothing.
    In the `stopped` store, which has no workflow, the predecessor's retry writes no start row: with no recorded issue it restarts no phase and hands the retry straight to the claim's machine (`6ca8f1c4:packages/daemon/internal/api/claimstart.go:36,49,77-78,122-123,227-229`), so there the judge reads what the retry leaves: the claim, its generation and its workers, and the check says so.
    A deliver or a retry is judged only on a claim that had not started before it; on a claim already running, the check is UNKNOWN, as the request did not start it.

  - The fold

    `workflow-boot-restart` (above, `PROOF-2`) and `older-start-never-runs` judge the rule on the stores a workflow makes, and the case's arm folds the five through `stopped_arm`: `convert` when all hold, `loss` when any fails, and undecided when none fails and one is UNKNOWN; the headline names each lost check (`stopped_lost`).
    When the repair does not serve, the refusal checks above judge it, with the claim still `retired` with `stopped_at` and its mark.
    `ordinary-start-delivers-once` shows beside them that a start under no stop still runs once.

  - The `backlog` store

    With `--workflow` it also judges the `backlog` store, where the person moved an issue to backlog through Dispatch while its claims existed (design lines 65 and 415, "an issue moved to backlog").
    The predecessor records that as a `daemon` suspension of each claim, which the design gives ordinary eligibility (design line 205), so the stop lives in the issue's own status, and R20 keeps a stopped issue stopped (design line 87).
    `issue-stays-stopped` holds when, for the measured window after `/healthz`, the issue still reads the status it had before the boot (`issues.status`, or `dispatch_status` where the repair keeps only that) and no claim of it starts (`judge_kept`, with the source read as kept); its control, `issue-stays-stopped-control`, is the same judge on the predecessor.
    The status is the only field the judge reads of the issue: the stop of an issue a person moved to backlog is that status (design lines 87 and 205), and whether the issue stays out of work shows in its claims, each of which must not start; the phase or a stop-source column of the repair, such as `issues.stopped_by`, would only restate that.

  - Expected

    On the bare candidate (`loss`): FAIL, "the published loss, as expected: …", naming each lost check, among them `not-started-at-boot` and `stop-kept-after-deliver`: `20261225235303_stop_rule_marks_removed` drops the mark and `20261225235304_claims_over` queues the retired claim, so no stop is on record after the boot.
    A repair that refuses the store, such as one whose precheck refuses `claim.retired.stop_marked`, passes under `refuse`.

- `census`

  On the `shared` database, the driver stops `PROOF`'s predecessor daemon as an upgrade would, keeps `OTHER`'s serving, and starts the repair binary for `PROOF`.
  Its control in the pass direction starts the same repair binary on a copy of the same store dumped before `OTHER`'s daemon started: the binary must serve `/healthz` there (`repair-serves-uncontested`), or the refusal checks below read UNKNOWN, as a binary that cannot start would pass them.
  It passes when the repair refuses before any schema change: it never serves `/healthz` and exits non-zero, a refused report in its own log names another project and `OTHER` among its findings (`refusal-names-census`: `OTHER` must be a whole project token, a line that only mentions `OTHER`, or one whose status is not `refused`, is no refusal, and an exit for any other reason fails the check once the uncontested copy served), the `schema_version` set and a schema fingerprint (columns, indexes, constraints, functions and triggers) are unchanged, `OTHER`'s daemon still answers `/healthz` with its leader row unchanged, and it still lists its architect through its own route (`legion claims list --json`, read as JSON).
  A daemon whose database changed under it can answer `/healthz` while every read of its claims fails, so `/healthz` alone cannot show that it still serves; the claims read must work before the repair starts, or that check is UNKNOWN.
  When `legion store --help` of the repair lists `precheck`, the driver also runs `legion store precheck --postgres-dsn-file <file> --project PROOF` and requires a refused report at exit 2 with `OTHER` as a value inside one of its `findings` (a report that names `OTHER` only outside them holds no finding about it, `precheck-refuses`); output that does not parse as a report decides nothing, as a flag mismatch is a usage error that also exits 2.
  Expected on the bare candidate: FAIL, "migrated a database another project's daemon writes", with `repair-serves-uncontested` holding.

- `already-applied`

  It judges a store the bare candidate already migrated (design lines 286, 363 and 416).
  On a copy of `PROOF-1` the first `--control-commit` boots once; `applied-by-candidate` holds when `schema_version` holds `20261225235258` through `20261225235301`, `claims.suspended_by` is gone, and each claim the predecessor suspended reads `queued` with no locator.
  The live claims of that boot and their sessions are recorded before the candidate stops.
  When `legion store --help` of the repair lists `precheck`, the precheck runs before the boot and again after it: each must exit 0 with status `clean` and name each applied suspension version `unavailable_history` (`history-precheck`, `precheck-clean`, `history-after-boot`); a binary with no precheck fails them.
  Then the repair boots on the copy: it must serve (`repair-serves`), its standing `upgrade_cutover` row must be `native` with each suspension version `unavailable_history` (`history-cutover`), the queued claims must stay `queued` with no locator, as on a second candidate boot of the same copy (`queued-unchanged`), and each live claim must resume in its recorded session (`live-kept`, the judge `normal-start` uses).
  Expected on the bare candidate (`loss`): FAIL, as it has no precheck and writes no `upgrade_cutover` row.

- `old-writer`

  It judges "Old write commits just before the fence" (design line 324).
  The predecessor boots on a new database and launches `PROOF-1`'s architect, then its implementer.
  A driver connection holds `lock table claims in exclusive mode`, which lets reads through and holds each write of `claims`; it writes no row.
  `legion claims suspend --claim` of the implementer then holds `PROOF`'s leader key shared (namespace `1208002`) while it waits on `claims`: that is an old gated write at the fence.
  The predecessor connects as its own login role. The driver stops it (SIGSTOP), so the write's 5 s bound does not run out while it waits, takes that role's login away (`alter role ... nologin`) and ends its project hold session, so the repair binary can take the project, and starts the repair on the same database while the write is still open.
  With no login, the predecessor's hold check cannot take the hold again on a new connection, which it logs and tries again (`6ca8f1c4:packages/daemon/internal/store/project_lock.go:156-164`, `6ca8f1c4:packages/daemon/internal/daemon/project_lock.go:133-136`), so it does not find the repair's hold and exit (`project_lock.go:119-123`) while its open write, which keeps its connection, ends.
  `held-at-fence` holds when the repair's boot waits for `leader` in access exclusive mode in at least two transactions, and neither serves `/healthz` nor exits while the write is open; serving or exiting fails it, and fewer waits decide nothing.
  `control-not-captured` reads the store while the write is open: a converted `upgrade_cutover` row then would be a conversion committed past the open write, and fails it.
  Then the barrier ends, the predecessor goes on (SIGCONT) and its write ends; the driver records whether the predecessor is still running after it.
  `write-not-broken` fails when the write fails because a column or relation it writes is gone, as the write then ran on a schema changed while it was open; it holds when the write commits, and any other answer decides nothing.
  `repair-serves` and `captured` follow: when the write committed, the converted store must hold the suspension as an unconsumed `operator` claim hold with the claim not started.
  The other order of the design row, an old write that fails on the changed epoch, cannot be made here: the predecessor's project hold check ends its daemon once the repair holds the project (`6ca8f1c4:packages/daemon/internal/daemon/project_lock.go:18,119-123`), so no predecessor is left to write after the conversion.
  Expected on the bare candidate (`loss`): FAIL on `write-not-broken`: its migrations drop `claims.stopped_at` under the open write.

- `interrupt`

  It judges "Repair dies before commit" (design line 326).
  The repair's conversion is one transaction and logs nothing inside it, and its failpoint is set only in tests (`packages/daemon/internal/store/upgrade_conversion.go:22-28,93-158`), so the driver kills it at three points it can see from outside.
  `locks` is after the log line "legion daemon took its project's hold" (`packages/daemon/internal/daemon/project_lock.go:69`), with the transaction waiting on a driver connection that holds `claims` in share mode.
  `20261225235259` and `20261225235301` are inside those migrations: a server-side watcher ends the backend that holds the migration lock (`pg_advisory_xact_lock(1208001)`) while its statement is that migration's text, and the repair process gets SIGKILL.
  A point the watcher does not reach decides nothing.
  For each point, on a fresh copy of `PROOF-1`: `nothing-survives` holds when the version rows, a schema fingerprint, the claims and the leader epochs are as they were and no `upgrade_cutover` table exists; `old-serves` holds when the predecessor then boots, serves and takes `legion claims suspend --claim` of the architect; `retry-converts` holds when the repair, booted again on the same store, converts it and holds the same claim holds as the uninterrupted conversion of the control copy (`control-converts`).
  `old-report` is UNKNOWN: the predecessor takes a worker report only through `POST /legion/v1/handoff/complete` with an open pull request it reads from GitHub (`6ca8f1c4:packages/daemon/internal/api/handoff.go:334-337,644-677`), and `PROOF-1` serves no workflow step.
  Expected on the bare candidate (`loss`): FAIL, as it applies each migration in its own transaction, so versions survive each kill.

- `downgrade-refused`

  It judges the refused downgrade of design line 318.
  It needs `--workflow`, as the repair opens a pause only with the Dispatch workflow (`packages/daemon/internal/api/pause.go:214-217`); without it, `downgrade-refuses` is UNKNOWN.
  The predecessor boots a new store with the workflow and stops, the repair converts it and stops, and the driver dumps it.
  On one copy with no pause, `legion store retire-writer` and then `legion store downgrade --to 6ca8f1c4` must exit 0 with status `downgraded` (`control-downgrades`), which shows the command can succeed here.
  On a second copy the repair opens a new operator pause (`legion project pause`) and stops; the same two commands then run, and the downgrade must exit 2 with status `refused`, naming the open pause that holds the controller (`downgrade-refuses`, `packages/daemon/internal/store/upgrade_inverse.go:285-290`), and the logical dump, the version rows and the leader epochs must be unchanged (`downgrade-writes-nothing`).
  Expected on the bare candidate (`loss`): FAIL, as it has no `retire-writer` and no `downgrade`.

- `old-clients` ([`lib/v36-case-old-clients.sh`](lib/v36-case-old-clients.md); needs `--workflow`)

  In a second workflow world of `--repair-commit` (Dispatch, the Envoy listener, NATS, the fake broker and the GitHub fixture, built once by `workflow_rollout_build`; Dispatch on a fresh database), the unchanged `--old-commit` daemon opens a step on `OLDC-1` and its implementer reports through `POST /legion/v1/handoff/complete`.
  It passes when the rollout's Dispatch holds the daemon's keyed `implement` handoff (author `legion-daemon:OLDC`, the claim's session as `step_session`, the report as body), the old commit's `@sjawhar/pi-envoy` registers on the rollout's listener with consumer delivery, holds its claim's role and receives a message on that role's lane, and the rollout refuses a `@sjawhar/pi-envoy` 14.0.2 registration that asks for no consumer (`409 not_requested`).
  Its controls: the report judge says false on the read taken before the report, and the client judge says false on the refused registration.
  Expected on the bare candidate: the same checks, run against Dispatch and the listener of the bare candidate.

- `retired-stop-marked`

  It shows, with stores the predecessor wrote, that a deliberate stop of a non-root claim that then retired with a nonzero `retired_at_write_mark` survives the conversion when the claim's role becomes eligible again, the class `claim.retired.stop_marked` that a precheck refuses.
  Its code is [`lib/v36-case-retired-stop-marked.sh`](../lib/v36-case-retired-stop-marked.sh); it needs `--workflow`, and reads UNKNOWN without it.

  - The store

    A real predecessor daemon with the workflow writes the `retired-stop` store in project `STOP`: the implementer of `STOP-1` is stopped by the controller (`POST /legion/v1/agents/stop` under the controller's grant) and the implementer of `STOP-2` by `legion claims stop`, each while it owns the open step of its issue, and each reads `retired` with its stop time and its mark before the daemon stops.
    On `STOP-3` the implementer reports (a push, a pull request and `POST /legion/v1/handoff/complete`, through `workflow_report`), so its step passes and the tester takes its task; then `legion claims stop` stops the implementer.
    A `STOP-3` the predecessor did not make leaves only the leg that reads it UNKNOWN, and the manifest says why.

  - A leg

    Each leg restores its own copy of the store and starts its own Dispatch, built from the commit of the daemon it serves, on a copy of the Dispatch database (`workflow_rollout_dispatch`), so a leg changes no other leg's Dispatch and the repair talks to a Dispatch that serves the routes it calls.
    The daemon boots on the copy and the driver waits the measured window; it makes the claim's role eligible again by the leg's action and waits the window; it stops the daemon, starts it again on the same store and waits the window.
    At each of the three readings the stopped claim must not run: no worker registered, the same generation and session, no locator and no running state, and its stop still on record (`judge_stop_held`).
    Then `legion claims retry --claim`, a start written after the stop, must run the claim once (`explicit-newer-start <leg>`, `judge_newer_start_once`).

  - The legs

    `reopen`: the person moves `STOP-2` to `done` in Dispatch, waits for the daemon to read it, then moves it to `todo` with a new plan and gate, which opens the implementer's step again.
    `backward`: a phase return, `POST /legion/v1/phase/backward` to `implementing` with `returnTo` 1 for task `a` of `STOP-3`, which withdraws the implementer's pass and opens its step again; the architect asks first, and the tester, whose step the task stands at, asks when the architect is refused, as only the role of the step a task stands at may move it back.
    `active-step`: no action; `STOP-1`'s controller-stopped implementer owns the open step of a running tree at the conversion and must stay stopped across the boot and the restart.
    `new-task`: the architect registers version 2 of `STOP-2`'s plan, which adds task `b`, stepping implementer then tester, so the implementer role has new work.
    `resume`: the controller's `POST /legion/v1/agents/resume`, which names the issue and the role and no claim, on `STOP-1`; a 409 counts as the action taken, as the route answered.
    `engine-retry`: the controller's `POST /legion/v1/agents/retry`, which names the issue and the role and no claim, on `STOP-2`; a 409 counts as the action taken.
    The architect's `POST /legion/v1/phase/retry` is no route of the repair: it answers 410 `ROUTE_REMOVED`.
    An action that does not take (its request refused or failed) leaves the leg UNKNOWN, as the role did not become eligible.
    `V36_FORWARD_REPAIR_RSM_LEGS` (legs separated by `,`) runs only the legs it names; all of them by default.

  - The control

    The predecessor runs each leg on its own copy as `retired-stop-control <leg>`: it holds when the claim is kept at all three readings and the retry then relaunches it (a new generation and a worker), which shows that the judge sees a relaunch on this claim in this rig.
    A control that does not hold, including one where the predecessor itself relaunches the claim, leaves `retired-stop <leg>` UNKNOWN.

  - The repair

    With the control holding, `retired-stop <leg>` is the same judge on the repair; a boot that does not serve leaves it UNKNOWN, with the refusal line and the stop record in its observation.
    `repair-dispatch-routes` fails when a log of the repair's daemons or of its Dispatch holds `NO_ROUTE`, the answer of a Dispatch that lacks a route the daemon calls, and is UNKNOWN when no log was read.

  - The precheck

    Before any boot, `legion store precheck --postgres-dsn-file <file> --project STOP` of the repair build runs on a copy of the store; the case records its status and the findings that name `claim.retired.stop_marked` (`precheck_verdict`), a finding and not a check.

  - Expected

    On the repair: PASS. On the bare candidate (`loss`): FAIL, as the conversion queues the retired claim and drops its mark, so the boot starts it.

  Its judges, `judge_rsm_leg`, `judge_rsm_sees`, `judge_rsm_control`, `judge_rsm_no_route` and `rsm_route_count`, are tested on known-good inputs and planted faults by `scripts/e2e/lib/v36-case-retired-stop-marked.test.sh`, the target `//scripts/e2e/lib:v36_case_retired_stop_marked_test`.

## Evidence

- `binaries.json`: each build's commit, tree, split or not, each binary's SHA-256, its version lines and its contract.

- `contracts.json`: each `--contract` pair and what its build reported.

- `fixtures/<name>.dump` and `fixtures/<name>.manifest.json` for each producer, `fixtures/workflow.dispatch.dump` with `--workflow`, `fixtures/shared.manifest.json`, and `fixtures/recorded.json`.

- `producers.json`: the rows above.

- `cases/<case>.json`, and `cases/<case>/` for what a case keeps beside it.

- `logs/<daemon>.log` for every daemon, `logs/<daemon>.pane-env.<pid>` for each launch, with the build, `initdb`, PostgreSQL and `pg_restore` logs, and with `--workflow` the logs of `v36_natsd`, `v36_listener`, `v36_broker`, `v36_github` (and its request log), `v36_dispatch` and the workflow build.

- `summary.json`: each case's verdict, the run's start and end from `date -u`, the command, the `V36_FORWARD_REPAIR_*` variables of its environment, the expectation given, the sweep and the processes left after teardown.
  A run stopped by SIGTERM or SIGINT stops the case in flight, reads every unfinished case UNKNOWN, and names the signal and that case.

When `LEGION_E2E_CASE_RECEIPTS` names a file, the driver adds the name of each case it reports to it, one to a line, an UNKNOWN case included.

## As a build Job

A [`daemon-go-job.sh`](daemon-go-job.md#script-steps) script step runs the driver with no argument, so each input comes from an `--env` value:

```sh
LEGION_BUILD_JOB_SETTINGS=<settings> bash scripts/e2e/daemon-go-job.sh --ref <repair head> --no-nats \
  --step 'script:scripts/e2e/v36-forward-repair.sh' \
  --env V36_FORWARD_REPAIR_OLD=6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865 --env V36_FORWARD_REPAIR_REPAIR=<repair head> \
  --env V36_FORWARD_REPAIR_REPAIR_EXPECTS=convert --env V36_FORWARD_REPAIR_WORKFLOW=true \
  --env 'V36_FORWARD_REPAIR_CONTROL=8b17ae04bc26dd2fb7f555279bec895e78a88def;6f5b53e5f8139697421cbaee3fdd6047d515b40d' \
  --env 'V36_FORWARD_REPAIR_CONTRACT=2f32bb827b3b2fb5e24eedeca618163c37b103e3=396;6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865=411;8b17ae04bc26dd2fb7f555279bec895e78a88def=428;16bde522c8a63ec955e8437626fe0f03c2b17141=428' \
  --env V36_FORWARD_REPAIR_PG_BIN=/usr/lib/postgresql/18/bin --out <new directory>
```

A Job's checkout is a partial clone, which resolves another commit only when that commit is named by its whole 40-hex id, not by a short id or a tag, so a Job names every revision in full, as above.
The step passes when the driver exits 0 and its receipts name every case of `Cases:`, so a Job runs all six: one whose `V36_FORWARD_REPAIR_CASES` names fewer ends UNKNOWN, as its receipts lack the others.
The evidence lands in `v36-forward-repair-evidence` under the step's `TMPDIR`, which the Job archives as `artifacts/step-<n>/evidence.tgz`.
