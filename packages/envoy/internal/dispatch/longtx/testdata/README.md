# Transaction-log fixtures

## Cloud Logging export

The first four entries of `cloud-logging-export.json` were captured from Dispatch's real Cloud Logging output with this command:

```sh
gcloud logging read 'resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND timestamp>="2026-12-06T11:49:00Z" AND timestamp<"2026-12-06T11:51:20Z" AND (textPayload:"dispatch embedqueue: coverage counts" OR textPayload:"dispatch duty: leased pass")' \
  --project <project> --limit=4 --order=asc --format=json
```

The command returned exactly four entries, with no later selection or filter.
Their entry timestamps are `2026-12-06T11:49:01.220245958Z`, `2026-12-06T11:49:01.615675479Z`, `2026-12-06T11:49:01.920837144Z` and `2026-12-06T11:49:02.586702841Z`.
No captured `textPayload` was changed.
These fields alone were redacted in every captured entry:

- `labels["compute.googleapis.com/resource_name"]`: the node's name became `gke-node-example`.
- `logName`: the project component became `example-project`.
- `resource.labels.project_id`: the project became `example-project`.

The labels `dispatch` and `envoy-dispatch`, pod names, locations, timestamps, severities, insert IDs and every other field remain as captured.
Whitespace was compacted to one entry per line, with no change to values.

Entries whose `insertId` begins `r3-test-` were added by hand in the captured entries' LogEntry shape; they are not observations from production.
They hold three processes' records:

- `dispatch-quiet-pod`, process `quiet-p`: a start record, three covered records each naming the one before, and a stop record with nothing unresolved, from 11:58:00 to 11:58:14, and no other record.
- `dispatch-fixture-pod`, process `fixture-p`, from 11:59:58 to 12:00:22: its lifecycle records; a long transaction's records at 5 s, 10 s and 15 s and its end record; a coverage record of an unresolved length; a second transaction's first record with no end record after it; and a stop record that counts that one unresolved.
  Two `dispatch: request` lines that are no record sit 1 ms outside the span from 12:00:05 to 12:00:16.200.
- `dispatch-hardening-pod`, process `hardening-p`, from 12:01:00 to 12:01:12: a failed observation, acknowledgements that keep counting it with `incomplete=1`, and a delayed long record and its end carrying `earliest_start` on the serving process's clock. The stop record clears the count after the episode settles.

Each entry's `timestamp` differs from the `time=` its record carries, so a reading that took the envelope's time would fail.
The store's tests also add each case's text-handler records to this export, in the form of its first entry, and compare the two readings.

## Local Dispatch text log

`local-dispatch.slog` is the store's transaction watch and observer writing through `slog.NewTextHandler`, captured by the store's database-backed tests.
Its extension is `.slog`, not `.log`, because the repository's `.gitignore` ignores every `*.log` file.
Each test appends to the file, so capture from a path that does not exist yet, one test at a time:

```sh
cd packages/envoy
f=$PWD/internal/dispatch/longtx/testdata/local-dispatch.slog
rm -f "$f"
for t in TestATransactionOpenPast5sThenCommittedLogsItsLineAndItsEnd \
  TestATransactionOpenPast5sThenRolledBackLogsItsLineAndItsEnd \
  TestATransactionStillOpenPast6sHasItsLineInTheLogBeforeItEnds \
  TestATransactionOpenPast16sLogsALineEach5sUnderOneID \
  TestATransactionWhoseStatementsShareOneMessageLogsEachTransactionApart \
  TestAnUnreadResponseThatEndsUnseenNearTheThresholdIsIncompleteCoverage \
  TestAFailedObservationIsACoverageRecordAndNeverAPass \
  TestTheServerStoreWritesItsLifecycleAndShortWorkPasses; do
  GOMAXPROCS=2 GOGC=20 GOMEMLIMIT=768MiB GOFLAGS=-p=1 GOCACHE=$TMPDIR/go-build \
    DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
    go test -count=1 -run "^$t\$" ./internal/dispatch/store/ -args -transaction-watch-capture="$f"
done
```

The first four tests write the records of their `Pool.Begin` way; the others write all their records.
One line was removed by hand: the end record of the 7 s case's transaction (`tx=46404@1796783025340344#532/7`, written at `2026-12-09T02:23:52.565Z`), so the fixture holds a long transaction with no end record.
Every other captured line is unchanged.

The earlier capture remains unchanged to test older records without `earliest_start` or
`incomplete`. The hardening checks append fresh records with those attributes by running these
two tests individually with the same environment and capture flag, without removing the file:

```sh
for t in TestFailedObservationsStayIncompleteAcrossAcknowledgements \
  TestATransactionWhoseStatementsShareOneMessageLogsEachTransactionApart; do
  GOMAXPROCS=2 GOGC=20 GOMEMLIMIT=768MiB GOFLAGS=-p=1 GOCACHE=$TMPDIR/go-build \
    DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
    timeout 170 go test -count=1 -timeout=160s -run "^$t\$" ./internal/dispatch/store/ \
      -args -transaction-watch-capture="$f"
done
```

The added lines are unedited database-backed test output, not a Dispatch-process or production capture.

The tests create a database of each test's own and drop it afterward, and put no fixture or application row in the administrative `postgres` database.

## The expected records

Each `<fixture>.spans.json` lists spans of its fixture, every record each span holds in the order the fixture holds them, and, for a judged span, whether it passes and how many long transactions, coverage records and gaps it has.
`expected_spans.py` writes both files with a parser of its own, not `longtx.Read`, and holds the spans and the judged expectations, which were written by hand:

```sh
cd packages/envoy/internal/dispatch/longtx/testdata
python3 expected_spans.py
```

## TLS check

`TestATLSBufferedQueryKeepsChannelBindingAndLogsNothing` in package store needs `DISPATCH_TEST_TLS_DATABASE_URL` pointing to a TLS-enabled Postgres test server with SCRAM-SHA-256-PLUS and the endpoint's matching CA settings.
It creates its own database and requires `channel_binding=require` on the store's connections.
The issue pod's shared test server has TLS disabled, so this check runs on a separate TLS-enabled test server rather than changing the shared server's settings.
