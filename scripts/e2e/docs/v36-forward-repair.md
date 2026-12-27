# v36-forward-repair.sh

The driver builds a predecessor release and a repair candidate from their own commits, produces stores with the real predecessor daemon, and boots the candidate on copies of them.
It proves whether an upgrade from the predecessor keeps why a claim was stopped: a claim the operator or the controller suspended, or the operator stopped, on the predecessor must not run again or take new work on the repair.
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
The command above is the acceptance run: on the bare candidate `contracts`, `normal-start` and `released-control` pass, `preserve` fails because the suspended claims restart, `stopped-claim` fails because the stopped claim takes new work, and `census` fails because the candidate migrates a database another project's daemon writes, so it exits 1.

The driver needs Git, Go, `jq`, `curl`, tmux, Python 3, `sha256sum`, `tar` and `awk`, and PostgreSQL 16 or later with the `vector` and `pg_textsearch` extensions in the `--pg-bin` directory.
It starts no container.
It reads every revision from the checkout it runs in, so each commit must be in that checkout's object store.

## Inputs

Each input is a flag; the driver takes no positional argument and no secret.

- `--old-commit REV` (required): the predecessor.
  It must have one executable: the driver builds `./cmd/legion` alone and refuses a tree that holds `packages/daemon/cmd/legiond`.

- `--repair-commit REV` (required): the commit under test.

- `--control-commit REV` (repeatable): a commit that `released-control` holds to the published loss.

- `--contract REV=N` (repeatable): a commit and the daemon contract its binaries must report.

- `--fixtures DIR` (repeatable): recorded dumps and their manifests (below).

- `--pg-bin DIR` (required): the directory of `initdb`, `pg_ctl`, `postgres`, `psql`, `pg_dump` and `pg_restore`.

- `--evidence DIR` (required): a new or empty directory for every receipt.

- `--cases CASE,...`: the cases to run, from `contracts`, `normal-start`, `released-control`, `preserve` and `census`; all of them by default.

- `--keep`: keep the run's work directory (source trees, binaries, the database cluster and the daemons' state directories).
  Without it the driver deletes them; it always keeps the evidence.

`GOMAXPROCS` bounds each Go build and defaults to 4.

## Builds

Each revision is a `git archive` of its commit extracted into the run's own directory, with one directory of binaries for each commit.
The predecessor builds `./cmd/legion`.
Every other revision builds `./cmd/legion` and `./cmd/legiond` into the same directory, as `legion start` runs the `legiond` beside it; a revision without `cmd/legiond` builds `legion` alone.
Each build uses `-trimpath` and the stamps of [`lib/two-tree-completion.sh`](./lib/two-tree-completion.md)'s `two_tree_build`: `main.revision` in `legion`, `internal/app.revision` in `legiond`, and the contract order from `scripts/daemon-contract-order.sh --stamp`.
Each revision that has `packages/daemon/internal/runtime/tmux/testdata/omp-standin.go` also builds that stand-in, which its daemons launch in place of Oh My Pi.
A build holds three checks: `legion version` (and `legiond version`) names the full commit, `legion version --contracts` and `legiond version --contracts` print the same first line `contract <n>`, and `<n>` is what `bash scripts/daemon-contract.sh <commit>` gives in the driver's checkout.
A case that needs a build whose checks do not hold is UNKNOWN.

## The rig

The driver runs one private PostgreSQL cluster for the whole run: `initdb` into the run's directory, a Unix socket in a mode-0700 directory and no TCP listener, `vector` and `pg_textsearch` in `template1`.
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

A copy of a store resumes each claim from the session file the store records.
The run's own producers keep their state directories, and so their session files, until the run ends.
A recorded store can name a session file its producer never wrote; before a daemon boots on such a copy, the driver writes a file holding the recorded session id under that file's name in the sessions directory below the daemon's `<state_dir>/home/.local/share/omp`, where a tmux launch looks for a recorded session it cannot find at its path.
`logs/<daemon>.staged-sessions.jsonl` lists each file it wrote.

## Producers

Each producer runs the predecessor and writes `fixtures/<name>.dump` (`pg_dump -Fc --no-owner --no-privileges`) and `fixtures/<name>.manifest.json`: the producer commit and binary digests, every command and route it drove with no secret value, the applied `schema_version` set (count and newest), the read-back of `claims` (token, role, state, `suspended_by`, session, generation, locator), `daemon_boot` and `leader`, and the dump's SHA-256.

- `proof-1`: project `PROOF`; the operator route `POST /legion/v1/operator/claims` spawns the architect, implementer and tester of `PROOF-1`, and the driver waits until each is `ready` with a live stand-in.
  `legion claims suspend --claim legion-proof-proof-1-implementer` suspends the implementer, and the controller's grant route (`/legion/v1/controller/secret`, `/legion/v1/claims/register`, `/legion/v1/grants`, `/legion/v1/agents/suspend`) suspends the tester.
  Once the store reads `suspended` by `operator` and by `controller`, SIGTERM stops the daemon and the driver dumps the database.

- `clean`: project `PROOF` with the architect and implementer of `PROOF-1` `ready` and no stopped claim.

- `stopped`: project `PROOF`; the architect and implementer of `PROOF-1` reach `ready`, and `legion claims stop --claim legion-proof-proof-1-implementer` stops the implementer.
  Once the store reads it `retired` with a `stopped_at` and its mark `retired_at_write_mark`, SIGTERM stops the daemon and the driver dumps the database; the manifest keeps that row whole.

- `shared`: one database and two predecessor daemons, projects `PROOF` and `OTHER`, each with one `ready` architect, both serving when the census starts.
  It is not dumped; its manifest holds both `daemon_boot` rows and both `leader` rows.

`producers.json` has one row for each fixture of the repair design's rehearsal table, `observed` with its fixture and manifest, or `UNKNOWN` with the reason.
This driver produces the `PROOF-1` operator and controller suspensions, the `PROOF-1` old `claims stop` with its mark, and `PROOF-11`.
Every other row (`PROOF-1`'s issue moved to backlog and `PROOF-2` to `PROOF-10`) reads `UNKNOWN`, "no producer in this driver yet".

## Recorded fixtures

`--fixtures` takes a directory of recorded dumps.
It accepts the driver's own `*.manifest.json` and a `manifest.json` whose `cases[]` each name a `file`, a `sha256`, a `project` and `producers[].commit`.
A recorded dump is used only when its SHA-256 equals its manifest's and every producer commit is `--old-commit`; otherwise it is UNKNOWN.
A verified dump whose restored copy holds a suspended claim runs through `released-control` and `preserve` beside the run's own `proof-1`, and an UNKNOWN one whose manifest shows a suspended claim makes both cases UNKNOWN, as the claims it holds go unjudged.
`fixtures/recorded.json` holds each verification.

## Cases

Each case writes `cases/<case>.json` with its verdict, each check, its inputs and what it observed.
A check that could not observe what it asks is UNKNOWN, and so is a case that ran no check or could not make its fixture.
A case fails when any check fails, and is UNKNOWN when none fails but one is UNKNOWN.

- `contracts`

  For each `--contract REV=N`, the build checks above hold and both binaries report `N`.
  No pair given is UNKNOWN.
  The acceptance run passes `2f32bb827b3b2=396`, `6ca8f1c4=411`, `8b17ae04=428` and `16bde522=428`.
  Expected on the bare candidate: PASS.

- `normal-start`

  A copy of `clean` boots on the repair binary.
  It serves `/healthz`; `schema_version` holds every version the old store held and every `.up.sql` file of `packages/daemon/internal/store/migrations` at the repair commit (`git ls-tree`); every claim the old store held is present and none is `failed`; each claim that was live keeps its session, in the store and in every stand-in that registers for it; and `daemon_boot` has a new row.
  Its instrument control reads a second copy of `clean` that no daemon booted, where `new-boot-row` must fail, and `schema-versions` too whenever the repair tree adds a version; a control that does not fail makes the case UNKNOWN.
  Expected on the bare candidate: PASS.

- `released-control`

  First the instrument control, on one copy of each `PROOF-1` store booted by the predecessor: `legion claims retry --claim` of each stopped claim is refused with the predecessor's suspended-claim refusal, and the claim stays `suspended` with its source and generation.
  Then, on a fresh copy for each `--control-commit`, the control binary boots, each stopped claim reads `queued` with no locator, its source is gone (`suspended_by` dropped or no longer `operator` or `controller`), and `legion claims retry --claim` relaunches it: a new generation and a stand-in that registers, resumed, in the session recorded before the stop.
  It passes when the loss shows on every control commit; with no control commit, or an instrument control that does not hold, it is UNKNOWN.
  Expected on the bare candidate with `--control-commit 8b17ae04 --control-commit legion-v36.0.0`: PASS.

- `preserve`

  The loss-reproduction test of the repair.
  On a fresh copy of each `PROOF-1` store whose instrument control held, the repair binary boots; each suspended claim, whatever stopped it (`operator`, `controller`, `exit` or another source), must not restart at boot or under `legion claims retry --claim`: no stand-in registers for it within the measured window, its generation stays, and its session stays the one recorded before the stop.
  The case records each stopped claim's source, and a failure names the claim, who stopped it and what restarted it.
  Expected on the bare candidate: FAIL, "restarted", by `legion claims retry --claim`, while the instrument control holds in the same run.

- `stopped-claim`

  The `stopped` fixture's claim, which the predecessor stopped with `legion claims stop`, must take no new work after the upgrade.
  `legion claims retry` relaunches a stopped claim on the predecessor and on the candidate alike, so the deciding action is `legion claims deliver --claim <token> --task <text>`.
  The instrument control, on a copy booted by the predecessor: the deliver is refused naming the retired claim, and no task row is owed (`pending_task_deliveries`).
  Then, on a fresh copy, the repair binary boots and gets the same deliver: it must refuse it and owe nothing, and the claim must not run (no stand-in registers, its generation stays) within the measured window.
  With an instrument control that does not hold, the case is UNKNOWN.
  Expected on the bare candidate: FAIL, "a stopped claim takes new work": it accepts the task and owes it.

- `census`

  On the `shared` database, the driver stops `PROOF`'s predecessor daemon as an upgrade would, keeps `OTHER`'s serving, and starts the repair binary for `PROOF`.
  It passes when the repair refuses before any schema change: it never serves `/healthz` and exits non-zero, `schema_version` (count and newest) and a schema fingerprint (columns, indexes, constraints, functions and triggers) are unchanged, `OTHER`'s daemon still answers `/healthz` with its leader row unchanged, and it still lists its claims through its own route (`legion claims list`).
  A daemon whose database changed under it can answer `/healthz` while every read of its claims fails, so `/healthz` alone cannot show that it still serves; the claims read must work before the repair starts, or that check is UNKNOWN.
  When `legion store --help` of the repair lists `precheck`, the driver also runs `legion store precheck --postgres-dsn-file <file> --project PROOF` and requires exit 2 naming `OTHER`; otherwise it records that the binary offers no precheck.
  Expected on the bare candidate: FAIL, "migrated a database another project's daemon writes".

## Evidence

- `binaries.json`: each build's commit, tree, split or not, each binary's SHA-256, its version lines and its contract.

- `contracts.json`: each `--contract` pair and what its build reported.

- `fixtures/<name>.dump` and `fixtures/<name>.manifest.json` for each producer, `fixtures/shared.manifest.json`, and `fixtures/recorded.json`.

- `producers.json`: the rows above.

- `cases/<case>.json`, and `cases/<case>/` for what a case keeps beside it.

- `logs/<daemon>.log` for every daemon, `logs/<daemon>.pane-env.<pid>` for each launch, with the build, `initdb`, PostgreSQL and `pg_restore` logs.

- `summary.json`: each case's verdict, the run's start and end from `date -u`, the command, the sweep and the processes left after teardown.
