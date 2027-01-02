# dispatch-historical-search-two-builds.sh

Run an actual historical meaning reader beside this checkout's reader on one disposable loopback PostgreSQL database.
The proof keeps `embeddings_cosine` intact while both binaries serve HTTP requests, including when the older binary receives no requests for 30 seconds and when its registration becomes stale and is pruned.
It tests historical reader coexistence, not index retirement or a production rollout.

## Invocation and prerequisites

Run from a checkout with no uncommitted tracked change and no untracked file under `packages/envoy`, so the head stamp names the source the build compiles.
The checkout must also hold the historical commit's Git objects.
`--base-commit` is required and must name an ancestor of `HEAD` that still returns historical meaning-only document and comment hits.
The script reads the base tree before building and refuses a base without `main.buildCommit` or the dev embedder.
It reads those files in the server's directory before the move where the base predates the move to `cmd/dispatchd`.
It also refuses a head that retires `embeddings_cosine`, one whose `packages/envoy/internal/dispatch/store/retired_indexes.go` lists it: such a head drops the graph this proof checks once it serves, so no run of it could pass.
The proof is for a pair of builds from before the retirement: run it in a checkout of such a commit, such as the reader release's merge `91611d77`.
`47db61791228a58a99b917bcb3a630bedf5d3ede` is a suitable historical baseline.
A shallow checkout must obtain that commit's objects before running the proof.
The script does not fetch history or change the checkout.

```sh
DATABASE_URL='postgres://<user>:<password>@127.0.0.1:<port>/<disposable-database>?sslmode=disable' \
TMPDIR='<scratch-directory-outside-the-checkout>' \
bash scripts/e2e/dispatch-historical-search-two-builds.sh \
  --base-commit 47db61791228a58a99b917bcb3a630bedf5d3ede
```

The database must be disposable and reserved for this run alone.
The shared [two-build harness](lib/two-builds.md) refuses a non-loopback `DATABASE_URL` using the existing [libpq loopback guard](lib/loopback-dsn.md).
It empties the database's `public` schema while preserving extensions, before either binary starts.
Never supply a deployment database, a sessions database, or a database another proof uses.
The script takes no default database from the caller's session.

Use the repository's PostgreSQL 18 test server with pgvector installed in the database before the run.
The login must own the disposable schema's objects, apply Dispatch migrations, inspect its tables, and create and remove a trigger and function there.
Go, Bun, curl, psql, Git, tar, OpenSSL, Python 3 with libpq, and `sha256sum` must be on `PATH`.
The base and head sources need their normal Go build dependencies, and the checkout needs the dependencies of `packages/dispatch/e2e/fake-envoy.ts`.
No model-service credential is needed: both servers use `DISPATCH_DEV_EMBEDDER=1` beside dev sign-in.
The fake Envoy supplies the existing rig's listener surface; it does not forward or answer searches.
Both search APIs and the database are real.

By default the run holds its ports itself ([`lib/two-builds.sh`](lib/two-builds.md)): each build serves on a socket a `lib/held-port.py` keeper opened on a port the kernel chose, and the fake Envoy binds port 0 and reports its own, so no fixed port can be taken by a client socket of the run.
`HISTORICAL_TWO_BUILDS_BASE_PORT`, `HISTORICAL_TWO_BUILDS_HEAD_PORT` and `HISTORICAL_TWO_BUILDS_ENVOY_PORT` give ports to use as given instead.
The harness refuses a given port already in use or inside the machine's ephemeral port range (a gVisor pod's is 16000–65535), and requires the given ports to differ.
It clears inherited Dispatch, Envoy, NATS and libpq routing overrides before starting the isolated processes.

Run this proof through the approved external shell-test route, not in a shared issue pod.
The caller supplies the disposable loopback database inside that run.
Pass the invocation above to `"$LEGION_REMOTE_TEST"` as its `--sh` command at the pushed head and retain the external run's output.

## Builds and corpus

The proof reuses `lib/two-builds.sh` for argument handling, the database guard and reset, the build of both binaries, process startup, identity, HTTP writes and teardown.
It passes the shared build the head's source commit, so each actual Dispatch binary is stamped with its source commit through `-ldflags "-X main.buildCommit=<sha>"`.
Each tree builds its `./cmd/dispatchd`, or the server's directory before the move where it predates the move to `cmd/dispatchd`.
The historical source comes from `git archive` of the requested commit; the head comes from this checkout's `HEAD`, or, under the head-without-reader-change control, from the base tree again, stamped with the base commit.
The proof records the base commit, checkout head, head build source, both binary SHA-256 hashes and both `go version -m` outputs.
It compares each serving `/healthz` commit and live registry row with its expected source SHA, then records the exact base and head instance UUIDs.

The base alone creates project `HIST` and eight searchable owners through HTTP:

- A lexical issue, its spec document and its comment contain `Quasar drift`.

- A meaning-only issue, its spec document, its comment, its ask and its issue message contain `Quasar`, without `drift`.

The dev embedder hashes shared words into a deterministic vector.
The query `quasar drift` has a keyword AND that misses every meaning-only row, while the short one-word texts have sufficient cosine similarity for meaning search.
The proof waits for coverage and checks each of the eight owners has a current dev vector before taking a database-clock cut.
It then waits for the historical keyword fill to answer that cut.
Every later historical search reuses this cut.

## Assertions and transitions

1. **Before head starts:** the older binary's explicit `keywords_only=true` document/comment request returns the lexical pair alone.
   Its ordinary historical request returns both pairs, including both meaning-only rows.
   An all-kind request also returns the meaning-only issue, ask and message.
   The actual older binary must supply this control; its source text is not a substitute.

2. **After head starts:** the older binary returns the same ordered document/comment results, ranks, snippets, filters and query reading as before startup.
   Head's document-only, comment-only and combined requests each return just their lexical rows, with exact totals and reachable counts.
   Their ordinary and explicit keyword-only answers have identical results, ranks and counts.
   They carry no degraded marker, no `block_id` and no document meaning-window fragment.
   The corresponding persisted `search_records` rows have shape `keyword`, no `embed` step, null `embed_us`, null embedder and text version, and no fallback reason.

3. **Mixed requests:** head's all-kind request keeps the lexical issue/document/comment and the meaning-only issue/ask/message, but not the meaning-only document/comment.
   The mixed request records an embedding step and a historical meaning shape.
   Its explicit keyword-only control excludes all five meaning-only rows.
   This distinguishes preserved issue/ask/message meaning arms from an accidental keyword-only cutover of every kind.

4. **Historical cut:** head writes another lexical comment after the cut.
   A present keyword search must find it; every subsequent historical answer must still exclude it.
   Every judged historical response must carry the requested `Dispatch-As-Of` cut, and its search record must preserve that cut.

5. **Idle base:** the script sends no request to base for 30 seconds, then repeats the old-reader control, head cases and graph check.
   The older server remains running, with its background loops enabled.
   This is request idleness, not a claim that the database or its background loops are idle.

6. **Stale registration:** a fixture trigger holds only the recorded base instance's heartbeat updates and re-admission inserts.
   Its existing request connections and server process are left alone.
   Requests continue while the database clock takes its unchanged heartbeat beyond the registry's 15-second live window.
   The proof checks the stale state before and after successful older-reader searches, then repeats head's cases.

7. **Pruned registration:** the fixture moves that instance's heartbeat back eleven minutes, past the ten-minute prune age.
   The running servers' existing prune loop must actually delete its row within 180 seconds; the proof does not delete it itself.
   Older-reader requests and graph checks continue during the wait.
   After deletion, the proof waits another six seconds, beyond a heartbeat interval, repeats successful base and head searches, and checks that the base row remains absent.
   It then removes the fixture trigger and function and waits for base to rejoin.

At startup and every transition, `graph_check` requires `public.embeddings_cosine` to be valid, ready and live, using HNSW and `vector_cosine_ops` with its non-null predicate.
Its catalog observation contains `indexrelid`, `pg_relation_filenode(indexrelid)`, `indisvalid`, `indisready`, `indislive`, its access method and `pg_get_indexdef(indexrelid)`.
The first observation happens after base startup and before head starts.
Each later observation must match it exactly after that transition's requests have completed.
A normal run performs no index drop, rebuild, retirement operation, scan-free timer or retirement eligibility check.
It makes no claim about planner index selection on this small corpus, production index costs or the termination of any deployed process.

The registry trigger and the eleven-minute timestamp adjustment are explicit disposable-database fixture mutations.
The observed facts are different: the registry actually stops counting the base instance as live, the real prune removes it, and the same older HTTP binary still returns its historical meaning-only document and comment hits.
Registry absence alone is not the evidence that an old reader stopped serving.
This proof demonstrates the opposite case without removing the graph that reader still needs.

## Negative controls

Normal runs never mutate `embeddings_cosine`.
Each opt-in control uses the same normal invocation and prerequisites, adding `HISTORICAL_TWO_BUILDS_CONTROL`.
Run controls separately from the qualifying normal run, against another disposable loopback database or after accepting that this one will be reset.
A control succeeds only when its run fails with the exact check and message below.
Any other failure is inconclusive and does not establish that the control caught the intended fault.

| Control | Fault introduced | Expected failure |
| --- | --- | --- |
| `graph-dropped` | After head identity, `drop index concurrently public.embeddings_cosine`. | `FAIL head-build: embeddings_cosine is not a valid, ready and live HNSW cosine graph of every non-null vector: []` |
| `graph-reindexed` | After head identity, `reindex index public.embeddings_cosine`. | `FAIL head-build: embeddings_cosine is not the index it was at its first reading: [...]` |
| `graph-recreated` | After head identity, drop concurrently, then create `embeddings_cosine` concurrently with the same definition. | `FAIL head-build: embeddings_cosine is not the index it was at its first reading: [...]` |
| `head-without-reader-change` | Build and run the head process from the base source, retaining historical document/comment meaning discovery. | `FAIL head-build: the head build's answer to ... is not the head answer ...`, preceded by `it answered [...], want [document <lexical key>]`, whose answered rows include `document <meaning key>` |

For the three graph controls, the console should show base and head requests passing in `head-build` before the final catalog check fails.
That ordering demonstrates that small-corpus request success is insufficient evidence of graph retention.
For `graph-reindexed`, the relation OID may remain unchanged; its relation filenode change is the expected identity mismatch.
For `graph-recreated`, the relation OID and filenode change while its definition remains identical.

Example invocation:

```sh
HISTORICAL_TWO_BUILDS_CONTROL=graph-dropped \
DATABASE_URL='postgres://<user>:<password>@127.0.0.1:<port>/<disposable-control-database>?sslmode=disable' \
TMPDIR='<scratch-directory-outside-the-checkout>' \
bash scripts/e2e/dispatch-historical-search-two-builds.sh \
  --base-commit 47db61791228a58a99b917bcb3a630bedf5d3ede
```

Every normal run also uses the historical base as a behavioral control.
The base must return meaning-only document and comment rows, record an embedding step and a historical meaning shape, and omit those rows from its explicit keyword-only control.
A base already carrying the new reader fails at `before-head`; the head-reader regression is covered by `head-without-reader-change`.

## Evidence and verdict

Each HTTP search saves its URL, status, response headers and JSON body under `answers/` in the run's scratch directory.
Each judged search saves the actual persisted row identified by its returned `search_id` under `records/`.
The console prints the result kinds and issue keys, totals, shape, step names, embedding time and fallback reason.
`identities.txt`, `build-base.txt`, `build-head.txt`, `cut.txt`, `graph.txt`, `registry.txt`, `registry-fixture.txt` and `logs/` preserve the build identities, cut, index observations, registry states, fixture operations and build/server logs.
The shared teardown stops the processes it started.
On failure it keeps those evidence files and prints their directory, while deleting extracted source and binaries.
On success it removes the scratch directory; retain the external run's console output as the passing record.
A failed run can leave its fixture trigger in the disposable database until the next reset.

The last statement is `run_end` from [lib/run-verdict.sh](lib/run-verdict.md).
Only a zero-status run that reaches every final assertion prints `dispatch historical search two builds e2e: PASS`.
An interrupted run or an early exit cannot become a pass through teardown.
