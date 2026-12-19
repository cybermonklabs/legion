# Request-line fixtures

One request line of production per shape in the text form, as the request-log view holds it: a
one-entry page in the shape of `gcloud logging read --format=json` (and of an `entries:list`
answer's entries) whose `textPayload` is slog's text line. Each was captured before the parser was
written, reduced to one entry and redacted by `loadgen mix-redact`, the redaction `mix-fetch`
applies to every line it counts: the caller, the session ids, the address, the host and the peer
became placeholders (`person-<n>@example.com`, `00000000-0000-4000-9000-…` for a session,
`192.0.2.<n>` and `2001:db8::<n>`, `dispatch.svc.example.internal:8766` for the in-cluster Service
and `dispatch.example.internal` for the tailnet name), keys `FIXT-<n>`, other ids
`00000000-0000-4000-8000-…`, the project `example-project`, and the node's labels were dropped.
`json/` holds the same 17 shapes in the JSON form the server now writes (below). The tests that
read them are in `mix_fetch_test.go` and `mix_redact_test.go`.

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

## The JSON form (`json/`)

The server writes the request line as one JSON object (`logging.NewCloudHandler`): on stderr the
raw line, and in Cloud Logging an entry whose `jsonPayload` holds its members but `severity`, which
is the entry's own. For each shape `json/<shape>.line.json` is the raw line the server wrote, and
`json/<shape>.json` its Cloud Logging form, a one-entry page.

### The two envelopes, from production

Each is one entry read as the issue pod (its own identity, as a pod reads another namespace's
logs), the newest at the read, and redacted by `loadgen mix-redact`, which keeps a JSON entry's
`message`, `msg` and `time` and makes every other string `<member>-redacted`:

```sh
gcloud logging read '<filter>' --project=<project> --limit=1 --format=json >raw/<envelope>.json
loadgen mix-redact -in raw/<envelope>.json -entry 0 -out testdata/requestlines/json/<envelope>.json
```

| fixture | `<filter>` | read (UTC) | entries | entry kept | sha256 of the raw capture | sha256 of the fixture |
| --- | --- | --- | ---: | ---: | --- | --- |
| `envelope-broker.json` | `resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-broker" AND jsonPayload.message:*` | 2026-12-18T17:20Z | 1 | 0 | `e8c578817eda640e7b46aef614fe6e0d040ede9315c6bd16ec502263936d0d54` | `1f6fc0c986157eea4170426cbed0de6529711fe47288bf01adb70820cbea9ab8` |
| `envelope-dispatch-rate-reading.json` | `resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND jsonPayload.msg="github_rate_reading"` | 2026-12-18T17:21Z | 1 | 0 | `55689578a7b605bf01c6c6defbdd823a8be40c263defeceb9c0d524cb8f3e806` | `93fe2c2bb62c64afd94c3fe712968fa9113263e75d456d1e74db8afff67a268b` |

The broker's entry shows the shape GKE's agent writes: `severity` on the entry, `message` and
`time` in `jsonPayload`. The rate reading is an entry of the `envoy-dispatch` container itself,
the resource and log name a JSON request line carries, and its numbers stay numbers.

### The 17 lines, from the server built at this branch

The server and the stack's other binaries were built from this branch at `fe1fd0585162`
(`go build -o <bin>/ ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dispatch ./cmd/listener
./cmd/cipher ./cmd/cipher-helper ./internal/testnats/cmd/natsd ./cmd/natsprobe
./internal/testnats/cmd/fixturebuckets` from `packages/envoy`, each renamed as
`scripts/dev-stack.sh` names it). Fifteen shapes came from the stack,
`LEGION_TEST_PG_DSN=<postgres> bash scripts/dev-stack.sh --binaries <bin>`, whose Dispatch runs
with dev sign-in. Its database was given one person and one project with `psql`
(`insert into people (email, member_kind) values ('fixture@example.com', 'full')` and
`insert into projects (key, name, default_assignee) values ('ACME', 'Fixture', 'fixture@example.com')`),
then, through the API, an issue, a document `notes.md` on it (`POST /api/v1/issues/{key}/artifacts`)
and three priorities with descriptions (`POST /api/v1/priorities`), so the full form of the
priorities read passes 1 KiB; a cookie came from `GET /auth/_dev/signin?login=fixture@example.com`.
Agent requests carried `Authorization: Bearer $DISPATCH_TOKEN`, writes the body's
`"actor": {"kind": "session", "id": <uuid>}`, and browser requests the cookie.

The two host shapes came from a second process of the same binary that shared nothing with the
stack, since the stack's dev sign-in refuses every Host but its own with a 421 that writes no
line: a database of its own on the same server (`createdb`; the server migrated it at boot), the
same two rows inserted, `HOME` a fresh directory, `DISPATCH_NATS_DISABLED=1`, a
`DISPATCH_AGENT_TOKEN` of its own and `DISPATCH_PORT` a port checked free first. It created one issue
(`POST /api/v1/issues`, 201) and read it twice with that token, once with
`Host: dispatch.dispatch.svc.cluster.local:8766` and once with `Host: dispatch.example.<tailnet
suffix>`, a name under the tailnet's domain, which `mix-redact`'s host rule tells apart; each
capture held exactly one request line, of status 200, route `/api/v1/issues/{key}` and the host it
sent.

For each shape the server's stderr from just before the shape's requests to its last request line
was kept, its request lines picked and counted against the requests sent (a count that differs
fails the capture), and each fixture made from the one picked line:

```sh
jq -cR 'fromjson? | select(type == "object" and .message == "dispatch: request")' <shape>.stderr >raw/<shape>.line
loadgen mix-redact -line -in raw/<shape>.line -out testdata/requestlines/json/<shape>.line.json
loadgen mix-wrap -envelope testdata/requestlines/json/envelope-dispatch-rate-reading.json \
  -line testdata/requestlines/json/<shape>.line.json -out testdata/requestlines/json/<shape>.json
```

The line's values as captured, which `TestParseRequestLineReadsEachForm` holds each form to:

| shape | the request | method | route | status | elapsed_ms | bytes | caller_kind | time (2026-12-18) | sha256 of the captured stderr |
| --- | --- | --- | --- | ---: | ---: | ---: | --- | --- | --- |
| `key-hole` | `GET /api/v1/issues/{key}/events`, the token | GET | `/api/v1/issues/{key}/events` | 200 | 7 | 2622 | shared-token | 17:42:12.414101966Z | `ce2dd02f136c0860f5a8ba6c7036c4f90ad69c1448f995026f958c810f1cfefe` |
| `issue-read` | `GET /api/v1/issues/{key}`, the token | GET | `/api/v1/issues/{key}` | 200 | 113 | 2349 | shared-token | 17:42:11.01618273Z | `b29f18eacc9119b07c09f69088d8bc5f719a75c9160f84cdb9bbfce201264518` |
| `question-map` | `GET /api/v1/references/questions?kind=artifact&id=<document>`, the cookie | GET | `/api/v1/references/questions` | 200 | 82 | 67 | user | 17:42:13.99335638Z | `ab79ab3604270aa0fa9dd93e44cf087fc6aa3f98972b1421c00653f50b3e6a93` |
| `events-304` | the events read with `If-None-Match` of the ETag an earlier read answered, the cookie | GET | `/api/v1/issues/{key}/events` | 304 | 2 | 0 | user | 17:42:16.707977262Z | `3f168702efb5db2a33b9b156879201b9ab5e5ef0a5f3b57147288ce4c00730f3` |
| `answers-poll` | `GET /api/v1/agents/{session_id}/answers`, the token | GET | `/api/v1/agents/{session_id}/answers` | 200 | 183 | 116 | shared-token | 17:42:18.593168584Z | `d2242cbbb02bb89be9c087081b1e9c785ca41b69d87c6ce8df34ceb07d5dc3ca` |
| `ws-live` | `GET /ws/live?web_build=fixture` upgraded, held 2 s and closed with a close frame, the cookie | GET | `/ws/live` | 101 | 2007 | 0 | user | 17:43:35.709362457Z | `c49a84ed7959c716ec25e8118314c6e147f8111c1de3d7a48a4921d9e5737e99` |
| `ws-doc` | `GET /ws/doc/<document>` upgraded, held 2 s and closed with a close frame, the cookie | GET | `/ws/doc/{room}` | 101 | 2078 | 0 | user | 17:42:23.583981246Z | `e7a6ccbb8dbd99374a16416d99c2a9ff64466e79c1c9bae6f8a9b0c2d1e57f91` |
| `status-5xx` | `GET /api/v1/issues/{key}/references` while a transaction held `lock table refs in access exclusive mode`: 503 `REFERENCES_TIMEOUT` at the read's 2 s bound | GET | `/api/v1/issues/{key}/references` | 503 | 2024 | 135 | shared-token | 17:42:34.91879045Z | `5069551808c94bc9746338cbb5d5d5bb2e01bb8ef327319d9b747a86aca21c55` |
| `status-499` | `GET /api/v1/issues/{key}` while a transaction held `issues` locked, its client gone at 1.5 s (`curl -m 1.5`) | GET | `/api/v1/issues/{key}` | 499 | 1544 | 52 | shared-token | 17:42:26.888537143Z | `ba51dd866617430679a14e967fa133a6ddf09f77a418b8fbbc66a6fc919a00d2` |
| `write-post` | `POST /api/v1/issues/{key}/comments`, the token and a session actor | POST | `/api/v1/issues/{key}/comments` | 201 | 387 | 651 | session | 17:42:40.80290986Z | `09a0e0ab1833ff05a40f05a229c768efa2e5a1e03cb9a6099026e2aaf15ebea2` |
| `search` | `GET /api/v1/search?q=fixture`, the token | GET | `/api/v1/search` | 200 | 821 | 2166 | shared-token | 17:42:43.209243563Z | `a3a4672d67f1de725621d7d880356afaea1a9cd9c22720cc18ff735ae68a3d84` |
| `unmatched` | `GET /api/v1/events`, which no route takes, the token | GET | `unmatched` | 404 | 0 | 102 | anonymous | 17:42:44.513529275Z | `033ffa6adb38a9924907dff2f324e6afe3091be7d715210d98efd886e18fb219` |
| `priorities-summary` | `GET /api/v1/priorities?summary=true`, the cookie | GET | `/api/v1/priorities` | 200 | 10 | 147 | user | 17:42:45.900590986Z | `bc0757581a0dca6621f56af26684baec967c0c0438c2d2eb91ed3dfe9ed240d0` |
| `priorities-full` | `GET /api/v1/priorities`, the cookie | GET | `/api/v1/priorities` | 200 | 92 | 2137 | user | 17:42:47.586657851Z | `6bcd490e3f6231a46cf955ce7e212ced8f3fcccdd9b54805e9d6416295f842fa` |
| `issue-create` | `POST /api/v1/issues`, the token and a session actor | POST | `/api/v1/issues` | 201 | 2199 | 1376 | session | 17:42:09.204284083Z | `3773582dd17c74fa51655c621d752844d2ee977f6e586e4eea026083f73c9f19` |
| `host-service` | the issue read with the in-cluster Service's Host, the second server | GET | `/api/v1/issues/{key}` | 200 | 291 | 1769 | shared-token | 17:45:14.213648941Z | `f33846ab3f7ad700f3bd63f73fe1798971d62f17e0d8cb6192bd5ca700f80ba8` |
| `host-tailnet` | the issue read with the tailnet's Host, the second server | GET | `/api/v1/issues/{key}` | 200 | 104 | 1769 | shared-token | 17:45:16.209366144Z | `ea5bc5d1e22e02b679e666cba4ba0e9f503c8bf7a6d55832fb09e2b6cc0ff7a3` |

The fixtures' own sha256s, `<shape>.line.json` then `<shape>.json`:

| shape | `<shape>.line.json` | `<shape>.json` |
| --- | --- | --- |
| `key-hole` | `5608b440febd09e85feb80a3037d698f8c8c8b0ad42c6386be609afa1a8513b2` | `44557b95419af2ae29b427e958ef59b92acadb5af3a4b530a1b09318ed593397` |
| `issue-read` | `a0847d4d40d19f45e92016d812c582d7b63b3236bc4e6b8bfac87d44d8a2317a` | `11762ccaaef476324accd1f42ec52a0c44b4ef432fd940576ba4648aa2d0d14b` |
| `question-map` | `bf1e3b840f0989047e853ab6165dfb667066833e1abf514dcf81778e517954a0` | `055d5281ef9f32d26fa5eb7fece052b42a182083f57231df72aef8a33f415d90` |
| `events-304` | `b4f8308b362f5027c9605fc826b43de5b64862b8868ac0e21a1281abd4c18bc6` | `6d42a55a7994b94ec454114ade016b1c09ff2ac014e9da31bf8e2a453a47cb3b` |
| `answers-poll` | `0c249caa362d048ba602b61c490de5313c64640e70375525bc45b3f85e1a1a73` | `ea08e825599a0a4ea408feebff77f2e7e6002b1a66c85f3fbc36b6972ad7e506` |
| `ws-live` | `6e6518088ec46f02c9201342dcd1469850dea30fb361a935cb55fba6f65f1a0e` | `37ac926a61f6524850ba28ad97fabbddb24e10d8da70a78b4d4ba8b9b3ac3311` |
| `ws-doc` | `8730a136db88b57531fdf8de333c379401ff9d29cc4de416c39345741c456ecd` | `b56c75b76b9f1b58707158cc7834a6b79fdf86f79f376f7e3395b01e43bdb26d` |
| `status-5xx` | `033e7bb3deb9d5d3410c26ef23fcd1fa36bdf4854a61999b051ef15e8473e219` | `05ef3087c60a8a57d64e338a93f232ff2236ea21abcce41c0c6fdf07f3042fa5` |
| `status-499` | `764b8117886be021755ced72c353c496c40b87566e8d946935eddd4dcf5432cd` | `af03a21fd76aee14cfadd76dbd0362a38173fd09e886a6c36e1a92c4848662ab` |
| `write-post` | `224cd1bb6cd9c7076641922c9065d0451e16b5fa19f2b4d1093d97df3f9e37d0` | `085d992df0771b4c5a132a7895ea60f352e7a762c7b3b106f55f9bb453606ed8` |
| `search` | `12d09e9488cb1c499db4d6ed8e6c3c5da6da5b95032997697cb63b41d3925594` | `11a39c88ebcb99e7a1181bd5b3f7d00abb6620455d61dba83a3799885a10c917` |
| `unmatched` | `f1e066775d68625a8e719966c21419ced2028923ed40e738b465127661673cd5` | `14922f6ed560657702f61f54fabdc7edb338017ce04482d038b56a76ba7ab14f` |
| `priorities-summary` | `7c0fd1b0ddab5ead7431c9ce5ea56d8324ebfd6676aaf0ce008d8bf3ff0ff390` | `5764fd46e07020baf26b70c01b3cd700d795fd5bbad9b238918ba8bff07b3a7d` |
| `priorities-full` | `229298e78da9bc77fc5929eff08429ce49f742986e6e075790d71722690c738b` | `c37c92ed7ecfb43acbcbfbfec38483dd2334e1dbf07f6fc8ae7b9d2887155965` |
| `issue-create` | `c4f6354dc842f50a2e41bc99357da8bbcb52d156d7c96d170f982877025af204` | `173c24c4f7a1bcb107ebdfa1a558a87fdad6944899708dd9dcf8831a8c476648` |
| `host-service` | `8a120d6e5fb919af5d661efd12b24a44a9349c26e5656b9248145e018cebe06b` | `2fa104a619507172c68511ad0581a71ea66ee9ae4a6582952a3c6a680d57043c` |
| `host-tailnet` | `3df67292856edfa9c6d7f8cb42e794b9ba62602c41174dd1677a2b9de0205226` | `4f9f58eb3a1f88f01366f4cd81f1902cbddcc1b03e71df9bc22848ab1138fe5f` |

Where these depart from the text fixtures: they are a stack's requests, not production's, so
their hosts are the stack's loopback (`host-1.example.internal:<port>`) but for the two host shapes,
their user agents `curl/8.14.1` and, for the two sockets, `ws-hold/1.0`, a WebSocket client of the
capture's own; the `5xx` is a 503 the references read answers at its own bound with `refs` locked,
and the `499` an issue read whose client left while `issues` was locked; and the live socket names
`web_build`, which a signed-in page's socket must.
