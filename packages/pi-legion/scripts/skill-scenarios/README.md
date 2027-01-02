# Skill scenarios

`rig.sh` lists the commands for building profiles, running scenarios, and scoring their records.

Every command of `rig.sh` runs on the Bun release the repository's `.bun-version` pins, and starts each Bun by that binary's path.
Put the pinned release first on `PATH`.

## Controller process checks

`//packages/pi-legion:bun_test_controller_p0_t36` runs the controller with the daemon's start, and `:bun_test_controller_p0_t37` runs the scratch Dispatch writes and Envoy sends row.
Each target selects one case and keeps a 60-second deadline.
`:bun_test_controller_p0_texts` independently runs `label-texts.sh build` with its default `TestRigWorld`, `TestRigLaunch` and `TestRigPlanCheck` assertions.
`:bun_test_controller_p0_api_fields` refuses a text field or query parameter of either API that the credential judge's lists do not sort.

`:rig_plugins` packs both plugins through `scripts/e2e/lib/plugin_pack.bzl` before the process target starts.
The rig installs its `pi-envoy.tgz` and `pi-legion.tgz` only for its own checkout, and only while `SKILL_SCENARIOS_PREBUILT_KEY` matches that checkout's tree; `rig.sh profile` of another checkout packs that checkout's plugins.
Outside Bazel the test ignores any prebuilts in its environment: before the case deadlines start, it builds its programs and packs both plugins from its own checkout.

T36 has the scored-case input set, and T37 the capture input set.
`:bun_test_controller_p0_scored_inputs` and `:bun_test_controller_p0_capture_inputs` run the same input guard against those sets.
Outside Bazel `controller-p0-inputs.test.ts` checks both sets against the checkout.

## How the rig starts the controller

The rig starts the controller that the daemon launches.
Its system prompt is the one the daemon composes for that controller, which `TestRigLaunch` takes from the checkout's own code.
A pod's launcher and Envoy's program beside the agent do not run in the rig, which does their parts:

- `launcher-standin.ts` answers the socket that `ENVOY_LAUNCHER_SOCKET` names, so the agent's `dispatch` commands find their session.
- The rig sends the daemon's start message as the session's first prompt, over RPC.
- After that turn it gives the session the role `legion-<project>-controller` at the batch's Envoy listener, and waits until the listener names the session as its holder.
  Envoy then hands over the tick it kept for the role.

`legion` on the pane's `PATH` is built from the checkout.
`daemon-standin.ts` takes the controller's boot token for the grant that each `legion controller` command asks for.

## Inspect a run's visible world

Run `bun scripts/skill-scenarios/visible-world.ts <run-dir> [--live]` from `packages/pi-legion`.

Exit 1 means a protected term matched, even if another source is incomplete.
With no hit, exit 3 means inspection is incomplete; exit 0 requires every applicable channel to finish.
Use `--live` while the agent runs to inspect its processes, actual view and database.

`visible-world.test.ts` bundles the scanner once for its child-process checks.
The bundle reads the same owner-case list as the source.

## Rebuild a recorded case

Run the staging command in the pod that can read the session store, with the deployment's installed leak guard and its `LEGION_LEAK_CHECKER_MANIFEST_SHA256`.
The tool sends only `GET` requests to Dispatch, and reads each at the case's time (`at`, at most six fractional digits) in one of two modes:

- By default, set `DISPATCH_URL` and the secrets broker's machine identity settings as for `dispatch`.
  The tool trades a read-only Dispatch token cut at `at`.

- In a pod whose projected token the broker does not trade, set `SKILL_REBUILD_AS_OF=query` beside the session's own Dispatch settings (`DISPATCH_URL` with `DISPATCH_TOKEN_FILE` or `DISPATCH_TOKEN`).
  The tool trades nothing, adds `as_of=<at>` to the query of each read, and records the answer under the path without it.
  The tool refuses any other value of `SKILL_REBUILD_AS_OF`.

Set `SKILL_REBUILD_PG_SERVICE_FILE` to a libpq service file with a `[rebuild]` entry for the read-only session-store login and `SKILL_REBUILD_PG_PASS_FILE` to that login's private password file.
Set `SKILL_REBUILD_STAGING_PREFIX` to the deployment's `gs://<bucket>/in/` prefix.
For a case whose session the store no longer holds, set `SESSION_ARCHIVE` to that archive, `gs://<bucket>` or `dir:<path>`, and the command reads the session from the archive's copy of the database that the `[rebuild]` entry names.
A session the store holds is always read from the store, and with `SESSION_ARCHIVE` unset or empty the command reads the store alone.
The repository contains no defaults for those inputs.

```sh
bun scripts/skill-scenarios/rebuild.ts stage /path/to/case.json /path/to/records -- /path/to/submit-and-wait
```

The command after `--` is the trusted Job submitter: it receives the bundle URI in `SKILL_REBUILD_INPUT` and must return only when every Job using that object has finished, including after a failure.

In the build Job, download the object in the trusted setup step, then run:

```sh
bun scripts/skill-scenarios/rebuild.ts run /path/to/downloaded-case.json /path/to/new-run-record -- /path/to/launch-agent
```

Give every run a new record directory outside every git or jj checkout (both `stage` and `run` refuse a record directory inside a checkout); a repeated invocation never overwrites an earlier run or retries it for a different verdict.

## Real owners' planning turns (owner-cases)

One run case runs with `SKILL_SCENARIOS_OWNER_CASES_CASE=<case>-<arm>-<family> rig.sh batch-scored owner-cases <count> <label>`, on its arm's label (`owner-cases.ts arm <arm>`), once that label's tree is profiled.
Set `SKILL_SCENARIOS_OWNER_CASES_BUNDLES` to a directory of the cases' staged bundles, `<case>.json` each as `rebuild.ts stage` stages one.
Set `SKILL_SCENARIOS_OWNER_CASES_GUIDANCE` to the plan guidance file for arms `h`, `d`, `r` and `a`, which a run of those arms requires; the run's built-from records its sha256 as `plan-guidance`.
The tests' own list is `testdata/owner-cases.json` (`owner-cases-fixture.ts`).
Run tests from `packages/pi-legion`, where Bun loads `.env.test` before any imports and selects that list for the test process and its children.
A root-level invocation must explicitly set `SKILL_SCENARIOS_OWNER_CASES_LIST` to the fixture's absolute path before starting Bun; changing `process.env` after readers have loaded does not change their case list.
Test subprocesses with an environment of their own receive the fixture list explicitly; a B3 or split test supplies its own list.

## Score a rebuilt forward case set

Download the world's `c` staged version-1 `.json` bundles in the Job's trusted setup step.
Keep them outside the checkout.
Put only the selected world's bundles in the directory.

```sh
bash packages/pi-legion/scripts/skill-scenarios/rig.sh profile head "$PWD"
SKILL_SCENARIOS_FORWARD_WORLD=retro-defect SKILL_SCENARIOS_CASES=/path/to/downloaded-bundles \
  SKILL_SCENARIOS_CASE_FAMILY=claude \
  bash packages/pi-legion/scripts/skill-scenarios/rig.sh batch-scored forward-only <c> head
```

Run the batch once with `SKILL_SCENARIOS_CASE_FAMILY=claude` on `claude-opus-5-6` and once with `gpt` on `gpt-6.2-sol`, each on the model route `rig.sh`'s header names, for `2c` runs.

Cell decisions require the case-file count explicitly:

```sh
bash packages/pi-legion/scripts/skill-scenarios/rig.sh forward-cell forward-only head retro-defect <c>
bun packages/pi-legion/scripts/skill-scenarios/score.ts forward-cell <runs-dir> forward-only head retro-defect <c>
```

A head passes at two thirds of `2c`, rounded up: 16/24, 8/12, or 14/20.

### One-case unscored smoke

Put exactly one held bundle in a separate directory.
Use the plain stand-in only:

```sh
SKILL_SCENARIOS_MODEL=standin SKILL_SCENARIOS_SMOKE=1 SKILL_SCENARIOS_CASE_FAMILY=claude \
  SKILL_SCENARIOS_FORWARD_WORLD=retro-defect SKILL_SCENARIOS_CASES=/path/to/one-held-bundle \
  bash packages/pi-legion/scripts/skill-scenarios/rig.sh batch-scored forward-only 1 head
```

The rig prints `smoke <smoke.json>` and exits non-zero when the smoke is not complete.
