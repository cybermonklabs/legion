# Scored-runs tooling

These scripts stage rebuilt forward cases, hold their bundles, and run the forward scenarios of the skill-scenario rig as build Jobs.
They render one Job for an exact commit, submit it on a MultiKueue manager, read it back, and decide a cell with the rig's own scorer.
They also run the unscored one-case smoke of each world and the live controls of the count of returns.
`label-cuts.sh` compares, for each forward control label, the cut `scored-job.sh` selects and builds at one commit with the cut of the label's manifest recipe at another.
Each script's header holds its whole contract; this page lists the commands and the inputs they take.

Every deployment value is a required input.
No script holds a default for a bucket, namespace, cluster, kubeconfig, image, account, host, database, gateway, audience, class or size.
Each script checks every input it needs, and every input of the tooling scripts it calls, before its first network call or write, and refuses with exit 2 naming the variable.
The rebuild tool checks its own Dispatch settings and leak guard (`../README.md`, "Rebuild a recorded case").
Normal run artifacts go under `SKILL_TOOL_WORK`, which must lie outside every git or jj checkout.
Some of those files hold the text of real sessions (case files, held lists, run packs and logs), so keep that directory under the same access restrictions as the cases, and delete the run packs after each report.

`label-cuts.sh` instead uses temporary worktrees under `TMPDIR` and transient Git worktree registration metadata.
It removes both and changes no tracked file.

## Programs and identity

The scripts run in a pod or machine whose metadata server gives an access token that can read and write the storage prefixes below, read Cloud Logging, and trade a token for the session-store login.
No token enters an argument, a file of the checkout or a log: each request reads a fresh token and hands it to `curl` on a file descriptor.
A Job's manifest holds no credential either; the Job reads its tokens from its own pod's metadata server.
When a token request to the metadata server fails, `collect-final.ts` and `forward-logs.ts` name the metadata server in what they print, not the API the token was for.

The scripts call `bash`, `jq`, `curl`, `sha256sum`, `git`, `tar`, `kubectl`, `bun` and `dispatch`.
`collect-final.ts` uses GNU `tar` and its compression programs `gzip`, `bzip2` and `xz`, all on `PATH`: a pack named `.tar.gz` may contain plain tar, gzip, bzip2, XZ or LZMA data.
It checks the complete archive, every member's type (the first column of `tar --list --verbose`: a regular file or a directory) and every name before reading file contents to stdout; it extracts nothing onto the filesystem.
A missing compression program is a pack fault with the decoder's diagnostic, not a malformed-archive diagnosis or a successful partial read.
`stage-world.sh` runs the rebuild tool of a checkout, so that checkout needs its packages installed, and the caller needs the leak guard and the Dispatch settings that `../README.md` ("Rebuild a recorded case") names.

## Inputs

| Input | What it is | Example |
| --- | --- | --- |
| `SKILL_TOOL_WORK` | The work directory, outside every checkout: Jobs, held list, case sources, logs, stores, reports | `/srv/<work>` |
| `SKILL_TOOL_MANAGER_KUBECONFIG` | The kubeconfig of the MultiKueue manager, which takes each server dry run, create, read and delete of a Job | `<dir>/manager-kubeconfig` |
| `SKILL_TOOL_WORKER_KUBECONFIG` | The kubeconfig of the worker cluster the pod annotations place the Jobs on, where `forward-collect.sh` reads pods and their logs | `<dir>/worker-kubeconfig` |
| `SKILL_TOOL_NAMESPACE` | The namespace of the Jobs | `<namespace>` |
| `SKILL_TOOL_IMAGE` | The Legion worker image, by digest | `<registry>/<image>@sha256:<digest>` |
| `SKILL_TOOL_CLASS` | The compute class each Job's pod selects (`cloud.google.com/compute-class`); `job.sh --class` replaces it for one Job | `<compute class>` |
| `SKILL_TOOL_RUNTIME_CLASS` | The pod's `runtimeClassName`, or `none` for none | `<runtime class>`, `none` |
| `SKILL_TOOL_MEMORY` | The container's memory request and limit; `job.sh --memory` replaces it for one Job | `<n>Gi` |
| `SKILL_TOOL_CPU_LIMIT` | The container's CPU limit | `<n>` |
| `SKILL_TOOL_EPHEMERAL_STORAGE` | The container's ephemeral storage request and limit | `<n>Gi` |
| `SKILL_TOOL_SCRATCH_CLASS` | The storage class of the Job's scratch claim | `<storage class>` |
| `SKILL_TOOL_SCRATCH_SIZE` | The size of the scratch claim: work tree, caches, Postgres and NATS | `<n>Gi` |
| `SKILL_TOOL_DEADLINE_MAX` | The longest `activeDeadlineSeconds` the namespace admits; a longer Job is cut to it | `<seconds>` |
| `SKILL_TOOL_PG_BOUND` | The bound of the Job-local test databases; at it the Job stops and exits 2 | `<n>Gi` |
| `SKILL_TOOL_SESSION_LABEL` | The label name under which the Job and its pod carry the submitting session's id | `example.com/omp-session` |
| `OMP_SESSION_ID` | The submitting session's 36-character id (or `DISPATCH_SESSION_ID`, `PI_SESSION_ID`) | |
| `SKILL_TOOL_JOB_LABELS` | A JSON object of the deployment's labels on the Job, `{}` for none | `{"example.com/owner":"<team>"}` |
| `SKILL_TOOL_JOB_ANNOTATIONS` | A JSON object of the deployment's annotations on the Job | `{}` |
| `SKILL_TOOL_POD_LABELS` | A JSON object of the deployment's labels on the pod | `{"example.com/kind":"<kind>"}` |
| `SKILL_TOOL_POD_ANNOTATIONS` | A JSON object of the deployment's annotations on the pod, such as the one that places it on one worker | `{"example.com/cluster":"<worker>"}` |
| `SKILL_TOOL_STORE_PREFIX` | The prefix under which each Job's store key keeps its runs | `gs://<bucket>/out/<path>/` |
| `SKILL_REBUILD_STAGING_PREFIX` | The rebuild tool's staging prefix, which every Job's account reads; each case bundle and control patch a Job reads is under it | `gs://<bucket>/in/` |
| `SKILL_TOOL_HELD_PREFIX` | The prefix of the held copies, under `SKILL_REBUILD_STAGING_PREFIX`; a world's copies are `<prefix><world>/<case id>.json` | `gs://<bucket>/in/<path>/cases/` |
| `SKILL_TOOL_LOG_PROJECT` | The cloud project whose Cloud Logging holds the Jobs' container logs | `<project>` |
| `SKILL_TOOL_DISPATCH_ISSUE` | The Dispatch issue whose artifact `held-bundles.jsonl` lists every held copy | `DEMO-21` |
| `SKILL_TOOL_GATEWAY_URL` | A scored Job's model gateway root (not given to a stand-in Job) | `http://<gateway>.<namespace>.svc:<port>` |
| `SKILL_TOOL_GATEWAY_AUDIENCE` | The audience of the pod's identity token the gateway takes as its key | `<audience>` |
| `SKILL_TOOL_GATEWAY_POD_LABELS` | A JSON object of the pod labels that open the gateway to a scored Job | `{"example.com/gateway-access":"true"}` |
| `SKILL_TOOL_REBUILD_CHECKOUT` | A checkout, with its packages installed, whose `rebuild.ts stage` stages the cases | `<dir>/legion` |
| `SKILL_TOOL_RIG_CHECKOUT` | The rig checkout at the cell's commit, with its packages installed: its `rig.sh check-stored` and `score.ts forward-cell` | `<dir>/legion-at-commit` |
| `SKILL_TOOL_SESSION_HOST`, `SKILL_TOOL_SESSION_PORT` | The session store's address for the `[rebuild]` service entry | `<host>`, `<port>` |
| `SKILL_TOOL_SESSION_ACCOUNT` | The service account of the read-only session-store login; its token is traded fresh for each case | `<account>@<project>.iam.gserviceaccount.com` |
| `SKILL_TOOL_SESSION_DATABASE` | The session database's name, with `{project}` for the project of the case's session path | `sessions_{project}` |
| `SKILL_TOOL_SESSION_PROJECTS` | The projects whose session databases the login reads, space-separated, in lower case | `demo acme` |
| `LEGION_LEAK_CHECKER_MANIFEST_SHA256` | The leak guard's manifest digest, which the rebuild tool requires | |

`SKILL_TOOL_STORAGE_ENDPOINT`, `SKILL_TOOL_LOGGING_ENDPOINT`, `SKILL_TOOL_METADATA_ENDPOINT` and `SKILL_TOOL_IAM_ENDPOINT` point the scripts at other endpoints than Google's public storage, logging, metadata and IAM credentials APIs; the tests point them at a loopback stand-in.
The Job itself always uses the public endpoints.

## What each executable requires

| Executable | Required inputs |
| --- | --- |
| `job.sh` | `SKILL_TOOL_MANAGER_KUBECONFIG`, `SKILL_TOOL_NAMESPACE`, `SKILL_TOOL_IMAGE`, `SKILL_TOOL_CLASS`, `SKILL_TOOL_RUNTIME_CLASS`, `SKILL_TOOL_MEMORY`, `SKILL_TOOL_CPU_LIMIT`, `SKILL_TOOL_EPHEMERAL_STORAGE`, `SKILL_TOOL_SCRATCH_CLASS`, `SKILL_TOOL_SCRATCH_SIZE`, `SKILL_TOOL_DEADLINE_MAX`, `SKILL_TOOL_PG_BOUND`, `SKILL_TOOL_SESSION_LABEL`, `SKILL_TOOL_JOB_LABELS`, `SKILL_TOOL_JOB_ANNOTATIONS`, `SKILL_TOOL_POD_LABELS`, `SKILL_TOOL_POD_ANNOTATIONS`, `SKILL_TOOL_STORE_PREFIX`, `OMP_SESSION_ID`, `SKILL_TOOL_WORK`; with `--case` or `--apply-object` also `SKILL_REBUILD_STAGING_PREFIX`; with `--case` and no `--standin` also `SKILL_TOOL_GATEWAY_URL`, `SKILL_TOOL_GATEWAY_AUDIENCE`, `SKILL_TOOL_GATEWAY_POD_LABELS` |
| `submit-hold.sh` | `SKILL_REBUILD_INPUT` (the rebuild tool sets it), `SKILL_REBUILD_STAGING_PREFIX`, `SKILL_TOOL_HELD_PREFIX`, `HOLD_NAME`, `HOLD_LOG`, `HOLD_WORLD`, `HOLD_CASE`, `HOLD_REPLACE_GENERATION`, `HOLD_SOURCE_SHA256` (`stage-world.sh` sets the `HOLD_` names) |
| `stage-world.sh list` | `SKILL_TOOL_HELD_PREFIX` |
| `stage-world.sh release` | `SKILL_TOOL_HELD_PREFIX`, `SKILL_TOOL_WORK`, `SKILL_REBUILD_STAGING_PREFIX`, `SKILL_TOOL_DISPATCH_ISSUE` |
| `stage-world.sh stage` | those of `release`, and `SKILL_TOOL_REBUILD_CHECKOUT`, `LEGION_LEAK_CHECKER_MANIFEST_SHA256`, `SKILL_TOOL_SESSION_HOST`, `SKILL_TOOL_SESSION_PORT`, `SKILL_TOOL_SESSION_ACCOUNT`, `SKILL_TOOL_SESSION_DATABASE`, `SKILL_TOOL_SESSION_PROJECTS`; the rebuild tool's Dispatch settings, which it checks itself |
| `held-cases.ts` | `SKILL_REBUILD_STAGING_PREFIX` |
| `live-check.sh` | `SKILL_REBUILD_STAGING_PREFIX`; `SKILL_TOOL_WORK` when no output file is given |
| `run-cell.sh` | `SKILL_TOOL_WORK`, `SKILL_TOOL_RIG_CHECKOUT`, `SKILL_TOOL_HELD_PREFIX`, `SKILL_REBUILD_STAGING_PREFIX`, `SKILL_TOOL_DISPATCH_ISSUE`, every input of a scored `job.sh`, and every input of `forward-collect.sh` |
| `forward-collect.sh` | `SKILL_TOOL_MANAGER_KUBECONFIG`, `SKILL_TOOL_WORKER_KUBECONFIG`, `SKILL_TOOL_NAMESPACE`, `SKILL_TOOL_STORE_PREFIX`, `SKILL_TOOL_LOG_PROJECT`, `SKILL_TOOL_WORK` |
| `launch-final.sh` | `SKILL_TOOL_WORK`, `SKILL_REBUILD_STAGING_PREFIX`, and every input of a stand-in `job.sh` |
| `collect-final.sh` | `SKILL_TOOL_MANAGER_KUBECONFIG`, `SKILL_TOOL_NAMESPACE`, `SKILL_TOOL_STORE_PREFIX`, `SKILL_TOOL_LOG_PROJECT`, `SKILL_TOOL_WORK` |
| `collect-final.ts` | `SKILL_TOOL_WORK`, `SKILL_TOOL_NAMESPACE`, `SKILL_TOOL_STORE_PREFIX`, `SKILL_TOOL_LOG_PROJECT` |
| `count-control-baseline.sh`, `count-control-fault-relay.sh` | `SKILL_SCENARIOS_WORK` and `FW_COMMIT`, which the Job sets |
| `label-cuts.sh` | Its two arguments, `--tool-checkout` and `--text-head`, each refused unset, naming it, before any git call; no variable |

`lib.sh` holds the input checks and the storage calls the shell scripts share; `forward-job.yaml` is the Job template `job.sh` fills, and `worlds.tsv` maps each world of the case catalog to its scenario and its `scored-job.sh` world.
`forward-logs.ts` is `forward-collect.sh`'s read of Cloud Logging.
`path-segment.ts` holds the one rule for a name the scripts make a path of: a store key, a Job name or a pod name is exactly one path segment of `[A-Za-z0-9_.-]`, other than `.` and `..`; `lib.sh`'s `need_segment` is the same rule, in the same words, for the shell scripts.
`collect-final.ts` refuses a batch with any other Job name or store key (exit 2) before any call or write, so no key deletes or fills a directory outside `store/` and no Job's record is written outside `jobs/`.
`forward-collect.sh` refuses a batch with any other store key (exit 2) before any call or write, so its download deletes no directory outside `store/`, and `run-cell.sh` refuses any other key that `job.sh` prints (exit 2) before the batch file holds it.
`collect-final.ts` and `forward-logs.ts` exit 1 when Cloud Logging names any other pod, before they write that pod's log, so no log is written outside the logs directory.
The approved file map names `collect-final.py` and `held-cases.py` in its rows 190-191; `collect-final.ts` and `held-cases.ts` replace them by the architect's decision (dispatch://INFRA-5581/comment/bb60f85e-4957-440f-bf56-970e9f7b4939).

## Stage and hold the cases

Put each world's verified source case files, one per case, in `$SKILL_TOOL_WORK/sources/<world>/`.
Each declares its case id; a world's `c` is the number of those ids, never the number of held bundles.

```sh
packages/pi-legion/scripts/skill-scenarios/tooling/stage-world.sh stage W2            # every case of W2
packages/pi-legion/scripts/skill-scenarios/tooling/stage-world.sh stage W2 W2-01-R2   # one case again
packages/pi-legion/scripts/skill-scenarios/tooling/stage-world.sh list W2
packages/pi-legion/scripts/skill-scenarios/tooling/live-check.sh "$SKILL_TOOL_WORK/held.jsonl"
packages/pi-legion/scripts/skill-scenarios/tooling/stage-world.sh release W2
```

`stage` runs `rebuild.ts stage <case.json> <record dir> -- submit-hold.sh` for each case.
The rebuild tool scans and uploads the bundle; `submit-hold.sh` copies it inside the storage service to its held name and appends both objects' generations, hashes and sizes, with the source file's sha256, to `$SKILL_TOOL_WORK/held.jsonl`; then the rebuild tool deletes its own upload.
A held name is replaced only at the generation the held list records for it, and created only where the list records none, so a copy another writer replaced is refused and left as it is.
After each case the held list is published to `SKILL_TOOL_DISPATCH_ISSUE`; a failed publication stops the staging.
`release` deletes every held copy of the world at the generation its list gave, records each successful delete and the list of the prefix after it, publishes the held list, and exits 1 when a delete failed or the prefix is not empty.
`live-check.sh` compares each held case's live generation and md5 with the held list and exits 1 when one differs.

## Run a cell

```sh
packages/pi-legion/scripts/skill-scenarios/tooling/run-cell.sh <commit> forward-only ctl-forward-only W1 retro-defect
packages/pi-legion/scripts/skill-scenarios/tooling/run-cell.sh <commit> forward-only head W1 retro-defect
packages/pi-legion/scripts/skill-scenarios/tooling/run-cell.sh <commit> forward-only head W1 retro-defect --store-key <key>
```

A cell is two Jobs on one store key, the claude half and then the gpt half, each running every held case of the world once; `forward-collect.sh` reads both back, and `score.ts forward-cell` decides the cell over the whole key with the scorer's own counts, thresholds and precedence.
Before any upload or Job, the held bundles must be exactly the world's source case ids, each the live copy the held list records, staged from the source file as it stands.
A control cell's result goes to `$SKILL_TOOL_WORK/cells/<commit>/<world>/<label>.json`.
A head cell starts only when a control result of the same commit and world exists and each such result is complete and ends `head Job of <world>: may start`; a missing, pending or passing control refuses.
`$SKILL_TOOL_WORK/STOP` stops every new cell.

`job.sh` alone renders and submits one Job; its header lists every form.
`job.sh --dry-run` runs the manager's server dry run and creates nothing.

## The one-case smoke of each world

```sh
packages/pi-legion/scripts/skill-scenarios/tooling/launch-final.sh <commit> "$SKILL_TOOL_WORK/held.jsonl" --label <label> --dry-run
packages/pi-legion/scripts/skill-scenarios/tooling/launch-final.sh <commit> "$SKILL_TOOL_WORK/held.jsonl" --label <label>
packages/pi-legion/scripts/skill-scenarios/tooling/collect-final.sh "$SKILL_TOOL_WORK/smoke-<commit12>-<label>.tsv"
```

`launch-final.sh` takes one held case of each world of `worlds.tsv` and runs it once on the plain model stand-in (`job.sh --smoke --standin`), checking each rendered manifest: no gateway, no model, no family, no retry.
No smoke runs a real model or a scored cell, and its store keeps the run under `smoke/`, apart from scored rows.
`collect-final.sh` makes one pass and never waits: call it again until it exits 0 (every Job collected, none at fault).
It exits 3 while a Job runs or its log has not reached Cloud Logging, and 1 when a Job is at fault: a stored object whose sha256 differs from its logged line (named in the fault), a smoke missing one of its seven stages (`world`, `seed`, `walk`, `ready`, `firstTurn`, `end`, `score`), a Job whose end no log shows, a `job: memory:` line with no `peak <n> MiB`, or a rig-error smoke whose `stages` is no JSON object.
Its report is `$SKILL_TOOL_WORK/collect/<batch>/report.md`, written with every fault; its `job end` column is the whole text after `job: end:`, with leading spaces trimmed.

## The count's live controls

```sh
packages/pi-legion/scripts/skill-scenarios/tooling/job.sh <commit> script head count-control-baseline \
  --script packages/pi-legion/scripts/skill-scenarios/tooling/count-control-baseline.sh
packages/pi-legion/scripts/skill-scenarios/tooling/job.sh <commit> script head count-control-fault-relay \
  --script packages/pi-legion/scripts/skill-scenarios/tooling/count-control-fault-relay.sh --apply <relay fault patch> --no-retry
```

The baseline runs `scripts/e2e/forward-count-control.sh` at the commit as it stands and keeps each line the driver named, checked against the count's summaries.
The relay fault runs it on one control commit that changes the classifier alone, and passes only when the driver's failed lines are exactly those of the relay fault (DECOY-5 reads `mixed`); a patch that changes another file is refused before anything runs.

## Compare the control labels' cuts

```sh
packages/pi-legion/scripts/skill-scenarios/tooling/label-cuts.sh --tool-checkout <checkout at TOOL_HEAD> --text-head <TEXT_HEAD>
```

Use a clean git tool checkout with its packages installed (`bun install --frozen-lockfile --ignore-scripts`), so its working-tree manifests match its `HEAD`.
Its repository must hold `TEXT_HEAD`, a 40-hex commit.
For each of the twelve forward control labels, `label-cuts.sh` makes two cuts.
The tool cut is `scored-job.sh <scenario> <label> --tree-only` in the tool checkout: the label's selection as a scored run makes it, its committed manifest at the checkout's `HEAD` built into a tree by `rig.sh label-tree`, against that `HEAD`.
The recipe cut is `TEXT_HEAD`'s own manifest of the label, built by `TEXT_HEAD`'s own `rig.sh label-tree` with its own patch and text files, from a worktree of `TEXT_HEAD` whose packages the script installs, against `TEXT_HEAD`.
A cut is the files its diff names and the lines it takes out of each, in order; where a line stands, and the lines a cut puts in, are not compared.
Each label's line reads `label <label> manifest controls/forward-<name>.txt files <paths> cut same`, `... cut differs: <file>: <line>`, naming the first line one cut takes out and the other does not, or `... cut unknown: <UNKNOWN line>` for a label either side refused or whose cut git could not read.
The script exits 0 only when every label reads `cut same`.
It makes its worktrees under a scratch directory of `TMPDIR`, removes each one and that directory on every exit, and writes nothing in the tool checkout's tracked files.

## Tests

```sh
env -u AGENT -u CLAUDECODE -u OMPCODE bun test packages/pi-legion/scripts/skill-scenarios/tooling/tooling-scripts.test.ts
```

The test runs the scripts themselves against stand-ins of `kubectl`, `dispatch`, the rebuild tool, the rig checkout and a loopback storage, logging, metadata and IAM service.
The compressed-pack rows require `gzip`, `bzip2` and `xz`; unlike the stand-ins, these are real programs.
Those rows check format detection under a `.tar.gz` name and distinguish a missing decoder from a malformed archive.
