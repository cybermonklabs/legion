# Synthetic exporter proof

This directory is measurement-only source for a parent-run proof.
Nothing here authorizes a live export, a private corpus read, restoration, load or scoring.
No proof command was run during source preparation.

## Parent workflow

Run each stage only after source review and the parent's authorization.
Each destination must not exist.
The launcher holds `/legion/scratch/tmp/pod.lock`, parses the three Python files without writing bytecode, checks its own Bash syntax, and retains every command, stdout, stderr and exit code.
It never automatically runs the complete 240-second matrix.

First, evaluate the retained event observations and exercise the controls without executing an exporter:

```bash
bash /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/proof/parent-checks.sh \
  retained /legion/scratch/tmp/a50-retained-parent-proof
```

Expected launcher exit: 0 only when retained events pass the corrected candidate oracle, the publication control fails on canonical publication, the known-wrong comparison fails only on the deliberate corpus-byte mismatch, and invalid input returns 2 without creating its output directory.
The command outcomes below are expectations, not observed results:

| Command record | Expected exit | Required meaning |
| --- | ---: | --- |
| `retained-events` | 0 | Both retained candidate fresh/prior refusals satisfy the current oracle; original failures stay in diagnostics. |
| `publication-control` | 1 | Each original incomplete publication, judged as a candidate output, has `premature-canonical-corpus` and `incomplete-export-qualified`; missing receipt/metadata alone cannot satisfy detection. |
| `known-wrong` | 1 | The ordinary success comparator rejects one comparison-only extra corpus newline; all run/root errors remain empty. |
| `wrong-input` | 2 | An unknown fixture is rejected before an output tree is created. |

Next, the only authorized new exporter execution is the selected KILL case:

```bash
bash /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/proof/parent-checks.sh \
  signal-kill /legion/scratch/tmp/a50-signal-kill-parent-proof
```

Expected launcher and evaluator exit: 0 only if both candidate fresh and prior attempts reach the blocked messages route, receive the owned-process-group KILL, avoid timeout, preserve the pre-publication contract and satisfy the metadata/token checks.
The invocation uses one shared 35-second budget, the unchanged 35-second process wait, 8-second route wait and 12-second handler wait.
No cap is raised.
The prior pair is reconstructed from the hash-bound retained tiny success; no seed exporter is executed.
Its `complete_matrix` remains false.
A timeout KILL does not count as reaching the fixture signal.

Only after the parent accepts those outputs, an offline composite can bind them to the retained observations:

```bash
bash /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/proof/parent-checks.sh \
  composite /legion/scratch/tmp/a50-composite-parent-proof \
  /legion/scratch/tmp/a50-signal-kill-parent-proof/selected/results.json
```

Expected exit: 0 only if all 34 cases are rejudged successfully under the current oracle with matching inputs and identities, and all controls are caught.
`composite_complete: true` means identity-bound coverage from separate observations, not a passing complete execution.
The composite also keeps `complete_matrix: false` and the original complete attempt's `status: fail`, exit 1 and three failed case names.
The failed retained KILL evaluation remains nested beside its separately executed replacement.
Missing or changed inputs remain unproved and cause a nonzero exit.
Do not rerun the full matrix or raise a cap without a separate decision.

### Direct evaluator commands

These are the commands behind the workflow; run them serially with fresh destinations and only when separately authorized:

```bash
flock /legion/scratch/tmp/pod.lock python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/proof/synthetic_parity.py \
  --retained-evaluation --case attachment-events --case invalid-json-events \
  --output /legion/scratch/tmp/a50-direct-retained-events
flock /legion/scratch/tmp/pod.lock python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/proof/synthetic_parity.py \
  --retained-evaluation --publication-control --case attachment-events --case invalid-json-events \
  --output /legion/scratch/tmp/a50-direct-publication-control
flock /legion/scratch/tmp/pod.lock python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/proof/synthetic_parity.py \
  --budget-seconds 35 --case signal-kill --output /legion/scratch/tmp/a50-direct-signal-kill
flock /legion/scratch/tmp/pod.lock python3 -B /legion/scratch/tmp/measure-branch/scripts/search-measure/infra7302/cb-related-recall/export-source/proof/synthetic_parity.py \
  --retained-evaluation --selected-results /legion/scratch/tmp/a50-direct-signal-kill/results.json \
  --output /legion/scratch/tmp/a50-direct-composite
```

Their expected exits are 0, 1, 0 and 0 respectively, subject to every assertion above.
`--retained-evaluation --case tiny --known-wrong` expects exit 1.
`--retained-evaluation --case not-a-fixture` expects exit 2.
`--list-cases` lists names and coverage without running exporters.
An unfiltered retained-only evaluation still fails on the retained KILL prior timeout; it is not a full pass.

## Inputs, identities and isolation

The original evidence root `/legion/scratch/tmp/a47-synthetic-parent-proof/` is read-only to the evaluator.
Output paths inside it are refused.
Pinned SHA-256 values bind `full/results.json`, the original full/control/invalid-input stdout, stderr and exits, and the retained known-wrong results.
The original oracle identity is `f6f366ee2e1528f61660c3f001e951158cf52d6dfd20b6c6882fae45d21aee38`.
No original result, case, input, corpus, receipt or diagnostic is rewritten.

`source_snapshots` verifies the existing `../source-hashes.json` and its four named public source files, then copies exporter/helper bytes into mode-400 snapshots under the new mode-700 output tree.
Live and offline modes check live source and snapshot hashes again at the end.
Retained reuse requires the same manifest digest and original revision, live source hashes, retained snapshot hashes, fixture-generator and fault-driver hashes, and all six recorded installed tool identities, including path, bytes, mode and SHA-256.
It does not invent a candidate VCS revision.
Current results also record hashes for the evaluator, launcher and this README.
Selected-run composition requires all five current proof-file hashes, the exact selected case, successful result, recorded 35/35/8/12 limits and the retained prior source.

Each reused fixture must exactly match its current generated JSON bytes and retained fixture SHA-256.
Each reused case and run must match the copies in the bound results; request ledgers must match exactly.
Stdout, stderr, canonical corpus/receipt, metadata values/hashes, file modes, token-scan findings and fault-trigger presence are rechecked against the recorded observations.
`evaluate_run`, `evaluate_case`, `compare_runs`, `failure_publication_errors`, `metadata_errors`, `qualified` and `qualification_controls` are shared by live and retained evaluation.
The original and current oracle hashes are recorded separately: changed oracle identity permits rejudging retained bytes, not copying an old verdict as a new pass.

Python 3.9+, Bash, curl with header-file/stdin-header support, jq and the standard exporter utilities are prerequisites.
No Python package or framework is required.
Each live attempt has a private TMPDIR, HOME, synthetic token input and destination.
The child environment contains no inherited Dispatch URL/token, proxy, cloud credential, database URL or startup-file setting.
HOME and CURL_HOME point to an owned empty directory.
The server binds only an ephemeral IPv4 loopback port and records authorization as a boolean.
The token input is removed before scanning all owned attempt files, including staging, scratch, metadata, stdout and stderr, for the fixed synthetic token.
Offline evaluation also scans the retained full and known-wrong trees, and the selected evidence tree when supplied.
These scans do not inspect process memory or establish a generic Authorization-string policy.

## Oracles

Complete valid input requires exact old/new corpus and stdout bytes and ordered `(method, route)` parity, without JSON normalization.
The server checks GET-only known routes, synthetic authorization and at most one active handler for every run, including baseline runs.
Corpus parsing is an independent census check, not a replacement for bytes.
All listed keys must appear in list order; counters must agree with issue/done/pair records and observed markdown/event/request counts.
Core literals retain rejection-reason counts, six kept pairs, direction, first-close unordered deduplication and the chain.
The original classifier remains the baseline; there is no replacement corpus-predicate formula.

A successful candidate also requires mode-600 corpus/receipt, mode-700 staging, successful observed exit and a receipt matching source identities, completion fields, length, digest and census.
Metadata must have exactly the named fields, bounded size and no token, title, body, markdown marker, URL or credential-input path.
Receipt controls reject absent receipts, changed corpus bytes, false completion/publication, wrong stage/exit and failed observed process exit.
The known-wrong control retains the ordinary byte comparator.

Required-input failures use the candidate refusal/publication oracle, not the original's failure behavior as an acceptance target.
The candidate must return nonzero, stop at the fixture's required-input route, retain bounded failure/progress metadata, install no qualifying completion receipt and leave a fresh canonical destination absent or the prior valid corpus/receipt byte-identical.
Transport injection retains its explicit fault-reach check instead of requiring a server route for a request that never reaches the server.
Candidate GET order must still match the baseline prefix through that required-input route; for injected transport, it must match the complete observed route list.
This retains unrelated route-error detection without requiring requests after the rejected input to be reproduced.
The original's exit-0 incomplete event publication, missing title history, stdout and route differences stay as baseline diagnosis.
Only the old `expected-refusal-exit` finding and failure-path old/new comparison findings move to that diagnosis; unrelated recorded/current timeout, infrastructure, token, authorization, route and fault errors remain failures.
No fixture or expected failure stage is changed.

Publication failures keep the existing post-publication rule: no adjacent receipt may survive, and the attempt cannot qualify as complete.
The prior corpus is derived from complete tiny output with one synthetic markdown prefix changed and a recomputed matching receipt.
Handled failures need failure metadata; SIGKILL needs the last progress metadata and cannot run a trap.
Signals target only the owned process group after the blocked request is observed.
The negative publication control applies the same candidate evaluator to each retained original event output and requires `premature-canonical-corpus`, independently of missing metadata or receipts.

## Coverage

- `tiny`: real curl original header-file versus candidate `-H @-`, Unicode, trailing newlines, empty markdown, query v1, historical target version and title histories.
- `core`: forward/reversed and equal filing times, first-close deduplication, chain, five wordings, bare/project/link references, punctuation, rejected branches, unlisted/cross-project/missing survivor, primary artifact after an irrelevant one, version response-order versus numeric/chronological order, absent v1, no spec and latest-version reuse.
- `message-selectors`: unsorted times, before/at/after close, fractional ties in opposite orders, no close/eligible message, null/empty body, selected deleted body, later ineligible deleted message and empty messages.
- `event-cursors`: a full 200-event page with irrelevant last cursor 9001, a short next page, cross-page title collapse, rename-back and missing title.
- `issue-page-empty` and `issue-page-short`: actual old/new helper key bytes and cursor routes across full 250-row pages; full exporter census uses the smaller cases.
- `irrelevant-aggregate` and `irrelevant-single-scalar`: unchanged tiny output with roughly a few MiB of aggregate ignored fields or a separate ignored 1 MiB scalar; neither is an OOM attempt or a measured bound.
- Refusals: mixed-case attachment with parameters and malformed/truncated JSON at detail/messages/events/markdown, syntax after selected markdown, HTTP 400, required markdown 404 and missing/null/boolean/number/object/array markdown; empty string succeeds.
- `transport-survivor`: injected curl exit 7/000 must not become survivor-not-found.
- Injected failures: before first record, second record, counts, digest, after corpus rename and final receipt rename, plus a real closed stdout pipe.
- TERM and KILL during an owned real-curl request, fresh and prior, with metadata and token scans.
- Known-wrong corpus comparison, required-input publication control, receipt controls and invalid input.

HTTP refusal uses 400/404 rather than retryable server failures; the unchanged native 12-retry policy is not repeatedly exercised.
Fake curl is confined to injected transport; all other routes use real curl.
Local jq/sha256sum/mv wrappers delegate nonmatching operations and record fault reach.
All 34 fixtures remain unchanged.

## Results and limits

`results.json` keeps `schema: 1`, synthetic-only kind, status/exit, selected/unselected/not-run cases, source revision/manifest/snapshots, tool/proof identities, qualification/oracle controls, errors and missing coverage.
Live results add mode, budget and limits.
Offline results add pinned retained bindings, immutable `original_attempt`, per-case original status/errors, baseline diagnosis, evidence root, current judgement and reuse decision.
A composite records selected-result SHA-256 and the failed retained KILL evaluation beside the new evidence.
No selected or composite result claims `complete_matrix: true`.
`cases/<name>/fixture.json` and `inputs/` seal live inputs; live run directories retain stdout/stderr, canonical output/receipt, staging/scratch, ledgers and result records.
Offline results reference, rather than modify or copy over, the original run directories.
Console summaries contain bounded status and paths, never corpus contents.

No near-copy-replay compatibility, malformed endpoint-schema/duplicate-key/multiple-top-level equivalence, INT/HUP, real outage/retry exhaustion, disk-full, concurrent-writer, fsync/power-loss, full exporter at 250/251 issues, measured RSS, scaling or asymptotic proof is claimed.
Deadline exhaustion fails with unrun cases named.
The publication checks establish a rename/receipt contract, not a two-file transaction.
SIGKILL may retain synthetic scratch response bytes.
A huge scalar, required version history or metadata census can still exceed memory.
No passing runtime result or live export/load authority follows from this source preparation.
