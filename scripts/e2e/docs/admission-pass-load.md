# admission-pass-load.sh

- `admission-pass-load.sh`

  The real daemon of one or two commits, at INFRA's size and under the selected load, each on a PostgreSQL 18 and a JetStream of its own.
  It reads every admission pass, each consumer's lag and each completion's next start, and prints one `RESULT` line per check and arm and a closing `VERDICT`.
  No model, GitHub App, deployed Dispatch or Docker.
  Its `c-boot-intake` mode runs the head alone through two restarts and judges how far its durable consumers keep up while the restart's settle runs ([c-boot-intake](#c-boot-intake)).

```sh
LOAD_WORK=<scratch> LOAD_BASE=<base commit> LOAD_HEAD=<head commit> LOAD_LIVE_ISSUES_SLEEP=<Y> LOAD_PASS_READ_SLEEP=<calibrated X> bash scripts/e2e/admission-pass-load.sh <mode>
```

It runs as a Job on the build farm, never on a shared host: a check's run takes 8 CPUs and 32 GiB for up to two hours.

## What it runs

For each arm the script archives its commit (`git archive <commit> | tar -x`), applies the rig's sleeps patch and the selected turn and rank patches, builds its `legion` (`go build ./cmd/legion`) and reads its daemon API contract (`scripts/daemon-contract.sh`).
It builds the driver, the daemon package's `-tags e2e` test binary, and the OMP stand-in (`internal/runtime/tmux/testdata/omp-standin.go`) from the head once, so two-arm runs are seeded and driven by the same code.
It refuses an arm whose tree the sleeps patch, the turn patch, the rank patch, or the base's instrumentation patch, does not apply to, with a `FAIL` line.
In `c-boot-intake` it applies the boot hold patch to the head's tree after the sleeps patch, builds no base, and reads no base reports and no base migrations ([The boot hold patch](#the-boot-hold-patch)).
A run whose two trees' migrations differ prints `VERDICT not-run` before any build and exits 0, since one seed serves both arms.

Each run of an arm starts its own PostgreSQL 18 with `initdb`, loaded with `shared_preload_libraries=pg_stat_statements`, and its own `nats-server -js` at `scripts/e2e/lib/live-daemon-proof.sh`'s pin.
It sets `track_activity_query_size=65536` so `pg_stat_activity` retains the full live-records query, including the slot subquery that identifies the backend for the planted failure.
The driver (`packages/daemon/internal/daemon/admission_load_live_test.go` and `admission_load_rig_live_test.go`) then:

- generates the seed from INFRA's shape: 3,600 live records, 300 roots waiting in the line, a cap of 157 with 157 non-P0 and 227 P0 slot holders, no P0 bound, 20 leaf roots whose planner's claim is mid-launch so the boot starts its stand-in, and every other claim operator-suspended with its session kept, so the boot starts nothing for it;

- writes the seed into the arm's database with the head's record writers, and onto the daemon package's board stand-in (`liveDispatch`), which serves the boot listing, the issue reads, the handoff records, the delivery-rank route and the read-back of each Dispatch event the driver publishes;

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

- `c-same-decisions`: the scripted steps one at a time, each settled 30 s, on both arms alike, and dumped (every issue's phase, status, tree, slot, hold and awaiting kind; the state route's admission block with its times removed and its lists sorted; the set of notices published to the project's controller role topic, by kind and issue, excluding other topics): roots up to and above the cap, a P0 root at the bound, a catch-up hold and its release, a slot released, a root moved under a live tree and back 200 ms later, a planted failure of a pass (`pg_terminate_backend` of the backend running the live records read), and a stop while a pass is owed.
  The settle is at least the rest, one pass, one rank read and its pass: the daemon's rest is twice the summed passes of its cycle, never less than 2 s, about 14.4 s with those at X = 1.5 s.

- `c-keeps-up`: 30 minutes of Dispatch events at 1/s, GitHub check settlements at 0.5/s (5 of them review approvals) and listener wakes at 2/s, with the 20 completions spread over the window and each consumer read every minute.

- `c-boot-intake`: the head alone, through a held restart and a loaded restart, `LOAD_BOOT_SCENARIO` naming which ([c-boot-intake](#c-boot-intake)).

- `c-keeps-up-9x`: the head arm alone, for 30 minutes:
  Dispatch events at 2/s, GitHub envelopes at nine times the measured rate in the measured mix (`LOAD_GITHUB_MIX_FILE`), and listener wakes at 1.5/s.
  Each minute's JetStream read must show each consumer at most 10 s behind (its next message's age) from minute 5 on, and no consumer's pending count may be higher at the end than at minute 10.
  A failed read is no sample: a minute or the pending rule it leaves unread makes the result `not-run`, unless a rule already failed.
  The daemon's own `prefixLagSeconds` in its minute lines is context: a line above 10 s and missing lines are named, and decide nothing.

- `c-hot-tree`: the head arm alone, for 20 minutes:
  Dispatch events at 1/s, GitHub envelopes at the measured rate in the measured mix, and listener wakes at 2/s, and from minute 5 a burst of 1,000 check settlements for one tree in 60 s.
  The script applies `scripts/e2e/admission-pass-load-ack.patch`, so the daemon logs each acknowledgement with its stream sequence.
  A fact envelope completes at the first 100 ms poll that finds its `processed_events` row; an envelope with no fact completes at its logged acknowledgement.
  Each consumer's acknowledgement floor is recorded as context only.
  After the window the run waits up to 2 minutes for every published envelope to complete; an envelope still without a completion then is a failure.
  The other trees' facts published during the burst and the 10 minutes after it must complete within 10 s at p99 on each consumer apart (Dispatch, GitHub and wake);
  a consumer with no such fact is `UNKNOWN` and fails the run, and the p99 over all three is context.
  The hot tree's backlog must complete within 10 minutes after the burst.
  Once after the window the rig reads each fact's `processed_at` into the report as evidence; it is the transaction's start and never a completion.

  Both modes run at INFRA-9065's Verification run line, and anything else is `not-run`:
  scale 1, `LOAD_LIVE_ISSUES_SLEEP=0.158s`, `LOAD_PASS_READ_SLEEP=1.5s`, and a stated GitHub rate of nine times (`c-keeps-up-9x`) or once (`c-hot-tree`) the mix's rate.
  `LOAD_GITHUB_MIX_FILE` is refused in every other mode.

  Make the measured mix just before the run with `python3 scripts/e2e/github_mix.py --to <T>`, where `<T>` is the run's start in UTC.
  The script counts the Envoy listener's `github published ...
  result=stored` lines and its `checks settlement published` lines in `[T-24h, T)`.
  It writes the window, the two log queries, the subject filters, each kind's count, the total, the shares and the rate.
  It exits nonzero for an empty window or a subject it cannot classify.
  Use the same file for the head run and each planted-fault run.
  `python3 -m unittest scripts/e2e/test_github_mix.py` tests the counter.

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

## c-boot-intake

`c-boot-intake` holds a restart to keeping its durable consumers acknowledging while its settle (the restore of the held catch-ups and the replays of stored launch and terminal facts) runs.
It runs the head arm alone, at the rig's model (`LOAD_DELAY_MS=1`, Y 0.158 s, X 1.5 s, the pool of 32), and needs no base, no base reports and no comparison of migrations.
`LOAD_BOOT_SCENARIO` names the scenario: `held`, `loaded`, or `both`, which runs the held scenario and then the loaded one.
Each scenario is a run of the driver of its own, `TestAdmissionPassLoadBootIntake` in `packages/daemon/internal/daemon/admission_load_boot_live_test.go`, on a PostgreSQL, a JetStream and a tmux server of its own, with its own first boot, stop and restart, so no restart boots over another scenario's marked rows.

```sh
LOAD_WORK=<scratch> LOAD_HEAD=<head commit> LOAD_LIVE_ISSUES_SLEEP=0.158s LOAD_PASS_READ_SLEEP=1.5s bash scripts/e2e/admission-pass-load.sh c-boot-intake
```

### The boot hold patch

`LOAD_BOOT_HOLD_PATCH`, `scripts/e2e/admission-pass-load-boot-hold.patch` of the checkout by default, is a rig-only patch, in no default build and in none of the daemon's sources.
The script applies it to the head's tree after the sleeps patch, as it applies that one, and prints its sha256 on the `ARM` line as `boot-hold-patch`.
It adds two variables, which the driver hands only to the restart each is for, and without which the patched daemon does what the unpatched one does:

- `LEGION_RIG_SETTLE_HOLD_UNTIL`, a time in RFC 3339: the settle starts no earlier than that time.
  The held restart takes it, set to the stop plus `LOAD_BOOT_HOLD`.

- `LEGION_RIG_REPLAY_FACT_DELAY`, a Go duration: each `ClaimLaunched` fact sleeps that long in its handler, inside its transaction once it holds the fact lock, so a replay in one transaction keeps the delay for every row too.
  The loaded restart takes it, set to `LOAD_BOOT_REPLAY_DELAY`.

A run of `c-boot-intake` whose patch file is missing ends before any build with `FAIL patch: LOAD_BOOT_HOLD_PATCH names no file: <path>`, and one whose patch does not apply ends with `FAIL prerequisites: the boot hold patch (<path>) does not apply to the head tree`.
No other mode reads the patch.

### The seed

Each scenario seeds the rig's issues at `LOAD_SCALE` with no completion root: at 1, 3,600 issues, 300 of them in the line, and no free slot.
Its claims are INFRA's at its first boot of legion-v27.8.0: 18,724, of which 3,147 are not retired.
The rig records one claim for each live issue outside the line, 3,300 at full size, so the last child implementers past 3,147 are retired, and the claims short of 18,724 are historical retired claims of numbered planners (`planner-2` and on).
No seeded issue is in planning and no historical claim is a root's architect, so no boot step launches one.
Of the 3,147 claims not retired, 3,137 stay operator-suspended with no locator, and 10 are the terminal facts the restart replays, at every scale.
In the loaded scenario the 10 are child implementers stored `failed`, with no locator and no mark `supervise:<claim>:<generation>:failed`.
In the held scenario 9 are such failed claims, and the tenth is the held target, stored `ready` with its terminal mark removed.
Each failed claim is a phase worker of an issue no publisher draws, and no failed claim is an architect's: a replayed failure of an architect queues the architect's restart, which would launch processes once the outbox runs after the settle.

The held target is the first non-P0 slot holder's worker, made `launching` with an interrupted boot token, its synthetic session cleared and its start's task pending, as the rig's completion roots are, so the first boot launches it.
The driver waits past the stand-in's report until the store holds the claim ready or idle with the launch's real session and locator, and stops the daemon, which leaves the process running.
It then stores the claim ready with that locator, session, generation and tree epoch, removes its terminal mark, and marks its pod's release through `Store.ReleaseIdleIssue`, a typed role stop (`SuperviseRequest`, op `release`) as the boundary row and a typed `IssueRelease` as the teardown, so the store gives the rows their ids.
The tmux runtime releases no pod, so the run proves the wake's durable acceptance through that unfinished release, not the release's end.

After the scenario's first stop, and never before it, the driver leaves 76,000 launch rows with no `launch-started:` mark, `round(76000 × LOAD_SCALE)` in a smoke: a row at each claim's own generation, and the rest on the historical claims.
The launch the first boot wrote for the held target counts toward that total, its mark removed, rather than being added on top.
The report keeps the seed as the driver planned it and as the database held it just before the restart, with the split of the claims not retired, and the judge requires both.

### The held scenario

The first boot runs with neither variable.
The stop is the driver's time once the first daemon's stop returned.
Five seconds after the restart's `legion workflow boot stage` line with stage `outbox`, the driver publishes a Dispatch issue event of the target's issue, a role message wake to the target's claim, and a GitHub check settlement; five seconds later it publishes the next event of each stream, a Dispatch event of another issue, a `listener_ready` wake and another settlement.
Every second from the restart it reads each consumer's acknowledged floor from JetStream's consumer info, then the committed `launch-started:` marks, whether the target's launch row is marked, whether the named wake's source mark is committed, and how many `listener_wake_apply` rows the outbox holds.
An event is acknowledged by the first reading whose floor of its stream reaches the event's stream sequence.
Its waits for the restart's lines are bounded by the hold, the replays' expected time and 15 minutes of boot steps, not by the 10 minutes a boot's `/healthz` takes elsewhere.

It passes when every event is acknowledged before the restart writes `legion daemon started` and while the target's launch row is still unmarked, the wake consumer's two within 600 s of the stop and the Dispatch and GitHub consumers' within 900 s.
At the named wake's acknowledgement its source mark and a `listener_wake_apply` row must be committed, and that row must stand until the restart serves, so the wake's effect waits for the settle.
Once the restart serves, each of the 10 terminal facts must have exactly one mark and every seeded launch row its mark.
A held run whose hold is not 900 s is `not-run`.

### The loaded scenario

The settle is not held, and the restart runs with `LEGION_RIG_REPLAY_FACT_DELAY` at 15 ms, so the 76,000 replays take at least 1,140 s.
Dispatch issue events at 1/s, drawn by the event mix's class shares, GitHub check settlements at 0.5/s and wakes at 2/s are published from 60 s before the stop until `legion daemon started`.
Every 10 s it reads each consumer's acknowledged floor, then the committed marks.
A consumer's lag at a reading is the age of the oldest envelope published on its stream by then that its floor does not cover.

It passes when, from the stop until `legion daemon started`, the wake's lag stays within 600 s and Dispatch's and GitHub's within 900 s, when the replays end more than 900 s after the stop, and when the restart wrote 76,000 `launch-started:` marks; each of the 10 terminal facts must then have exactly one mark.
A loaded run whose readings leave more than 20 s unread, whose replays end within 900 s of the stop, whose delay is not 15 ms, or whose publisher reached under 95% of its stated rate is `not-run`.

### The smoke

At `LOAD_SCALE` below 1, with `LOAD_BOOT_HOLD=60s`, each scenario is held to a smoke rule of its own and prints `SMOKE-VERDICT c-boot-intake <scenario> pass|fail|not-run <reason>`.
Its `RESULT` line is `not-run` where the smoke passed, so a smoke never records a pass of the check, and no smoke bound stands for a full one.
The held smoke passes when the named wake and Dispatch event, and the next event on each stream, are acknowledged before `legion daemon started` while the target's launch row is unmarked, with the wake's acceptance as at full size.
The loaded smoke passes when each consumer acknowledges an envelope published after the restart began in a reading whose committed replay marks, read after its floors, are still below the scaled total, and when every seeded row is marked at the end.
A replay in one transaction offers no such reading, since its marks commit all together.
Both smokes expect the scaled count of launch rows and the 10 terminal facts.

### The controls

Each control is one commit over the head, run with the same patch first at smoke size and then at full size, each in a Job of its own.

- `nc-boot-intake-order` puts today's order back: `runIntake` starts in `serve`, after the settle.
  At full size the held scenario's wake is acknowledged more than 600 s after the stop; at smoke size the wake and the Dispatch event are acknowledged only after `legion daemon started`.

- `nc-boot-intake-one-transaction` applies every replayed launch in one transaction that takes the fact lock once and has no write bound (`store.WithoutWriteBound`), keeping the patch's delay for each row.
  At full size the wake's lag passes 600 s; at smoke size no consumer acknowledges an envelope from the restart's `consumers` line until that transaction commits, and each lag reading rises until the replays end.
  A control that loses the delay is no control.

The result names the Job, the head, the seeded counts with their split, the stop, each acknowledgement time, the patch's sha256 and both controls' runs.
The scheduling and start of a pod are not in this rig: `c-production` reads them.

## Inputs

- `LOAD_WORK`, required: the run's scratch.

- `LOAD_HEAD`, required: the head commit.

- `LOAD_BASE`: the base commit, required unless `LOAD_BASE_REPORTS` names an earlier run's base reports or the mode is `c-boot-intake`, `c-keeps-up-9x` or `c-hot-tree`; `c-boot-intake` reads neither the base commit nor base reports.

- `LOAD_SOURCE`: the git repository holding both commits, this checkout when unset.

- `LOAD_BASE_PATCH`: an instrumentation-only patch the base tree takes before its build.
  The base's `ARM` line prints its sha256 and whether each arm's tree writes the refresh timing line, read from its non-test Go sources.

- `LOAD_LIVE_ISSUES_SLEEP`: Y, the sleep inside each live records read of both arms, a Go duration, `0s` when unset; required for a measured check.

- `LOAD_PASS_READ_SLEEP`: X, the sleep inside each pass's read of both arms, a Go duration, `0s` when unset; required for a measured check, which runs at the calibration's choice, and set by the calibration itself for each of its runs.

- `LOAD_SLEEP_PATCH`: the patch that adds both sleeps, `scripts/e2e/admission-pass-load-read-sleeps.patch` of the checkout when unset.

- `LOAD_TURN_PATCH` and `LOAD_TURN_PATCH_ARMS`: the turn patch and the arms it applies to (above).

- `LOAD_RANK_PATCH` and `LOAD_RANK_PATCH_ARMS`: the rank patch and the arms it applies to (above).

- `LOAD_ARMS`: the arms a smoke runs, `base head` when unset, or `base` or `head`.

- `LOAD_DELAY_MS`: the round-trip delay, 1 when unset, as every run of the model has it.

- `LOAD_SCALE`: the seed's share of INFRA's size, 1 when unset, 0.05 for a smoke.

- `LOAD_WINDOW`: a Go duration replacing each mode's own load window.

- `LOAD_GITHUB_MIX_FILE`: the measured GitHub mix `scripts/e2e/github_mix.py` wrote, which
  `c-keeps-up-9x` and `c-hot-tree` require; the head run and each planted-fault run read the same file.

- `LOAD_HOT_TREE_STOP=burst-end` and `LOAD_ACK_RECORD=off`: `c-hot-tree`'s stop-before-drain and
  acknowledgement-record controls ("Hot-tree controls" below); every other mode refuses them.

- `LOAD_OUT_URL`: a `gs://` prefix each run's output is copied to as it ends.

- `LEGION_E2E_NATS_BIN`: a nats-server in place of the pinned one.

- `LOAD_BOOT_SCENARIO`: `c-boot-intake`'s scenario, `both` when unset, or `held` or `loaded`; any other value is refused with exit 2.

- `LOAD_BOOT_HOLD`: how long after the stop the held restart holds its settle, a Go duration, `900s` when unset and `60s` for a smoke.

- `LOAD_BOOT_REPLAY_DELAY`: the sleep in each replayed launch fact of the loaded restart, `15ms` when unset.

- `LOAD_BOOT_HOLD_PATCH`: the boot hold patch, `scripts/e2e/admission-pass-load-boot-hold.patch` of the checkout when unset.

Other modes read none of the four.

## The Job

`scripts/e2e/admission-pass-load.yaml` is the Job, in the form of `packages/envoy/internal/dispatch/legion/legionbench/r8.yaml`: gVisor, the worker image by digest, the pool's Spot class, 8 CPUs and 32 GiB requested and limited.
Its opening comment lists the inputs it renders and the command that renders it; the build farm's label domain and bucket are inputs this file does not name.
It renders `BOOT_SCENARIO`, `BOOT_HOLD`, `BOOT_REPLAY_DELAY` and `BOOT_HOLD_PATCH` into the container's environment and hands them to the script as the four `LOAD_BOOT_*` inputs, `BOOT_HOLD_PATCH` as a path in the checkout.
For `c-boot-intake` render `MODE=c-boot-intake`, `BASE` as the `HEAD` commit, a placeholder the checkout names and no arm runs, `BASE_REPORTS=none`, `ARMS=head`, `PATCH_GENERATION=none` and `PATCH_SHA256=none`, with `DELAY_MS=1`, `LIVE_ISSUES_SLEEP=0.158s`, `PASS_READ_SLEEP=1.5s`, `SCALE=1`, `BOOT_SCENARIO=both`, `BOOT_HOLD=900s`, `BOOT_REPLAY_DELAY=15ms` and `BOOT_HOLD_PATCH=scripts/e2e/admission-pass-load-boot-hold.patch`, and for its smoke `SCALE=0.05` and `BOOT_HOLD=60s`.
Every other mode renders the inert `BOOT_SCENARIO=both`, `BOOT_HOLD=900s`, `BOOT_REPLAY_DELAY=15ms` and that default path.

From an issue pod, follow the deployment's heavy-work page for a Job in `builds`:

1. Make the bundle in a git clone of the commits, `git bundle create legion.bundle <head> --not origin/main`, and stage it, and any base patch, under the bucket's input prefix, keeping the generation each upload prints and each file's sha256.

2. Render the Job, dry run it on the MultiKueue manager, and create it there.

3. Read where it runs with `job-where <name> builds`, watch its pods on that worker, and follow the log of the pod while its container runs, keeping what the follow prints in a file.

4. Read the Job's end on the manager, then delete the Job.

A suspended Job waits for a worker; it is queued, not stuck.

## Reading the log

The log is the evidence, never the Job's phase.

- `ARM <arm> commit=<sha> sleep-patch=<sha256> turn-patch=<sha256|none> rank-patch=<sha256|none> boot-hold-patch=<sha256|none> [patch=<sha256|none>] instrumented=yes|no`: each arm's tree; `boot-hold-patch` is the boot hold patch's sha256 in `c-boot-intake` and `none` in every other mode.

- `MARK <time> <what>`: each build, each run's PostgreSQL and JetStream, and each run's exit.

- `== <step>` and `ok <step> (<s>s)`: each step of a driver's run, with what it drove or read on the lines between.

- `RESULT <check> <arm> pass|fail|not-run <reason>; model: delay <n>ms, Y <y>s, X <x>s (sleep patch <sha256>), turn patch <sha256|none>, rank patch <sha256|none>, base <commit prefix> median handler <s>s (<n> facts); read-back: in-process stand-in, Dispatch API time not measured`: the check's rule at that arm, the base commit it was compared with, the base's median `handler` at X, and the read-back the run does not measure.
  For `c-coalesce` and `c-keeps-up` the base arm is the negative control, which must fail; a base that passes makes the check `not-run`, as a base that keeps up at the chosen X does `c-keeps-up`.
  `c-same-decisions` compares the head's dump after each step with the base's; a step whose dumps differ is followed by the rank reads around each arm's dump (above).
  `c-boot-intake` prints one `RESULT c-boot-intake head` line for each scenario it ran, its reason what the rule held or broke, then `<scenario> run: seed <the counts, with the split of the claims not retired>; stop <time>, restart, consumers line and legion daemon started, each as its offset from the stop; boot hold patch <sha256>; model: …`.
  A check result of `c-boot-intake` needs a passing line of each scenario, from one `both` run or a run of each.

- `BOOT held <event> <stream> seq <n> published +<s>s acknowledged +<s>s (after +<s>s), replay marks <n>, target launch unmarked|marked, accepted wakes <n>`: each event of the held scenario, its times as offsets from the stop, acknowledged at the latest by the first reading that showed it and after the reading before it.
  `BOOT loaded <stream> lag at most <s>s (at +<s>s) over <n> readings from the stop to +<s>s`, then `BOOT loaded replay marks <n> of <n> once the restart served`: the loaded scenario's lag and marks, and at smoke size the acknowledgement each consumer's proof read.

- `SMOKE-VERDICT c-boot-intake <scenario> pass|fail|not-run <reason>`: a `c-boot-intake` smoke's verdict, which no `RESULT` line records as a check pass.

- `TURNS <check> <arm> <n> fact(s) held the turn over <s>s (turn patch <sha256|none>)`, then `TURNS <check> <arm> #<k> <fact> <source>/<event id> at <time> held <s>s (lock <s>s, <handler> <s>s, …, settle <s>s)` for the ten longest: each run's facts that held the fact turn long.

- `RANKS <check> <arm> <n> read(s): <n> taken, <n> answers not taken, <n> unread; ask to its taken read: median <s>s, longest <s>s (rank patch <sha256|none>)`, then `RANKS <check> <arm> #<k> <s>s: ask <id> asked <time>, taken <time>, fetched in <s>s, applied <time>, <outcome>; taken by <the taken read>` for the five longest waits.

- `VERDICT pass|fail|not-run`: every result read together.
  A run that printed no verdict printed a `FAIL` line naming the step it could not take, and exited 1.

Each run's output, under `out/<check>/<arm>/` (`out/c-boot-intake/head-<scenario>/` for `c-boot-intake`) and copied to `LOAD_OUT_URL`, holds the daemon's log, the driver's output (`proof.log`), the report the judge reads, the raw series (`consumers.jsonl`, `state-consumers.jsonl`, `statement-reads.jsonl`, `completions.jsonl`, and a burst's `statements.jsonl`), `pg-stat-statements.csv`, the OMP stand-in's log, and the PostgreSQL, `initdb` and nats-server logs.
A `c-boot-intake` run's series are `boot-consumers.jsonl`, each reading of the consumers' floors and the marks, and `boot-lines.jsonl`, the restart's `outbox` and `consumers` boot stage lines and its `legion daemon started`; its report is `c-boot-intake-<scenario>.json`.
A reading of `state-consumers.jsonl` whose state route answered other than 200 holds `refused`, its status and body, in place of `consumers`: the route answers `500 state unavailable` once its read waits out its own 60 s bound.

## Production minute-line judge

Pipe the JSON array returned by `gcloud logging read --format=json` for the daemon's minute lines into `bash scripts/e2e/trees-in-flight-judge.sh --revision <revision> --from <start> --to <end> --consumers legion-go-INFRA-dispatch,legion-go-INFRA-github,legion-go-INFRA-wake`.
`<end>` must be `<start>` plus exactly 24 hours, else the judge refuses the window (exit 2).
A line whose minute ends at or before `<start>` is refused; the minute the daemon booted in, which starts before `<start>`, is allowed.
A line whose minute starts at or after `<end>` is refused.
Each line must name each `--consumers` name;
with none given, it must name the `legion-go-<project>-dispatch`, `-github` and `-wake` groups of the one project the lines name, so another project's group fills nothing.
Each consumer group must carry `applied`, a whole number; a group without it, or with another type, fails and is never read as 0.
In every whole hour `[<start> + k h, <start> + (k + 1) h)` each of those consumers must have applied something:
the sum of its `applied` over the hour's lines above 0, else the judge fails naming the consumer and the hour.
This sees a drift in GitHub's payload that leaves every message decoding to no fact, where the consumer still handles each one.
A line counts in the hour its minute starts in, and the boot minute, which starts before `<start>`, counts in hour 0;
so a fact applied in the first seconds of hour k + 1 can fill hour k, never more than one minute's line.
A line with a missing or invalid field stops the judge at once; otherwise the verdict names every rule the day breaks, joined by `; `.
An empty log is `UNKNOWN` and exits nonzero.
Run `bash scripts/e2e/trees-in-flight-judge-fixtures.sh` to exercise the passing day and fault cases.

## Production consumer-lag samples

The minute lines cannot see a consumer that stops fetching: its `prefixLagSeconds` reads 0 when nothing is delivered.
JetStream's view can.
From the deploy, run `bash scripts/e2e/consumer-lag-sample.sh --until <start + 24h> --out <file> -- <legion state arguments>`, which appends one line a minute with `legion state --json`'s `daemon.project`, `daemon.startedAt`, `daemon.boots`, each consumer's `name`, `waiting`, `oldestAgeSeconds`, `lastHandledAt`, `stalled` and `unavailable`, and `intakeGiveUps`:
each entry of the state's `intakeGiveUps.consumers` as its `name` and `open`, or null when the body has no such list (never an empty list in its place).
It ends the whole `legion state` command after 60 s, process start included.
A read that failed, ran longer or answered a body that is no state appends `{at, error}`.
It parses only the command's standard output;
`error` holds the failed read's standard error, `legion state ran longer than 60 s`, jq's reason the body could not be read, or `the state could not be read: empty body`.
Judge it with `bash scripts/e2e/consumer-lag-judge.sh --project <project> --from <start> --to <end> --started <the first sample's startedAt> < <file>`.
`<end>` must be `<start>` plus exactly 24 hours, else the judge refuses the window (exit 2).
It refuses a `--started` before `<start>`, a sample of another project or another boot, and a sample that lacks `legion-go-<project>-dispatch`, `-github` or `-wake`.
A consumer NATS does not find fails at once:
its `unavailable` begins `read the consumer's info:` and carries `err_code=10014` (consumer not found) or `err_code=10059` (stream not found) followed by a character that is not a digit;
the judge matches the code, not the description.
In every readable sample, counted or not, each consumer entry that reads an `oldestAgeSeconds` must have it at most 300.
A failed read, and a sample in which a consumer reads `unavailable` or has a null `oldestAgeSeconds` while messages wait, does not count:
more than 5 minute buckets in a row with no counted sample fail, the spans from `<start>` to the first counted sample and from the last one to `<end>` included, and the counted samples must cover at least 1,380 distinct minutes.
Each of the three consumers must handle a message in every whole hour `[<start> + k h, <start> + (k + 1) h)` of the window:
some sample must read its `lastHandledAt` within that hour, else the judge fails naming the consumer and the hour.
This sees a consumer that hears almost nothing, such as a GitHub consumer left on the filter that hears no repository, where nothing waits and every age is null.
A silence must cover a whole hour to fail.
Every readable sample must carry a give-up list: a null list, as the state gives a reader below contract 228, fails.
Between any two samples less than 60 minutes apart, no consumer's open give-ups may rise by more than 10, else the judge fails naming the consumer and the two samples; a consumer the list leaves out has 0.
No consumer's `lastHandledAt` may be more than 120 s after its sample's `at`, else the judge fails naming the sample:
more means the sampler host's clock and the daemon's node disagree.
A sample line that does not parse, such as one a sampler killed while writing left half-written, is a fault of the instrument:
the verdict is `UNKNOWN`, naming the line's number, unless a `FAIL` among the other lines outranks it.
A run, hour or minute-rule `FAIL` over minutes that unparsed lines may fill (each lies between the samples of its nearest parsed lines) adds `(N lines could not be parsed)`.
Run `bash scripts/e2e/consumer-lag-judge-fixtures.sh` to exercise its fixtures and the sampler.

## Hot-tree controls

The hot-tree commit-delay control applies `scripts/e2e/admission-pass-load-commit-delay.patch` to a scratch commit with `treelock.Take` before building its daemon;
`git apply` refuses it where `internal/treelock/treelock.go` is absent, as on main.
Every tree-scope `Take` whose roots leave out the hot tree, ACME-1, then sleeps 30 s holding its keys:
facts, and also API routes, supervise loops and outbox lanes that take tree keys.
A fact's completion in the report comes late while its `processed_at`, the transaction's start, stays early;
compare the two in the report, since no check reads `processed_at`.

For the one-key control, replace `hashtext('tree/' || t)` with `hashtext('tree/project')` in the tree-lock migration, leaving the write fence unchanged.
For the stop-before-drain control, set `LOAD_HOT_TREE_STOP=burst-end`:
the publishers stop with the burst and the daemon stops at once, with no drain wait, so whatever the burst left unfinished counts as failures.
For the acknowledgement-record control, set `LOAD_ACK_RECORD=off`:
the daemon logs no acknowledgement, so every envelope with no fact has no completion and counts as a failure.

For the GitHub-hold control, make a scratch commit of the head whose intake holds a fact 90 s before it commits when three things hold:
the fact came from the GitHub consumer, its tree is not ACME-1, and its transaction starts within the 60 s from the burst's start.
The rig gives the daemon `LEGION_RIG_BURST_START_FILE`, a file to which c-hot-tree writes the burst's start (RFC 3339) before the burst begins;
the scratch commit reads it, and holds nothing while the file is absent or empty.
The GitHub consumer's own p99 then passes 10 s and the run fails, while the pooled p99 can stay under it.
Run each control with the head run's `LOAD_GITHUB_MIX_FILE`, and keep its result with the ordinary run.
