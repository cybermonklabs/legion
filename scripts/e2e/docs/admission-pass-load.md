# admission-pass-load.sh

- `admission-pass-load.sh`

  The real daemon of two commits, the base and the head, at INFRA's size and under R3's load, each on a PostgreSQL 18 and a JetStream of its own.
  It reads every admission pass, each consumer's lag and each completion's next start, and prints one `RESULT` line per check and arm and a closing `VERDICT`.
  No model, GitHub App, deployed Dispatch or Docker.

```sh
LOAD_WORK=<scratch> LOAD_BASE=<base commit> LOAD_HEAD=<head commit> LOAD_DELAY_MS=<calibrated ms> bash scripts/e2e/admission-pass-load.sh <mode>
```

It runs as a Job on the build farm, never on a shared host: a check's run takes 8 CPUs and 32 GiB for up to two hours.

## What it runs

For each arm the script archives the arm's commit (`git archive <commit> | tar -x`), builds its `legion` (`go build ./cmd/legion`) and reads its daemon API contract (`scripts/daemon-contract.sh`).
It builds the driver, the daemon package's `-tags e2e` test binary, and the OMP stand-in (`internal/runtime/tmux/testdata/omp-standin.go`) from the head once, so both arms are seeded and driven by the same code.
It refuses a run whose two trees' migrations differ, since one seed serves both arms.

Each run of an arm starts its own PostgreSQL 18 with `initdb`, loaded with `shared_preload_libraries=pg_stat_statements`, and its own `nats-server -js` at `scripts/e2e/lib/live-daemon-proof.sh`'s pin.
It sets `track_activity_query_size=65536` so `pg_stat_activity` retains the full live-records query, including the slot subquery that identifies the backend for the planted failure.
The driver (`packages/daemon/internal/daemon/admission_load_live_test.go` and `admission_load_rig_live_test.go`) then:

- generates the seed from INFRA's shape: 3,600 live records, 300 roots waiting in the line, a cap of 157 with 157 non-P0 and 227 P0 slot holders, no P0 bound, 20 leaf roots whose planner's claim is mid-launch so the boot starts its stand-in, and every other claim operator-suspended with its session kept, so the boot starts nothing for it;

- writes the seed into the arm's database with the head's record writers, and onto the daemon package's board stand-in (`liveDispatch`), which serves the boot listing, the issue reads, the handoff records and the delivery-rank route;

  Running subtrees have separate roots in `awaiting_children`, so open children do not hold the planners whose completions the run drives.
  Each running issue has a phase row and a matching claim.
  The fixture's bare origin holds the seed commit by a full fetch: a shallow origin makes the daemon's `jj git clone` take no `main`, and every launch is then refused for an untracked `main@origin`.
  The five reviewers have entry tasks and matching claims, and the GitHub stand-in serves their pull requests and merge state so their approvals can settle.
  Each of the 300 seeded roots of the line has a `blocked_by` link to a running issue that no step finishes, and every event of such a root keeps that link, so only the roots a step mints compete for the free slots; the first boot's settle fails the run unless the state route's free count (`cap - inUse + p0`) equals the seed's.
  The blocked roots stay in the line, so every pass still reads and judges all 300, and the `c-same-decisions` dump holds them, identical on both arms.
  Every seeded slot holder is in a phase that keeps its slot without a review binding, so the boot gives none back.

- starts the arm's `legion start` on a held socket with runtime tmux and the OMP stand-in, a loopback HTTPS GitHub through a CONNECT proxy, Envoy's listener stand-in, the controller's wake every 30 seconds, and its database reached through a TCP proxy that delays each round trip by `LOAD_DELAY_MS`;

- publishes Dispatch issue events, GitHub check settlements and review approvals, and listener wakes straight onto JetStream in the shapes of `packages/daemon/internal/intake/testdata`, drawing each Dispatch event's issue by the class shares of `packages/daemon/internal/daemon/testdata/admission-load/event-mix.json`, and moving the board with each event;

- completes a phase as a planner does, with a grant and `POST /legion/v1/handoff/complete`, as the session and secret the stand-in wrote into its `standin-<pid>.json` report;

- reads the daemon's JSON log (`admission: pass`, the owed pass's failure line, `api: handoff completion answered`, the intake stage sample's `intake: fact stage timing`, the temporary `daemon: live records refresh timing (temporary)`), `GET /legion/v1/state`, each consumer's pending count and next message from JetStream, `pg_stat_statements`, and the database's `processed_events`, outbox and slots, and writes each arm's report and raw series as it goes.

The readers of those lines and reads carry no build tag (`admission_load_readers_test.go`), and their unit tests hold them to the lines under `packages/daemon/internal/daemon/testdata/admission-load/`, each captured from a real run.

A run whose daemon logs `delivery rank fallback: Dispatch serves no delivery-rank route`, and a run whose publisher reached less than 95% of a stated rate, is `not-run`.

## The modes

- `smoke`: both arms at a seed of 5% of INFRA's size.
  A burst of ten Dispatch events, the listed facts of `c-coalesce`, a planted failure of a pass, every completion, two minutes of load, and, last, the arm's nats-server stopped while the daemon serves, so its state route names the consumer it could not read.
  Its `RESULT smoke <arm>` line names each part a pass needs that the arm did not show.

- `calibration`: the base arm at the `c-keeps-up` load for 5 minutes at each round-trip delay of 0, 1, 2 and 4 ms, and 8 and 16 ms where none of those reached a median `handler` stage of 2.0 s for the record-writing Dispatch facts.
  It prints `CALIBRATION delay=<n>ms`, the smallest delay that reached it, or `CALIBRATION none medians=...`, every delay's median, and its verdict is `pass` or `not-run`.

- `c-coalesce`: 50 Dispatch issue events in 2 s across every branch of the Dispatch path, then the listed facts in their order (the operator's P0 bound, a controller tick, a root of the line moved under a running tree, `project.updated`, a restart whose boot holds a root its listing shows ahead of its record, the rank read, and the consumer position that releases the hold), then 10 minutes of Dispatch events at 1/s.

- `c-same-decisions`: the scripted steps one at a time, each settled 15 s and dumped (every issue's phase, status, tree, slot, hold and awaiting kind; the state route's admission block with its times removed and its lists sorted; the notices published): roots up to and above the cap, a P0 root at the bound, a catch-up hold and its release, a slot released, a root moved under a live tree and back 200 ms later, a planted failure of a pass (`pg_terminate_backend` of the backend running the live records read), and a stop while a pass is owed.

- `c-keeps-up`: 30 minutes of Dispatch events at 1/s, GitHub check settlements at 0.5/s (5 of them review approvals) and listener wakes at 2/s, with the 20 completions spread over the window and each consumer read every minute.

- `measure`: the three checks, each arm in turn.

With `LOAD_HEAD`, `LOAD_BASE` and a new `LOAD_WORK` set for each run:

```sh
bash scripts/e2e/admission-pass-load.sh smoke
bash scripts/e2e/admission-pass-load.sh calibration
LOAD_DELAY_MS=<chosen ms> bash scripts/e2e/admission-pass-load.sh c-coalesce
LOAD_DELAY_MS=<chosen ms> bash scripts/e2e/admission-pass-load.sh c-same-decisions
LOAD_DELAY_MS=<chosen ms> bash scripts/e2e/admission-pass-load.sh c-keeps-up
LOAD_DELAY_MS=<chosen ms> bash scripts/e2e/admission-pass-load.sh measure
```

For the final head after the temporary samples are removed, set `LOAD_BASE_REPORTS` to the kept `reports/base` directory and run the same measured mode with a new `LOAD_HEAD` and `LOAD_WORK`.
It runs only the head and judges it against those base reports.
The arms must have the same schema, seed and delay.
Shortened load windows cannot produce an accepted measured result.

`c-coalesce` uses the base's SQL-call counter for its negative control, never the waits log as a pass count.
The head uses pass lines for the burst and rest rule, and checks each measured burst handler against a tenth of the base median while the stage sample is present.
`c-same-decisions` compares each settled dump, holds the planted retry to the rest, and permits only a boot or rank-read pass to admit the root after the restart.
`c-keeps-up` reads lag and pending over the last 20 minutes and the 19th of the 20 next-start latencies.
Its report keeps the stage medians and the refresher's read, lock-wait and lock-held medians; the base's refresher source is the instrumentation patch named on its `ARM` line.

## Inputs

- `LOAD_WORK`, required: the run's scratch.

- `LOAD_HEAD`, required: the head commit.

- `LOAD_BASE`: the base commit, required unless `LOAD_BASE_REPORTS` names a directory of an earlier run's base reports, which runs the head arm alone and judges it against them.

- `LOAD_SOURCE`: the git repository holding both commits, this checkout when unset.

- `LOAD_BASE_PATCH`: an instrumentation-only patch the base tree takes before its build.
  The base's `ARM` line prints its sha256 and whether each arm's tree writes the refresh timing line.

- `LOAD_DELAY_MS`: the calibrated round-trip delay, required for a measured check; a smoke defaults to 0.

- `LOAD_SCALE`: the seed's share of INFRA's size, 1 when unset, 0.05 for a smoke.

- `LOAD_WINDOW`: a Go duration replacing each mode's own load window.

- `LOAD_OUT_URL`: a `gs://` prefix each run's output is copied to as it ends.

- `LEGION_E2E_NATS_BIN`: a nats-server in place of the pinned one.

## The Job

`scripts/e2e/admission-pass-load.yaml` is the Job, in the form of `packages/envoy/internal/dispatch/legion/legionbench/r8.yaml`: gVisor, the worker image by digest, the pool's Spot class, 8 CPUs and 32 GiB requested and limited.
Its opening comment lists the inputs it renders and the command that renders it; the build farm's label domain and bucket are inputs this file does not name.

From an issue pod, follow the deployment's heavy-work page for a Job in `builds`:

1. Make the bundle in a git clone of the commits, `git bundle create legion.bundle <head> --not origin/main`, and stage it, and any base patch, under the bucket's input prefix, keeping the generation each upload prints and each file's sha256.

2. Render the Job, dry run it on the MultiKueue manager, and create it there.

3. Read where it runs with `job-where <name> builds`, watch its pods on that worker, and follow the log of the pod while its container runs, keeping what the follow prints in a file.

4. Read the Job's end on the manager, then delete the Job.

A suspended Job waits for a worker; it is queued, not stuck.

## Reading the log

The log is the evidence, never the Job's phase.

- `ARM <arm> commit=<sha> [patch=<sha256|none>] instrumented=yes|no`: each arm's tree.

- `MARK <time> <what>`: each build, each run's PostgreSQL and JetStream, and each run's exit.

- `== <step>` and `ok <step> (<s>s)`: each step of a driver's run, with what it drove or read on the lines between.

- `RESULT <check> <arm> pass|fail|not-run <reason>`: the check's rule at that arm.
  For `c-coalesce` and `c-keeps-up` the base arm is the negative control, which must fail; a base that passes makes the check `not-run`.
  `c-same-decisions` compares the head's dump after each step with the base's.

- `VERDICT pass|fail|not-run`: every result read together.
  A run that printed no verdict printed a `FAIL` line naming the step it could not take, and exited 1.

Each run's output, under `out/<check>/<arm>/` and copied to `LOAD_OUT_URL`, holds the daemon's log, the driver's output (`proof.log`), the report the judge reads, the raw series (`consumers.jsonl`, `state-consumers.jsonl`, `statements.jsonl`, `completions.jsonl`), `pg-stat-statements.csv`, and the PostgreSQL and nats-server logs.
