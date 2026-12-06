# tools/bazelci/testdata/replay

The fixtures of `tools/bazelci/cmd/bazel-replay`: real `ci.yaml` runs of cybermonklabs/legion as GitHub's API answered, saved whole.
The JSON captures are saved without hand edits.
The tests read the graph from `../bazel/query/deps.streamed_jsonproto`, build events from `../bazel/<shape>/bep.json`, paired results from `../artifacts/<case>/results/`, and keyed actions from `../bazel/variants/<name>/execution-log.binpb.zst`.
`../README.md` records the capture commands.

| File | Command | What it holds |
| --- | --- | --- |
| `runs-merge_group.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=merge_group&created=2026-12-04T14:00:00Z..2026-12-04T15:20:00Z&per_page=5' > runs-merge_group.json` | Two pages (5 and 3 runs), one after the other as `--paginate` prints them: a queue of five merge-group builds started within three seconds, each built on the head of the one ahead (#6948, #6713, #6762, #6967, #6201), two cancelled builds of an earlier queue, and #3729's build. `per_page=5` makes the second page. |
| `runs-pull_request.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&created=2026-12-04T14:00:00Z..2026-12-04T14:03:00Z&per_page=100' > runs-pull_request.json` | Five pull-request runs, three of them cancelled; GitHub gives no `pull_requests` for two. |

The commands ran on 2026-12-05 from this directory, read-only, with the pod's `gh` (an App installation token of cybermonklabs).

## Real S3 request recorder proof

From the repository root, run the final target with its architecture-selected pinned release:

```sh
bazel test --config=ci //tools/bazelci/cmd/bazel-cache:bazel-cache_test \
  --test_filter='^TestBazelRemoteRecorderMatchesBucketLog$' --test_output=all
```

`TestBazelRemoteRecorderMatchesBucketLog` starts the pinned public release, not a source build.
It sends real REAPI `BatchUpdateBlobs`, `FindMissingBlobs` and ByteStream `Read` calls.
The production `s3record.NewProxy` forwards the release's signed S3 requests over verified TLS to the upload harness's `bucketfake`.
The neutral S3 hostname prevents Go's loopback `HTTP_PROXY` bypass.
The test compares every outbound request with the bucket's independent log, including method, key, status and bytes in both directions.
It removes the bucket copy after download, then proves repeated local reads and local `FindMissingBlobs` calls add no record.
The verbose output prints the full matching sequence and the one request-record directory.

`//tools/bazelci/cmd/bazel-cache:bazel-cache_test` includes `recorder_test.go` and requests the `bazel_remote` tool.
The existing `tool_attributes` pattern supplies `@bazel_remote//:bazel-remote` as test data and sets `BAZEL_REMOTE_BIN` to its runfiles path.
That repository selects the `bazel-remote` or `bazel-remote-aarch64` CI-tools row for the architecture, with no separate URL, version or digest.
Outside Bazel, a direct Go test can set `BAZEL_REMOTE_BIN` to the release executable.
Without it, the protocol case skips outside CI and fails in CI or Bazel.

## Replay inputs

The replay requires a shard-plan JSON envelope through `--shard-plan`.
The shard-plan producer is part of the subsequent reuse change, not this uploader change.
`tools/bazelci/cmd/bazel-replay/plan.go` defines the accepted envelope:

- `head` records the immutable registry head.
- `ci_base_sha` records the comparison base.
- `registry_mode` records the producer's registry selection.
- Optional `two_builds_previous` records `named`, `commit` and `sha256` for the preceding build.
- `query_seconds` records planning query time.
- `shard`, `browser` and `lint` hold ordered arrays of job entries.

Each job entry has `entry`, `architecture` (`x86-64` or `arm64`), `runs_on` and ordered `groups`.
Each group has `configuration`, `command` (`test` or `build`), `startup_flags`, `flags`, optional `run_under`, `labels_file` and `count`.
The replay uses the matrices, configuration, architecture, command and label files.
It accepts the other declared fields as provenance or runner options, without replaying them.
Unknown fields are refused.
It reads `shard`, `browser` and `lint` entries, including build groups.
The strict envelope also accepts `registry_mode` (`head` or `merged-range`).
The producer has already selected that registry mode.
The `head` field records the immutable registry head, so the replay does not select the registry again.
Each group's `labels_file` is relative to the plan file, not the command's working directory.
The reader checks its label count against `count`.
It keeps group order and label order.
The replay accepts no `jobs` envelope and no `--required` file.

One entry is one runner job.
The job names for fixed costs and request reports are `shard-x86-64-1`, `shard-arm64-1`, `browser-alone`, and `lint`, for example.
The plan's `x86-64` architecture becomes `x86_64` before core lookup.
A job pays its fixed cost once and runs its groups sequentially.
Each group schedules ready build actions and test shards on the runner's cores.
A consumer waits for its build dependencies; exclusive tests run alone after the group's other work.
Producer associations use the original artifact path and digest, resolving runfiles through the compact log's recorded mappings.
Equal bytes at another output path or in a source file do not create a dependency.
CAS downloads still deduplicate by digest.
Build groups run their actions but create no test cache entry.

Measurements belong to `(architecture, named configuration, Bazel label)`, not the label alone.
A results manifest provides the architecture and invocation token, `<configuration>-<ordinal>`.
Each job attempt uploads two artifacts, results and cache, with per-invocation subdirectories.
The replay reads the results artifact recursively.
It ignores the job's `s3-requests.jsonl` at the results root and preserves each invocation's own provenance.
For native files, the invocation directory must use that token as its name.
The reader removes only the final ordinal.
Without a manifest, the plan must assign that configuration to exactly one architecture.
BEP's opaque configuration hash is not a named configuration.
The reader lists streams with missing or ambiguous provenance and does not use their measurements.
It lists missing test and build durations, output sizes, execution logs and later-invocation timing intervals.
No other configuration supplies a missing time or size.
Numeric predictions exclude unmeasured work and are not complete cost evidence when any input is missing.

The tests place captured streams under invocation directories to exercise the native-file layout.
The paired-artifact tests use their recorded manifest provenance without changing it.
The variant logs check that different action-input keys remain separate and that identical keys share entries across profile names.
Graph lookup and held-back membership still use the plain Bazel label.
Reports show the label, configuration and architecture for each configured target.

## Measured execution and coverage

Build-action occupancy comes from an executed compact spawn's `SpawnMetrics.total_time`, with `execution_wall_time` used only when `total_time` is absent.
The decoder keeps the distinction between an absent duration and a measured zero.
A cache-hit spawn's metrics measure the lookup, not the original execution, and never supply executed build seconds.
Logs with one input key share the longest executed observation, regardless of whether a hit-only log is read before or after it.
Metrics never enter input keys.

The fixed-cost file's `start_to_first_action_seconds` already includes analysis.
The replay does not add `analysis_seconds` to it, for either a runner job or `changes`.
The first requested group is covered by that job's fixed interval.
Each later requested group adds its own BEP `timingMetrics.actionsExecutionStartInMs`, from invocation start to first action, without adding overlapping analysis.
When several streams measure one architecture and configuration, the replay retains the longest interval, as it does for executed test durations.
A later group without this interval is an explicit coverage gap, not a measured zero.
Negative or overflowing invocation timing values are invalid input; the BEP reader rejects them before conversion to a duration.

On the per-action write path, a build entry becomes readable at that action's completion, not at group start.
On the upload path, it becomes readable after the run and its upload end.
A cancelled action contributes only execution before the cut and publishes no entry.
Completed actions before cancellation remain eligible for publication.
Forks execute with no remote cache and write nothing.
Pull requests publish test entries only, so a merge group may repeat a completed build action of its own pull request with the same inputs.
The report gives executed build seconds and those repeated PR build seconds separately from executed and repeated test seconds.
Both per-merged runner-minute tables report zero when there are no merged changes.
A run with no recorded PR number cannot be attributed to a prior PR build.

The replay prints its measurement status and writes `complete` and `missing` into `--cost-out`.
Exit 0 certifies coverage of these model inputs; exit 3 means measurements are incomplete, even though the report and estimate file were written.
Exit 1 is a failure, and exit 2 is a usage error.
The `costs --estimate` command also marks incomplete estimates, including old files with no completeness field.
An incomplete replay cannot decide the 10-percentage-point write-path threshold.
Completeness does not turn the existing cache cost model into a bill: ActionResult sizes, prices and the initial warm contents remain the model's documented assumptions.
The model has no guessed time for unlogged actions, post-action job steps or gaps outside the measured intervals.
Production evidence still needs the full executed logs and build events for each planned architecture/configuration, later-invocation timings, complete test durations and sizes, and the served jobs' start-to-first-action intervals, runner cores and upload delay.

The focused controls use the captured compact logs in `../bazel/cold`, `../bazel/disk-hit`, `../bazel/remote-hit` and `../bazel-9.3.3/cold`.
The full CLI control reads those captured logs and BEP through native invocation directories, a local git repository and a synthetic two-group shard plan.
It checks complete output against hit-only and missing-log output by exit status and the estimate's coverage contract, not diagnostic sentences.
Exact dependency, core, visibility, cancellation and repeated-PR figures use synthetic scheduler actions.
