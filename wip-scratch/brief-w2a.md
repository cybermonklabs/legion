# W2a: the reading's `read` subcommand

## Target

Plan item W2, its first bullet `read` and the facts it rests on (plan-v13.md lines 75-90), and W3 item 3 (the size and the budget floors).
Files in scope: `.github/scripts/step-limits.py` (add the `read` subcommand beside W1's subcommands), and its header text.
Not in scope: the join, `limits`, `audit`, the fixtures and their test cases (the next item does those), and any workflow change.

## Change

`python3 .github/scripts/step-limits.py read --end <T0> --days <n> --cache <dir> [--files <file>...]` reads the Actions API and keeps each answer verbatim in `<dir>`, so a second run with the same arguments makes no call.
Model it on dispatch://INFRA-6469/artifact/ci-reading-py, saved at `/legion/scratch/tmp/infra7846-impl.NH1miS/ci-reading.py.txt` (its `GitHub` class, `list_runs`, `jobs_of`, `workflow_graphs`): at most 4 calls at once, `gh api -i` for REST, `gh api graphql` for GraphQL, the cache keyed by a hash of the request.

1. Which files: each file under `.github/workflows` of the working tree that holds an `in` step by W1's `list`, and each top-level workflow that calls it, through every level (`ci.yaml` and `large-pr-lanes.yaml` for each `ci-job-*.yaml`; `dispatch-browser-nightly.yaml` for `dispatch-browser.yaml`; `docs-pages.yaml` for `docs-site.yaml`; `release.yaml` for `worker-image.yaml`). A called file has no runs of its own: its runs are its callers'. `--files` restricts the listing to the named files (the 30-day read of W3 uses it).
2. Runs: for each top-level file, `repos/cybermonklabs/legion/actions/workflows/<file>/runs?created=<a>..<b>&per_page=100&page=<n>`, every event and every page, the window `[end - days, end)` cut into slices halved until each slice's `total_count` is below 1,000 (the list pages no further than 1,000 runs, and `total_count` stops at 2,500). Keep each run whose `created_at` is in the window and whose conclusion is not `skipped`.
3. Steps: through GraphQL, `nodes(ids: [<run node_id>…]) { … on WorkflowRun { databaseId checkSuite { checkRuns(first: 100, filterBy: {checkType: ALL}) { pageInfo { hasNextPage endCursor } nodes { name databaseId startedAt completedAt conclusion steps(first: 100) { pageInfo { hasNextPage endCursor } nodes { number name status conclusion startedAt completedAt } } } } } } }`, with every further page of each connection read (a run whose check runs pass 100, a job whose steps pass 100). Pick a batch size that keeps a query below GitHub's node limit (500,000 nodes) and its cost low; ask `rateLimit { cost remaining resetAt limit }` in each query. Read each run once.
4. Definitions: the workflow files at each run's `head_sha` (every file the run's jobs can reach: the top-level file and each file it calls, through every level), read as `workflow_graphs` reads them (one GraphQL query of `.github/workflows`' tree entries per 50 heads, then each distinct blob once by its oid), kept by blob id. Read `.github/e2e-scripts.json` at each `e2e.yaml` head the same way.
5. The budgets: the implement App's REST core budget (limit 15,000 an hour) and GraphQL budget (limit 10,000 points an hour) are shared with every Legion implementer and merger. Keep at least half of each for them: before each call, when the remaining budget is below half of its limit (read the limit from the answer's headers or `rateLimit`, never a constant), wait until its reset and go on; never exit for the budget. Log each wait with its reset time.
6. Failure: a call refused with a 5xx, a timeout or a dropped connection is tried again with growing waits; one refused with a 4xx that is no rate limit is recorded and not tried again. A page that stays unread after the retries marks its file `unread` in a state file in `<dir>`, never as zero runs; `read` exits non-zero while any file is unread, and a later run with the same arguments reads only what is missing.
7. Progress: print one line per file and per hundred runs read, with the calls made, the calls answered from the cache, the GraphQL points spent and the budgets left, so a background run's log shows where it stands; print a final summary of the same counts, per file the runs listed and read.
8. Document the cache layout and the command in the script's header.

## Acceptance

- A smoke run against the real API over a small window shows each part working: `python3 .github/scripts/step-limits.py read --end 2026-12-04T15:00:00Z --days 0.05 --cache "$d"` (with `$d` a `mktemp -d` under `$TMPDIR`), then the same command again making zero calls. Paste both summaries, and the count of runs, check runs and steps read. Delete `$d` after.
- Show from that cache one run of `ci.yaml` whose jobs include a called file's job (a name with ` / `), with its check runs' steps and the `ci-job-*.yaml` blob at its head.
- `step-limits.test.sh` still passes, `python3 -m py_compile` passes, and the checks of the shared context that the change reaches pass.
- Spend no more than 300 REST calls and 300 GraphQL points on the smoke runs.
