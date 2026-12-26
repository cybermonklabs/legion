# wake-pacing-plugin.sh

This driver checks wake pacing, pause/resume and plugin cutover through the real-worker rig in [`packages/daemon/internal/daemon/RIG.md`](../../../packages/daemon/internal/daemon/RIG.md).
Run it outside an issue pod: it builds the daemon and pinned listener and starts multiple real Oh My Pi processes.

## Run

Prepare two separate checkouts with their own dependencies.
The old plugin checkout must be the clean commit `f7705423a455c87742034d80b5b62f0f02a56b96`.
The other checkout supplies the daemon and replacement plugins under test.
Do not share `node_modules`: workspace imports must resolve inside their own tree.

```sh
(cd "$LEGION_E2E_OLD_PLUGIN_ROOT" && bun install --frozen-lockfile)
bun install --frozen-lockfile
TMPDIR=/absolute/scratch \
LEGION_OMP_PATH=/opt/omp/bin/omp \
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
LEGION_E2E_OLD_PLUGIN_ROOT=/absolute/old-checkout \
LEGION_E2E_WAKE_SETTINGS_DIR=/absolute/private/settings-copies \
WAKE_PACING_PLUGIN_EVIDENCE_DIR=/absolute/scratch/wake-plugin-evidence \
  bash scripts/e2e/wake-pacing-plugin.sh
```

The script takes no arguments.
Its inputs are:

- `TMPDIR`: an existing absolute scratch directory with room for builds, both plugin profiles and evidence.
  The script puts its shared native cache under this directory too.

- `LEGION_TEST_PG_DSN`: a loopback PostgreSQL test server on which the driver can create isolated databases.
  Never use the shared sessions database.

- `LEGION_OMP_PATH`: the executable real Oh My Pi the workers run.

- `LEGION_E2E_OLD_PLUGIN_ROOT`: the clean old checkout with its own installed dependencies.
  `RT_SECOND_ROOT` is the fallback when the deployment's remote-test runner supplies that checkout.

- `LEGION_E2E_WAKE_SETTINGS_DIR`: a private directory holding `SOURCE` and the settings copies `infra-legion.yaml`, `bet-legion.yaml`, `ossv-legion.yaml` and `linux-legion.yaml`, each the `legion.yaml` that project's daemon boots on.
  A `SOURCE` line `<file> ... sha256 <hex>` names each copy's SHA-256, and its other lines say where the copies came from.
  Make a copy from the deployment's committed render, or with a read-only GET of the project's ConfigMap; never apply, edit or patch live configuration to make one.
  The copies hold a deployment's private names, so keep them out of the repository and out of every commit.
  The full proof and the `first-start-settings-copies` case refuse to run without this directory.

- `WAKE_PACING_PLUGIN_EVIDENCE_DIR`: optional evidence directory under `TMPDIR`.
  When unset, the library makes and keeps a fresh directory there.

- `WAKE_PACING_PLUGIN_CASE`: optional single case, such as `explicit-rate-zero-pause`, `loaded-old-plugin-registration` or `first-start-settings-copies`.
  Leave it unset for the full proof.

- `LEGION_E2E_NATS_BIN`, `LIVE_RIG_TEST_TIMEOUT` and `LIVE_RIG_PREBUILT`: the existing [live-rig inputs](lib/live-rig.md).
  A prebuilt rig still needs the matching `LEGION_E2E_LEGION_BINARY` to avoid rebuilding the worker/CLI binary.

The run needs Go, git, jj, jq, Bun, tar, awk, Python and the PostgreSQL client tools.
It uses scripted model endpoints only.
Unset `LEGION_E2E_MODEL_KEY_FILE` and `LEGION_E2E_MODEL_KEY_COMMAND`; the library refuses those unused credentials.

For the deployment's remote-test runner, give it the pushed head, `--second-ref f7705423a455c87742034d80b5b62f0f02a56b96` and `--omp`.
In its `--sh` command, install dependencies separately at the main checkout and `RT_SECOND_ROOT`, set `LEGION_OMP_PATH="$LEGION_TEST_OMP"`, and run the script above.
Give the settings copies as a private `--input` archive, unpack it under the run's `TMPDIR` in the `--sh` command, and name that directory in `LEGION_E2E_WAKE_SETTINGS_DIR`.
Put evidence beneath that run's `TMPDIR` and copy it into the runner's requested artifact directory before the command ends.
This script is catalogued under `elsewhere` because it needs the explicit old source checkout.
It adds no automatic pull-request or nightly CI run.

## Runtime boundary

The daemon's `run`, PostgreSQL, NATS, pinned Envoy listener, worker shims, OMP and both plugin generations are real.
The model answers and the rig's Dispatch/GitHub inputs are scripted.
Kubernetes configuration enables the daemon's pause service, but `localRuntime` starts local process groups instead of pods.
The proof makes no claim about the Sandbox generation installer, pod deletion, retained volumes or workspace checks.

For setup only, the daemon has no configured plugin source (`Plugins=nil`).
Production's degraded mode then accepts genuine older loaded plugins without rewriting their registration or stored contract.
Before the measured restart, the driver enables the current packed plugin sources and selects the already installed current profile for future launches.
Existing workers remain on their actual old loaded code until a relaunch replaces them.
This setup does not reproduce the startup of a prior daemon binary.

The first-start case's old start stands in for a daemon before #12599 on this binary: it runs with `Plugins=nil` at that daemon's default rate 8 and burst 1, which the driver sets.
The first start it measures sets no rate of its own: it applies the rate and burst each settings copy loads through the daemon's own loader.
Each copy's other first-start keys are applied too.
The rig keeps its own value for every other key: URLs, token and seed files, NATS, the `runtime` block, session store, sandbox, GitHub Apps, role files, instructions, gates and `controller_p0`.
It keeps its own idle release too, so no pod is released while the case runs; the evidence keeps the copy's `runtime.kubernetes.idle_release` as written.
Each rig of the case runs its daemon on a database of its own.

The driver queries `read_build` through real model-requested tool calls to report the loaded plugin versions/contracts and the daemon contract.
It does not infer a loaded build from `SpawnSpec` or an image-path manifest.

## Observations

The driver is `TestWakePacingAndLoadedPluginCutoverLive` in `internal/daemon/wake_pacing_plugin_live_test.go` and `wake_pacing_first_start_live_test.go`, built with `-tags e2e`.
The first-start case's reads, its join and its window count are in `wake_pacing_first_start_test.go`, whose unit tests the package's ordinary build runs.
Its named steps check:

1. Ten actual launch wakes from a configuration with no pacing key, all unpaced within one minute.

2. HTTP pause/resume, termination and replacement of real worker processes, and reconciliation of held rows with the resume's released count.
   A separate daemon loads an explicit `worker_wakes_per_minute: 0` and pauses and resumes over the same API.

3. Genuine older loaded idle and working sessions at the measured restart, with a daemon-managed controller and separately with an operator-managed controller.
   The idle worker and managed controller keep their processes, sessions and generations; the working worker also keeps its process when its actual turn ends without new work.
   Between the first daemon's stop and the measured restart, the driver records each idle worker's step as completed on that worker's phases row, so no idle worker owes work at the boot; the working worker still owes its step.
   With the daemon-managed controller the boot also adopts a worker that has registered and is not yet ready: the observing proxy holds its genuine old plugin's `claims/ready` from the first boot until after the new-contract boot.
   That worker keeps its process, session and generation through the boot (`idle-process-session-generation-preserved`), and its held ready then reaches the new daemon, which takes it on the same process and generation (`registered-old-worker-completes-its-start-on-its-process`).
   After the working turn ends, the idle workers, the managed controller and the registered worker are read again on the same process, session and generation (`adopted-processes-kept-after-the-turn`).

4. Successful old-plugin activity, owed and turn-outcome calls before the idle session's next task, every call the old plugin's message turn makes included.
   In the registration case the old plugin first starts an owned job that outlives its message turn.
   Its own activity report that the job runs reaches the daemon after the daemon recorded that turn's end, while the daemon reads the claim idle on the same old process, and the daemon must serve it.
   The claim reads just before that report and just after its answer show the same process, session, generation and turn; the job's end then starts a turn of its own, which the driver waits out before it requires every call of the step served.
   A separate case queues marked work and makes that replacement load the genuine older plugin one more time.
   The observer keeps its 200 registration answer at the older contract, and the daemon's line `supervise: the ready process cannot take the work it owes; the work stays owed` must name the claim, the registered contract and the required one.
   The replacement keeps running with no failure recorded and no second replacement, and the marked work stays owed and reaches no model.

5. A marked task whose minimum exceeds the old registration replaces a fully reported idle worker.
   The driver runs both with and without a real asynchronous job.
   Before the task, the driver waits for the worker's own activity report of its last turn.
   The first ordinary model request after relaunch must contain the relaunch record before the unique task in the same new user message, not merely somewhere in resumed history.
   The driver checks that request against the ended-work facts stored for the old process.

6. A catch-up that the running daemon holds in its wake pacing, with rate 8.
   The driver captures the outbox row the workflow wrote, stops the daemon, and restarts it with rate 8 and separately with rate 0.
   The restore precedes `legion daemon started`, names the same row, issue and `heldFrom`, and the catch-up's wake line names that row.
   Delivery must reach the existing architect process's model endpoint.

7. The first daemon start on each of the four projects' settings copies (`first-start-settings-copies`).
   Each copy must match the SHA-256 that `SOURCE` names for it and name its own project, or the case fails at `settings-copy-input`.
   The copy's `worker_wakes_per_minute`, `worker_wake_burst`, `admission_cap`, `admission_p0_bound`, `worker_boot_timeout_seconds`, `launch_failure_limit`, `controller_session_max_age_hours`, `pod_update_max_open_rounds`, `pod_update_rounds_per_minute`, `pod_update_grace_minutes` and `production_check_hours` load through `config.LoadForValidation` as the copy writes them, and a key it leaves out is left to the build.
   Its `controller` is read as YAML.
   Before each first start a bootstrap boot brings up the architect, and the daemon-managed controller where the copy names it, on the current plugin.
   The old start then has ten implementer launches due on the old plugin.
   It lets out three: the model holds the first seed turn so that session is working at the stop, and the next two settle idle.
   Right after a later let-out, an ordinary architect start makes the workflow write a catch-up that the pacing holds, and the daemon stops with the other launches owed.
   The inventory at the stop is each claim whose last join of the pacing had no wake line after it, and each held catch-up row in the outbox.
   After the stop, the driver records each idle session's step as completed on its phases row, so neither idle session owes work at the first start.
   Each project's first start runs alone on a rig of its own, and then the four run on four rigs whose daemons boot back to back.
   The first start enables the current plugin source and launches on the current plugin.
   The driver watches until every owed launch has its wake, every held row its catch-up wake, and a minute has passed with no wake, at most four minutes after the last boot.
   It records each copy's effective rate and burst, each owed launch matched to a wake of its claim within two minutes of the boot or unmatched, each held row with its restore line and its wake, and the wakes of claims the old start did not owe.
   It records the busiest 60-second window of wake lines and of model requests in the measured window, from each boot to the end of the watch, and for the overlapping run the four projects together with each project's share.
   The steps require a read that found wakes and model requests (`no-wakes-read`), and each copy's loaded rate 0 and burst 1, named on every wake line (`copy-rate-off`).
   They require no wake paced or waited and no launch waiting for its turn (`unpaced-first-start`), and the working and idle old-plugin sessions kept on their processes and woken by nothing (`no-boot-refresh`).
   They require every owed launch matched (`every-owed-launch-matched`), every held row restored and woken (`restored-rows-woken`), and the four overlapping daemons started inside one minute (`overlapping-starts`).
   The evidence is `first-start-settings-copies/settings-<token>.json` and `first-start-overlap-sum.json`, and `first-start-<token>-<run>.json` and `first-start-<token>-<run>-sessions.json` in each rig's directory beneath it.

The library retains its transcript, proof log, daemon/pane/NATS logs and the driver's extracted JSON evidence.
The run succeeds only when its proof and process teardown succeed.
A setup, compilation, skipped-test or teardown failure is not evidence that a behavior was checked.

## Pre-change control

Use the `main` commit that the tested head last merged, with only the driver's three files (`wake_pacing_plugin_live_test.go`, `wake_pacing_first_start_live_test.go` and `wake_pacing_first_start_test.go`) and the entry script overlaid.
Keep the same genuine old plugin checkout at `f7705423a455c87742034d80b5b62f0f02a56b96` and install the control checkout's dependencies separately.
Run the same script with the same old-root input and the same settings copies.
When overlaid on a daemon that predates the work marker, the control also needs the `SuperviseRequest.MinPluginContract` declaration so the Go driver compiles.
Add no logic to the control build that reads or enforces it.

The old plugin source declares contract 337, below both daemons' contracts.
Read each daemon's contract and the loaded plugin versions from the run, and keep the control commit in the evidence.
The control's omitted rate loads 0, main's default since #12599; the driver does not reject that configuration before observing the real wave.
The explicit-rate-zero case must reach the pause API, which main also answers 200 at rate zero since #12599.
The registration case starts two idle stale sessions with a one-wake-a-minute rate and burst 1.
The old refresh gate admits only one at the boot, leaving another on its old plugin long enough for its running-job activity report and its message turn to reach the daemon before any relaunch.
The driver keeps those answers even if the boot-preservation step failed, and the control must show that running-job report refused while the daemon reads the old process idle.
The first-start case's old start is the same on both builds, so the control reaches every first start.
There the copies, which leave the rate out, load the control's default of 0, as main has loaded since #12599, so the control passes `copy-rate-off` and `unpaced-first-start`.
The control writes no restore line, so it fails `restored-rows-woken`, and its boot relaunches the idle old-plugin sessions eagerly, as in the cutover cases, so it fails `no-boot-refresh`; `every-owed-launch-matched` can pass.
A failure at `settings-copy-input` or at an `old-start-` assertion is a setup failure, not a control.

Accept the control only when it reaches the named runtime assertions and fails on the changed behavior: eager relaunch of an idle or registered worker, refused stale activity, a refused or failed registration of the older replacement (`old-plugin-registration-answered-200`, `owed-work-line-names-both-contracts`), a missing combined first prompt, or missing restored-row logging.
A compile error, missing input, skipped test or nonzero wrapper status alone is not a behavioral control.
Keep the complete positive and control evidence separately.
