# pending-relay-predicate.sh

- `pending-relay-predicate.sh`

  the predicate over the request lines of Dispatch's two pending relays, `GET /api/v1/credential-requests` and `GET /api/v2/credential-requests`, read from a file of Dispatch's log: no such line answered 409, and each that answered 200 names the broker rows and pages its relay read and no continuation it left unfollowed.
  A file of Dispatch's log and `bun`, and it starts nothing

```sh
scripts/e2e/pending-relay-predicate.sh --input <file> [--expected-rows <n> --expected-pages <n>] [--redacted-out <file>]     # → {"verdict":"pass",…}, exit 0
```

The predicate over the request lines of Dispatch's two pending relays, which read a person's pending credential requests from the secrets broker: `GET /api/v1/credential-requests`, which answers the whole list, and `GET /api/v2/credential-requests`, which answers one page of it.
Each relay notes on its request's line what it read of the broker (`NotePendingTraversal` in `packages/envoy/internal/dispatch/accesslog`): `pending_rows`, the rows of every broker page it successfully decoded, `pending_pages`, the broker pages it read, and `pending_continuation_left`, true where the last of those pages named a continuation it did not follow.
`pending_rows` includes any explicit prefix discarded when an older replica returns a complete legacy answer.
It counts decoded rows, not unique ids or the rows Dispatch returns.
An explicit page of 100 rows followed by a complete legacy answer of 251 records `pending_rows=351`, `pending_pages=2` and `pending_continuation_left=false`.
Dispatch returns only the legacy answer's 251 rows.
The traversal proof applies to a configured broker.
Brokerless v1's valid `200 null` records zero pages: it is deliberately not a qualifying production traversal and fails `no_pages`, rather than proving that any broker was read.
The script runs `lib/pending-relay-predicate.ts` with `bun`, which reads the file `--input` names and nothing else.
It calls no route, sets no credential, and writes nothing but `--redacted-out`, so it needs only `bun` on PATH and the two files, not a checkout's build.

Each item below names an input it reads, then how.

- A file whose first byte that is no space is `[` is one JSON array.
  Any other file is read line by line: a line that starts with `{` is a JSON value, any other line a slog text line, and a blank line no record.

- A slog text line is what Dispatch writes to stderr, which Cloud Logging keeps as `textPayload`.
  Each field is read whole, left to right: a value is a run with no space and no quote, or a quoted value read to its closing quote and decoded as Go's `strconv.Quote` wrote it, so no field is ever found inside another field's value.

- A JSON line is a record of slog's JSON handler, whose message is `msg`, or of `internal/logging.NewCloudHandler`, whose message is `message`.

- A Cloud Logging entry, in the array that `gcloud logging read --format=json` prints or one entry a line, holds its line as `textPayload`, read as a text line, or as `jsonPayload`, read as a JSON record, and its `timestamp` stands in for a record that names no time.
  An entry with neither, such as a load balancer's, is skipped.

Each item below names a record it judges, then how.

- A record is selected where its message is exactly `dispatch: request`, its method `GET` and its route exactly one of the two.
  Every other record is counted in `skipped`: among them the dismiss route's line, another method on either route, and a load balancer's entry.

- A selected record of status 409 is a violation, `status_409`, whatever else it carries: it is the broker's `PENDING_PAGING_REQUIRED`, which a relay that pages never meets.

- A selected record of status 200 must carry `pending_rows` and `pending_pages` as whole numbers, and `pending_continuation_left` as a boolean, unquoted `true` or `false` in a text line.
  `pending_pages` must be at least 1 and `pending_continuation_left` false.
  With `--expected-rows` and `--expected-pages`, given together or not at all, the two counts must equal them.
  Each miss is a violation: `fields_absent` (none of the three, as a build before the relays noted their reads writes), `field_absent` and `bad_type` (each naming its field), `no_pages`, `continuation_left`, `rows_mismatch` and `pages_mismatch`.
  A 200 record with no miss is a qualifying 200.

- A selected record of any other status, such as 401, 403, 499 or a 5xx, is counted in `statuses` and judged no further.

- Evidence the predicate cannot read is an evidence failure, never a skipped record: a file it cannot read (`input_unreadable`, with the error's code), a JSON document that does not parse (`json_unparsed`), a request line cut inside a quoted value or before its method, route or status (`text_cut`), a request line that holds text that is no field (`text_not_fields`) or a field the predicate reads twice (`field_repeated`), a request record with no method or route (`record_incomplete`), and a selected record whose status is no whole number (`status_unreadable`).
  A text line with no whole message is no record, unless it is cut inside a message that may still be `dispatch: request`.

It prints one JSON object on stdout on every exit but 2 and `--help`'s: `verdict`, `qualifying_200`, `statuses` (each selected record's status, with its count), `skipped`, `violations` (each with its `record` and `reason`, and the `field` where it names one), `evidence_failures` (each with its `record`, null for the whole input, and its `reason`), and `expected` (the two values given, or null).
A record's number is its line's in a file of lines, and its place in the array in an array, from 1.
Nothing it prints holds text of the input but those fields: no caller, host, address, peer, user agent or path, and no parser's message, which can quote the input.
`--redacted-out <file>` writes one JSON line for each selected record whose status it read: its `time` where it names an RFC 3339 time, its `method`, `route` and `status`, and the three fields, each null where it is absent or of the wrong kind.

| exit | verdict | when |
| :--- | :--- | :--- |
| 0 | `pass` | no violation, no evidence failure, and at least one qualifying 200 |
| 1 | `fail` | at least one violation: a violation is a finding whatever the records the predicate could not read hold, so it decides the verdict before an evidence failure does |
| 1 | `evidence_failed` | no violation, and the input or a record of it is evidence the predicate cannot read |
| 2 | none | a usage error, with the usage on stderr, no `bun` on PATH, or a `--redacted-out` it cannot write; `--help` prints the usage on stdout and exits 0 |
| 3 | `pending` | no violation, no evidence failure and no qualifying 200: an empty input, or one of skipped records and other statuses alone |

Locally, give it what a Dispatch of this checkout wrote to stderr while a person's Inbox or `dispatch` command read their credential requests.
Where the run seeded that person's pending list, `--expected-rows` is its count, and `--expected-pages` the broker pages a relay reads for it: one for each 100 rows or part of them, and one for an empty list, from a broker that pages, while a broker from before paging answers the whole list on one page.
In production, export the request lines of the deployed Dispatch from Cloud Logging (`gcloud logging read <filter> --format=json`), with a filter that names the deployment's Dispatch container, whose name is in that deployment's own declaration and in no file of this repository, and give the file to `--input`, with `--redacted-out` for a copy to keep that holds no caller.
A `pass` there says no relay request of the window answered 409, and each that answered 200 named at least one broker page and no continuation left unfollowed; a `pending` says none answered 200 in the window, which proves nothing.

`scripts/e2e/lib/pending-relay-predicate.test.ts` (`bun test scripts/e2e/lib`, in CI's `test` job) runs it on each case it names, on both the text and the JSON form of each line, and on Cloud Logging entries of a good line and of a 409.
Its inputs are the fixtures of `scripts/e2e/lib/testdata/pending-relay-predicate/`, whose README distinguishes real handler renderings, the redacted real predeploy `textPayload` envelope with absent fields, derived lines and made envelopes.
Each row holds the whole answer and the exit, and that no output holds the caller, host, address, peer, user agent or path of its input.
Rows also hold `--redacted-out`'s lines, `--help` and each usage error.
