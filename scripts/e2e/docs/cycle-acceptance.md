# cycle-acceptance-probe.sh and dispatch-cycle-acceptance

`cmd/dispatch-cycle-acceptance` is the program of `cf-production`, the production acceptance of the index upkeep's first complete cycle of `public.embeddings`.
Its four modes are `collect`, which reads production's record, `evaluate`, which judges a record by every failing rule of the check's negative control, `alter`, which writes the altered copies of a record the control lists, and `probe`, which runs the evaluation's controls against a server built from the head.
`scripts/e2e/cycle-acceptance-probe.sh` runs the probe before the merge; `collect` and `evaluate` run after the deploy.

## The probe

Run it only in a builds Job, never in an issue pod.

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" TMPDIR=/work/tmp bash scripts/e2e/cycle-acceptance-probe.sh --output /work/cycle-acceptance
```

It needs go, git, jq and python3, a disk-backed `TMPDIR`, network access for Go's module downloads, an empty absolute `--output`, and `DATABASE_URL` naming a loopback PostgreSQL 18 with pgvector and preloaded `pg_textsearch`, whose login creates databases and extensions.
The script builds `envoy-dispatch` and the program from the checkout, and the program makes its own database there, migrated by the head's store with its search indexes built.
The server build carries `-tags testhooks`: the program starts it with `DISPATCH_TEST_HOOKS=1`.

The program starts the head's server with `DISPATCH_TEST_HOOKS=1`, header identity and `DISPATCH_TEST_EMBEDDER_FILE`, a file whose one listed text, the meaning search's words, has a fixed vector, so the probe knows the query vector the server binds.
Through the API it writes a project, three issues, a message and an ask, and waits for the embedding queue to embed an issue, a message block and an ask part with the file's identity, and for the keyword search to find the first issue.
It then inserts 3,000 synthetic issue vectors of that identity (`--vectors`) and analyzes `embeddings`, so the planner walks the issue graph, `embeddings_cosine_issue`, as it does at production's size rather than sorting a fixture's handful of rows.

Every read of the catalog and the statistics views is the read `collect` makes (`reads.go`), recorded with its time.
Every executed plan is read through `api.ExplainSearch`, which explains the statement a search of the present sends, with the arguments it binds and the settings its transaction sets, built by the search's own code.
A statistics reading waits out `--settle` (20 s) after the statement it follows, since an idle backend writes its statistics within 10 s; the second probe fails if a meaning search's rise of `idx_scan` takes longer than that to show.
A traffic window starts after one settle, so an earlier statement's statistics do not show inside it.
A `REINDEX INDEX CONCURRENTLY` of the issue graph stands in for the server's rebuild in a window: the probe records it as a rebuild line naming the two OIDs, and judges the window with the evaluation's own window rules, `replacement-scans`, `statement-in-window` and `plan-scan`.

| Probe | Requires |
| --- | --- |
| keyword-only search leaves the graph unscanned | every HNSW graph's `idx_scan` flat across a keyword-only search of issues, its record `keywords_only` with the shape the plan names, and its plan scanning no graph |
| meaning search scans the graph, before and after a swap | the issue graph's `idx_scan` rising within one settle of a meaning search of issues, its plan scanning the graph, its record naming the file's embedder; then a window with a swap and meaning searches after it, which passes the window rules: the control that a window can pass |
| the check's catalog and statistics reads leave every graph unscanned | inside a window with no API traffic, two rounds of each read the check makes (the graphs, their presence in `pg_class` and `pg_index`, `pg_stat_user_tables`, the write counts where the table is there, `legion_read.activity()` where the function is there, and the daily ages) leave every graph's `idx_scan` flat and pass the timing rule |
| diagnostic EXPLAIN (ANALYZE) without index-reading traffic fails the evaluation | an `EXPLAIN (ANALYZE)` of the meaning statement inside a window fails on `statement-in-window` alone, though its scan raises the counter; a window with a swap and no traffic, whose `EXPLAIN (ANALYZE)` follows its end, fails on `replacement-scans` alone |
| traffic before a swap and none after it fails on the replacement | meaning searches before a swap raise the old graph's `idx_scan`, none follow it, and the window fails on `replacement-scans` alone |
| meaning search of a dropped graph neither finds nor scans it | with the issue graph dropped, `pg_class` and `pg_index` name it nowhere, a meaning search of issues answers with the plan's shape, and its plan scans no such graph |

Then it evaluates `testdata/record-pass`, which must pass, and each copy `alter` makes of it: each of the eighteen altered copies must fail on its own rule alone, and each of the three benign copies must pass (`packages/envoy/cmd/dispatch-cycle-acceptance/testdata/README.md` lists them).
The script writes `verdict.json` as `{"check":"cf-production-probe","pass":true,"probes":6,"altered_copies_failed":18,"benign_copies_passed":3}` only when all of it holds, and exits nonzero otherwise.
`--output` keeps `probe/probes.json`, each probe's readings, windows and plans, `probe/statements.json`, every statement the probe's reads ran, `probe/server.log`, `probe/embedder.json`, each copy with its `verdict.json` under `probe/copies/`, and `source-identities.txt`.
Use the builds runner's `--artifacts /work/cycle-acceptance` to retain it.

## Collect and evaluate after the deploy

`collect` runs from the deploy of the release that holds R5 to R10 until one hour after the first complete cycle of `--table` ends, or until the deadline after the cycle became due, reading:

- each UTC day, the age of each relation the freeze may vacuum, with its TOAST table, and of each shared catalog from `pg_class`, and `legion_read.activity()`, through the read login.
  The relations are `hnswfreeze.FreezePopulation`'s, with its privileges asked of the server's login, `--dispatch-login` (`dispatch` by default), not of the read login: no temporary table, no shared catalog and no relation the server's login may not vacuum;

- the server's index-upkeep and freeze lines from Cloud Logging, through `--log-filter`, each minute;

- the cycle's due time from `index_upkeep_tables` until its first rebuild starts;

- `idx_scan` of the table's indexes at the window's start, each hour and its end;

- after the window, the write counts of the seven days before the cycle and of its hours, the search records of the same span through the API, the instance log's wraparound vacuums through `--instance-log-filter`, the releases' lines, the transaction IDs assigned and the disk and write-ahead-log series from Cloud Monitoring, and one identified search of each kind whose meaning statement walks a graph (issue, ask and message), each with its executed plan through the read login.

```bash
CYCLE_ACCEPTANCE_READ_DATABASE_URL=<the read login's URL> dispatch-cycle-acceptance --mode collect --output <record> \
  --project <project> --instance <instance> --log-filter '<the server's lines>' --instance-log-filter '<the instance log>' \
  --api-url <Dispatch's URL> --api-token-file <file> --release <commit> --deploy-at <RFC 3339> \
  --copy-run <cf-cycle-copy's durations> --deadline 20h
dispatch-cycle-acceptance --mode evaluate --record <record> --deadline 20h
```

Every private name is a flag with no default, and the read login's URL is read from the environment, never from an argument.
A collect that stops goes on from `collect-state.json` when it starts again on the same `--output`.
`--copy-run` is a JSON file of `cf-cycle-copy`'s run under the same build setting: its run, build setting, rows, day, rebuild window, graph repair, rest of the cleanup and cycle, the shape `platform.json`'s `copy` holds.
The identified searches' plans bind as their query vector a vector the kind's graph holds, since the API's query vector is the embedder's and leaves no copy; the statement, its other arguments and its settings are the search's own.
`evaluate` writes `verdict.json` beside the record: `pass`, or each failure with its rule.
