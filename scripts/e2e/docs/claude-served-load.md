# claude-served-load.sh

The Load row of c-output-durability, as a stand-in: commits per turn and the session store's commit times on one store, at the day's peak count of live sessions and at 5 and 10 times it.

Manual, never CI.
A Job cannot run thousands of Claude Codes, and the row measures the store, which the bridge's own journal code drives, so the script runs copies of that code rather than whole sessions.

## The store

It starts its own PostgreSQL, never a shared one: PostgreSQL 16 behind pgbouncer, both fetched as PGDG packages for the host's Debian or Ubuntu release and unpacked with no root ([`claude-served-rows/fetch-postgres.ts`](../claude-served-rows/fetch-postgres.ts)).
Its settings are the production session store's: `max_connections` 2000 and `idle_in_transaction_session_timeout` 300000 on the server, and a transaction-mode pooler with 52 server connections for the (database, login) pair, 10000 client connections, `max_prepared_statements` 1000 and `server_lifetime` 3600.
Memory and CPU are the Job's, not the production instance's; `summary.json` holds the server's own settings as it read them.

## The copies

Each copy is the bridge's `Journal` over its own `ompsessions.JournalStore`, so its own connection to the store, as a bridge holds, with its own local file; its journal's own rewrites drop each settled attempt.
[`servedrowsload_test.go`](../../../packages/daemon/internal/claudebridge/servedrowsload_test.go), in `packages/daemon/internal/claudebridge` under the `e2e` build tag, holds them: the shell builds that package's test binary with `-tags e2e` and runs it in `--processes` processes, each with its share of the copies.
One process with no copies makes Oh My Pi's tables first, as the launcher's keeper does before any bridge writes.

Each copy writes its capture's start, then plays one turn every `--period-ms` for `--turns` turns, starting at a random point of the first period.
The turn is [`claude-served-rows/load-turn.jsonl`](../claude-served-rows/load-turn.jsonl), one turn of a real served session's journal: a run of `claude-served-rows.sh`, row Send to handoff on Claude Code 2.1.311, journal records 27 to 37 (handover, three response records, take, two observed rows with the output and owed records, ack, sealed).
The records that share one time were one `Append` call of the bridge, so the turn is eight calls, at the times they came after the handover, and the default period, 4951 ms, is the time from that handover to the next.
Each turn has identities of its own, so it is a new attempt, as a person's next Send is.

## In a build Job

```sh
legion-remote-test.sh --ref <commit> --namespace builds-linux --cpus 8 --mem 16Gi --deadline 5400 \
  --artifacts /work/load-out --sh 'bash scripts/e2e/claude-served-load.sh --out /work/load-out --base <n>'
```

`--base` is the day's peak count of live sessions, which the run record states with its source.

## Evidence

`--out` holds `summary.json`, the store's settings and, per factor, the copies that opened and failed with the first failure, the turns, commits per turn, the append and rewrite commit times (p50, p95, p99), the commit errors with the first, and the server's own commit count; `x<factor>/events.jsonl.gz`, each commit and each turn; `x<factor>/pgbouncer-pools-mid.txt` and `server-connections-mid.txt`, read halfway through; and `logs/`.

Exit status: 0 every factor ran; 1 a step failed (`FAIL <step>`); 2 refused.
A factor whose copies fail or whose commits err still ends with its summary: a limit the store or the host meets at a count is the row's result.
