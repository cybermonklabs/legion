# Skill scenarios

`rig.sh` lists the commands for building profiles, running scenarios, and scoring their records.

Every command of `rig.sh` runs on the Bun release the repository's `.bun-version` pins, and starts each Bun by that binary's path.
Put the pinned release first on `PATH`.

## Controller process checks

`//packages/pi-legion:bun_test_controller_p0_t36` runs the controller with the daemon's start, `:bun_test_controller_p0_t37` runs the scratch Dispatch writes and Envoy sends row, and `:bun_test_controller_p0_t38` runs the controller without a start.
Each target selects one case and keeps a 60-second deadline.
`:bun_test_controller_p0_texts` independently runs `label-texts.sh build` with its default `TestRigWorld`, `TestRigLaunch` and `TestRigPlanCheck` assertions.
`:bun_test_controller_p0_api_fields` refuses a text field or query parameter of either API that the credential judge's lists do not sort.

`:rig_plugins` packs both plugins through `scripts/e2e/lib/plugin_pack.bzl` before the process target starts.
The rig installs its `pi-envoy.tgz` and `pi-legion.tgz` only for its own checkout, and only while `SKILL_SCENARIOS_PREBUILT_KEY` matches that checkout's tree; `rig.sh profile` of another checkout packs that checkout's plugins.
Outside Bazel the test ignores any prebuilts in its environment: before the case deadlines start, it builds its programs and packs both plugins from its own checkout.

T36 and T38 share the scored-case input set; T37 has the capture input set.
`:bun_test_controller_p0_scored_inputs` and `:bun_test_controller_p0_capture_inputs` run the same input guard against those sets.
Outside Bazel `controller-p0-inputs.test.ts` checks both sets against the checkout.

## Replay a role's recorded task

Run `rig.sh` and `role-replay.ts` from this directory.
Set `SKILL_SCENARIOS_WORK` to a private directory outside every checkout and prepare labels for the base, a changed checkout and the base with the group's role text removed:

```bash
bash rig.sh label-tree old <base-commit> -
bash rig.sh label-tree ctl-workers <base-commit> controls/role-replay-own-part-workers.txt
bun install --frozen-lockfile --cwd "$SKILL_SCENARIOS_WORK/label-trees/old/tree"
bun install --frozen-lockfile --cwd "$SKILL_SCENARIOS_WORK/label-trees/ctl-workers/tree"
bash rig.sh profile old "$SKILL_SCENARIOS_WORK/label-trees/old/tree"
bash rig.sh profile new <changed-checkout>
bash rig.sh profile ctl-workers "$SKILL_SCENARIOS_WORK/label-trees/ctl-workers/tree"
```

Install the dependencies in the changed checkout too.
Use the same model route on all labels.
For worker roles that use different models, prepare profiles with the intended model separately and use `SKILL_SCENARIOS_ROLE_REPLAY_ARM` when a label is not itself an arm name.
To reuse local services, give `SKILL_SCENARIOS_NATS_URL` the loopback URL of a disposable JetStream server; role replay needs no live Dispatch or Postgres when this is set.
Do not share this server with other work.

```bash
SKILL_SCENARIOS_ROLE_REPLAY_GROUP=workers bash rig.sh batch-scored role-replay 3 old new ctl-workers
bun role-replay.ts blind "$SKILL_SCENARIOS_WORK" workers
bun role-replay.ts judge "$SKILL_SCENARIOS_WORK" workers
bun role-replay.ts report "$SKILL_SCENARIOS_WORK" workers
```

Set `SKILL_SCENARIOS_ROLE_REPLAY_CASE` to one case ID or `SKILL_SCENARIOS_ROLE_REPLAY_CASES` to a comma-separated list to run fewer cases.
With neither filter, the batch takes all cases in `SKILL_SCENARIOS_ROLE_REPLAY_GROUP`, including cases shared with that group.
One run per service is the default: Oh My Pi claims and Envoy deliveries use the fixture's issue and project keys.
Use separate JetStream servers for concurrent batches that can run the same claim.

`role-replay.ts prompt <checkout> <role>` reads the built-in role text from the checkout's daemon; `sizes <checkout>` counts UTF-8 bytes before addressing and deployment text.
`freeze <seed> <path>` records the case pool's digest and holds cases out by their source.
`controls --write <path> <case-id>...` checks each case's good trace, bad trace and the same good trace against its alternate world.
An inconclusive control does not become a passing case.
The judge compares trace claims with the selected world's tool replies and records; a reply available in the fixture is not proof the agent read it.
To describe alternative valid behaviors, put each complete set of required action names in `anyOf`; for example, A17 accepts a plan edit followed by registration, or a scope-decision ask.
For a prerequisite that the fixture can check directly, use `worldFacts` to name the source paths and, for a record or collection entry, the fields that must match. A successful operation in a trace does not establish that prerequisite.

Each worker sees a scratch Git repository and only the answers the fixture has for GitHub and Dispatch.
Dispatch validates the command with the arm's real argument parser, not with a live server; its server-side refusals are scripted.
Simulated notices show what a role does given a notice, not whether production delivers it.
The scorer reads independent copies under opaque IDs; keep `arm-key.json` and the unblinded run paths out of its inputs.
The report shows passes out of conclusive runs, the Wilson interval, and missing or inconclusive runs separately.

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
