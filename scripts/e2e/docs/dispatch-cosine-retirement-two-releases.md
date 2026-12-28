# dispatch-cosine-retirement-two-releases.sh

Run the two releases that retire `embeddings_cosine`, the HNSW graph of every kind's vectors, on one disposable loopback PostgreSQL database, with an earlier reader of the graph serving at first.
The reader release serves beside the earlier reader and keeps the graph, including while the earlier reader takes no request and while its registry row lapses and is pruned.
The retirement release starts only once the earlier reader's process has ended, serves while maintenance holds the table, gives its drop up at the lock bound, and drops the graph and the leftovers of cut-short rebuilds once the maintenance ends.
A rollback onto the earlier reader drops whatever graph stands and builds it again first, and the earlier reader reads it again.
It tests the release order and the retirement, not a production rollout or a production plan.

## Invocation and prerequisites

Run from a checkout with no uncommitted tracked change and no untracked file under `packages/envoy`, so the head stamp names the source the build compiles.
The checkout must hold the Git objects of all three commits; the script fetches nothing and changes no checkout.
It must not hold migration `20261228100954_drop_finished_fill_tables`, which drops tables that the earlier reader and the reader release read.

- `--base-commit` names the earlier reader: a commit whose search at a past time still finds documents and comments by meaning.
  Use the last build production served before the reader release, so the proof runs against the reader that had to end before the retirement deploys:
  `8f73174a44e836a0066431b307f4b23b5ca20031`, the base of every run of this proof since 2026-12-19.

- `RETIREMENT_TWO_RELEASES_READER_COMMIT` names the reader release: a descendant of the base and an ancestor of `HEAD`, whose search at a past time finds documents and comments by their words alone, and which retires no index.

- `HEAD` is the retirement release: it holds `internal/dispatch/store/retired_indexes.go`.

```sh
DATABASE_URL='postgres://<user>:<password>@127.0.0.1:<port>/<disposable-database>?sslmode=disable' \
TMPDIR='<scratch-directory-outside-the-checkout>' \
RETIREMENT_TWO_RELEASES_READER_COMMIT=<reader release commit> \
bash scripts/e2e/dispatch-cosine-retirement-two-releases.sh \
  --base-commit 8f73174a44e836a0066431b307f4b23b5ca20031
```

The database must be disposable and reserved for this run alone: the shared [two-build harness](lib/two-builds.md) refuses a non-loopback `DATABASE_URL` and empties the database's `public` schema, keeping its extensions, before any build starts.
The login must own the database, since the rollback step sets two planner settings on it, and must be able to create and drop a trigger and a function and end its own sessions.
Use PostgreSQL 18 with pgvector and pg_textsearch, and Go, Bun, curl, psql, Git, tar, OpenSSL, Python 3 with libpq and `sha256sum` on `PATH`.
Both meaning readers use `DISPATCH_DEV_EMBEDDER=1`; no model service is reached.
The default loopback ports are 15111, 15112, 15113 and 15114 for the base, the reader release, the head and the fake Envoy; `RETIREMENT_TWO_RELEASES_BASE_PORT`, `RETIREMENT_TWO_RELEASES_READER_PORT`, `RETIREMENT_TWO_RELEASES_HEAD_PORT` and `RETIREMENT_TWO_RELEASES_ENVOY_PORT` override them.
They sit below 16000, the first ephemeral port of a gVisor pod (its range is 16000–65535, Linux's 32768–60999): in the 19000s, a client socket of the proof's own `psql` and `curl` calls took a server's port often enough that its bind failed with "address already in use" (10 of 300 connections in one pod drew a port in 19000–19999).
A run takes about fifteen minutes, five of them the retirement's lock bound, so run it through the external builds route, not in a shared pod.

## Steps

1. **Earlier reader.**
   The base builds and migrates the database, which migration `0072` gives the graph.
   It seeds project `RETR`: a lexical issue whose spec and comment hold `Quasar drift`, and a meaning-only issue whose spec and comment hold `Quasar`.
   Once their vectors are current, the proof takes a database-clock cut, which every search below reads at.
   The base's search of documents and comments at the cut finds both the lexical and the meaning-only rows: it reads the graph.

2. **Reader release.**
   The reader release starts beside the base.
   The base still finds the meaning-only rows; the reader release finds the lexical rows alone.
   The base then takes no request for 30 seconds;
   its registry heartbeats and re-admissions are then suppressed by a trigger until the registry reads its row stale, and its heartbeat is moved past the prune age until the servers' own prune deletes the row.
   Through each state the base still answers by meaning, and `graph_check` finds `embeddings_cosine` valid, ready and live under the identity and filenode of its first reading.

3. **Release gate.**
   The proof stops the base's process and records its exit:
   the pid, its registry instance, its commit and the exit status its parent shell reads, with the process gone from `/proc`.
   The gate passes only on that record, never on the registry's state.

4. **Leftovers.**
   Two `REINDEX CONCURRENTLY` of the graph, each under a one-second `lock_timeout`, are cut short:
   one behind an idle reader's transaction after its swap, which leaves `embeddings_cosine_ccold` not valid but still taking writes, and one behind an idle writer's transaction before its build, which leaves `embeddings_cosine_ccnew`.

5. **Retirement under maintenance.**
   A session holds `SHARE UPDATE EXCLUSIVE` on `embeddings`, as a vacuum or a rebuild does, and then sits idle in its transaction, so it holds the lock and no snapshot.
   A vacuum holds no snapshot that a concurrent index build waits for either;
   a session that held one would hold up every `create index concurrently` among the head's own migrations, whatever its table, since such a build waits for every older snapshot (main's `20261217112820_issues_rank_order` did, and the head never answered `/healthz`).
   The retirement release starts beside the reader release, answers `/healthz`, and writes a comment while its drop waits behind the session;
   both releases answer their searches at the cut, and the graph is unchanged.
   The head logs the deferred attempt about 300 seconds after its drop began to wait (`pgmigrate.IndexBuildLockTimeout`), and still answers `/healthz`.

6. **Retirement.**
   The proof ends the maintenance session.
   The head's next attempt, a minute later, drops the graph and both leftovers, and logs the completed removal.
   The HNSW indexes of `embeddings`, and the indexes of the graph's definition, are then exactly the three per-kind graphs, each valid and ready.
   The head writes another comment, and both releases answer their searches at the cut.

7. **Rollback.**
   The proof stops the head, as a rollback's first step replaces it, and plants a not-valid index named `embeddings_cosine`, as a drop or a build cut short leaves one:
   a unique build on a constant, which fails since `embeddings` holds more than one row.
   Then it runs the rollback [the store README's "Retired indexes"](../../../packages/envoy/internal/dispatch/store/README.md#retired-indexes) writes: it drops whatever graph of that name stands and builds it again concurrently with its migration's definition.
   As that section's rollback asks, it checks that `pg_index` reads the graph valid, ready and live, with its migration's definition, before the earlier build starts.
   It sets `enable_seqscan` and `enable_sort` off on the database, so the tiny corpus is read the way production's size has it read, by an index where one serves.
   It starts the base again, whose search of documents and comments at the cut finds the meaning-only rows, and `pg_stat_user_indexes.idx_scan` of `embeddings_cosine` rises within 30 seconds: the earlier reader reads the graph.

The registry trigger, the heartbeat moved back, the cut-short rebuilds, the maintenance session, the planted not-valid index and the two planner settings are fixture actions on the disposable database.

## Negative controls

Each control uses the same invocation with `RETIREMENT_TWO_RELEASES_CONTROL` set, against another disposable database or after accepting that this one is reset.
A control succeeds only when its run fails with the check and message below; any other failure is inconclusive.

| Control | Fault introduced | Expected failure |
| --- | --- | --- |
| `retire-while-earlier-serves` | The base is not stopped at the release gate; its registry row is pruned. | `FAIL release-gate: the earlier reader pid <pid> (instance <instance>) has no termination record; its registry row reads pruned` |
| `obsolete-graph-left` | After the removal, a copy of the graph that takes writes is built under the name `embeddings_cosine_ccold`. | `FAIL retirement: after the removal embeddings holds [...embeddings_cosine_ccold hnsw valid ready...]; want the three per-kind graphs alone, valid: [...]` |
| `rollback-without-rebuild` | The rollback starts the base without building the graph again, and without the check before it starts. | `FAIL rollback: the earlier build answered its past-time document search without embeddings_cosine (idx_scan -1 -> -1), reading embeddings by sequential scans (seq_scan <n> -> <m>): it needs the graph rebuilt before it serves` |
| `rollback-if-not-exists` | The rollback runs `create index concurrently if not exists` alone over the planted not-valid index. | `FAIL rollback: embeddings_cosine reads (valid false, ready false, live true, CREATE UNIQUE INDEX embeddings_cosine ON public.embeddings USING btree ((1))) before the earlier build starts; the rollback starts it only once the graph reads (valid true, ready true, live true, CREATE INDEX embeddings_cosine ON public.embeddings USING hnsw (embedding vector_cosine_ops) WHERE (embedding IS NOT NULL))`, since the not-valid index stays |

The fifth negative control of the retirement, a drop at boot that holds readiness behind maintenance, is a change of code rather than of the fixture: the Go test `TestABootRetiresTheGraphOnceItServesAndServesWhileMaintenanceHoldsTheTable` (`packages/envoy/cmd/dispatch`) fails against a build that drops the graph before it serves.

## Evidence and verdict

Each HTTP answer is saved under `answers/` in the run's scratch directory, with its URL, headers and status.
`identities.txt`, `build-<name>.txt`, `cut.txt`, `graph.txt`, `registry.txt`, `registry-fixture.txt`, `terminations.txt`, `leftovers.txt` and `logs/` keep the build identities, the cut, each graph reading, the registry states, the fixture's writes, the exit records, the cut-short rebuilds and the servers' logs.
The teardown stops every process the run started; on failure it keeps the scratch directory and prints it, and on success it removes it, so keep the run's console output as the passing record.
The last statement is `run_end` from [lib/run-verdict.sh](lib/run-verdict.md): only a run that reaches it prints `dispatch cosine retirement two releases e2e: PASS`.
