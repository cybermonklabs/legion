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

The replay reads the shard-plan JSON envelope from `bazel-shards plan` through `--shard-plan`.
`tools/bazelci/cmd/bazel-replay/plan.go` defines the accepted envelope:

- `head` records the immutable registry head.
- `ci_base_sha` records the comparison base.
- `registry_mode` records the producer's registry selection.
- Optional `two_builds_previous` records `named`, `commit` and `sha256` for the preceding build.
- Optional `dispatch_admission` holds the producer's versioned Dispatch compatibility metadata. The replay accepts it and ignores it.
- `query_seconds` records planning query time.
- `shard`, `browser` and `lint` hold ordered arrays of job entries.

Each job entry has `entry`, `architecture` (`x86-64` or `arm64`), `runs_on`, optional `restores` and ordered `groups`.
Each group has `configuration`, `command` (`test` or `build`), `startup_flags`, `flags`, optional `run_under`, optional `git_reads`, `labels_file` and `count`.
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

## GitHub artifact storage

The replay and `costs` each print GitHub's storage of the `bazel-results-*` and `bazel-cache-*` artifacts in a block of its own, apart from the bucket's S3 table, whose figures it does not change.
`tools/bazelci/cmd/bazel-replay/artifacts.go` holds both readings.
Each family is a row in GB-months: a GB is 2^30 bytes, and each hour counts as a share of its calendar month (UTC), as `bytehours.Months` counts it.
GitHub bills artifact storage for private repositories only, and `cybermonklabs/legion` read as public on 2026-12-06, so each row's price is $0 with that rule and https://docs.github.com/en/billing/concepts/product-billing/github-actions.
For another `--repo` the price is unknown, since its visibility was not read.
`bazel-cache-*` is an artifact, priced as artifact storage, and not the Actions cache, which GitHub prices apart.
GitHub bills no unit for an artifact's download, so no consumer records downloads: both readings print the downloads as "not measured", at $0.

The replay's forecast takes the artifact sizes of the change's own full run, `--prototype-run`, the first `ci.yaml` run of the change's branch that ran every job.
Find its id with `gh run list -R cybermonklabs/legion --workflow ci.yaml --branch <the change's branch> --json databaseId,createdAt,conclusion`.
Save its artifact list once, after the run ends and while its `bazel-cache-*` artifacts are kept:

```sh
gh api --paginate 'repos/cybermonklabs/legion/actions/runs/<run id>/artifacts?per_page=100' > prototype-artifacts.json
```

Then pass `--prototype-run <run id> --prototype-artifacts prototype-artifacts.json`.
A replay given `--prototype-run` alone reads the list with `gh api`, and `--save-prototype-artifacts <file>` keeps what it read.
The run must be a full run of the `--shard-plan`: its jobs are `changes`, each plan entry under its matrix and entry as `ci.yaml` names the artifacts (`shard-x86-64-1`, `browser-alone`, `lint-lint`), and `browser-report`.
For each of those jobs the forecast takes the newest attempt over both families, and that attempt must hold both the job's `bazel-results-*` and its `bazel-cache-*` artifact.
An earlier attempt's artifact never stands in for one that the newest attempt lacks.
The selected pairs' `created_at` and `expires_at` must establish the nominal retention: 90 days for results, 30 for cache.
Each expiry must be within one hour of creation plus that retention.
The replay refuses selected metadata outside that allowance.
Superseded attempts need not establish this retention.
A job with no artifact, a newest attempt that lacks one of its pair, a job the plan does not hold, two artifacts of one name, and an artifact of another run each fail the replay, named, so no missing job counts as zero bytes.
The forecast assumes that each run of the window stores what those newest attempts stored.
It keeps each artifact from its run's start for its family's `retention-days` in `ci.yaml`, 90 days for results and 30 for cache, and prints those assumptions.
A full replay without `--prototype-run` is a usage error.
The forecast changes neither the measurement status nor `--cost-out`.

`costs --artifact-lists <file>` measures the window's artifact storage, separately from that lifetime forecast.
Follow the collection procedure in `tools/bazelci/cmd/bazel-replay/costs.go`, also referenced by `main.go`.
The input has one line per run: its id and its artifact-list file, relative to the input file.
Discover current and prior `ci.yaml` runs for every UTC day from `--since` minus 90 days through `--until`, including both endpoint days.
Include all events.
Use UTC midnights as query bounds.
GitHub caps each `created` query at 1,000 runs, so split any query returning 1,000 raw ids into shorter intervals.
Deduplicate ids at the inclusive query boundaries.
Capture each run's complete paginated artifact list at or after `--until`.
Run ids alone do not prove coverage.

The reading counts each artifact only over `[max(created_at, since), min(expires_at, until))`.
It divides GB-hours by the full hours of each UTC calendar month, not a fixed 30-day month.
A page saved twice counts once.
A missing or invalid list, another run's artifact, conflicting metadata for one id, or a count other than `total_count` makes that run `UNKNOWN`.
A member missing its size, creation or expiry also makes the run `UNKNOWN`.
The sums exclude such runs, not as measured zeroes.

Post-window lists establish only a lower bound: the listed artifacts' overlapping kept hours.
They cannot reconstruct artifacts deleted before capture, and an empty list does not prove zero historical use.
Earlier lists cannot establish survival to `--until`.
Deleted artifacts and omitted runs remain unmeasured, including older runs outside the discovery lookback and their later reruns.
Downloads remain unmeasured and print at $0.
