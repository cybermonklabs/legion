# results-many-heads.sh

This guard runs the packed `dispatch results` client against the real Dispatch server, with PostgreSQL, a private NATS server, the real Envoy listener, and a fake GitHub.
It checks both results routes, the full, brief, JSON and named-commit client views, and the answers of released clients.
The main fixture has ten open heads in three repositories, 196 merged heads, and six checks with 630 recorded results at 516 distinct commits.
The history fixture has its own repository, `acme/many-heads-history`, and includes a pull request with 6,829 commits and an intake width check with 9,999 commits.

Tools: `go`, `bun`, `curl`, `psql`, `openssl`, `python3`, `git`, `tar`, `jq`, `nproc`, `sha256sum`, `base64`.
Cases: `c1`, `c2`, `c3`, `c4`, `c5a`, `c5b`, `c5b2`, `c5c`, `c5d`, `c5e`, `c5f`, `c5g`, `c5h`, `c5i`, `c5j`, `c6`, `c7`, `c9a`, `c9b`, `c9c`, `c9d`, `c9e`, `c9f`, `c9g`, `c9h`, `c9i`, `c9j`, `c9k`, `c9l`, `c9m`, `c9n`, `c9o`, `c9q`, `c9508-unrecorded-pull`, `c7179-cold-long-history-miss`.

```sh
scripts/e2e/daemon-go-job.sh --ref <commit> --no-nats \
  --step 'script:scripts/e2e/results-many-heads.sh' \
  --step 'script:scripts/e2e/results-many-heads-history.sh' \
  --step 'script:scripts/e2e/verification-results.sh' \
  --out <evidence-directory>
```

See the [build Job's script-step contract](./daemon-go-job.md#script-steps) and the [history-only wrapper](./results-many-heads-history.md).
The report writes a receipt only when all cells in a declared case have a result.
Receipts are written before cell 8 checks the judges against corrupted evidence. If cell 8 cannot read the evidence or fails to reject a corruption, the run still fails.
Cell 8 has no case receipt of its own.
A filtered run is useful for diagnosis but does not satisfy the build Job's full case inventory.
Every invocation fetches the baseline and any other older builds required by the selected cells from the checkout's origin, builds them and the head's own binaries into `bin` in its fresh work directory, and packs the checkout's client into `pack` there.
No invocation reuses a server binary or the head's packed client, even if it inherits `RESULTS_MANY_HEADS_CACHE_DIR`.
The server digests and the head client's integrity in `provenance.json` are computed from that invocation's outputs.
The Go builds use the caller's build and module caches, or Go's defaults. The script does not clear them.
The script stops each stack before starting the next one, including between the keyed and keyless cold-history seeds and the judged read.
It prints the duration of the build phase, the client phase, each seed and each cell when it finishes and records those values in `timings.txt`.
The run downloads the released clients used by its selected cells from the npm registry.

## Inputs

- `DATABASE_URL`: a PostgreSQL URL whose effective host is `127.0.0.1`, `localhost` or `::1` and whose role can create databases. The launcher checks the host through libpq and gives the driver the original URL and the selected database name separately. Each cell reads a new copy of its seed database. The run drops its databases when it passes; a failed run names the databases it keeps.
- `RESULTS_MANY_HEADS_BASELINE`: the older build for the oracle and the control that shows discovery still occurs in the GET. The default is `b2a95425baaf97444351e667fd70279b98288477`. Cell 3 separately uses `f6e969538d9747d457ad3cf40e39593b7e7e07c6` for the serial-discovery timeout control. Its artificial delay is 130 ms per commit-pulls request.
- `RESULTS_MANY_HEADS_PRIOR` and `RESULTS_MANY_HEADS_BEFORE`: optional revisions for the older history controls. The prior build treats the truncated list as complete, and the build before reads compare pages serially.
  Each older build seeds a blank database using its own migrations. The head migrates a copy of the prior seed forward, so the whole-history trigger cannot change the old writer's seed before the control reads it.
- `RESULTS_MANY_HEADS_CELLS`: comma-separated cell names or prefixes ending in `*`. The driver includes the controls and oracle cells on which the selection depends.
- `RESULTS_MANY_HEADS_EVIDENCE_DIR`: the evidence destination, a fresh directory under `TMPDIR` by default.
- `RESULTS_MANY_HEADS_PG_DELAY`: `on` by default. The proxy holds each PostgreSQL TCP chunk in each direction; the seed read without the proxy supplies the calibration. For 9k and 9l, `off` lets the read reach PostgreSQL directly and the latency judge rejects a mean statement cost below 3 ms. The cold long-history miss requires the proxy.
- `RESULTS_MANY_HEADS_DISPATCH_PORT`, `RESULTS_MANY_HEADS_PROXY_PORT`, `RESULTS_MANY_HEADS_ENVOY_PORT`, `RESULTS_MANY_HEADS_GITHUB_PORT` and `RESULTS_MANY_HEADS_PG_PROXY_PORT`: optional loopback ports. Unset, the run chooses ports.

## Writers and reads

The test sets `DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=720h` by default to keep background reads out of the request counts.
Cells that exercise repair override this interval.

The head's healthy seed records pull requests #404 and #2010 through normalized intake envelopes, not SQL.
The fake holds their commit messages, whose trailers name the issue even though the title, body and branch do not.
Omitting #404 would let `h-selectors` claim a pass over nine heads; the oracle and the planted omitted-head control reject that answer.
Healthy head and baseline reads start from copies of that same seed, so event sequence numbers and result identities are directly comparable.
The head build orders open heads by their stored timestamps. Its GET does not refresh them.
The ordering judge takes a snapshot of the stored timestamps before the read and orders the expected bases from those timestamps, breaking ties by pull request number, then repository.
It compares that ordered expectation with the response without reordering the response.
Discovery-fault cells remove only the facts their writer must attempt again, from the cell's private database copy.
The unrecorded-pull candidate selects the CI record and leaves #404 only on GitHub, with a recorded result at its head.
Both results routes must retain the check and result, answer `not_recorded`, name the repository and commit on the request's cause line, and make no GitHub call.
The baseline must fail that assertion through an observed discovery send and a different standing or cause.
The middle-merge cells plant their own issue and merged rows, with an earlier HTTP 502 history failure stored for each unproven row.
The results read identifies those stored writers on its own request's `log_id`; it does not retry the failed calls.

The driver plants commit-pulls faults before a real result write, history faults before a normalized intake envelope, and merge or branch faults before intake settles a merge.
The fake's counters separate the writer's attempts from the results GET.
The writer checks retain the per-key fetch, retry, pagination and rate-gate assertions.
An immediate 502 from commit-pulls takes three sends for one fetch.
A request that never answers must reach the planted key and be cancelled within the writer's deadline. The stored failure names that deadline.
The judge measures a fetch by its key: for example, repository and commit for a commit's pull requests, or repository and pull request number for the commit list. It counts each page and retry separately.
The judge checks the GET's verdict and basis independently of the writer's requests. A commit-pulls request or history read during the GET fails the check.
A failed writer read must have its cause on the GET's own request, with `earlier_log_id` joining the two when the writer stored a failure.
Where the evidence has never been recorded, the GET instead says `not_recorded`.
The intake baseline leaves the heads unannounced so the older GET has to discover them.
For baseline controls paired with the unproven-pull and repository hang cells, the fake must record a GET-time request that reaches the planted fault; unrelated discovery requests do not count.
The judge also checks that neither build sends a commit-pulls, pull-request or commit-list request for any of the six externally linked heads in a default main-issue read. It uses the combined capture when two reads overlap.

For continuous integration (CI) results, the listener receives signed `check_run`, `workflow_run` and `check_suite` deliveries.
The driver waits for the `dispatch-ci-copies` position before posting deliveries for the cells that use the CI record. It records the serving view before and after activation.
The CI fault cells plant HTTP 500, 429, 502, and a request that never answers in separate runs of `envoy-dispatch ci-backfill` against the target's check-runs listing. The target has no stored CI after the failed backfill.
The partial-evidence cell stores a completed suite that lists two runs, with only one run recorded.
In each case, the results GET keeps its comparison bases, answers not known with the specific missing evidence for that repository, commit and check, and makes no GitHub calls.
The healthy backfill then records the missing evidence for the same head, and a second GET returns a pass on the same bases without calling GitHub.
The older build must reach the target's check-runs listing in its own GET.

### Case groups

| Cases | What the answer and control must establish |
| --- | --- |
| 1–4, 6 | The default answers keep every head and the recorded standings. Named-commit reads keep their own basis. The undelayed oracle is compared in both JSON and printed text. The serial build under the delay times out; the head and the released clients complete. Two concurrent reads both keep the oracle's answer. |
| 5a–5d | Refused commit-pulls and comparisons are not a pass or `other_commit`. A 502 takes three sends for one fetch; a 500 takes one. The primary-rate hold admits no send after release. |
| 5e–5i | Unread CI, failed commit messages and missing merged-only discovery leave the check not known. The packed client gives the cause beside the tally and the released client keeps its tally. Reading at a known head still gives that named basis. |
| 5j | With #70's credit unproven on `main` and #71's credit unproven on a side branch that never reached `main`, `k6` and `k8` (`default_branch`) read `unknown:not_placed`. For `after_merge`, unscoped `k5` reads `unknown:not_placed` beside the proven pass in the linked repository, and scoped `k7` reads `unknown:read_failed`. Read-only and writable callers each get a complete HTTP answer and packaged-client JSON inside 60 s, with the same check, result, repository and ordering assertions and no GitHub requests. Stored history failures name `k5`, `k6`, `k7` and `k8` for #70, and only `k6` and `k8` for #71. |
| 7, 8 | Credential behavior stays the same, including a read-only token's refusal on a write route. The judge rejects a planted omitted head, false pass, named-commit answer used as the default, changed CI URL or stripped diagnostic, a middle-merge pass made definite, and the other corruptions printed by the report. |
| 9a–9g, 9q | Whole history, page width, attribution, and the intake deadline are checked against the fake's writer counts and stored heads. The read keeps the expected basis or leaves the check not known for an unread history. An incomplete closed pull request changes no comparison. |
| 9h–9o | A hold, a refused read, or a route that never answers leaves the expected check not known, with the cause attached to the request. Cold reads record their end-to-end time, database costs and GitHub sends. |
| Unrecorded pull and cold long-history miss | A pull request nobody stored does not become a basis. A missing fixed-commit comparison is the only allowed GitHub read. The [cold case](./results-many-heads-history.md#cold-long-history-comparison-miss) checks six cold misses and zero warm sends on each results route. |

In 5a, 5b and 5c, a stored failure of discovery in the issue's own repository can make an in-scope result `unknown:read_failed` without changing a result in another repository.
Repository scope matters when there is no known eligible merge: a `default_branch` check scoped to the issue's own repository is not affected by a linked repository's failed discovery, and a scoped `after_merge` check considers only its named repository.
Within the selection scope, a failed discovery leaves a `default_branch` check's default-branch bases in place, but an `after_merge` check with no eligible merge can have no basis for `read_failed` rather than `not_merged`. An unreadable linked result keeps `repository_unreadable`.
These no-known-merge rules are not a separate assertion of the many-heads fixture.

For 9a and 9b, the head walks the full pull-request histories in the writer phase before serving the results. The results read must not fetch the histories again.
The 9b judge counts 32 writer history calls (three commit-list pages, the pull request and 28 comparison pages), checks the `commit_history` metric for installation 804, and checks the rate reading before reset.
The 9d case includes a comparison page over 1 MiB; 9g checks that the writer replaces a prior build's truncated attribution with the whole-history credit before the GET serves it.
In 9h and 9i, the GET names the earlier result write or intake delivery as the source of the failure. The overlapping reads must not cite each other's failure.
The 9j installation and token-mint cases require at least one send on the planted key: for a 502, no more than one send per token request; for a 429, exactly one send and no later GitHub App-signed request while the limit holds. Branch checks outside the failed repositories keep the oracle's answer.
In 9q the intake completes a 9,999-commit history within its 40-second deadline, with at most two comparison pages in flight. The serial control must stop at the deadline without marking the history complete.

The 9k and 9l head reads must send nothing to GitHub and finish the server request within 50 seconds, with a mean database statement cost of at least 3 ms. The prior control in 9k must exceed 50 seconds.

For each 5j caller, cell 8 changes the HTTP answer's `k8` to definite `no` and `k6` to definite `yes` in separate controls.
It also makes packaged-client JSON report definite `no` for `k8` or replaces it with malformed JSON.
The log controls remove either pull request's diagnostic, omit `k5` from #70's cause, or add `k5` and `k7` to #71's cause.

When judging equality, the driver normalizes generated identifiers, timestamps and the recorded origin of the loopback GitHub fake.
It treats URL query parameters in a different order as equal (for example, `?filter=all&page=1&per_page=100` and `?filter=all&per_page=100&page=1`), but retains their values and does not replace an unrecorded origin.
It omits a check's `repo` or a check or subject's CI job link (`ci.url`) only where the oracle lacks the field and the candidate names the fixture's expected repository or run. Wrong values remain differences.
For `--json` printed text, the same allowance applies only when both sides use two-space indentation and a trailing newline.
Array order, comparison bases and all other fields remain part of equality. The repeated read in 5f compares against the first without omitting either field.
Cell 8 plants incorrect check repositories, swapped run links, an extra subject, reindented JSON and a duplicate fetch in the baseline `c1-full` counts. The stored reader cannot supply a warm discovery fetch to duplicate.

## Evidence

- `manifest.json`, `stored-manifest.json`, `prior-manifest.json`, and `before-manifest.json`: fixture identities and expected results for the seeds used by the run.
- `provenance.json`: server commits and binary SHA-256 digests, packed client versions and integrity, and CPU count.
- `cells/<id>/cell.json`: client exit, time, answer completion, request log IDs, fake-GitHub counts, and verdict.
- `cells/<id>/writer.github-requests.json` and `<read>.github-requests.json`: separate counters for the writer and the read.
- `cells/<id>/writer.coverage.json`: stored commit-pulls answers and writer failure identifiers for result-writer cells.
- `cells/<id>/ci-serving.json`: the CI serving view before and after activation.
- `cells/<id>/ci-evidence-before-get.json`, `ci-evidence-after-get.json` and `ci-evidence-healthy.json`: the target's runs, suite and workflow around the unread GET and after the healthy backfill.
- `cells/<id>/ci-backfill-healthy.github-requests.json` and `ci-healthy-read.json`: the successful backfill's request capture and the GET that reads its evidence.
- `cells/<id>/comparison-miss.json`: the cold and warm comparison evidence.
- `cells/<id>/middle-merge.json`: the middle-merge issue and the merged rows it planted, read back from the database.
- `cells/<id>/diff.txt`, `base-difference-<n>.txt`, `oracle-difference-<n>.txt` and `first-read-difference-<n>.txt`: the full path-by-path or line-by-line differences for cells that compare answers. The request reader accepts both JSON and slog text.
- `cells/<id>/exchanges/` and `logs/`: response bodies, request logs and failure details. The proxy redacts credential headers.
- `timings.txt`, `summary.json` and `summary.md`: durations, case and control verdicts, and failures.

The script exits zero only when every selected cell passed, every selected control failed in its stated way, and the judge rejected the corruptions whose input cells ran.
A corruption control reports `UNKNOWN` and fails the report when the source cell did not supply the evidence it needs to mutate.
