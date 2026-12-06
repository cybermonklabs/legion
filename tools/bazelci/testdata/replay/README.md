# tools/bazelci/testdata/replay

The fixtures of `tools/bazelci/cmd/bazel-replay`: real `ci.yaml` runs of cybermonklabs/legion as GitHub's API answered, saved whole.
No file here is written by hand.
The tests read the graph from `../bazel/query/deps.streamed_jsonproto`, build events from `../bazel/<shape>/bep.json`, paired results from `../artifacts/<case>/results/`, and keyed actions from `../bazel/variants/<name>/execution-log.binpb.zst`.
`../README.md` records the capture commands.

| File | Command | What it holds |
| --- | --- | --- |
| `runs-merge_group.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=merge_group&created=2026-12-04T14:00:00Z..2026-12-04T15:20:00Z&per_page=5' > runs-merge_group.json` | Two pages (5 and 3 runs), one after the other as `--paginate` prints them: a queue of five merge-group builds started within three seconds, each built on the head of the one ahead (#6948, #6713, #6762, #6967, #6201), two cancelled builds of an earlier queue, and #3729's build. `per_page=5` makes the second page. |
| `runs-pull_request.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&created=2026-12-04T14:00:00Z..2026-12-04T14:03:00Z&per_page=100' > runs-pull_request.json` | Five pull-request runs, three of them cancelled; GitHub gives no `pull_requests` for two. |

The commands ran on 2026-12-05 from this directory, read-only, with the pod's `gh` (an App installation token of cybermonklabs).

## Replay inputs

The replay reads the JSON envelope from `bazel-shards plan` through `--shard-plan`.
It reads `shard`, `browser` and `lint` entries, including build groups.
The strict envelope also accepts `registry_mode` (`head` or `merged-range`).
The producer has already selected that registry mode.
The `head` field records the immutable registry head, so the replay does not select the registry again.
Each group's `labels_file` is relative to the plan file, not the command's working directory.
The reader checks its label count against `count`.
It keeps group order and label order.
The old synthetic `jobs` envelope and the label-only `--required` splitter are not replay inputs.

One entry is one runner job.
The job names for fixed costs and request reports are `shard-x86-64-1`, `shard-arm64-1`, `browser-alone`, and `lint`, for example.
The plan's `x86-64` architecture becomes `x86_64` before core lookup.
A job pays its fixed cost once and runs its groups sequentially.
Each group runs plain targets concurrently up to the runner's core count, then exclusive targets alone.
Build groups retain their actions but create no test cache entry.
The model still gives build work no duration and charges no extra analysis duration for later groups.

Measurements belong to `(architecture, named configuration, Bazel label)`, not the label alone.
A results manifest provides the architecture and invocation token, `<configuration>-<ordinal>`.
Each job attempt uploads two artifacts, results and cache, with per-invocation subdirectories.
The replay reads the results artifact recursively.
It ignores the job's `s3-requests.jsonl` at the results root and preserves each invocation's own provenance.
For native files, `bazel-shards run` uses that token as the invocation directory's name.
The reader removes only the final ordinal.
Without a manifest, the plan must assign that configuration to exactly one architecture.
BEP's opaque configuration hash is not a named configuration.
The reader lists streams with missing or ambiguous provenance and does not use their measurements.
It lists planned tests without measurements and models each as zero seconds, not as a measured duration.
No other configuration supplies a missing time or size.

The tests place captured streams under invocation directories to exercise the native-file layout.
The paired-artifact tests use their recorded manifest provenance without changing it.
The variant logs check that different action-input keys remain separate and that identical keys share entries across profile names.
Graph lookup and held-back membership still use the plain Bazel label.
Reports show the label, configuration and architecture for each configured target.
