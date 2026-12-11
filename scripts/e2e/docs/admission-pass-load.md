# admission-pass-load.sh

- `admission-pass-load.sh`

  The real daemon of two commits, the base and the head, at INFRA's size and under R3's load, each on a PostgreSQL 18 and a JetStream of its own.
  It reads every admission pass, each consumer's lag and each completion's next start, and prints one `RESULT` line per check and arm and a closing `VERDICT`.
  No model, GitHub App, deployed Dispatch or Docker.

```sh
LOAD_WORK=<scratch> LOAD_BASE=<base commit> LOAD_HEAD=<head commit> LOAD_DRIVER=<driver commit> LOAD_LIVE_ISSUES_SLEEP=<Y> LOAD_PASS_READ_SLEEP=<calibrated X> bash scripts/e2e/admission-pass-load.sh <mode>
```

It runs as a Job on the build farm, never on a shared host: a check's run takes 8 CPUs and 32 GiB for up to two hours.

## What it runs

For each arm the script archives the arm's commit (`git archive <commit> | tar -x`), applies the rig's sleeps patch to it (below), and the turn and rank patches to the arms each names, builds its `legion` (`go build ./cmd/legion`) and reads its daemon API contract (`scripts/daemon-contract.sh`).
It archives `LOAD_DRIVER`, which defaults to `LOAD_HEAD`, and builds the driver, the daemon package's `-tags e2e` test binary, and the OMP stand-in (`internal/runtime/tmux/testdata/omp-standin.go`) from that tree once, so both arms are seeded and driven by the same code.
The driver's tree also supplies the default sleeps, turn and rank patches, the event mix and the nats-server pin.
Each arm's daemon still builds only from its own commit.
It refuses an arm whose tree the sleeps patch, the turn patch, the rank patch, or the base's instrumentation patch, does not apply to, with a `FAIL` line.
A run whose two trees' migrations differ prints `VERDICT not-run` before any build and exits 0, since one seed serves both arms.

Each run of an arm starts its own PostgreSQL 18 with `initdb`, loaded with `shared_preload_libraries=pg_stat_statements`, and its own `nats-server -js` at the driver's `scripts/e2e/lib/live-daemon-proof.sh` pin.
It sets `track_activity_query_size=65536` so `pg_stat_activity` retains the full live-records query, including the slot subquery that identifies the backend for the planted failure.
The driver (`packages/daemon/internal/daemon/admission_load_live_test.go` and `admission_load_rig_live_test.go`) then:

- generates the seed from INFRA's shape: 3,600 live records, 300 roots waiting in the line, a cap of 157 with 157 non-P0 and 227 P0 slot holders, no P0 bound, 20 leaf roots whose planner's claim is mid-launch so the boot starts its stand-in, and every other claim operator-suspended with its session kept, so the boot starts nothing for it;

- writes the seed into the arm's database with the driver's record writers, and onto the daemon package's board stand-in (`liveDispatch`), which serves the boot listing, the issue reads, the handoff records, the delivery-rank route and the read-back of each Dispatch event the driver publishes;

  Running subtrees have separate roots in `awaiting_children`, so open children do not hold the planners whose completions the run drives.
  Each running issue has a phase row and a matching claim.
  The fixture's bare origin holds the seed commit by a full fetch: a shallow origin makes the daemon's `jj git clone` take no `main`, and every launch is then refused for an untracked `main@origin`.
  The five reviewers have entry tasks and matching claims, and the GitHub stand-in serves their pull requests and merge state so their approvals can settle.
  Each of the 300 seeded roots of the line has a `blocked_by` link to a running issue that no step finishes, and every event of such a root keeps that link, so only the roots a step mints compete for the free slots; the first boot's settle fails the run unless the state route's free count (`cap - inUse + p0`) equals the seed's.
  The blocked roots stay in the line, so every pass still reads and judges all 300, and the `c-same-decisions` dump holds them, identical on both arms.
  Every seeded slot holder is in a phase that keeps its slot without a review binding, so the boot gives none back.
  After the records, the seed writer writes the `step_starts` row of each run in progress with the engine's own boot pass (`workflow.Engine.OpenUncountedRuns`), in one transaction on the direct connection, as a production daemon holds those rows; each boot of each arm then fails the run, naming the count, when it logs `opened the runs a start of an earlier release began` with a count above 0.
  It then applies the cutover merger repair once, the real fact under its one event id `cutover-merger-repair:ACME`, as a production daemon's `processed_events` already holds it; each boot fails the run when its repair line shows the repair ran rather than being taken as a duplicate (`… the repair ran at an earlier boot`).
  Every other boot step up to the consumers' start runs at every boot, as in production, so a delay at which one of them overruns its bound is `not-run`, with that step's error as the reason.

- starts the arm's `legion start` on a held socket with runtime tmux and the OMP stand-in, a loopback HTTPS GitHub through a CONNECT proxy, Envoy's listener stand-in, the controller's wake at INFRA's 3,600 s, `LEGION_RIG_LIVE_ISSUES_SLEEP` set to `LOAD_LIVE_ISSUES_SLEEP` and `LEGION_RIG_PASS_READ_SLEEP` to `LOAD_PASS_READ_SLEEP`, and its database reached through a TCP proxy that delays each round trip by `LOAD_DELAY_MS`, with `pool_max_conns=32` in its `postgres_dsn`;
  The first boot settles before anything is measured: within 15 minutes both of its boot facts, `DaemonBooted` and the repair of the owners' acceptances, which the daemon applies beside its serving API under the fact lock, are in `processed_events`, and every consumer is caught up, or the run fails.
  At INFRA's size that boot fact holds the fact lock for tens of seconds, and longer with each millisecond of delay, so a reading taken before it ends reads a daemon whose every fact waits behind its boot.
  The settle then waits up to 5 minutes for the boot's first controller tick, its `controller-tick:<project>:<boot>:<ns>` event in `processed_events`, which the daemon applies a minute after its runtime starts (`firstControllerTick`), or the run fails.
  The next tick comes 3,600 s later, so no tick falls inside a burst or a load window: every step of every mode begins after the first tick, and no mode's run lasts an hour after a boot.
  Each report lists every tick the run applied, and the judge records a `c-coalesce` burst or a `c-keeps-up` window that a tick fell in as `not-run`, naming the tick.

- publishes Dispatch issue events and `project.updated`, GitHub check settlements and review approvals, and listener wakes straight onto JetStream in the shapes of `packages/daemon/internal/intake/testdata`, drawing each Dispatch event's issue by the class shares of `packages/daemon/internal/daemon/testdata/admission-load/event-mix.json`, and moving the board with each event;
  Each Dispatch event is first stored on the board under the next global id, as Dispatch stores an event before it publishes it (`liveDispatch.storeNext`), and its envelope's `event_id` is `dispatch-<id>`.
  The daemon reads each Dispatch event back by that id before it applies it, an issue event from `GET /api/v1/issues/<key>/events?ids=<id>` and `project.updated` from the global log `GET /api/v1/events/log`, and drops an event Dispatch does not store with `intake: a Dispatch event that Dispatch does not store was dropped`.
  The fact's `processed_events` row takes the id `dispatch-<id>`, and `project.updated`'s takes `rank:<project>:dispatch-<id>`, which the driver's waits and judges read.

- completes a phase as a planner does, with a grant and `POST /legion/v1/handoff/complete`, as the session and secret the stand-in wrote into its `standin-<pid>.json` report;

- reads the daemon's JSON log (`admission: pass`, the owed pass's failure line, `api: handoff completion answered`, the temporary `daemon: live records refresh timing (temporary)` where the arm's tree writes it, each boot's `opened the runs a start of an earlier release began` and cutover merger repair line, and each `intake: a Dispatch event that Dispatch does not store was dropped`), `GET /legion/v1/state`, each consumer's pending count and next message from JetStream, `pg_stat_statements`, and the database's `processed_events`, outbox and slots, and writes each arm's report and raw series as it goes.
  It reads the log from where its last read ended, and the live records read's counter by its `queryid`, found once, so its own reads add little to the database it measures.

The readers of those lines and reads carry no build tag (`admission_load_readers_test.go`), and their unit tests hold them to the lines under `packages/daemon/internal/daemon/testdata/admission-load/`, each captured from a real run.

A run whose daemon logs `delivery rank fallback: Dispatch serves no delivery-rank route`, and a run whose publisher reached less than 95% of a stated rate, is `not-run`.
An arm whose daemon's log in a mode holds any `intake: a Dispatch event that Dispatch does not store was dropped` line ran less load than the mode states, so that arm's result for the mode is `not-run`, naming how many such lines the log holds, whatever the check's rule read.

## The model of production's pass

The rig models what production's reads cost at INFRA's size, by caller, not what the network costs: a round-trip delay alone could not reach production's pass time, since the first calibration's base reached a median `handler` of 0.439 s at 4 ms and did not boot at 8 ms.

- Each arm's `legion` is built from its tree with `scripts/e2e/admission-pass-load-read-sleeps.patch` applied, the same patch the same way on both arms.
  It adds two sleeps, each after its reads and before its call returns, inside the caller's transaction.
  Y is inside `record.Store.LiveIssues`, the call behind `liveIssuesSQL`, for every caller: production's per-call time of that statement, 0.158 s, from 35 calls and 5.516 s of execution in 62.4 s on INFRA's database, 06:12:23Z to 06:13:26Z on 2026-12-10.
  X is inside admission's pass read alone (`admit`'s `readPass`, the read every pass takes, a tick's and a rank read's included), calibrated at the base (below).
  The daemon reads Y once from `LEGION_RIG_LIVE_ISSUES_SLEEP` and X from `LEGION_RIG_PASS_READ_SLEEP`, each a Go duration, which the driver sets to `LOAD_LIVE_ISSUES_SLEEP` and `LOAD_PASS_READ_SLEEP` for both arms; `0s` sleeps nothing, so one build per arm serves every sleep.
  The patch is in no default build and in none of the daemon's own sources, and it applies cleanly to the base `b989e76d`, to the measurement commit `e4c19f78` and to `b0d5283a`.

- The controller wakes every 3,600 s on both arms, `controller_wake_interval_seconds`' default, which INFRA's rendered `legion.yaml` leaves unset.

- PostgreSQL sits behind a 1 ms round-trip delay (`LOAD_DELAY_MS`) for every run.

- The daemon's pool holds 32 connections on both arms, as INFRA's deployment builds its DSN with `pool_max_conns=32`, where pgxpool's default is the machine's CPU count.

- The board answers the daemon's read-back of each Dispatch event inside the driver's process, so the run does not measure Dispatch's API time for that read.
  The daemon takes that read before the fact's transaction, outside the fact lock (`handleMessage` in `packages/daemon/internal/intake/consume.go`).
  Every `RESULT` line ends with `read-back: in-process stand-in, Dispatch API time not measured`.

The sleeps and the delay are a departure from the Verification document, which names none of them; it changes no check's pass rule.
Each arm's `ARM` line names the sleeps patch's sha256 and the turn and rank patches', or `none`, and every `RESULT` line and report names the model it was read under: the delay, Y, X, the sleeps patch, the arm's turn and rank patches, the base's commit and the base arm's median `handler` stage for record-writing Dispatch facts at X (read from the base arm's stage lines in `c-keeps-up`'s load window, `c-coalesce`'s series window, and `c-same-decisions`' steps).
The calibration that chose X, and the criteria read from intake's stage sample, ran from the measurement commit `e4c19f783a022392e5bebf7b51a6f0cbaec45cd5` with the same rig parts this commit carries (the 3,600 s wake, Y and X), whose daemon still wrote that sample, kept by its id and named in its results.
Every later run takes the chosen X as `LOAD_PASS_READ_SLEEP`, with Y as `LOAD_LIVE_ISSUES_SLEEP`.

## The turn patch

`scripts/e2e/admission-pass-load-turn-holder.patch` is a temporary rig-only patch, never in the default build or the daemon's sources, applied after the sleeps the same way to the arms `LOAD_TURN_PATCH_ARMS` names (`base head` by default; `head` or `none`); it applies cleanly to `b989e76d`, `e4c19f78` and `b0d5283a`.
Each fact that held its pool's fact turn longer than 5 s (50 ms in a smoke, so its short run writes the line too; `LEGION_RIG_TURN_HOLD_LONG`) logs `intake: a fact held the fact turn (temporary)` once it hands the turn on, with the fact's type, its source and event id, how long it held the turn, its wait for the fact lock, each handler's time, named by the handler's Go type, and its settle's time.
Each report counts those lines and keeps the ten longest, and the judge prints them as `TURNS` lines.
The arm's `ARM` line and every result name the patch's sha256, or `none` for an arm that ran without it.

## The rank patch

`scripts/e2e/admission-pass-load-rank-reader.patch` is a temporary rig-only patch, never in the default build or the daemon's sources, applied after the turn patch the same way to the arms `LOAD_RANK_PATCH_ARMS` names (`base head` by default; `head` or `none`); it applies cleanly to `b989e76d` and `7f434407`.
For each ask the rank reader takes (`readDeliveryRank`), once the read's fact applied, it logs `delivery rank: a read (temporary)` with the ask's id and project, when the ask committed (`asked`; admission keeps that time for the line alone), when the reader took it (`took`), the fetch's duration (`fetch_ms`), whether Dispatch answered (`answered`) or why the read is unread (`unread`), whether admission took the answer (`taken`), and the reader's failures after it and the retry backoff it kept (`failures`, `backoff_ms`).
Each report keeps every such line, and the judge prints them as `RANKS` lines: how many reads each run took and how each ended, and the time from each ask's commit to the apply of the first taken read at or after it, its median, its longest, and the five longest.
Where a `c-same-decisions` step's dumps differ, the head's result names, at each arm's dump, the last read applied before it and the next read after it: the ask's commit, the take, the apply and the outcome.
A smoke requires one such line of each arm that ran with the patch.

## The modes

- `smoke`: both arms at a seed of 5% of INFRA's size, or the arms `LOAD_ARMS` names.
  A burst of ten Dispatch events, the listed facts of `c-coalesce`, a planted failure of a pass, every completion, two minutes of load, and, last, the arm's nats-server stopped while the daemon serves, so its state route names the consumer it could not read.
  Its `RESULT smoke <arm>` line names each part a pass needs that the arm did not show.

- `c-coalesce`: 50 Dispatch issue events in 2 s across every branch of the Dispatch path, after the boot's first tick, then the listed facts in their order (the operator's P0 bound, a root of the line moved under a running tree, `project.updated`, a restart whose boot holds a root its listing shows ahead of its record, the rank read, the consumer position that releases the hold, and the restart's first controller tick), then 10 minutes of Dispatch events at 1/s.
  The tick is the restart's boot's first, a minute after its runtime starts; its pass is read from its processed event, `controller-tick:<project>:<boot>:<ns>`, as each Dispatch fact's is from its own, and the next tick comes an hour later.

- `c-same-decisions`: the scripted steps one at a time, on both arms alike: roots up to and above the cap, a P0 root at the bound, a catch-up hold and its release, a slot released, a root moved under a live tree and back 200 ms later, a planted failure of a pass (`pg_terminate_backend` of the backend running the live records read), and a stop while a pass is owed.
  The catch-up step stops the daemon, publishes a new root while it is down, records the stream target, and gates only that root's event read-back before booting again.
  It first waits up to 5 minutes after the boot serves for the boot's hold line (`admission reconcile: holding roots for the Dispatch consumer to reach a stream position`) at that target and a committed Dispatch mirror row for the root.
  While the read-back is blocked, that row must show the published sequence, the `legion` label, status `todo` and no parent, with no issue record and no applied event.
  This is positive evidence that the listing reached the daemon and satisfied admission's hold rule, not an inference from an absent issue alone.
  The state route's `admission.held` lists workflow holds, not these in-memory catch-up summaries.
  Only then does the driver open the read-back gate.
  It waits up to another 5 minutes for the event to apply, the hold's committed release line (`admission: the Dispatch consumer has caught up; releasing held roots`), and the root recorded and holding a slot or waiting in `admission.waiting`.
  The release must follow this boot's hold and reach its target by ack floor or an idle consumer, as admission's own position rule requires.
  The report keeps this evidence as `catchUp`: root, event id, issue sequence, stream target, boot and start time, hold and release lines, the held root's mirror row and read time, read-back blocked and opened times, root state and read time, both measured waits (`holdWaited` and `waited`, in nanoseconds), `bound`, and the last read error if any.
  If either catch-up wait reaches its bound, the daemon stops and the driver takes no dump for that step and drives no later input.
  It still writes the partial report and preserves the run's artifacts.
  The report lists later steps as `notDriven`, and `proof.log` gives their stop reason.
  Each completed step then settles 30 s and waits up to 120 s until the arm's rank decision is current (`GET /legion/v1/state`'s `admission.rank.unread` is null).
  Each step's report records that extra wait as `rankSettled`, a duration in nanoseconds, and whether it reached the bound as `rankBound`.
  A wait is zero if the first state read already finds the rank current, so a positive wait names a step whose rank was still unread after the 30 s settle.
  The step then dumps every issue's phase, status, tree, slot, hold and awaiting kind, the state route's admission block with its times removed and its lists sorted, and the set of notices published to the project's controller role topic, by kind and issue, excluding other topics.
  Reaching the rank wait's bound does not fail the driver test: it records the bound and dumps, and the judge records the head's comparison as `not-run`, naming every such step and arm.
  The judge requires each catch-up step's held-root evidence, the correctly ordered gate opening and release, and the root's state read after release and before its dump.
  The dump itself must contain the root's issue line and show its slot or its place in `admission.waiting`.
  The head's comparison requires this of both arms, so missing evidence or a bound on either arm makes it `not-run`, never a pass.
  The base's own result requires it of the base's catch-up step alone, so a missing or unsettled head never hides the base's own failure.
  The catch-up step also stops later input if its dump lacks the root's admission state or its rank wait reaches its bound.
  Once both arms have settled, the full dump comparison still decides pass or fail, including tree and rank differences.
  The 30 s settle is sized for the rest, one pass, one rank read and its pass: the daemon's rest is twice the summed passes of its cycle, never less than 2 s, about 14.4 s with those at X = 1.5 s.
  The settle shows none of them happened, so the rank wait reads the rank, and the catch-up step reads its release, rather than trust it.

- `c-keeps-up`: 30 minutes of Dispatch events at 1/s, GitHub check settlements at 0.5/s (5 of them review approvals) and listener wakes at 2/s, with the 20 completions spread over the window and each consumer read every minute.

- `measure`: the three checks, each arm in turn.

With `LOAD_HEAD`, `LOAD_BASE` and a new `LOAD_WORK` set for each run:

```sh
bash scripts/e2e/admission-pass-load.sh smoke
LOAD_LIVE_ISSUES_SLEEP=0.158s LOAD_PASS_READ_SLEEP=<chosen X> bash scripts/e2e/admission-pass-load.sh c-coalesce
LOAD_LIVE_ISSUES_SLEEP=0.158s LOAD_PASS_READ_SLEEP=<chosen X> bash scripts/e2e/admission-pass-load.sh c-same-decisions
LOAD_LIVE_ISSUES_SLEEP=0.158s LOAD_PASS_READ_SLEEP=<chosen X> bash scripts/e2e/admission-pass-load.sh c-keeps-up
LOAD_LIVE_ISSUES_SLEEP=0.158s LOAD_PASS_READ_SLEEP=<chosen X> bash scripts/e2e/admission-pass-load.sh measure
```

A two-arm run uploads the base's reports alone as `<RUN>/base-reports.tgz`, each `<check>.json` at the tar's root.
For the final head after the temporary samples are removed, give that object as the Job's `BASE_REPORTS` (the script's `LOAD_BASE_REPORTS` is the directory it unpacks to) and run the same measured mode with a new `LOAD_HEAD` and `LOAD_WORK`.
It runs only the head and judges it against those base reports.
The arms must have the same schema, seed, delay, Y, X and sleeps patch.
Shortened load windows cannot produce an accepted measured result.

`c-coalesce` uses the base's SQL-call counter for its negative control, never the waits log as a pass count.
The head uses pass lines for the burst and rest rule.
The rest rule checks R1's floor, `max(2 s, the last pass's duration)` after the last pass of any kind ended; the daemon's rest is longer, twice the summed passes of its cycle and never less than 2 s, so a rest it keeps holds the floor (`restViolations`).
A listed fact's own pass is matched by where it stands against the fact's own transaction, never by its fact's type alone: for a fact with a processed event, the first pass of its type, not owed, that began at or after that event's processed time (when its transaction wrote it); a pass of its type that began before it is another fact's, such as another position fact of the same boot.
The rig waits for that pass from the processed time on, so another fact's pass of the same type never ends the wait (`listedOwnPass`, `ownTransaction`, with unit rows over the measured run that showed the case).
`c-same-decisions` compares each settled dump, holds the planted failure to R2's retry, and permits only a boot or rank-read pass to admit the root after the restart.
The retry is the timer's own owed pass, which pays the owe the failure left and begins at least `max(2 s, the failed pass's read)` after the failure; both it and the failure line are required, in `c-same-decisions` and in the smoke.
The head plants the failure only once its launches have settled: no claim mid-launch; each completion root's planner's task confirmation since the boot either committed (`processed_events`) or failed (the daemon's `apply the confirmation of a task` line naming its claim, which the workflow runtime drops for the next tick to decide, and at the hourly wake no tick comes within the wait); and none committed or failed in the last 5 s (`confirmationsSettled`).
It then publishes nothing else until the retry is read.
Neither rule changes a check's pass rule; both came from the measured run of `8988ce4c`, whose head waited out the planted failure behind 22 failed confirmations and whose judge took another position fact's pass for the listed one's.
A listed fact's own pass that pays the owe first, such as a task confirmation or a controller tick, is right but exercises no retry: the step plants again, up to 3 times, naming that fact for each attempt, and fails where no attempt shows the timer's retry.
`c-keeps-up` reads lag and pending over the last 20 minutes and the 19th of the 20 next-start latencies.
Its report keeps the refresher's read, lock-wait and lock-held medians where the arm's tree writes the temporary refresh timing line, as the base does through the instrumentation patch named on its `ARM` line; the `ARM` line's `instrumented` says whether it does.

## Inputs

- `LOAD_WORK`, required: the run's scratch.

- `LOAD_HEAD`, required: the head commit.

- `LOAD_DRIVER`: the commit supplying the driver and OMP stand-in for both arms, their default patches, the event mix and the nats-server pin; `LOAD_HEAD` when unset.
  The script's first `MARK` line, each `ARM` line and each report's `driver` field record this commit.

- `LOAD_BASE`: the base commit, required unless `LOAD_BASE_REPORTS` names a directory of an earlier run's base reports, which runs the head arm alone and judges it against them.

- `LOAD_SOURCE`: the git repository holding all commits, this checkout when unset.

- `LOAD_BASE_PATCH`: an instrumentation-only patch the base tree takes before its build.
  The base's `ARM` line prints its sha256 and whether each arm's tree writes the refresh timing line, read from its non-test Go sources.

- `LOAD_LIVE_ISSUES_SLEEP`: Y, the sleep inside each live records read of both arms, a Go duration, `0s` when unset; required for a measured check.

- `LOAD_PASS_READ_SLEEP`: X, the sleep inside each pass's read of both arms, a Go duration, `0s` when unset; required for a measured check, which runs at the calibration's choice, and set by the calibration itself for each of its runs.

- `LOAD_SLEEP_PATCH`: the patch that adds both sleeps, `scripts/e2e/admission-pass-load-read-sleeps.patch` of `LOAD_DRIVER` when unset.

- `LOAD_TURN_PATCH` and `LOAD_TURN_PATCH_ARMS`: the turn patch and the arms it applies to (above).

- `LOAD_RANK_PATCH` and `LOAD_RANK_PATCH_ARMS`: the rank patch and the arms it applies to (above).

- `LOAD_ARMS`: the arms a smoke runs, `base head` when unset, or `base` or `head`.

- `LOAD_DELAY_MS`: the round-trip delay, 1 when unset, as every run of the model has it.

- `LOAD_SCALE`: the seed's share of INFRA's size, 1 when unset, 0.05 for a smoke.

- `LOAD_WINDOW`: a Go duration replacing each mode's own load window.

- `LOAD_OUT_URL`: a `gs://` prefix each run's output is copied to as it ends.

- `LEGION_E2E_NATS_BIN`: a nats-server in place of the pinned one.

## The Job

`scripts/e2e/admission-pass-load.yaml` is the Job, in the form of `packages/envoy/internal/dispatch/legion/legionbench/r8.yaml`: gVisor, the worker image by digest, the pool's Spot class, 8 CPUs and 32 GiB requested and limited.
Its opening comment lists the inputs it renders and the command that renders it; the build farm's label domain and bucket are inputs this file does not name.
The Job checks out `DRIVER` and runs its script with `LOAD_HEAD=HEAD` and `LOAD_DRIVER=DRIVER`, keeping the driver separate from both daemon revisions.
Set `DRIVER` to `HEAD` to use the same revision for the driver and the head daemon.

From an issue pod, follow the deployment's heavy-work page for a Job in `builds`:

1. Make the bundle in a git clone of the commits, `git bundle create legion.bundle <driver> <head> --not origin/main`, and stage it, and any base patch, under the bucket's input prefix, keeping the generation each upload prints and each file's sha256.

2. Render the Job, dry run it on the MultiKueue manager, and create it there.

3. Read where it runs with `job-where <name> builds`, watch its pods on that worker, and follow the log of the pod while its container runs, keeping what the follow prints in a file.

4. Read the Job's end on the manager, then delete the Job.

A suspended Job waits for a worker; it is queued, not stuck.

## Reading the log

The log is the evidence, never the Job's phase.

- `ARM <arm> commit=<sha> driver=<sha> sleep-patch=<sha256> turn-patch=<sha256|none> rank-patch=<sha256|none> [patch=<sha256|none>] instrumented=yes|no`: each arm's daemon tree and the driver revision that drives it.

- `MARK <time> <what>`: each build, each run's PostgreSQL and JetStream, and each run's exit.

- `== <step>` and `ok <step> (<s>s)`: each step of a driver's run, with what it drove or read on the lines between.

- `RESULT <check> <arm> pass|fail|not-run <reason>; model: delay <n>ms, Y <y>s, X <x>s (sleep patch <sha256>), turn patch <sha256|none>, rank patch <sha256|none>, base <commit prefix> median handler <s>s (<n> facts); read-back: in-process stand-in, Dispatch API time not measured`: the check's rule at that arm, the base commit it was compared with, the base's median `handler` at X, and the read-back the run does not measure.
  For `c-coalesce` and `c-keeps-up` the base arm is the negative control, which must fail; a base that passes makes the check `not-run`, as a base that keeps up at the chosen X does `c-keeps-up`.
  `c-same-decisions` compares the head's dump after each step with the base's; a step whose dumps differ is followed by the rank reads around each arm's dump (above).
  The head's `c-same-decisions` reason also names the driver revision, both daemon commits, each arm's rank wait at every step, and which steps were still unread when the 30 s settle ended.
  A rank wait that reaches 120 s on either arm makes that comparison `not-run`, never a pass, without removing the rank from the dumps or changing their comparison.
  Each result's reason also names the catch-up evidence it rests on, the base's for the base and both arms' for the head: root, event and target, boot start, held listing, hold and release times and positions, read-back gate times, root state and read time, both measured waits and their bounds, and the dump time relative to release.
  Missing evidence, a release at or after the dump, or a catch-up wait at its bound makes that result `not-run`.
  No rank field or other decision state is removed to make the dumps agree.

- `TURNS <check> <arm> <n> fact(s) held the turn over <s>s (turn patch <sha256|none>)`, then `TURNS <check> <arm> #<k> <fact> <source>/<event id> at <time> held <s>s (lock <s>s, <handler> <s>s, …, settle <s>s)` for the ten longest: each run's facts that held the fact turn long.

- `RANKS <check> <arm> <n> read(s): <n> taken, <n> answers not taken, <n> unread; ask to its taken read: median <s>s, longest <s>s (rank patch <sha256|none>)`, then `RANKS <check> <arm> #<k> <s>s: ask <id> asked <time>, taken <time>, fetched in <s>s, applied <time>, <outcome>; taken by <the taken read>` for the five longest waits.

- `VERDICT pass|fail|not-run`: every result read together.
  A run that printed no verdict printed a `FAIL` line naming the step it could not take, and exited 1.

Each run's output, under `out/<check>/<arm>/` and copied to `LOAD_OUT_URL`, holds the daemon's log, the driver's output (`proof.log`), the report the judge reads, the raw series (`consumers.jsonl`, `state-consumers.jsonl`, `statement-reads.jsonl`, `completions.jsonl`, and a burst's `statements.jsonl`), `pg-stat-statements.csv`, the OMP stand-in's log, and the PostgreSQL, `initdb` and nats-server logs.
A reading of `state-consumers.jsonl` whose state route answered other than 200 holds `refused`, its status and body, in place of `consumers`: the route answers `500 state unavailable` once its read waits out its own 60 s bound.
