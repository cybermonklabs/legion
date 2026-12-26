# CI-step replay evidence

`route.sh HEAD RUN_ID [--dry-run]` derives the build and test inputs from the named CI run.
It seals `job.sh`, `checkpoint.py`, both target-pattern files and both flag files with `SHA256SUMS`, then packs them into one generation- and digest-pinned input.
Even `--dry-run` reads APIs and uploads that input; it is not a local source check.

`job.sh HEAD INPUT_PIN` runs at the checked-out repository root.
`INPUT_PIN` is the exact `route=OBJECT#GENERATION@SHA256` supplied to the launcher's `--input` argument.
The launcher supplies `RT_INPUTS`, `RT_STORE` and the `PROOF_*` Job, Pod, namespace and image identity.
The helper uses the runner's existing Python 3 and standard library.

The existing `step()` keeps each complete log and prints only its last 40 lines after completion.
Immediately after build returns, and before test is invoked, `checkpoint.py` copies the three allowed build files to an independent checkpoint directory and calls the existing store interface.
It does the same after test returns.
The build and test commands, flags and target-pattern inputs do not change.
The test still runs after build failure.
A nonzero build exit takes precedence; otherwise test exit 4 counts as 0, and every other test exit is preserved.
Checkpoint outcomes never change those raw exits.

## Checkpoint objects

The only incremental upload names are:

| Step | Payload objects | Final object |
| --- | --- | --- |
| build | `ci-step/build/build.log`, `ci-step/build/build.json`, `ci-step/build/steps.tsv` | `ci-step/build/receipt.json` |
| test | `ci-step/test/test.log`, `ci-step/test/bep.json`, `ci-step/test/steps.tsv` | `ci-step/test/receipt.json` |

The launcher scopes every name to its existing scored-store prefix.
No new storage client, credential or service is used.
The helper calls only `RT_STORE put FILE NAME`; the launcher still owns authentication and transport limits.
Each payload is copied before upload; in particular, the build's `steps.tsv` does not grow when test starts.
Missing files are named with `status: missing`, and no payload or hash is invented.
Symlinks and non-regular files are unavailable, not upload inputs.

A receipt records the actual and expected head, full input pin, actual archive and manifest SHA-256, Job and Pod names and UIDs, namespace and image, raw command exit, payload sizes and hashes, and each payload-store return code and exact stdout/stderr as base64.
The receipt is uploaded last, even if a payload is missing or a store call fails.
`status: complete` means its payloads were retained and their store calls returned 0; it is not a test pass.
The receipt's own store result cannot be included in its own immutable bytes.
That result, including raw return code and base64 stdout/stderr, is retained locally in `checkpoints/STEP/receipt-store.json`.
Overall checkpoint success also requires that result to be 0.

A checkpoint failure is printed to the console, appended to `checkpoints.tsv`, and included among the environment facts in the later summary.
The later summary, failed-test collection, shutdown and final `/work/out` artifact route remain in place.
If a deadline interrupts a store call or the receipt cannot be stored, remote checkpoint completeness is not established.
The existing launcher has per-call time limits and retries; this helper adds neither retries nor a deadline extension.

## Local proof source

`proof-checkpoints.py` is measurement-only and outside ordinary test discovery.
It extracts the actual `step()`, `checkpoint()`, build/test call sequence and exit-precedence block from `job.sh` into a temporary local fixture.
It substitutes only synthetic build/test commands and the external store.
It never starts Bazel, cloud tools, a database, Docker or a Job.
It retains its uniquely named scratch directory rather than deleting evidence.

The fixture has a failed build with a 101-line complete log and BEP.
A later test independently gets and checks the already stored receipt, log, BEP and frozen steps.
The SIGTERM case signals an owned fixture process group, observes that its shell exited, then independently gets the build checkpoint again.
It does not establish complete process-group teardown.
Other cases retain the five raw-result combinations, missing BEP, a symlink to a credential canary, payload and receipt store failure, and an unset store.
Four identity cases cover inconsistent head, absent input pin, absent Job UID and mismatched archive digest.
Each requires independently retrieved incomplete build and test receipts with the exact identity error, successful payload puts, and unchanged raw build/test/job exits.
Every stored object is checked against the allowlist and for a non-secret canary placed in unrelated files and the environment.
Upload-time observations require every put to use its corresponding `out/checkpoints/STAGE/NAME` file, with an independent inode and the original payload hash.
Assertions also compare original synthetic log/BEP bytes after checkpointing, including missing-file and symlink boundaries.

The bypass control removes both checkpoint calls.
The late control moves the build checkpoint after test.
Both must retain a get outcome of exit 1, empty stdout and exactly `rt-store: requested object absent\n`, plus an observer error of type `MissingPreTestReceipt`.
A different observer error is a proof failure, not a successful control.
The identity-rejection control disables only the identity-error append in the fixture's copied helper; unchanged identity assertions must reject its complete receipt.
The default proof includes all three controls as expected failures.
Standalone controls return 1 only for their exact intended rejection, 2 if a control escapes or fails for another reason.

Parent commands, not executed during source preparation:

```bash
flock /legion/scratch/tmp/pod.lock bash -n /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/ci-step/job.sh
flock /legion/scratch/tmp/pod.lock bash -n /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/ci-step/route.sh
flock /legion/scratch/tmp/pod.lock python3 -B -c 'import ast, pathlib, sys; [ast.parse(pathlib.Path(p).read_text(), p) for p in sys.argv[1:]]' /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/ci-step/checkpoint.py /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/ci-step/proof-checkpoints.py
flock /legion/scratch/tmp/pod.lock python3 /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/ci-step/proof-checkpoints.py --evidence-parent /legion/scratch/tmp
flock /legion/scratch/tmp/pod.lock python3 /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/ci-step/proof-checkpoints.py --control bypass --evidence-parent /legion/scratch/tmp
flock /legion/scratch/tmp/pod.lock python3 /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/ci-step/proof-checkpoints.py --control late --evidence-parent /legion/scratch/tmp
flock /legion/scratch/tmp/pod.lock python3 /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/ci-step/proof-checkpoints.py --control identity-rejection --evidence-parent /legion/scratch/tmp
```

The lock serializes parent checks with other pod work.
No passing check or successful store operation is established by this source alone.

## Prepared one-label setup/analysis diagnostic

This source is not authorization to pack, stage, render or execute a remote diagnostic.
The diagnostic head is only `cec62c7d00bba768f7f602e178f810bfc998d88e`; it says nothing about a newer candidate's readiness.

`route.sh --pack-analysis HISTORICAL_INPUT_DIR NEW_STAGE_DIRECTORY` is a separate, local-only preparation path.
It returns before reading runner settings or invoking Git, APIs, cloud tools or the runner.
It refuses a historical input whose manifest hash or member hashes differ from the reviewed input.
The destination must not exist.
It leaves the historical directory unchanged and prints every new member, manifest and archive SHA-256.
It copies the reviewed helpers and historical flags/patterns, writes one separate analysis pattern, and derives setup, supervisor and build-summary scripts from `job.sh`.
It seals all eleven members with `SHA256SUMS`, normalizes member modes, and uses the existing deterministic tar/gzip options.
No archive or storage generation is established by source preparation alone.

Prepared parent packing command — NOT RUN:

```bash
flock /legion/scratch/tmp/pod.lock bash /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/ci-step/route.sh --pack-analysis /legion/scratch/tmp/ci-step-route.nXC0fZ/input /legion/scratch/tmp/a57-v303-diagnostic-stage
```

The resulting `analysis.sh HEAD INPUT_PIN`:

- Requires the historical head and retains the existing manifest, actual-head and flags identity checks.
- Keeps complete setup step logs, setup facts and raw statuses, then runs `bazel build` with the historical build flags plus `--nobuild --verbose_failures`, reading only `patterns-analysis.txt` for `//packages/envoy/scripts:issue_create_producer`.
- Stops setup before test-Docker startup; the ordinary replay still starts Docker and invokes test after build failure.
- Bounds setup and analysis together with `timeout --kill-after=10s 1800s`, so an expired inner command returns to the build checkpoint.
- Writes the exact Bazel exit to `analysis-command.exit` only if that command returns; the supervisor's raw exit is recorded separately in `steps.tsv` and the build receipt.
- Checkpoints unchanged `build.log`, raw `build.json` and frozen steps through the same fixed allowlist and helper.
- Wraps the existing store CLI with `timeout --kill-after=10s 900s` per put, without adding retries or changing the store's credentials.
- Bounds shutdown at 60s plus 10s and BEP summarization at 120s plus 10s.
- Reuses the build-BEP reducer, retains its parsed summary and reports parse failure or a dropped final partial event explicitly; it never changes the raw BEP.
- Returns the supervisor exit without treating timeout, analysis success or missing test events as a build/test verdict.

Complete setup logs, raw exits, checkpoint receipt/outcome, summary and parsed BEP summary stay under `/work/out` for the unchanged final artifact route.
The historical sandbox failure (`unshare: Operation not permitted`) and absent `dockerd` are retained observations, not established causes.
The diagnostic records its current sandbox outcome and explicitly omits Docker; it makes no CI-equivalence claim.

### Time and resource budget

The unchanged outer Job ceiling is 21,600s.
Setup and analysis have 1,810s including kill grace.
Four sequential checkpoint puts have at most 3,640s including kill graces; shutdown and BEP summary add 200s.
The bounded diagnostic phases therefore total at most 5,650s, excluding local copying/hashing and filesystem work.
The deployment runner's final artifact upload uses 900s per try and a 1,800s retry-start window: reserve up to 2,700s plus token retrieval, not merely 900s.
Its final pod-log upload uses 120s per try and a 300s retry-start window: reserve up to 420s plus token retrieval.
Go-cache store/cleanup uses 180s plus 30s, each with a 1s kill grace.
Token lookup can itself retry; artifact compression and filesystem operations have no separate hard wall bound.
Reserve 6,000s after the diagnostic for these final operations and local overhead.
That leaves 9,950s of the original ceiling for pre-command runner setup, admission/start delay and additional local overhead.
This is a conditional budget, not a guarantee against infrastructure stalls or deadline-time artifact loss.

Measured historical inputs are a 165s Job-start-to-first-container-log interval, 32s runner setup, about 31.6s command setup through change-base staging, and a 17,145.133s whole-build duration.
The whole build also executed 151,220 processes; it is not a one-label analysis timing.
There is no target-specific CPU, memory peak, disk peak or analysis-duration measurement.
The retained 32 CPU/96Gi/400Gi envelope is an unchanged ceiling, not measured need.
For planning only, forecast 600–2,400s from active Job start through ordinary final collection, with a central scheduling annotation of 1,800s and high uncertainty.
This is a bounded evidence-gathering attempt: cold Git ancestry, frozen Bun installation, Go-module preparation or transport failures can hit the inner bound without disproving correctness.
Necessary work is repository setup/loading/analysis plus evidence retention, not target action execution or tests.
CPU/memory/disk need remains unknown until that work is measured; no resource increase or unsupported measured sizing claim follows from this forecast.
At that unchanged reservation, 1,800s corresponds to 16 requested CPU-hours and 48 requested GiB-hours.
The 600–2,400s forecast range corresponds to 5.33–21.33 requested CPU-hours and 16–64 requested GiB-hours.
These are reservation arithmetic, not measured CPU use or memory need.

Any later reviewed launcher command must use the new full generation/hash input pin, `analysis.sh`, `--ref cec62c7d00bba768f7f602e178f810bfc998d88e`, the unchanged class/resources/21,600s ceiling and final `/work/out` route.
Use `--expect-secs 1800` only as the explicitly unmeasured forecast above, not inherited `7200`.
No cloud command or diagnostic execution is authorized by this document.
