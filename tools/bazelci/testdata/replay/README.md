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

## Complete run histories

`ReadRunPages` reads one query's raw pages.
Each page must give the same nonnegative integer `total_count`, below 1,000, and the query must contain exactly that many distinct run IDs.
A duplicate ID makes the query invalid, even when its distinct IDs account for `total_count`.
A query at GitHub's filtered-list cap, including exactly 1,000 runs, is refused rather than treated as a complete replay window.
`FetchRuns` still halves a capped creation-time window and refuses one it cannot split further.

`--save-runs` writes a JSON metadata envelope, `{"bazel_replay_query":"<query URL>","total_count":0,"workflow_runs":[]}`, before the unchanged GitHub pages of each independent day, event or split window.
The named `bazel_replay_query` field distinguishes this metadata from a captured GitHub page.
The zero count and empty run array let earlier readers read past the metadata without adding a run.
It saves complete empty queries too, so a quiet window can be read back.
Where a marker is present, `--runs` requires that metadata shape.
It validates each following query separately, including its last page before the next marker.
The raw captures above need no marker because each file contains just one query.
An older saved file that concatenated independent queries without markers cannot establish their boundaries; capture those queries again or supply each query as its own `--runs` file.
An empty unmarked save also has no query to validate and must be captured again.
Split an old multi-query save only when the original query provenance identifies each boundary; counts alone cannot identify them.

`FetchRuns` validates each query before writing its marker, captured response bytes and delimiter directly to the save writer.
It returns no runs on a write error; any partial output from a direct writer is unusable and must be discarded.
The CLI publishes `--save-runs` only after the entire fetch and file close succeed, before Git mapping or simulation.
A later mapping gap can therefore leave valid saved history beside an incomplete replay.
The CLI creates a same-directory regular temporary file with mode 0600 before umask, so the destination directory must be writable.
Rename replaces an existing non-directory destination path rather than writing through a symlink or streaming to a FIFO or device.
Fetch, write or close failure leaves an existing destination unchanged.

Every selected run with an unknown tree is a measurement gap, whether its head could not be fetched or its base could not be mapped.
The full replay lists that run's ID and head in its missing inputs, skips its unknown work and retains known merged counts and partial figures.
Those figures are not complete cost evidence: the report is incomplete, `--cost-out` has `complete:false`, the threshold conclusion is suppressed and the CLI exits 3.
Mapping-only `--dry-run` remains diagnostic: it prints mapping counts, simulates no work, writes no cost estimate and exits 0.

`runs_test.go` constructs synthetic completeness envelopes without changing the captured JSON files.
