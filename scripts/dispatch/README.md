# Dispatch scripts

## Ask census

```bash
bun scripts/dispatch/ask-census.ts \
  --from 2026-10-01T03:40:00Z \
  --to 2026-10-02T02:10:00Z \
  --project ACME \
  --project LEGION
```

The script resolves Dispatch as every command does, with `sessionDispatchSettings`
(`packages/envoy-client/src/session-settings.ts`) over the envoy.json harness `command` reads: the
file `ENVOY_CONFIG_FILE` names, else the omp profile's or `CLAUDE_CONFIG_DIR`'s (only under
`CLAUDE_CODE_CHILD_SESSION=1`, as in a Claude Code shell), else `~/.config/legion/envoy.json`: the
URL from `DISPATCH_URL`, else `dispatch.serverUrl` with `dispatch.enabled`; the token from
`DISPATCH_TOKEN_FILE`, else `DISPATCH_TOKEN`, else `dispatch.token`.

## Cross-project basis census

```bash
bun run census:cross-project-basis \
  --project LEGION \
  --project ACME \
  --from 2026-11-07T00:00:00Z \
  --to 2026-11-21T00:00:00Z \
  --pair LEGION-12=ACME-6
```

Without `--events-file`, `--from` and `--to` are both required.
`--events-file PATH` reads a saved log instead, one event to a line as the event log route serves
it, such as the `dispatch-events.jsonl` an end-to-end run keeps.

## Display read census

```bash
bun run census:display-read --fetch-only   # hours: read production
bun run census:display-read --no-fetch      # minutes: class what was read
bun run census:display-read --no-fetch --json
```

The corpus is written under `$TMPDIR` (`--work`, `--corpus`) and **is never committed**: it is
production's prose.

`--check-no-stored-text FILE...` is the guard that keeps production's words out of the repository.
It refuses a file that holds, run together with its whitespace collapsed, the first 64 characters
of any paragraph of any text the census read, and names the text it came from; it exits 1 on a hit
and 0 on none. It reads the corpus and nothing else, so it needs a pass to have been run.

## Comment delivery

The run has three steps. Every step only reads.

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

## Meaning search check

```bash
bun scripts/dispatch/meaning-search-check.ts \
  --a1-query 'meaning search' \
  --pair 'KEY=QUERY' \
  --lexeme-database "$TMPDIR/pg/.s.PGSQL.5432" \
  --coverage --expect-model '<the identity the deploy configures>' \
  --coverage-wait 600
```

`--lexeme-database` takes a Postgres URL (`postgres://` or `postgresql://`) or the path of a
server's `.s.PGSQL.5432` socket. Any Postgres 18 works, as production and CI run 18: the check uses only
the built-in `english` configuration, in one statement per pair with every value bound, and
reads or writes no table.

A throwaway PostgreSQL 18.6, the version production runs, that listens only on a unix socket in
`$TMPDIR/pg`, from zonky's pinned Linux x86-64 binaries on Maven Central.

```bash
pg="$TMPDIR/pg" v=18.6.0 && mkdir -p "$pg" && (
  flock 9 && cd "$pg" || exit 1
  # Ask the socket, never pg_ctl status: each role of an issue pod has its own PID namespace, so
  # postmaster.pid names a process only in the role that started the server.
  if python3 -c 'import socket, sys; s = socket.socket(socket.AF_UNIX); s.settimeout(5); s.connect(sys.argv[1])' "$pg/.s.PGSQL.5432" 2>/dev/null; then
    echo "$pg/.s.PGSQL.5432"
    exit 0
  fi
  if [ -e data/postmaster.pid ]; then
    echo "no server answers on $pg, but data/postmaster.pid is left: stop the server from the shell that started it, or remove $pg" >&2
    exit 1
  fi
  if [ ! -d server ]; then
    rm -rf server.new &&
      curl -fsSL -o pg.jar "https://repo1.maven.org/maven2/io/zonky/test/postgres/embedded-postgres-binaries-linux-amd64/$v/embedded-postgres-binaries-linux-amd64-$v.jar" &&
      python3 -c 'import zipfile; zipfile.ZipFile("pg.jar").extract("postgres-linux-x86_64.txz")' &&
      python3 -c 'import lzma, tarfile; tarfile.open(fileobj=lzma.open("postgres-linux-x86_64.txz")).extractall("server.new", filter="data")' &&
      mv server.new server ||
      exit 1
  fi
  if [ ! -d data ]; then
    rm -rf data.new &&
      server/bin/initdb -D data.new -U postgres --auth=trust -E UTF8 -c listen_addresses= -c "unix_socket_directories=$pg" &&
      mv data.new data ||
      exit 1
  fi
  # 9>&-: the server must not inherit the lock, or every later run waits on it.
  server/bin/pg_ctl -D data -l pg.log start 9>&- || exit 1
  echo "$pg/.s.PGSQL.5432"
) 9>"$pg/setup.lock"
```

Pass it as `--lexeme-database "$TMPDIR/pg/.s.PGSQL.5432"`; the check connects as `postgres` to the
`postgres` database.

## Cases of an older plugin

- `OLDER_PLUGIN_CASES_DATABASE_URL`: the URL of a read-only login to Dispatch's database that can
  read `comments`, `comment_mentions`, `comment_deliveries`, `messages`, `message_deliveries`,
  `delivery_intents` and `events`.
- `tq` on the `PATH`, which reads the transcript store.
- For a window after the release, the sessions of each hub, each a saved
  `GET /v1/sessions?include=unresponsive`: `--sessions-attached` from before the release, which is
  required, and `--sessions-now` from the time of the count, without which no session counts as
  live. Each repeats, one file for each hub.
- For direct posts, `--sessions-saved`: the same list, saved at any other time, such as once a day.
  It repeats too. The more often a list is saved, the fewer posts have a plugin that is not known.

```bash
# One working day before the release.
bun scripts/dispatch/older-plugin-cases.ts --release-at 2026-12-28T10:00:00Z --day 2026-12-25

# After the release, beside the last working day before it.
bun scripts/dispatch/older-plugin-cases.ts --release-at 2026-12-28T10:00:00Z \
  --from 2026-12-28T10:00:00Z --to 2026-12-30T00:00:00Z \
  --sessions-attached attached-hub-a.json --sessions-now now-hub-a.json \
  --sessions-saved 2026-12-28-hub-a.json --sessions-saved 2026-12-29-hub-a.json
```

## Answers check

`answers-check.sh` checks an issue's implement-handoff answer table against its findings and proposals documents and against the specs its answers name, reading Dispatch only through the `dispatch` command.

```bash
scripts/dispatch/answers-check.sh --issue <KEY>
bash scripts/dispatch/answers-check.test.sh
```

`scripts/dispatch/answers-check.sh --help` gives its flags, what each row must hold and its exit statuses; its test runs it against a fake `dispatch` on `PATH`.
