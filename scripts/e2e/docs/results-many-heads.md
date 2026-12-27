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
  --env RESULTS_MANY_HEADS_BASELINE=87434baede0a3a710905dbc369e2248b3bfe5cb0 \
  --out <evidence-directory>
```

See the [build Job's script-step contract](./daemon-go-job.md#script-steps) and the [history-only wrapper](./results-many-heads-history.md).
The report writes a receipt only when all cells in a declared case have a result.
Receipts are written before cell 8 checks the judges against corrupted evidence. If cell 8 cannot read the evidence or fails to reject a corruption, the run still fails.
Cell 8 has no case receipt of its own.
A filtered run is useful for diagnosis but does not satisfy the build Job's full case inventory.
Every invocation fetches the baseline and each named older commit from the checkout's origin, builds them and the head's own binaries into its fresh work directory, and packs the checkout's client there; it takes no server binary and no packed client from an earlier run.
The run downloads the released clients used by its selected cells from the npm registry.

## Inputs

- `DATABASE_URL`: a loopback PostgreSQL URL whose role can create databases. Each cell reads a new copy of its seed database. The run drops its databases when it passes; a failed run names the databases it keeps.
- `RESULTS_MANY_HEADS_BASELINE`: the older build for the oracle and the control that shows discovery still occurs in the GET. The default is `87434baede0a3a710905dbc369e2248b3bfe5cb0`. Cell 3 separately uses `f6e969538d9747d457ad3cf40e39593b7e7e07c6` for the serial-discovery timeout control; its artificial delay is 130 ms per commit-pulls request, not a production measurement.
- `RESULTS_MANY_HEADS_PRIOR` and `RESULTS_MANY_HEADS_BEFORE`: optional revisions for the older history controls. The prior build treats the truncated list as complete, and the build before reads compare pages serially.
  Each older build seeds a blank database using its own migrations. The head migrates a copy of the prior seed forward, so the whole-history trigger cannot change the old writer's seed before the control reads it.
- `RESULTS_MANY_HEADS_CELLS`: comma-separated cell names or prefixes ending in `*`. The driver includes the controls and oracle cells on which the selection depends.
- `RESULTS_MANY_HEADS_EVIDENCE_DIR`: the evidence destination, a fresh directory under `TMPDIR` by default. The run keeps no build cache, and an inherited `RESULTS_MANY_HEADS_CACHE_DIR` changes nothing.
- `RESULTS_MANY_HEADS_PG_DELAY`: `on` by default. The proxy holds each PostgreSQL TCP chunk in each direction so a cold read measures production-like statement latency. Use `off` to check that the latency judge rejects the old cold-read cells. The cold long-history miss requires the proxy.
- `RESULTS_MANY_HEADS_DISPATCH_PORT`, `RESULTS_MANY_HEADS_PROXY_PORT`, `RESULTS_MANY_HEADS_ENVOY_PORT`, `RESULTS_MANY_HEADS_GITHUB_PORT` and `RESULTS_MANY_HEADS_PG_PROXY_PORT`: optional loopback ports. Unset, the run chooses ports.

## Writers and reads

The head's healthy seed records pull requests #404 and #2010 through normalized intake envelopes, not SQL.
The fake holds their commit messages, whose trailers name the issue even though the title, body and branch do not.
Omitting #404 would let `h-selectors` claim a pass over nine heads; the oracle and the planted omitted-head control reject that answer.
Healthy head and baseline reads start from copies of that same seed, so event sequence numbers and result identities are directly comparable.
Open heads now appear by when Dispatch last learned them through a writer, not by metadata refreshed by this GET.
The ordering judge takes a snapshot of the stored timestamps before the read and orders the expected bases from those timestamps, breaking ties by pull request number, then repository.
It compares that ordered expectation with the response without reordering the response.
Discovery-fault cells remove only the facts their writer must attempt again, from the cell's private database copy.
The unrecorded-pull cell instead leaves #404 only on GitHub, with a recorded result at its head.
Both results routes must retain the check and result, answer `not_recorded`, name the repository and commit on the request's cause line, and make no GitHub call.
The baseline must fail that assertion through an observed discovery send and a different standing or cause.
The middle-merge cells plant their own issue and merged rows, with an earlier HTTP 502 history failure stored for each unproven row.
The results read identifies those stored writers on its own request's `log_id`; it does not retry the failed calls.

The driver plants commit-pulls faults before a real result write, history faults before a normalized intake envelope, and merge or branch faults before intake settles a merge.
The fake's counters separate the writer's attempts from the results GET.
The writer checks retain the per-key fetch, retry, pagination and rate-gate assertions.
The GET checks the verdict and basis independently; a commit-pulls request or history read fails the check.
A failed writer read must have its cause on the GET's own request, with `earlier_log_id` joining the two when the writer stored a failure.
Where the evidence has never been recorded, the GET instead says `not_recorded`.
The intake baseline leaves the heads unannounced so the older GET has to discover them.
For the legacy unproven-pull and repository timeout controls, the fake must record a GET-time request that reaches the planted fault; unrelated discovery requests do not count.

For continuous integration (CI) results, the listener receives signed `check_run`, `workflow_run` and `check_suite` deliveries.
The unread cells withhold the target head's CI evidence and run `envoy-dispatch ci-backfill` with a 500, a 429 or 502, or a request that never answers.
The partial-evidence cell announces a suite with two runs and provides one.
The check keeps its comparison bases and answers not known, with a cause naming the repository, commit and check run.
The older build's GET that asks GitHub for CI is a negative control.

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
| Unrecorded pull and cold long-history miss | A pull request nobody stored does not become a basis. A missing fixed-commit comparison is the only allowed GitHub read. The [cold case](./results-many-heads-history.md#cold-long-history-comparison-miss) checks exactly six misses and no warm send. |

For each 5j caller, cell 8 changes the HTTP answer's `k8` to definite `no` and `k6` to definite `yes` in separate controls.
It also makes packaged-client JSON report definite `no` for `k8` or replaces it with malformed JSON.
The log controls remove either pull request's diagnostic, omit `k5` from #70's cause, or add `k5` and `k7` to #71's cause.

When judging equality, the driver normalizes generated identifiers, timestamps and the origin of the loopback GitHub fake.
It normalizes the order of URL query parameters but does not drop query values, change the host of an unrecorded origin, reorder arrays or remove a comparison basis.

## Evidence

- `manifest.json`, `stored-manifest.json`, `prior-manifest.json`, and `before-manifest.json`: fixture identities and expected results for the seeds used by the run.
- `provenance.json`: server commits and binary SHA-256 digests, packed client versions and integrity, and CPU count.
- `cells/<id>/cell.json`: client exit, time, answer completion, request log IDs, fake-GitHub counts, and verdict.
- `cells/<id>/writer.github-requests.json` and `<read>.github-requests.json`: separate counters for the writer and the read.
- `cells/<id>/writer.coverage.json`: stored commit-pulls answers and writer failure identifiers for result-writer cells.
- `cells/<id>/comparison-miss.json`: the cold and warm comparison evidence.
- `cells/<id>/middle-merge.json`: the middle-merge issue and the merged rows it planted, read back from the database.
- `cells/<id>/exchanges/` and `logs/`: response bodies, request logs and failure details. The proxy redacts credential headers.
- `timings.txt`, `summary.json` and `summary.md`: durations, case and control verdicts, and failures.

The script exits zero only when every selected cell passed, every selected control failed in its stated way, and the judge rejected the corruptions whose input cells ran.
A corruption control reports `UNKNOWN` and fails the report when the source cell did not supply the evidence it needs to mutate.
