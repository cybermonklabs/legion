# Request-line fixtures

One request line of production per shape, as the request-log view holds it: a one-entry page in
the shape of `gcloud logging read --format=json` (and of an `entries:list` answer's entries). Each
was captured before the parser was written, reduced to one entry and redacted by `loadgen mix-redact`,
the redaction `mix-fetch` applies to every line it counts: the caller, the session ids, the address,
the host and the peer became placeholders (`person-<n>@example.com`, `00000000-0000-4000-9000-…`
for a session, `192.0.2.<n>` and `2001:db8::<n>`, `dispatch.svc.example.internal:8766` for the
in-cluster Service and `dispatch.example.internal` for the tailnet name), keys `FIXT-<n>`, other ids
`00000000-0000-4000-8000-…`, the project `example-project`, and the node's labels were dropped. The
tests that read them are in `mix_fetch_test.go`.

## How each page was captured

Each page is one `gcloud logging read` of the request-log view, at most 500 entries:

```sh
gcloud logging read '<filter>' --project=<project> --bucket=<bucket> --location=global \
  --view=<view> --format=json --limit=500 >raw/requestlines/<capture>.json
```

where `<filter>` is the request lines' filter, the capture's extra clause, and its window:

```
resource.type="k8s_container" resource.labels.namespace_name="dispatch" resource.labels.container_name="envoy-dispatch" textPayload:"msg=\"dispatch: request\"" <extra> timestamp>="<from>" timestamp<"<to>"
```

and each fixture was written from its page by

```sh
loadgen mix-redact -in raw/requestlines/<capture>.json -entry <entry> -out testdata/requestlines/<fixture>.json
```

| fixture | shape | capture | extra clause | window (UTC) | entries | entry kept | sha256 of the raw page |
| --- | --- | --- | --- | --- | ---: | ---: | --- |
| `key-hole.json` | a GET with a key hole | key-hole | `textPayload:"route=/api/v1/issues/{key}/events "` | 2026-11-30T12:00:00Z to 12:00:05Z | 9 | 0 | `37669b1aa93c7e9370ddc2d948bdd9e1b640997ae527792e6c36023b9320b953` |
| `issue-read.json` | the issue read | issue-read | `textPayload:"route=/api/v1/issues/{key} "` | 2026-11-30T12:00:00Z to 12:00:05Z | 14 | 1 | `b097959868f54be5350c5ddae28006d59efe13981348cbe47b2593d1358c9a14` |
| `question-map.json` | the question-map poll, 200 (it sends no `ETag`) | question-map | `textPayload:"route=/api/v1/references/questions "` | 2026-11-30T12:00:00Z to 12:00:05Z | 19 | 0 | `5d9e3f5d3683bb8a26b3d8e06d46176dee561f803c923c6ef701141bc25f5756` |
| `events-304.json` | a 304 (see below) | events-304 | `textPayload:"route=/api/v1/issues/{key}/events " textPayload:"status=304 "` | 2026-11-30T12:00:00Z to 12:10:00Z | 98 | 0 | `3c49166150780e9ee014dd4be77deb3c498acba5576a97ff768f1faa986dec8d` |
| `answers-poll.json` | the answers poll | answers-poll | `textPayload:"route=/api/v1/agents/{session_id}/answers "` | 2026-11-30T12:00:00Z to 12:00:05Z | 193 | 2 | `30e5a0f2b066c60b71c2b9ec2f37a2275cf5ac30a35690a72e841b11258efbe1` |
| `ws-live.json` | a live socket, 101 with its lifetime | ws-live | `textPayload:"route=/ws/live "` | 2026-11-30T12:00:00Z to 12:05:00Z | 2 | 0 | `8c67f791fd9de5d964706aa1cd04a202a30c535edf862703b7d5a2774b0de5f6` |
| `ws-doc.json` | a document socket, 101 with its lifetime | ws-doc | `textPayload:"route=/ws/doc/{room} "` | 2026-11-30T12:00:00Z to 12:30:00Z | 24 | 0 | `e9ad8c5259606968f06ceeccf1e90ad726735092dbc38a0a76ab082341bb9703` |
| `status-5xx.json` | a 5xx (a 503 of the references read) | status-5xx | `textPayload:" status=5"` | 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z | 500 | 7 | `06ae3de156f15d8dbca205f9a79f745f84b5db6df8d74c31af204da21a5b87ea` |
| `status-499.json` | a 499 (an answers poll its client closed) | status-499 | `textPayload:" status=499 "` | 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z | 500 | 0 | `db62ebb2ef282666143fc68adc6620561a3cf2bbc1b0ffe5ef1ff2d2afef7600` |
| `write-post.json` | a write POST, a session under the shared token | write-post | `textPayload:"method=POST route=/api/v1/issues/{key}/comments "` | 2026-11-30T12:00:00Z to 12:10:00Z | 148 | 0 | `76fe75b9c4c70ed3650b4ee07459f87a219c7723d25c58d0ce8e294c8a3da4de` |
| `search.json` | a search with `search_shape` | search | `textPayload:"route=/api/v1/search "` | 2026-11-30T12:00:00Z to 12:30:00Z | 407 | 0 | `b8b94cc3f65a42c17cfb536e72d2e279da4879f49159c40240f2df17d4f7dcf0` |
| `unmatched.json` | an unmatched path | unmatched | `textPayload:"route=unmatched "` | 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z | 500 | 0 | `1debc9118e2034b672aee17a882e023eebfc6c505c8a65aa51b9f16c5bbd7cd1` |
| `priorities-summary.json` | `GET /api/v1/priorities`, the summary form (151 bytes) | priorities | `textPayload:"route=/api/v1/priorities "` | 2026-11-30T12:00:00Z to 12:10:00Z | 184 | 0 | `e5b249644911fdc019510bef8b342fdf019f401dc1eb1aa4431e1e256f371116` |
| `priorities-full.json` | `GET /api/v1/priorities`, the full form (20,751 bytes) | priorities | the same | the same | 184 | 21 | `e5b249644911fdc019510bef8b342fdf019f401dc1eb1aa4431e1e256f371116` |
| `issue-create.json` | `POST /api/v1/issues` | issue-create | `textPayload:"method=POST route=/api/v1/issues "` | 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z | 500 | 0 | `0dd7b88c78af82173f89411c606338fde110eb3ce5bf7bd8eb8bdc7f4b457f1b` |
| `host-service.json` | the issue read sent to the in-cluster Service | issue-read | `textPayload:"route=/api/v1/issues/{key} "` | 2026-11-30T12:00:00Z to 12:00:05Z | 14 | 0 | `b097959868f54be5350c5ddae28006d59efe13981348cbe47b2593d1358c9a14` |
| `host-tailnet.json` | the issue read sent to the tailnet name | issue-read | the same | the same | 14 | 5 | `b097959868f54be5350c5ddae28006d59efe13981348cbe47b2593d1358c9a14` |

## Where the fixtures depart from the plan

- **The 304 is of `GET /api/v1/issues/{key}/events`.** The plan names a 304 of
  `GET /api/v1/issues/{key}/references`. The view holds none on 2026-11-30: the read with the extra
  clause `textPayload:"route=/api/v1/issues/{key}/references " textPayload:"status=304"` over
  2026-11-30T00:00:00Z to 2026-12-01T00:00:00Z answered 0 entries (raw page sha256
  `37517e5f3dc66819f61f5a7bb8ace1921282415f10551d2defa5c3eb0985b570`, the empty list `[]`), so
  `events-304.json` stands for the conditional answer.
- **The internal load balancer's line is the pair `host-service.json` and `host-tailnet.json`.**
  The view holds only the `envoy-dispatch` container's lines: the read of its other resources,
  `NOT resource.type="k8s_container"` over 2026-11-30T12:00:00Z to 12:05:00Z with `--limit=50`,
  answered 0 entries (the same sha256 as above). A request that came through the in-cluster Service
  names its host (`host-service.json`), one that came through the tailnet names the tailnet's
  (`host-tailnet.json`); both hosts are placeholders.
- **`priorities-commit.json` is written, not captured.**
  Its line is `priorities-full.json`'s with `commit=<sha>` right after `roster_wait_ms`, as a build
  stamped with its commit writes it (`accesslog.Committed`), so the tests read the field before a
  capture of production can hold it.
