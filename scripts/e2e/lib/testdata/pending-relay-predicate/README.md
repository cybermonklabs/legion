# Fixtures of the pending relay predicate's tests

These files are the inputs of `scripts/e2e/pending-relay-predicate.sh` in `scripts/e2e/lib/pending-relay-predicate.test.ts`, which reads them in this directory.
Each holds lines of Dispatch's request log, one line for each request, or Cloud Logging entries that hold such lines.
No file holds a login, an address, a host or a name of a deployment: the caller is `redacted@example.com`, the addresses are documentation addresses, and an entry's names are `example`.

## The captures: real handlers' renderings of one request line

The three `captured-*` files are one request line of the v1 relay, `GET /api/v1/credential-requests`, rendered by each of the three handlers that write Dispatch's log.
The relay read a stand-in broker of 251 pending rows in three pages of at most 100, and answered 200 with all 251 rows.
`TestPendingRelaysRecordActualTraversal/logger_formats` (`packages/envoy/internal/dispatch/api/pending_relay_test.go`) renders that line, and writes `text.log`, `json.log` and `cloud.log` into the directory `PENDING_RELAY_CAPTURE_DIR` names, when it is set.
They were captured at commit `296b8c6456c2b2f6d5130a1670d5a9bb7d365e73` (`jj log -r @- --no-graph -T commit_id` of the working copy that ran it), with this command, run in `packages/envoy`:

```sh
PENDING_RELAY_CAPTURE_DIR=<dir> DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  go test -count=1 -run '^TestPendingRelaysRecordActualTraversal$' ./internal/dispatch/api/
```

| File | Captured file | Handler |
| --- | --- | --- |
| `captured-text.txt` | `text.log` | `slog.NewTextHandler`, which Dispatch writes to stderr in production and Cloud Logging keeps as `textPayload` |
| `captured-json.jsonl` | `json.log` | `slog.NewJSONHandler`, whose message is `msg` |
| `captured-cloud.jsonl` | `cloud.log` | `internal/logging.NewCloudHandler`, whose message is `message` and whose level is `severity` |

What was changed, the same in all three: the caller `alice` is `redacted@example.com`, the address and the peer `192.0.2.1` are `198.51.100.7` and `203.0.113.8`, and the empty user agent (`user_agent=""`) is `redacted user agent/1.0`.
Every other byte of each line is the capture's: the text handler's time in milliseconds, the JSON handlers' in nanoseconds, and each field in the order `recorder.write` (`packages/envoy/internal/dispatch/accesslog/accesslog.go`) writes it.
Each replacement is a value no other field holds, so a test row can hold that none of them reaches the predicate's output, and the user agent's spaces put a quoted value between the selected fields and the three the predicate judges.

## Lines derived from the captures

Each file below is the capture's line with only the fields its row names changed: each `.txt` from `captured-text.txt`, each `.jsonl` from `captured-json.jsonl`, with the same change.
Every other field, `bytes` and `elapsed_ms` among them, is the capture's, even where no real line of that status would carry it, such as a 409's `bytes=63767`: the predicate reads no field but the time, the message, `method`, `route`, `status` and the three.

| Files | Change | The line it stands for |
| --- | --- | --- |
| `v2.txt`, `v2.jsonl` | `route` and `path` are `/api/v2/credential-requests` | Both pages of the v2 relay that the same test reads (`v2_first`, offset 0, and `v2_last`, offset 200): each request reads the broker's whole list from its first page, so each line names 251 rows and 3 pages, and no line names the offset, since the line holds no query. The cases `good_v2_first` and `good_v2_last` read this one file. |
| `legacy-409.txt`, `legacy-409.jsonl` | `status=409`, `pending_rows=0`, `pending_pages=0` | The relay's line when the broker refuses its first page with 409 `PENDING_PAGING_REQUIRED` (`legacy_409` of the same test). |
| `rows-one-short.txt`, `rows-one-short.jsonl` | `pending_rows=250` | Made. |
| `pages-wrong.txt`, `pages-wrong.jsonl` | `pending_pages=2` | Made. |
| `continuation-left.txt`, `continuation-left.jsonl` | `pending_continuation_left=true` | Made: a relay that leaves a continuation unfollowed answers no 200 (`later_error` of the same test writes it with 500). |
| `fields-absent.txt`, `fields-absent.jsonl` | v2's `route` and `path`, and the three fields removed | Made. |
| `field-absent.txt`, `field-absent.jsonl` | `pending_pages` removed | Made. |
| `no-pages.txt`, `no-pages.jsonl` | `pending_rows=0`, `pending_pages=0` | The line of a v1 relay with no broker configured, which answers 200 `null` (`brokerless` of the same test). |
| `bad-type.txt`, `bad-type.jsonl` | `pending_rows` and `pending_continuation_left` quoted in the text line, and JSON strings in the JSON line | Made. |
| `refused.txt`, `refused.jsonl` | Line 1: `status=403` and the three fields removed. Line 2: v2's `route` and `path`, `status=499`, `pending_rows=100`, `pending_pages=1`, `pending_continuation_left=true`. Line 3: `status=503`, `pending_rows=0`, `pending_pages=0`. | Line 1 is a call without the person scope, which no relay reads the broker for. Line 2 is a request its caller ended after the first page, with the values `later_error` of the same test writes. Line 3 is a refusal of the first page, with the values its `legacy_409` writes. |
| `dismiss.txt`, `dismiss.jsonl` | Line 1: `method=POST`, `route=/api/v1/credential-requests/{id}/dismiss`, `path=/api/v1/credential-requests/record-000/dismiss`, and the three fields removed. Line 2: `method=POST`, `status=409`, and the three fields of `legacy-409`. | Line 1 is the dismiss route's line, which answers 200. Line 2 is made: another method on a relay's route, which the predicate skips whatever its status. |
| `old-fields.txt`, `old-fields.jsonl` | The three fields removed | The line a build before the relays noted their reads writes: `recorder.write` at commit `41ecd813e7c5100619ad793eaba7f1c41985fe39`, the capture commit's parent, writes the same fields up to `roster_wait_ms` and none after. |

## Cloud Logging envelope: real predeploy capture

`real-predeploy-text-payload.json` is a redacted, actual Cloud Logging answer captured at `2026-12-08T14:06:24.288297+00:00`.
It preserves the JSON array and `textPayload` shape returned by the authorized request-log view, including the entry's original timestamp and the text handler's own timestamp, message, method, route and status.
The request answered 200 before the relays recorded paging fields; none of the three was present.
The regression therefore fails with `fields_absent`, with one status-200 record and no evidence failure, even without expected counts.
Unlike the envelopes below, this one was not made from a handler fixture.

The capture command was:

```sh
gcloud logging read '<container/request-route/status-200 filter>' \
  --project="$PENDING_LOG_PROJECT" --bucket="$PENDING_LOG_BUCKET" \
  --location="$PENDING_LOG_LOCATION" --view="$PENDING_LOG_VIEW" --limit=1 --format=json
```

The limit belongs only to this parser-format capture, not to production verification, which reads a complete window.
A whole quoted-field tokenizer kept only `time`, `level`, `msg`, `method`, `route`, `status` and any of the three paging fields.
It removed caller, address, peer, user agent, path, host and every resource or deployment identifier; it invented no paging field.

## Cloud Logging entries: made

Each entry holds a line above as Cloud Logging keeps a container's output, beside a load balancer's entry of the same request, which holds `httpRequest` and no payload.
A `jsonPayload` holds the Cloud handler's record without `time` and `severity`, which Cloud Logging moves into the entry's `timestamp` and `severity`.

| File | Shape |
| --- | --- |
| `cloud-text-payload-good-v1.json` | A JSON array, as `gcloud logging read --format=json` prints: the load balancer's entry, then an entry whose `textPayload` is `captured-text.txt`'s line. |
| `cloud-json-payload-good-v1.json` | A JSON array: an entry whose `jsonPayload` is `captured-cloud.jsonl`'s record, then the load balancer's entry. |
| `cloud-text-payload-legacy-409.jsonl` | One entry a line: the `textPayload` of `captured-text.txt`'s line, then of `legacy-409.txt`'s line, then the load balancer's entry of the 409. |
| `cloud-json-payload-legacy-409.jsonl` | The same with `jsonPayload` records: `captured-cloud.jsonl`'s, then the Cloud handler's form of `legacy-409.jsonl`'s. |

## Inputs the test makes

The test makes the rest of its inputs in its temporary directory, in its `beforeAll`, from the files above:

- Joined inputs, whole fixtures one after another: `legacy-409-beside-good` (the capture, then `legacy-409`), `refused-with-success` (`refused`, then the capture) and `dismiss-beside-good` (`dismiss`, then the capture), each in both forms.

- Empty inputs: a file of no byte, and a JSON array of no entry.

- Cut lines: `captured-text.txt`'s line cut inside its user agent's quoted value, inside its message, inside its route, and before its status, and an entry whose `textPayload` is the first of those.

- Documents that do not parse: `cloud-text-payload-good-v1.json` without its closing bracket, and `captured-json.jsonl`'s line cut before `"user_agent"`.

- `captured-text.txt`'s line whose user agent holds `status=409`, a route and `pending_continuation_left=true` inside its quoted value.
