# Embedding queue

`embedqueue` keeps the vectors that meaning search reads.
The `embed` client calls Cohere Embed v4 on AWS Bedrock or Azure AI Foundry.
Each stored vector records the embedder's identity in `embeddings.model`.
Search compares query vectors only with stored vectors of the same identity.

## Queue wakes and claims

Write triggers enqueue text in `embeddings` inside the write's transaction.
Migration `0151_embeddings_notify` makes `embeddings_enqueue` notify `dispatch_embeddings` when it writes a row.
The queue never calls the model inside that transaction.

`Run` uses `duty.RunWoken` to scan at start and after these events:

- A notification wakes the queue.

- The coverage pass writes embedding rows and signals the queue.

- The earliest pending row becomes due.

Scans start at least five seconds apart (`retryInterval`).
Claims keep concurrent processes on separate rows.
A claim advances `next_attempt_at` without holding a transaction open across the model call.
The queue renews claims during long work.
A crashed process's rows become eligible when their claims expire.

## Coverage repair and identity rechecks

`Cover` runs at start in every process with an embedder, without a lease.
It adds issue rows that triggers missed and repairs stale issue text.
It records each issue's inputs in `embedding_issue_sources` when its embedding row holds the current text (`recordIssueSources`).
Window rows remain the block indexers' responsibility.
Each coverage step changes at most 500 rows per short transaction and repeats until it changes nothing.
The steps are safe beside live writes and another process's pass.

Only a process with the active embedder identity runs the identity steps.
Once that embedder answers, the pass drops vectors made by another identity and re-admits rows marked dead under another identity.
The identity steps and input recording repeat every `identityRecheckInterval` (ten minutes), plus up to ten percent jitter.
If a canary did not answer, the queue's first successful embedding wakes those skipped identity steps at once.
A process whose identity is not active checks again on the timer.

The pass logs a failed closing report at WARN as `dispatch embedqueue: coverage pass report failed` while its context remains live.
That report failure does not fail the completed pass.
A successful report logs the counts at INFO.

The recorded inputs let an issue refresh reuse its stored content hash.
The refresh builds and hashes the text when the current inputs differ from the recorded inputs, or when it must check for blank text.
Input recording builds and hashes the text only of an issue whose recorded source differs from its current inputs, or that has none.

## Coverage counts and recounts

`GET /api/v1/search/coverage` calls `Coverage` to read counts maintained by writes.
The counted tables are `embeddings`, `issues`, `artifacts`, `artifact_versions`, `components`, `check_results` and `handoffs`.
Their triggers insert one `search_coverage_deltas` row per changed class inside the write's transaction.
An issue's class is stored in `search_coverage_issues`.

`RunCounts` runs in every serving process, with an embedder or without one.
It waits until the server listens and the process registry admits the process.
Its first pass recounts the rows.
The route reports counts available at its snapshot without waiting for that recount.

The loop folds delta rows into `search_coverage_counts` every ten seconds, plus up to one second jitter.
It recounts every class under one deadline, `coverageRecountTimeout` (80 seconds).
Each recount starts at most eleven minutes minus that deadline after the previous recount started, when recounts succeed.
A write that bypasses triggers is then counted within eleven minutes.
A failed recount retries after capped exponential backoff with full jitter.
The backoff bound starts at ten seconds, doubles after each failure and stops at ten minutes.

Each recount group uses one statement to count its rows, replace its base counts and delete visible deltas at one snapshot.
A write that commits after that snapshot keeps its delta for a later fold.
Folds and recount groups take the same transaction-scoped advisory lock.
They take turns across all processes, without a lease.

## Coverage reports and refusals

The report sums base counts and at most 100,001 delta rows in one statement, at one snapshot.
Its work does not grow with the corpus.
More than 100,000 unfolded deltas produce `503 SEARCH_COVERAGE_FOLD_BEHIND` instead of a larger read.

Each covered kind's oldest lacking age comes from the first entry of an index.
Window probes use `embeddings_window_unembedded_since` and `embeddings_window_embedded_since`.
Issue probes use `search_coverage_issues_unmatched` and `search_coverage_issues_matched`.

The statement has a server-side `statement_timeout` of ten seconds.
If PostgreSQL ends it at that bound, it counts nothing and the route returns `503 SEARCH_COVERAGE_TIMEOUT`.
The coverage probe waits thirty seconds, so it receives that response before its connection ends.
The server-side bound also applies when a saturated server cannot accept pgx's separate connection for a CancelRequest.
Without that bound, the probe could lose its connection and the route could return `500`.

## Window recount scan strategy

`planCoverage` sets the report and window recount transactions' local planner settings without reading statistics.
It disables sequential scans, sorts, parallel workers and JIT.
It sets `work_mem` to `128MB` to keep the bitmap exact.

The window predicates test the kind with a regex that no other embedding index can read.
The recount groups by the kind's position rather than its name, so no index order helps.
These conditions leave one bitmap heap scan over a BitmapOr of both window indexes.
It visits each heap page that holds windows once, without testing window text.
This holds regardless of the visibility map, recorded statistics or the share of windows already embedded.
