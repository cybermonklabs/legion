# Dispatch scripts

## Ask census

`ask-census.ts` reproduces the question and approval-request counting used for LEGION-470.

```bash
bun scripts/dispatch/ask-census.ts \
  --from 2026-10-01T03:40:00Z \
  --to 2026-10-02T02:10:00Z \
  --project ACME \
  --project LEGION
```

`--project` is required and repeats: name each Dispatch project the census reads.

The script resolves Dispatch as every command does, with `sessionDispatchSettings`
(`packages/envoy-client/src/session-settings.ts`) over the envoy.json harness `command` reads: the
file `ENVOY_CONFIG_FILE` names, else the omp profile's or `CLAUDE_CONFIG_DIR`'s (only under
`CLAUDE_CODE_CHILD_SESSION=1`, as in a Claude Code shell), else `~/.config/legion/envoy.json`: the
URL from `DISPATCH_URL`, else `dispatch.serverUrl` with `dispatch.enabled`; the token from
`DISPATCH_TOKEN_FILE`, else `DISPATCH_TOKEN`, else `dispatch.token`.

## Cross-project basis census

`cross-project-basis-census.ts` reads two lists for the named projects from Dispatch's event log.

```bash
bun run census:cross-project-basis \
  --project LEGION \
  --project ACME \
  --from 2026-11-07T00:00:00Z \
  --to 2026-11-21T00:00:00Z \
  --pair LEGION-12=ACME-6
```

`--project` is required and repeats: the asks, comments and messages on the issues of each named
project are counted.
Without `--events-file`, `--from` and `--to` are both required.
Dispatch is resolved as for the ask census above.

## Display read census

`display-read-census.ts` reads every stored text of a Dispatch deployment through its API and
asks, text by text, whether Go's display read (`pmdoc.ReadForDisplay`) says what the browser's own
engine says.

```bash
bun run census:display-read --fetch-only   # hours: read production
bun run census:display-read --no-fetch      # minutes: class what was read
bun run census:display-read --no-fetch --json
```

Dispatch is resolved as for the ask census, with
`sessionDispatchSettings`, so it reads with the session's own agent token.

The corpus is written under `$TMPDIR` (`--work`, `--corpus`) and **is never committed**: it is
production's prose.

## Comment delivery

`comment-delivery/report.ts` answers which comments people wrote in Dispatch reached no agent
session, and why (sjawhar/legion#2366). The run has three steps. Every step only reads.

example-org/deployment's `transcript-store/comment-delivery/run.sh` does steps 1 and 2 on a dev box, which
reaches both Dispatch's database and the transcript store.

```bash
FROM=2026-10-01T00:00:00Z
TO=2026-10-27T05:00:00Z

# 1. Dispatch: every person's comment in the window, one row per pair.
psql "$DATABASE_URL" --single-transaction -q -X -v ON_ERROR_STOP=1 --csv \
  -c 'SET TRANSACTION READ ONLY' \
  -v from="$FROM" -v to="$TO" \
  -f packages/envoy/internal/dispatch/deliveryaudit/comments.sql > comments.csv
# Or, with the subcommand of the envoy-dispatch image or a build of packages/envoy/cmd/dispatch:
envoy-dispatch delivery-audit comments --from "$FROM" --to "$TO" > comments.csv

# Optional: Dispatch's whole record of one comment, once for each comment to show.
psql "$DATABASE_URL" --single-transaction -q -X -v ON_ERROR_STOP=1 --csv \
  -c 'SET TRANSACTION READ ONLY' \
  -v comment=03207432-749f-4211-9607-e378dc636807 \
  -f packages/envoy/internal/dispatch/deliveryaudit/trace.sql > trace-03207432.csv
# Or:
envoy-dispatch delivery-audit trace --comment 03207432-749f-4211-9607-e378dc636807 > trace-03207432.csv

# 2. The transcript store (example-org/deployment transcript-store/): receipts.tsv on stdout, the counts on stderr.
tq receipts --comments comments.csv --from "$FROM" > receipts.tsv 2> receipts-counts.txt

# 3. The document, and the TSV file of its pairs.
bun scripts/dispatch/comment-delivery/report.ts \
  --comments comments.csv --receipts receipts.tsv --counts receipts-counts.txt \
  --findings findings-bet-15.md --trace trace-03207432.csv \
  --pairs human-comment-delivery-2026-10-pairs.tsv > human-comment-delivery-2026-10.md
```

`--pairs` is required.

## Meaning search check

`meaning-search-check.ts` is a production check of Dispatch meaning search, and anyone can run it
again.

```bash
bun scripts/dispatch/meaning-search-check.ts \
  --a1-query 'meaning search' \
  --pair 'KEY=QUERY' \
  --lexeme-database "$TMPDIR/pg/.s.PGSQL.5432" \
  --coverage --expect-model '<the identity the deploy configures>' \
  --coverage-wait 600
```

Each check runs only when its flags are given, and at least one must be. `--coverage` and
`--expect-model` go together, and `--coverage-wait` (seconds, default 600) only with them.
`--pair KEY=QUERY` repeats, one per pre-registered pair, and splits at the first `=`; the operator
gives each pair's key at run time. Dispatch is resolved as for the census
above (`sessionDispatchSettings` over the envoy.json `command` reads, `DISPATCH_URL` and
`DISPATCH_TOKEN_FILE` or `DISPATCH_TOKEN` first). With Dispatch off it prints
`unavailable: config` and exits 2; it never prints the resolution's notices, which name files.

`--lexeme-database` takes a Postgres URL (`postgres://` or `postgresql://`) or the path of a
server's `.s.PGSQL.5432` socket. Any Postgres 18 works, as production and CI run 18: the check uses only
the built-in `english` configuration, in one statement per pair with every value bound, and
reads or writes no table.

The last line is `result pass|fail|unavailable exit=<code>`. Exit 0: every check asked for passed.
Exit 1: a check failed and none was unavailable. Exit 2: a check was unavailable, or a usage
error.

## Cases of an older plugin

`older-plugin-cases.ts` counts the comments that Dispatch sent to an agent's session and that the
session was never shown, or was shown more than once, as can happen on an older plugin.

### What the count needs

- `OLDER_PLUGIN_CASES_DATABASE_URL`: the URL of a read-only login to Dispatch's database that can
  read `comments`, `comment_mentions`, `comment_deliveries`, `messages`, `message_deliveries`,
  `delivery_intents` and `events`.
- `tq` on the `PATH`, which reads the transcript store.
- For a window after the release, the sessions of each hub, each a saved
  `GET /v1/sessions?include=unresponsive`: `--sessions-attached` from before the release, which is
  required, and `--sessions-now` from the time of the count, without which no session counts as
  live. Each repeats, one file for each hub.

### Run the count

```bash
# One working day before the release.
bun scripts/dispatch/older-plugin-cases.ts --release-at 2026-12-28T10:00:00Z --day 2026-12-25

# After the release, beside the last working day before it.
bun scripts/dispatch/older-plugin-cases.ts --release-at 2026-12-28T10:00:00Z \
  --from 2026-12-28T10:00:00Z --to 2026-12-30T00:00:00Z \
  --sessions-attached attached-hub-a.json --sessions-now now-hub-a.json
```

`--release-at` is the time from which production runs the release.
