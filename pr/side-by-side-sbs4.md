# Side-by-side run

**Filtered by --route (`PUT /api/internal/projects/{key}/controller`, `PUT /api/internal/projects/{key}/fence`, `POST /api/internal/projects/{key}/outages`, `GET /api/internal/repositories/{owner}/{repo}`, `POST /api/v2/projects/{key}/delivery-rank`, `PUT /api/v2/projects/{key}/controller`, `PUT /api/v2/projects/{key}/legion/fence`, `POST /api/v2/projects/{key}/legion-outages`, `GET /api/v2/repositories/{owner}/{repo}/app-installation`): only the routes it names were sent, so this report is no record of a run.**

Base `d81c036da44741330d256b2e7bb1583d5b430cfe`, head `45c54838e450569bc0838cd95392b02947b1576e`: 1157 requests to 9 routes (231 of them a drive's Setup sent), in 11 worlds.

Subject `project-writes`: the routes sent nothing, the tables no request changed and the fields left out below are the subject's; the differences, and the rules named with their requests, are every route's.

47 requests or replayed writes named a time ahead of the recorder's clock or read from it; both sides got it moved to the run's.

**233 differences.**

## The first difference

Request 85, GET /api/internal/repositories/{owner}/{repo} as cookie (reads, test hooks off): 2 differences.

- body /code: base `"NUL_CHARACTER"`, head `"INVALID_INPUT"`
- body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#nul_character"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`

## Differences by where they are (31)

- body /code: 39 differences, requests 85 to 774
- body /type: 39 differences, requests 85 to 774
- body /detail: 29 differences, requests 88 to 774
- body /error: 29 differences, requests 88 to 774
- table event_delivery_queue: 4 differences, requests 209 to 210
- table event_delivery_state: 4 differences, requests 209 to 210
- table event_recipients_written: 2 differences, requests 209 to 210
- event project.controller_changed: 2 differences, requests 209 to 210
- table project_controllers: 2 differences, requests 209 to 210
- table projects: 2 differences, requests 209 to 210
- table request_keys column headers: 1 difference, request 209
- table request_keys column response: 2 differences, requests 209 to 210
- table request_keys column status: 1 difference, request 209
- table request_keys: 28 differences, requests 209 to 746
- table request_keys column committed_at at the request's end: 2 differences, requests 209 to 210
- status: 5 differences, requests 209 to 772
- header Content-Type: 1 difference, request 209
- body /revision: 1 difference, request 209
- body /session: 1 difference, request 209
- body /status: 5 differences, requests 209 to 772
- body /status_session: 1 difference, request 209
- body /title: 5 differences, requests 209 to 772
- body /write_recipients: 1 difference, request 209
- body /written_at: 2 differences, requests 209 to 210
- published outbox /*: 2 differences, requests 209 to 210
- body /write_recipients/event_ids/*: 1 difference, request 210
- body /write_recipients/known: 1 difference, request 210
- header Vary: 6 differences, requests 274 to 746
- header Idempotency-Key: 7 differences, requests 285 to 478
- body /declared: 4 differences, requests 308 to 772
- body /key: 4 differences, requests 308 to 772

## Every difference

differing.jsonl holds, by the request's number, the whole of what both sides were sent, answered, stored and published there.

- request 85, GET /api/internal/repositories/{owner}/{repo} as cookie (reads, test hooks off): body /code: base `"NUL_CHARACTER"`, head `"INVALID_INPUT"`
- request 85, GET /api/internal/repositories/{owner}/{repo} as cookie (reads, test hooks off): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#nul_character"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 86, GET /api/internal/repositories/{owner}/{repo} as cookie (reads, test hooks off): body /code: base `"INVALID_UTF8"`, head `"INVALID_INPUT"`
- request 86, GET /api/internal/repositories/{owner}/{repo} as cookie (reads, test hooks off): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_utf8"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 88, GET /api/internal/repositories/{owner}/{repo} as cookie (reads, test hooks off): body /code: base `"INVALID_QUERY"`, head `"INVALID_INPUT"`
- request 88, GET /api/internal/repositories/{owner}/{repo} as cookie (reads, test hooks off): body /detail: base `"session is given 2 times; it names one session"`, head `"session is given 2 times; it takes one value"`
- request 88, GET /api/internal/repositories/{owner}/{repo} as cookie (reads, test hooks off): body /error: base `"session is given 2 times; it names one session"`, head `"session is given 2 times; it takes one value"`
- request 88, GET /api/internal/repositories/{owner}/{repo} as cookie (reads, test hooks off): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_query"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table event_delivery_queue (id=52): base `(absent)`, head `inserted`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table event_delivery_queue (id=52): base `(absent)`, head `deleted`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table event_delivery_state (id=52): base `(absent)`, head `inserted`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table event_delivery_state (id=52): base `(absent)`, head `updated`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table event_recipients_written (event_id=52): base `(absent)`, head `inserted`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): event project.controller_changed #3 of project TOUR18: base `(absent)`, head `written`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table project_controllers (project_key=TOUR18): base `(absent)`, head `updated`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table projects (key=TOUR18): base `(absent)`, head `updated`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table request_keys column headers (login=alice idempotency_key=06a1d629-beb0-464d-8304-8e0a66d2cdc7): base `{"Content-Type":["application/json"],"Vary":["Accept-Encoding","Dispatch-Trees"],"X-Content-Type-Options":["nosniff"],"successor value own refusal":[],"successor value problem representation":["INVALID_PROJECT","Bad Request"]}`, head `{"Content-Type":["application/json"],"Vary":["Accept-Encoding","Dispatch-Trees"],"X-Content-Type-Options":["nosniff"]}`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table request_keys column response (login=alice idempotency_key=06a1d629-beb0-464d-8304-8e0a66d2cdc7): base `"\\x7b22636f6465223a22494e56414c49445f50524f4a454354222c226572726f72223a22696e76616c696420636f6e74726f6c6c6572207075626c69636174696f6e207265766973696f6e227d0a"`, head `"\\x7b2273657373696f6e223a6e756c6c2c227374617475735f73657373696f6e223a6e756c6c2c227772697474656e5f6174223a22323032372d30312d30325431303a33343a31352e3730373933345a222c227265766973696f6e223a6e756c6c2c2277726974655f726563697069656e7473223a7b226b6e6f776e223a66616c73652c226974656d73223a5b5d2c226576656e74`…
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table request_keys column status (login=alice idempotency_key=06a1d629-beb0-464d-8304-8e0a66d2cdc7): base `400`, head `200`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=06a1d629-beb0-464d-8304-8e0a66d2cdc7): base `(absent)`, head `updated`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table request_keys column committed_at at the request's end (login=alice idempotency_key=06a1d629-beb0-464d-8304-8e0a66d2cdc7): base `null`, head `"2027-01-02T10:34:15.707434+00:00"`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): status: base `400`, head `200`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): header Content-Type: base `application/problem+json`, head `application/json`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /code: base `"INVALID_PROJECT"`, head `(absent)`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /detail: base `"invalid controller publication revision"`, head `(absent)`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /error: base `"invalid controller publication revision"`, head `(absent)`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /revision: base `(absent)`, head `null`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /session: base `(absent)`, head `null`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /status: base `400`, head `(absent)`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /status_session: base `(absent)`, head `null`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /title: base `"Bad Request"`, head `(absent)`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_project"`, head `(absent)`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /write_recipients: base `(absent)`, head `{"event_ids":[52],"items":[],"known":false}`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /written_at: base `(absent)`, head `"2027-01-02T10:34:15.707934Z"`
- request 209, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): published outbox /0: base `(absent)`, head `{"dedupe_key":"dispatch-52","event_id":"dispatch-52","issued_at":1798886055707,"payload":"{\"id\":52,\"issue_key\":null,\"artifact_id\":null,\"project\":\"TOUR18\",\"seq\":3,\"type\":\"project.controller_changed\",\"actor\":{\"kind\":\"user\",\"id\":\"alice\",\"proven\":true},\"notify\":false,\"crea`…
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table event_delivery_queue (id=52): base `inserted`, head `(absent)`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table event_delivery_queue (id=52): base `deleted`, head `(absent)`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table event_delivery_state (id=52): base `inserted`, head `(absent)`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table event_delivery_state (id=52): base `updated`, head `(absent)`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table event_recipients_written (event_id=52): base `inserted`, head `(absent)`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): event project.controller_changed #3 of project TOUR18: base `written`, head `(absent)`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table project_controllers (project_key=TOUR18): base `updated`, head `(absent)`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table projects (key=TOUR18): base `updated`, head `(absent)`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=f8625f28-e4d0-4668-841a-a1f9fc7e8345): base `updated`, head `(absent)`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table request_keys column response (login=alice idempotency_key=f8625f28-e4d0-4668-841a-a1f9fc7e8345): base `"\\x7b2273657373696f6e223a6e756c6c2c227374617475735f73657373696f6e223a6e756c6c2c227772697474656e5f6174223a22323032372d30312d30325431303a33343a31352e3734343130385a222c227265766973696f6e223a6e756c6c2c2277726974655f726563697069656e7473223a7b226b6e6f776e223a66616c73652c226974656d73223a5b5d2c226576656e74`…, head `"\\x7b2273657373696f6e223a6e756c6c2c227374617475735f73657373696f6e223a6e756c6c2c227772697474656e5f6174223a22323032372d30312d30325431303a33343a31352e3730373933345a222c227265766973696f6e223a6e756c6c2c2277726974655f726563697069656e7473223a7b226b6e6f776e223a747275652c226974656d73223a5b5d2c226576656e745f`…
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): table request_keys column committed_at at the request's end (login=alice idempotency_key=f8625f28-e4d0-4668-841a-a1f9fc7e8345): base `"2027-01-02T10:34:15.743658+00:00"`, head `null`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /write_recipients/event_ids/0: base `52`, head `(absent)`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /write_recipients/known: base `false`, head `true`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): body /written_at: base `"2027-01-02T10:34:15.744108Z"`, head `"2027-01-02T10:34:15.707934Z"`
- request 210, PUT /api/v2/projects/{key}/controller as cookie (writes, test hooks off, part 1 of 4): published outbox /0: base `{"dedupe_key":"dispatch-52","event_id":"dispatch-52","issued_at":1798886055743,"payload":"{\"id\":52,\"issue_key\":null,\"artifact_id\":null,\"project\":\"TOUR18\",\"seq\":3,\"type\":\"project.controller_changed\",\"actor\":{\"kind\":\"user\",\"id\":\"alice\",\"proven\":true},\"notify\":false,\"crea`…, head `(absent)`
- request 274, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=2790ee97-3d05-4939-ae42-53a7366e6a19): base `(absent)`, head `inserted`
- request 274, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=2790ee97-3d05-4939-ae42-53a7366e6a19): base `(absent)`, head `deleted`
- request 274, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): header Vary: base `6 values: Accept-Encoding, Dispatch-Trees, Authorization, Cookie, X-Dispatch-User, X-Goog-IAP-JWT-Assertion`, head `5 values: Accept-Encoding, Dispatch-Trees, Authorization, Cookie, X-Dispatch-User, X-Goog-IAP-JWT-Assertion`
- request 275, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /code: base `"NUL_CHARACTER"`, head `"INVALID_INPUT"`
- request 275, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#nul_character"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 276, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /code: base `"INVALID_UTF8"`, head `"INVALID_INPUT"`
- request 276, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_utf8"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 280, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=50834c96-ed12-4349-90a6-6e9932bda063): base `(absent)`, head `inserted`
- request 280, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=50834c96-ed12-4349-90a6-6e9932bda063): base `(absent)`, head `deleted`
- request 280, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): header Vary: base `6 values: Accept-Encoding, Dispatch-Trees, Authorization, Cookie, X-Dispatch-User, X-Goog-IAP-JWT-Assertion`, head `5 values: Accept-Encoding, Dispatch-Trees, Authorization, Cookie, X-Dispatch-User, X-Goog-IAP-JWT-Assertion`
- request 280, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /code: base `"INVALID_QUERY"`, head `"INVALID_INPUT"`
- request 280, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /detail: base `"session is given 2 times; it names one session"`, head `"session is given 2 times; it takes one value"`
- request 280, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /error: base `"session is given 2 times; it names one session"`, head `"session is given 2 times; it takes one value"`
- request 280, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_query"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 285, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=372b455c-1be8-4448-b483-49027d38bb70): base `updated`, head `(absent)`
- request 285, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=372b455c-1be8-4448-b483-49027d38bb70): base `(absent)`, head `deleted`
- request 285, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): header Idempotency-Key: base `372b455c-1be8-4448-b483-49027d38bb70`, head `(absent)`
- request 285, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /code: base `"INVALID_BODY"`, head `"INVALID_INPUT"`
- request 285, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /detail: base `"action must be join or end"`, head `"body: expected required property action to be present"`
- request 285, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /error: base `"action must be join or end"`, head `"body: expected required property action to be present"`
- request 285, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_body"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 286, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=642d06a0-791f-4e63-9bd8-89504547db86): base `updated`, head `(absent)`
- request 286, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=642d06a0-791f-4e63-9bd8-89504547db86): base `(absent)`, head `deleted`
- request 286, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): header Idempotency-Key: base `642d06a0-791f-4e63-9bd8-89504547db86`, head `(absent)`
- request 286, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /code: base `"INVALID_BODY"`, head `"INVALID_INPUT"`
- request 286, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /detail: base `"item and effect must be positive"`, head `"body: expected required property item to be present"`
- request 286, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /error: base `"item and effect must be positive"`, head `"body: expected required property item to be present"`
- request 286, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_body"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 287, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=2c8d9a67-f431-448c-9c98-ca8bbe0d3268): base `updated`, head `(absent)`
- request 287, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): table request_keys (login=alice idempotency_key=2c8d9a67-f431-448c-9c98-ca8bbe0d3268): base `(absent)`, head `deleted`
- request 287, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): header Idempotency-Key: base `2c8d9a67-f431-448c-9c98-ca8bbe0d3268`, head `(absent)`
- request 287, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /code: base `"INVALID_BODY"`, head `"INVALID_INPUT"`
- request 287, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /detail: base `"item and effect must be positive"`, head `"body: expected required property effect to be present"`
- request 287, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /error: base `"item and effect must be positive"`, head `"body: expected required property effect to be present"`
- request 287, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_body"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 304, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /code: base `"INVALID_JSON"`, head `"INVALID_INPUT"`
- request 304, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /detail: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 304, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /error: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 304, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_json"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 308, POST /api/internal/projects/{key}/outages as session-elsewhere (writes, test hooks off, part 1 of 4): status: base `400`, head `403`
- request 308, POST /api/internal/projects/{key}/outages as session-elsewhere (writes, test hooks off, part 1 of 4): body /code: base `"QUERY_KEY_UNKNOWN"`, head `"PROJECT_SCOPE"`
- request 308, POST /api/internal/projects/{key}/outages as session-elsewhere (writes, test hooks off, part 1 of 4): body /declared: base `["session"]`, head `(absent)`
- request 308, POST /api/internal/projects/{key}/outages as session-elsewhere (writes, test hooks off, part 1 of 4): body /detail: base `"this route does not declare the query key \"zz_undeclared\"; it declares session"`, head `"this request's credential names project OTHER, and this write resolves to no project that it may write: the target does not exist, or the person the credential acts for is not on its project's list, which the project's owner can change"`
- request 308, POST /api/internal/projects/{key}/outages as session-elsewhere (writes, test hooks off, part 1 of 4): body /error: base `"this route does not declare the query key \"zz_undeclared\"; it declares session"`, head `"this request's credential names project OTHER, and this write resolves to no project that it may write: the target does not exist, or the person the credential acts for is not on its project's list, which the project's owner can change"`
- request 308, POST /api/internal/projects/{key}/outages as session-elsewhere (writes, test hooks off, part 1 of 4): body /key: base `"zz_undeclared"`, head `(absent)`
- request 308, POST /api/internal/projects/{key}/outages as session-elsewhere (writes, test hooks off, part 1 of 4): body /status: base `400`, head `403`
- request 308, POST /api/internal/projects/{key}/outages as session-elsewhere (writes, test hooks off, part 1 of 4): body /title: base `"Bad Request"`, head `"Forbidden"`
- request 308, POST /api/internal/projects/{key}/outages as session-elsewhere (writes, test hooks off, part 1 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#query_key_unknown"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#project_scope"`
- request 310, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /code: base `"INVALID_JSON"`, head `"INVALID_INPUT"`
- request 310, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /detail: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 310, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /error: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 310, POST /api/internal/projects/{key}/outages as daemon (writes, test hooks off, part 1 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_json"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 316, POST /api/internal/projects/{key}/outages as session-other (writes, test hooks off, part 1 of 4): body /code: base `"INVALID_JSON"`, head `"INVALID_INPUT"`
- request 316, POST /api/internal/projects/{key}/outages as session-other (writes, test hooks off, part 1 of 4): body /detail: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 316, POST /api/internal/projects/{key}/outages as session-other (writes, test hooks off, part 1 of 4): body /error: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 316, POST /api/internal/projects/{key}/outages as session-other (writes, test hooks off, part 1 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_json"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 423, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=9054d3b9-be25-4b24-b68f-2799ec7d5697): base `(absent)`, head `inserted`
- request 423, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=9054d3b9-be25-4b24-b68f-2799ec7d5697): base `(absent)`, head `deleted`
- request 423, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): header Vary: base `6 values: Accept-Encoding, Dispatch-Trees, Authorization, Cookie, X-Dispatch-User, X-Goog-IAP-JWT-Assertion`, head `5 values: Accept-Encoding, Dispatch-Trees, Authorization, Cookie, X-Dispatch-User, X-Goog-IAP-JWT-Assertion`
- request 424, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /code: base `"NUL_CHARACTER"`, head `"INVALID_INPUT"`
- request 424, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#nul_character"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 425, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /code: base `"INVALID_UTF8"`, head `"INVALID_INPUT"`
- request 425, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_utf8"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 429, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=71980b4f-152e-4ebd-8509-62dc0615d230): base `(absent)`, head `inserted`
- request 429, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=71980b4f-152e-4ebd-8509-62dc0615d230): base `(absent)`, head `deleted`
- request 429, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): header Vary: base `6 values: Accept-Encoding, Dispatch-Trees, Authorization, Cookie, X-Dispatch-User, X-Goog-IAP-JWT-Assertion`, head `5 values: Accept-Encoding, Dispatch-Trees, Authorization, Cookie, X-Dispatch-User, X-Goog-IAP-JWT-Assertion`
- request 429, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /code: base `"INVALID_QUERY"`, head `"INVALID_INPUT"`
- request 429, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /detail: base `"session is given 2 times; it names one session"`, head `"session is given 2 times; it takes one value"`
- request 429, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /error: base `"session is given 2 times; it names one session"`, head `"session is given 2 times; it takes one value"`
- request 429, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_query"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 434, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=cfff6b43-254a-40b3-8602-bc1f65a86d06): base `updated`, head `(absent)`
- request 434, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=cfff6b43-254a-40b3-8602-bc1f65a86d06): base `(absent)`, head `deleted`
- request 434, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): header Idempotency-Key: base `cfff6b43-254a-40b3-8602-bc1f65a86d06`, head `(absent)`
- request 434, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /code: base `"INVALID_PROJECT"`, head `"INVALID_INPUT"`
- request 434, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /detail: base `"session must be a non-empty session ID or null"`, head `"body: expected required property session to be present"`
- request 434, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /error: base `"session must be a non-empty session ID or null"`, head `"body: expected required property session to be present"`
- request 434, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_project"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 460, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /code: base `"INVALID_JSON"`, head `"INVALID_INPUT"`
- request 460, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /detail: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 460, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /error: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 460, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_json"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 464, PUT /api/internal/projects/{key}/controller as session-elsewhere (writes, test hooks off, part 2 of 4): status: base `400`, head `403`
- request 464, PUT /api/internal/projects/{key}/controller as session-elsewhere (writes, test hooks off, part 2 of 4): body /code: base `"QUERY_KEY_UNKNOWN"`, head `"PROJECT_SCOPE"`
- request 464, PUT /api/internal/projects/{key}/controller as session-elsewhere (writes, test hooks off, part 2 of 4): body /declared: base `["session"]`, head `(absent)`
- request 464, PUT /api/internal/projects/{key}/controller as session-elsewhere (writes, test hooks off, part 2 of 4): body /detail: base `"this route does not declare the query key \"zz_undeclared\"; it declares session"`, head `"this request's credential names project OTHER, and this write resolves to no project that it may write: the target does not exist, or the person the credential acts for is not on its project's list, which the project's owner can change"`
- request 464, PUT /api/internal/projects/{key}/controller as session-elsewhere (writes, test hooks off, part 2 of 4): body /error: base `"this route does not declare the query key \"zz_undeclared\"; it declares session"`, head `"this request's credential names project OTHER, and this write resolves to no project that it may write: the target does not exist, or the person the credential acts for is not on its project's list, which the project's owner can change"`
- request 464, PUT /api/internal/projects/{key}/controller as session-elsewhere (writes, test hooks off, part 2 of 4): body /key: base `"zz_undeclared"`, head `(absent)`
- request 464, PUT /api/internal/projects/{key}/controller as session-elsewhere (writes, test hooks off, part 2 of 4): body /status: base `400`, head `403`
- request 464, PUT /api/internal/projects/{key}/controller as session-elsewhere (writes, test hooks off, part 2 of 4): body /title: base `"Bad Request"`, head `"Forbidden"`
- request 464, PUT /api/internal/projects/{key}/controller as session-elsewhere (writes, test hooks off, part 2 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#query_key_unknown"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#project_scope"`
- request 466, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /code: base `"INVALID_JSON"`, head `"INVALID_INPUT"`
- request 466, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /detail: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 466, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /error: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 466, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_json"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 472, PUT /api/internal/projects/{key}/controller as session-other (writes, test hooks off, part 2 of 4): body /code: base `"INVALID_JSON"`, head `"INVALID_INPUT"`
- request 472, PUT /api/internal/projects/{key}/controller as session-other (writes, test hooks off, part 2 of 4): body /detail: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 472, PUT /api/internal/projects/{key}/controller as session-other (writes, test hooks off, part 2 of 4): body /error: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 472, PUT /api/internal/projects/{key}/controller as session-other (writes, test hooks off, part 2 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_json"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 476, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=4415a330-133a-49e7-b10b-af21d443a3d0): base `updated`, head `(absent)`
- request 476, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=4415a330-133a-49e7-b10b-af21d443a3d0): base `(absent)`, head `deleted`
- request 476, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): header Idempotency-Key: base `4415a330-133a-49e7-b10b-af21d443a3d0`, head `(absent)`
- request 476, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /code: base `"INVALID_PROJECT"`, head `"INVALID_INPUT"`
- request 476, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /detail: base `"session must be a non-empty session ID or null"`, head `"body.session: expected string"`
- request 476, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /error: base `"session must be a non-empty session ID or null"`, head `"body.session: expected string"`
- request 476, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_project"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 477, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=917abf56-da18-424d-9408-2919146c07c4): base `updated`, head `(absent)`
- request 477, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=917abf56-da18-424d-9408-2919146c07c4): base `(absent)`, head `deleted`
- request 477, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): header Idempotency-Key: base `917abf56-da18-424d-9408-2919146c07c4`, head `(absent)`
- request 477, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /code: base `"INVALID_PROJECT"`, head `"INVALID_INPUT"`
- request 477, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /detail: base `"status_session must be a non-empty session ID or null"`, head `"body.status_session: expected string"`
- request 477, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /error: base `"status_session must be a non-empty session ID or null"`, head `"body.status_session: expected string"`
- request 477, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_project"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 478, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=069e583c-74a6-4f37-a231-809eef791a0d): base `updated`, head `(absent)`
- request 478, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): table request_keys (login=alice idempotency_key=069e583c-74a6-4f37-a231-809eef791a0d): base `(absent)`, head `deleted`
- request 478, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): header Idempotency-Key: base `069e583c-74a6-4f37-a231-809eef791a0d`, head `(absent)`
- request 478, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /code: base `"INVALID_PROJECT"`, head `"INVALID_INPUT"`
- request 478, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /detail: base `"invalid controller publication revision"`, head `"body.revision: expected integer"`
- request 478, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /error: base `"invalid controller publication revision"`, head `"body.revision: expected integer"`
- request 478, PUT /api/internal/projects/{key}/controller as cookie (writes, test hooks off, part 2 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_project"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 652, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /code: base `"NUL_CHARACTER"`, head `"INVALID_INPUT"`
- request 652, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#nul_character"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 653, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /code: base `"INVALID_UTF8"`, head `"INVALID_INPUT"`
- request 653, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_utf8"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 657, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /code: base `"INVALID_QUERY"`, head `"INVALID_INPUT"`
- request 657, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /detail: base `"session is given 2 times; it names one session"`, head `"session is given 2 times; it takes one value"`
- request 657, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /error: base `"session is given 2 times; it names one session"`, head `"session is given 2 times; it takes one value"`
- request 657, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_query"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 662, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /code: base `"INVALID_BODY"`, head `"INVALID_INPUT"`
- request 662, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /detail: base `"returned and starting must both be arrays"`, head `"body: expected required property returned to be present"`
- request 662, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /error: base `"returned and starting must both be arrays"`, head `"body: expected required property returned to be present"`
- request 662, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_body"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 663, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /code: base `"INVALID_BODY"`, head `"INVALID_INPUT"`
- request 663, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /detail: base `"returned and starting must both be arrays"`, head `"body: expected required property starting to be present"`
- request 663, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /error: base `"returned and starting must both be arrays"`, head `"body: expected required property starting to be present"`
- request 663, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_body"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 674, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /code: base `"INVALID_JSON"`, head `"INVALID_INPUT"`
- request 674, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /detail: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 674, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /error: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- request 674, POST /api/v2/projects/{key}/delivery-rank as cookie (writes, test hooks off, part 3 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_json"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#invalid_input"`
- request 678, POST /api/v2/projects/{key}/delivery-rank as session-elsewhere (writes, test hooks off, part 3 of 4): status: base `400`, head `403`
- request 678, POST /api/v2/projects/{key}/delivery-rank as session-elsewhere (writes, test hooks off, part 3 of 4): body /code: base `"QUERY_KEY_UNKNOWN"`, head `"PROJECT_SCOPE"`
- request 678, POST /api/v2/projects/{key}/delivery-rank as session-elsewhere (writes, test hooks off, part 3 of 4): body /declared: base `["session"]`, head `(absent)`
- request 678, POST /api/v2/projects/{key}/delivery-rank as session-elsewhere (writes, test hooks off, part 3 of 4): body /detail: base `"this route does not declare the query key \"zz_undeclared\"; it declares session"`, head `"this request's credential names project OTHER, and this write resolves to no project that it may write: the target does not exist, or the person the credential acts for is not on its project's list, which the project's owner can change"`
- request 678, POST /api/v2/projects/{key}/delivery-rank as session-elsewhere (writes, test hooks off, part 3 of 4): body /error: base `"this route does not declare the query key \"zz_undeclared\"; it declares session"`, head `"this request's credential names project OTHER, and this write resolves to no project that it may write: the target does not exist, or the person the credential acts for is not on its project's list, which the project's owner can change"`
- request 678, POST /api/v2/projects/{key}/delivery-rank as session-elsewhere (writes, test hooks off, part 3 of 4): body /key: base `"zz_undeclared"`, head `(absent)`
- request 678, POST /api/v2/projects/{key}/delivery-rank as session-elsewhere (writes, test hooks off, part 3 of 4): body /status: base `400`, head `403`
- request 678, POST /api/v2/projects/{key}/delivery-rank as session-elsewhere (writes, test hooks off, part 3 of 4): body /title: base `"Bad Request"`, head `"Forbidden"`
- request 678, POST /api/v2/projects/{key}/delivery-rank as session-elsewhere (writes, test hooks off, part 3 of 4): body /type: base `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#query_key_unknown"`, head `"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#project_scope"`
- request 682, POST /api/v2/projects/{key}/delivery-rank as session-other (writes, test hooks off, part 3 of 4): body /code: base `"INVALID_JSON"`, head `"INVALID_INPUT"`
- request 682, POST /api/v2/projects/{key}/delivery-rank as session-other (writes, test hooks off, part 3 of 4): body /detail: base `"invalid JSON body: unexpected EOF"`, head `"body: unexpected EOF after offset 2"`
- … and 33 more, in report.json

## Rows written another number of times, or in other steps, by one transaction or by the search index's batches (0)


## What each world was sent (14)

- reads, test hooks off: 109 lines recorded, 109 sent to the base and 109 to the head
- writes, test hooks off, part 1 of 4: 269 lines recorded, 269 sent to the base and 269 to the head
- writes, test hooks off, part 2 of 4: 220 lines recorded, 220 sent to the base and 220 to the head
- writes, test hooks off, part 3 of 4: 211 lines recorded, 211 sent to the base and 211 to the head
- writes, test hooks off, part 4 of 4: 151 lines recorded, 151 sent to the base and 151 to the head
- reads, test hooks on: nothing recorded, so nothing sent
- writes, test hooks on: nothing recorded, so nothing sent
- reads, test hooks off, issue-create scope on: nothing recorded, so nothing sent
- writes, test hooks off, issue-create scope on: 35 lines recorded, 35 sent to the base and 35 to the head
- reads, test hooks off, projects public: 55 lines recorded, 55 sent to the base and 55 to the head
- writes, test hooks off, projects public, part 1 of 4: 95 lines recorded, 95 sent to the base and 95 to the head
- writes, test hooks off, projects public, part 2 of 4: 82 lines recorded, 82 sent to the base and 82 to the head
- writes, test hooks off, projects public, part 3 of 4: 102 lines recorded, 102 sent to the base and 102 to the head
- writes, test hooks off, projects public, part 4 of 4: 53 lines recorded, 53 sent to the base and 53 to the head

## Routes, and drives of a route, sent nothing (0)


## Drives sent to both sides whose answer shows nothing of what they are for (8)

- POST /api/v2/projects/{key}/legion-outages step within a run: the write is refused with 403 to the person whose run it is, so nothing it leaves names the run (on writes, test hooks off, part 1 of 4)
- PUT /api/v2/projects/{key}/legion/fence step within a run: the write is refused with 403 to the person whose run it is, so nothing it leaves names the run (on writes, test hooks off, part 1 of 4)
- POST /api/internal/projects/{key}/outages step within a run: the write is refused with 403 to the person whose run it is, so nothing it leaves names the run (on writes, test hooks off, part 3 of 4)
- PUT /api/internal/projects/{key}/fence step within a run: the write is refused with 403 to the person whose run it is, so nothing it leaves names the run (on writes, test hooks off, part 3 of 4)
- POST /api/v2/projects/{key}/legion-outages step within a run: the write is refused with 403 to the person whose run it is, so nothing it leaves names the run (on writes, test hooks off, projects public, part 1 of 4)
- PUT /api/v2/projects/{key}/legion/fence step within a run: the write is refused with 403 to the person whose run it is, so nothing it leaves names the run (on writes, test hooks off, projects public, part 1 of 4)
- POST /api/internal/projects/{key}/outages step within a run: the write is refused with 403 to the person whose run it is, so nothing it leaves names the run (on writes, test hooks off, projects public, part 3 of 4)
- PUT /api/internal/projects/{key}/fence step within a run: the write is refused with 403 to the person whose run it is, so nothing it leaves names the run (on writes, test hooks off, projects public, part 3 of 4)


## Requests by kind

| Kind | Requests | Routes | Setup requests before them |
|---|---|---|---|
| ?session= | 18 | 9 | 14 |
| a body member's odd value | 46 | 7 | 14 |
| a body past its limit | 7 | 7 | 2 |
| a body that names another writer than its token's session | 4 | 2 | 0 |
| a credential the caller record holds no answer to | 108 | 9 | 5 |
| a missing record | 11 | 9 | 0 |
| a query value no column stores | 18 | 9 | 0 |
| a refusal the route declares | 5 | 2 | 6 |
| a refused body | 14 | 7 | 0 |
| a repeated query key | 9 | 9 | 7 |
| a request header the handler reads | 29 | 9 | 15 |
| a request two layers refuse | 58 | 9 | 13 |
| a required member missing | 12 | 7 | 7 |
| a text past its cap | 2 | 2 | 0 |
| a tour step | 18 | 7 | 32 |
| a write guarded by what was just read | 2 | 1 | 7 |
| an Idempotency-Key of no form a route takes | 6 | 6 | 6 |
| an optional query key absent, present or empty | 9 | 9 | 0 |
| an unknown body member | 13 | 7 | 4 |
| an unknown query key | 9 | 9 | 1 |
| the same Idempotency-Key twice | 12 | 6 | 6 |
| the same Idempotency-Key with another body | 6 | 6 | 0 |
| the valid request as each caller | 510 | 9 | 92 |

A route's valid request goes as each caller. A changed request, one of a kind that the run makes of the route's declaration or a guarded write, goes as one accepted caller of the route alone, but where its case is another caller. The list of requests by route at the end names the callers that sent each route's changed requests.

## Kinds of request a route was not sent (34)

- a body member's odd value: it declares no member of a JSON body: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation
- a body past its limit: it takes no body: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation
- a body that names another writer than its token's session: it declares no actor in a JSON body: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 2 more, in report.json
- a malformed query: the shared decoder reads its query, and an unknown key is the query it refuses: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a past-time read: it answers no as_of: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a read that matches no item: a write reads no list: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/internal/projects/{key}/fence and 2 more, in report.json
- a read that matches no item: it declares no query key but session: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation
- a refusal the route declares (a closed issue): its path names no issue and no record of one: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a refusal the route declares (a deleted comment or message): its path names no comment or message: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a refusal the route declares (a deleted document): its path names no document of an issue or a project: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a refusal the route declares (a document holding an element of a newer build): its path names no document of an issue or a project: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a refusal the route declares (a document outside the schema): its path names no document of an issue or a project: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a refusal the route declares (a document whose history does not load): its path names no document of an issue or a project: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a refusal the route declares (a file that is no document): its path names no document of an issue or a project: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a refusal the route declares (an answered ask): its path names no ask: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a refusal the route declares (an id that two records begin with): its path names no document, ask, comment or message by its id: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a refused body: it takes no body: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation
- a request header the handler reads (Authorization): its answer varies on the header, and the run holds no value to send of it: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a request header the handler reads (Cookie): its answer varies on the header, and the run holds no value to send of it: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a request header the handler reads (X-Dispatch-User): its answer varies on the header, and the run holds no value to send of it: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a request header the handler reads (X-Goog-Iap-Jwt-Assertion): its answer varies on the header, and the run holds no value to send of it: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a request two layers refuse (a refused body): it takes no body: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation
- a request two layers refuse (a refused body with an Idempotency-Key): it takes no Idempotency-Key: POST /api/v2/projects/{key}/delivery-rank
- a required member missing: it declares no required member or query key that the valid request holds: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation
- a sort: it declares no sort: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- a text past its cap: its valid body holds no text: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/v2/projects/{key}/delivery-rank, PUT /api/internal/projects/{key}/controller, PUT /api/internal/projects/{key}/fence and 2 more, in report.json
- a write guarded by what was just read: a read writes nothing: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation
- a write guarded by what was just read: it declares no member that names a state its caller read: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/fence, PUT /api/v2/projects/{key}/legion/fence
- a write guarded by what was just read (revision): a gap: the recorder has no read of what it names: PUT /api/internal/projects/{key}/controller
- an Idempotency-Key of no form a route takes: it takes no Idempotency-Key: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/v2/projects/{key}/delivery-rank
- an unknown body member: it takes no body: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation
- text read before its document was deleted: it declares no delete_count, so it stores no text a caller read: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- the same Idempotency-Key twice: it takes no Idempotency-Key: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/v2/projects/{key}/delivery-rank
- the same Idempotency-Key with another body: it takes no Idempotency-Key: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/v2/projects/{key}/delivery-rank

## Refusals a route declares and the run holds no request for: a gap, which a pull request shows in another way (19)

- 400 CAP_EXCEEDED: the run holds no request for it: POST /api/v2/projects/{key}/delivery-rank
- 400 EPOCH_INPUT: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/v2/projects/{key}/controller
- 400 INVALID_MARKDOWN: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 400 INVALID_PROJECT: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 400 INVALID_REPOSITORY: the run holds no request for it: GET /api/internal/repositories/{owner}/{repo}
- 403 ISSUE_CREATE_SCOPE_REQUIRED: the run holds no request for it: POST /api/internal/projects/{key}/outages
- 403 STATUS_WRITE_NOT_PERMITTED: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 404 NOT_FOUND: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 409 DOCUMENT_UNLOADABLE: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 409 DOC_NEWER_CONTENT: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 409 DOC_SCHEMA: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 409 EPOCH_NOT_RAISED: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/v2/projects/{key}/controller
- 409 ISSUE_CHECKS_NOT_PASSING: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 409 ISSUE_CLOSED: the run holds no request for it: POST /api/internal/projects/{key}/outages
- 409 ISSUE_CLOSE_BASIS_CHANGED: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 409 PARENT_STATUS_CONFLICT: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 409 ParentStatusConflictBody: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 409 STALE_EPOCH: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/v2/projects/{key}/controller
- 429 EDIT_QUEUE_FULL: the run holds no request for it: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/v2/projects/{key}/controller

## Refusals a route declares and no request can get, or the request sent for it did not (24)

- 400 REQUEST_BODY_UNREADABLE: a broken connection: the body ends before its length: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/internal/projects/{key}/fence and 2 more, in report.json
- 409 KEY_COMMITTED: a server fault: it stopped after the write and before it kept the answer: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/internal/projects/{key}/fence, PUT /api/v2/projects/{key}/controller and 1 more, in report.json
- 409 KEY_IN_FLIGHT: a race: the first request of the key is still running: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/internal/projects/{key}/fence, PUT /api/v2/projects/{key}/controller and 1 more, in report.json
- 409 PARENT_CONTENDED: a race: another request changes the record while this one runs: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 429 BROKER_TOKEN_RATE_LIMITED: an outside service: the token broker refuses the server's rate: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- 500 IDENTITY_ERROR: a server fault: the identity store fails: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- 500 INTERNAL: a server fault or an outside service that fails, by its status: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- 502 GITHUB_UNREADABLE: a server fault or an outside service that fails, by its status: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation
- 503 BROKER_UNAVAILABLE: an outside service: the token broker does not answer: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- 503 DOC_SERVICE_UNAVAILABLE: a server fault or an outside service that fails, by its status: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 503 ErrorBody: a server fault or an outside service that fails, by its status: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 503 FENCE_BUSY: a server fault or an outside service that fails, by its status: PUT /api/internal/projects/{key}/fence, PUT /api/v2/projects/{key}/legion/fence
- 503 FENCE_NOT_CHECKED: a server fault or an outside service that fails, by its status: PUT /api/internal/projects/{key}/fence, PUT /api/v2/projects/{key}/legion/fence
- 503 GITHUB_APP_UNCONFIGURED: a server fault or an outside service that fails, by its status: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation
- 503 ISSUE_CHECKS_CHANGED: a server fault or an outside service that fails, by its status: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 503 ISSUE_CHECKS_UNREADABLE: a server fault or an outside service that fails, by its status: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 503 OIDC_ISSUER_UNAVAILABLE: an outside service: the token issuer does not answer: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- 503 OUTAGE_NOT_READY: a server fault or an outside service that fails, by its status: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- 503 PROOF_STORE_UNAVAILABLE: a server fault: the proof store fails: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- 503 REQUEST_BODIES_BUSY: a server fault or an outside service that fails, by its status: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/internal/projects/{key}/fence and 2 more, in report.json
- 503 REQUEST_TIMEOUT: a server fault or an outside service that fails, by its status: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation
- 503 SIGNIN_UNAVAILABLE: an outside service: the sign-in issuer does not answer: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- 503 TRANSACTION_TIMEOUT: a server fault or an outside service that fails, by its status: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- 503 WRITE_CONFLICT: a server fault or an outside service that fails, by its status: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/internal/projects/{key}/fence and 2 more, in report.json


## Writes guarded by what was just read (1)

A gap: guards that no accepted write names, though the value was just read (0):


A finding: guards whose stale value the base accepts, so they stop no lost write there (1):

- `revision` on PUT /api/v2/projects/{key}/controller: the base answered 200

No request was built from a mix: the run was given no --plan.

## Tables no request changed (0)



## Tables with no private-project row (3)

- core_outage_effects: its rows reach no project
- core_outage_items: its rows reach no project
- legion_fences: no row in a private project on the base or the head before the requests, from the seed or a Setup

## Values left out of the comparison (but for a trace header and a table, whether each side holds one, how many times and as which JSON kind is compared) (2)

- the moment the outbox relay published the envelope, which it does on its own schedule after the write commits, so it can fall at the end of one request on one side and at the start of the next on the other.
  - published outbox /*/issued_at, 461 times: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
- the server's clock at the answer.
  - header Date, 1157 times: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json

## Values matched rather than held equal (17)

- a Content-Length: the two differ by as many bytes as the two bodies do, or one side states none, since only the other's body fits in the server's write buffer of 2048 bytes.
  - header Content-Length, 108 times: GET /api/internal/repositories/{owner}/{repo}, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller and 3 more, in report.json
- a generated id: a UUID, a token <prefix>_<20 or more characters> or 32 or more hex digits is matched, with one of the same form, through one map from the base's value to the head's, learned where it first appears; a value both sides name alike pairs with itself.
  - body /id, 14 times: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/internal/projects/{key}/fence and 2 more, in report.json
  - published outbox /*/payload, 79 times: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
- a time past the run: the two lie as far apart as the sides ran the request that made it, give or take the time each spent on it, or, to the millisecond, as two times that both sides made at one request before; a pair matched once is matched again.
  - body /ends_at, 14 times: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages, PUT /api/internal/projects/{key}/controller, PUT /api/internal/projects/{key}/fence and 2 more, in report.json
- a time within the run: each side made it within the same request and its settle, or after the same request and before the next, or at its boot.
  - body /created_at, 224 times: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
  - body /raised_at, 24 times: PUT /api/internal/projects/{key}/fence, PUT /api/v2/projects/{key}/legion/fence
  - body /read_at, 30 times: POST /api/v2/projects/{key}/delivery-rank
  - body /written_at, 50 times: PUT /api/internal/projects/{key}/controller, PUT /api/v2/projects/{key}/controller
  - published outbox /*/payload, 332 times: GET /api/internal/repositories/{owner}/{repo}, GET /api/v2/repositories/{owner}/{repo}/app-installation, POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages and 4 more, in report.json
  - table core_outage_effects column applied_at, 40 times: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
  - table core_outage_items column closed_at, 1 time: POST /api/v2/projects/{key}/legion-outages
  - table core_outage_items column opened_at, 39 times: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/legion-outages
  - table legion_fences column raised_at, 22 times: PUT /api/internal/projects/{key}/fence, PUT /api/v2/projects/{key}/legion/fence
  - table project_controllers column written_at, 43 times: PUT /api/internal/projects/{key}/controller, PUT /api/v2/projects/{key}/controller
- an ETag that digests its body: on both sides it is the digest of the body beside it, and the two bodies are compared by their members.
  - header Etag, 2 times: PUT /api/v2/projects/{key}/controller
- how many batches of the search index wrote a row: a batch, which is a transaction that takes rows off search_items_queue, takes what the queue holds when it starts, so the items of one request go in one batch or in several. The row is compared as the last batch left it, and every write that another transaction made of it as a write of any table is.
  - table search_word_counts, 150 times: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages; at the requests 267, 270, 599, 798, 843, 846, 1119, 1124, 1228, 1318, 1360
  - table search_word_projects, 22 times: POST /api/internal/projects/{key}/outages, POST /api/v2/projects/{key}/delivery-rank, POST /api/v2/projects/{key}/legion-outages; at the requests 267, 270, 599, 798, 843, 846, 1119, 1124, 1228, 1318, 1360

## What the run does to both sides (4)

- the generated ids of one line sort alike: both sides make the ids of one line of the stream so that they sort alike (sidebyside.LineIDs), and not in the order they were made: so what a server puts in the order of its ids is compared as it lies
- a search chooses among items that score alike from one order: the search index takes those of equal score by where a row lies in search_items: before each search the run rewrites each side's search_items in the order its items were written
- a time that a drive read from the recorder's clock, and a deadline that a replayed row stores, are moved to the run's: both sides get the same moment, as far from the request or the write as the drive meant it
- the databases run no JIT: the run turns it off on both sides' databases, since its compilation adds time and changes no answer

## Background work not covered (7)

- POST /api/internal/projects/{key}/outages: leaves work owed in artifact_version_pass_owed, backlink_pending, refs_grammar_owed, search_term_queue after the settle
- POST /api/v2/projects/{key}/delivery-rank: leaves work owed in backlink_pending, search_term_queue, task_progress_owed after the settle
- POST /api/v2/projects/{key}/legion-outages: leaves work owed in artifact_version_pass_owed, backlink_pending, refs_grammar_owed, search_term_queue after the settle
- PUT /api/internal/projects/{key}/controller: leaves work owed in backlink_pending after the settle
- PUT /api/internal/projects/{key}/fence: leaves work owed in backlink_pending after the settle
- PUT /api/v2/projects/{key}/controller: leaves work owed in backlink_pending after the settle
- PUT /api/v2/projects/{key}/legion/fence: leaves work owed in backlink_pending after the settle

## Store writes replayed, not served (18)

- GET /api/internal/repositories/{owner}/{repo}: its Setup wrote session_projects through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- GET /api/v2/repositories/{owner}/{repo}/app-installation: its Setup wrote agent_tokens, session_projects through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- POST /api/internal/projects/{key}/outages: its Setup wrote access_losses, delivery_rank_order_wakes, delivery_rank_project_revisions, event_delivery_queue, event_delivery_state, event_recipients_written, events, project_access_changes, project_privacy_preparations, projects, question_project_revisions, session_projects through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- POST /api/internal/projects/{key}/outages step within a run: its Setup wrote going_requests, graph_nodes through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- POST /api/v2/projects/{key}/delivery-rank: its Setup wrote access_losses, agent_tokens, delivery_rank_order_wakes, delivery_rank_project_revisions, embeddings, event_delivery_queue, event_delivery_state, event_recipients_written, events, issue_folds, issue_list_times, issue_resolved, issues, issues_never_appended, project_access_changes, project_privacy_preparations, projects, question_project_revisions, search_coverage_deltas, search_coverage_issues, search_items_queue, search_term_queue, search_upkeep_marks, search_upkeep_window_slots, session_projects, task_progress_owed through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- POST /api/v2/projects/{key}/delivery-rank step within a run: its Setup wrote embeddings, going_requests, graph_nodes, issue_folds, issue_list_times, issue_resolved, issues, issues_never_appended, search_coverage_deltas, search_coverage_issues, search_items_queue, search_term_queue, search_upkeep_marks, search_upkeep_window_slots, task_progress_owed through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- POST /api/v2/projects/{key}/legion-outages: its Setup wrote access_losses, agent_tokens, delivery_rank_order_wakes, delivery_rank_project_revisions, event_delivery_queue, event_delivery_state, event_recipients_written, events, project_access_changes, project_privacy_preparations, projects, question_project_revisions through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- POST /api/v2/projects/{key}/legion-outages step within a run: its Setup wrote going_requests, graph_nodes through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- PUT /api/internal/projects/{key}/controller: its Setup wrote access_losses, agent_tokens, delivery_rank_order_wakes, delivery_rank_project_revisions, event_delivery_queue, event_delivery_state, event_recipients_written, events, project_access_changes, project_controllers, project_privacy_preparations, projects, question_project_revisions through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- PUT /api/internal/projects/{key}/controller step within a run: its Setup wrote going_requests, graph_nodes, project_controllers through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- PUT /api/internal/projects/{key}/fence: its Setup wrote access_losses, delivery_rank_order_wakes, delivery_rank_project_revisions, event_delivery_queue, event_delivery_state, event_recipients_written, events, project_access_changes, project_privacy_preparations, projects, question_project_revisions through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- PUT /api/internal/projects/{key}/fence step within a run: its Setup wrote going_requests, graph_nodes through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- PUT /api/v2/projects/{key}/controller: its Setup wrote access_losses, agent_tokens, delivery_rank_order_wakes, delivery_rank_project_revisions, event_delivery_queue, event_delivery_state, event_recipients_written, events, project_access_changes, project_controllers, project_privacy_preparations, projects, question_project_revisions through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- PUT /api/v2/projects/{key}/controller step clear by a person: its Setup wrote project_controllers through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- PUT /api/v2/projects/{key}/controller step clear by a person, within a run: its Setup wrote going_requests, graph_nodes, project_controllers through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- PUT /api/v2/projects/{key}/controller step clear of a published controller: its Setup wrote project_controllers through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- PUT /api/v2/projects/{key}/legion/fence: its Setup wrote access_losses, delivery_rank_order_wakes, delivery_rank_project_revisions, event_delivery_queue, event_delivery_state, event_recipients_written, events, project_access_changes, project_privacy_preparations, projects, question_project_revisions through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped
- PUT /api/v2/projects/{key}/legion/fence step within a run: its Setup wrote going_requests, graph_nodes through the store, outside a request; the run wrote those rows on each side, so their comparison shows only that each side's ids were mapped

## Not covered (16)

- cmd/dispatch's wiring: the servers compared are each commit's API test binary as its caller worlds serve it, since the caller record needs the cookie, the Identity-Aware Proxy and the header sign-in on one server and envoy-dispatch takes one (DISPATCH_IDENTITY); envoy-dispatch's settings, its NATS and its outside services are not built or compared
- what a build without the test hooks holds in their place: both servers are built with the tag testhooks, as the worlds and the tour need, so a file that only a deployed server compiles (//go:build !testhooks) is on no side
- the wire to Envoy's listener: each side's server calls a fake listener of its own, and what it received is not compared; the rows each delivery is recorded in are
- a call to GitHub: both sides call the recorder's one GitHub fake, and what each asked it is not compared; the answers and the rows that follow from its answers are
- a web push: the run reads no push a server sends to a device
- an embedding: the caller worlds' servers have no embedder
- what a drive's Setup left outside the database: the run sets on each side only the states sidebyside.State names (the listener's topics, the secrets broker's answers, a session's history, a keyed body being received, a closed document room, the merge window's repositories); both sides call the recorder's one GitHub, OAuth, token broker, sign-in and model fakes, which answer as the last drive of the world left them
- the compaction of a document's updates: its queue folds them on a timer, minutes after they were written, and a document's room folds them as it closes, a minute after its last use, whatever is being served then: so the worlds' servers run no queue, and close a room only where a drive has them close it
- what requests that overlap do to each other: the run sends a request once the one before it has settled, so two writers of one row, or an answer that arrives while a background call still waits for it, are not sent: only a test of the API that sends both at once shows those
- what a request leaves behind that fails partway: the run adds no failed statement and no failed outside call to what the drives hold, so a write that now commits a part of itself before a later step fails would not show: only a test of the API that makes the step fail shows it
- a change in the order in which a transaction takes its locks: the run sees the rows that a transaction leaves and not what it waits for, and it sends no two requests to a side at once, so two transactions that now wait for each other would not show
- a write that leaves its row as it was, and which transaction makes a write: the change log holds a row only where a statement changed it, and each row is compared as a transaction left it, whatever else that transaction wrote; the run holds one pair together, a save and the mark of its settlement
- an edit sent over a document's socket: the run opens each socket a drive opens and compares its handshake, and sends no message over it, so an edit only the editor makes there, such as taking an open question block out of a document and putting it back, is not compared
- what Go's HTTP client changes in an answer, or keeps apart from its headers: the run compares the headers as the client gives them: a trailer and the Transfer-Encoding are in none of them, and a Cache-Control that the client adds beside a lone Pragma: no-cache reads as the server's own
- what the servers publish at their boot: the run reads it so that it is charged to no request, and compares none of it; the rows that a boot writes are compared
- what a part of the server does that no world turns on: each world's server is built with these fields of the server's Deps unset, on both sides: AllowOmittedArchitectSession, AnswerModel, Answerer, AskCompare, BuildCommit, CIEvidence, CIRecords, ChangeWriter, CheckStatesCurrentHeadExpiry, ConflictWorker, DashboardAssets, DashboardEntry, Decider, DeployRecorderOrigin, DeployRecorderRows, DispatchChecks, EmbedKeepWarmIdentity, Embedder, Files, ForwardMergeManualResults, GoingRunEvents, HedgeEmbedder, InvocationsDeclared, LargeFileStorage, MeaningSlots, MeaningVectorArms, NewIssueLabel, NewIssueSession, Notices, OutageIssueProjects, ParentStatusRule, PodView, PrivateSwitch, ProcessRoles, PushEndpointOrigins, PushFormerOrigins, ResultsGitHub, RoleSender, RolesAtService, SearchAddedIssues, SearchLiveMean, SearchOneKeywordList, SearchOneListRestricted, SearchReranking, SessionCopyForm, SessionMoveLegacy, Shares, SpecForm, StagedCI, Telemetry, WhoamiOrigins

## Requests by route, with the base's answers by status class, and by kind (9 routes)

- GET /api/internal/repositories/{owner}/{repo} (2xx 48, 3xx 1, 4xx 32): ?session= 2; a credential the caller record holds no answer to 12; a missing record 2; a query value no column stores 2; a repeated query key 1; a request header the handler reads 4 (Accept-Encoding: gzip; Dispatch-Trees: 1; If-None-Match, matching; If-None-Match, stale); a request two layers refuse 2; an optional query key absent, present or empty 1; an unknown query key 1; the valid request as each caller 54; the changed ones as cookie 12, read-only 1, session-elsewhere 1, session-own 1
- GET /api/v2/repositories/{owner}/{repo}/app-installation (2xx 48, 3xx 1, 4xx 33): ?session= 2; a credential the caller record holds no answer to 12; a missing record 2; a query value no column stores 2; a refusal the route declares 1; a repeated query key 1; a request header the handler reads 4 (Accept-Encoding: gzip; Dispatch-Trees: 1; If-None-Match, matching; If-None-Match, stale); a request two layers refuse 2; an optional query key absent, present or empty 1; an unknown query key 1; the valid request as each caller 54; the changed ones as cookie 12, read-only 1, session-elsewhere 1, session-own 1
- POST /api/internal/projects/{key}/outages (2xx 20, 4xx 95): ?session= 2; a body member's odd value 16; a body past its limit 1; a credential the caller record holds no answer to 12; a missing record 1; a query value no column stores 2; a refused body 2; a repeated query key 1; a request header the handler reads 3 (Accept-Encoding: gzip; Dispatch-Going-Run: 00000000-0000-4000-8000-00000000dead; Dispatch-Trees: 1); a request two layers refuse 8; a required member missing 3; a text past its cap 1; a tour step 2; an Idempotency-Key of no form a route takes 1; an optional query key absent, present or empty 1; an unknown body member 1; an unknown query key 1; the same Idempotency-Key twice 2; the same Idempotency-Key with another body 1; the valid request as each caller 54; the changed ones as daemon 41, session-elsewhere 2, outsider 1, read-only 1, session-other 1, session-own 1
- POST /api/v2/projects/{key}/delivery-rank (2xx 30, 4xx 65): ?session= 2; a body member's odd value 4; a body past its limit 1; a credential the caller record holds no answer to 12; a missing record 1; a query value no column stores 2; a refused body 2; a repeated query key 1; a request header the handler reads 3 (Accept-Encoding: gzip; Dispatch-Going-Run: 00000000-0000-4000-8000-00000000dead; Dispatch-Trees: 1); a request two layers refuse 6; a required member missing 2; a tour step 2; an optional query key absent, present or empty 1; an unknown body member 1; an unknown query key 1; the valid request as each caller 54; the changed ones as cookie 21, session-elsewhere 2, outsider 1, read-only 1, session-other 1, session-own 1
- POST /api/v2/projects/{key}/legion-outages (2xx 20, 4xx 125): ?session= 2; a body member's odd value 16; a body past its limit 1; a credential the caller record holds no answer to 12; a missing record 1; a query value no column stores 2; a refusal the route declares 4; a refused body 2; a repeated query key 1; a request header the handler reads 3 (Accept-Encoding: gzip; Dispatch-Going-Run: 00000000-0000-4000-8000-00000000dead; Dispatch-Trees: 1); a request two layers refuse 8; a required member missing 3; a text past its cap 1; a tour step 2; an Idempotency-Key of no form a route takes 1; an optional query key absent, present or empty 1; an unknown body member 1; an unknown query key 1; the same Idempotency-Key twice 2; the same Idempotency-Key with another body 1; the valid request as each caller 80; the changed ones as daemon 41, session-elsewhere 2, outsider 1, read-only 1, session-other 1, session-own 1
- PUT /api/internal/projects/{key}/controller (2xx 21, 4xx 84): ?session= 2; a body member's odd value 4; a body past its limit 1; a body that names another writer than its token's session 2; a credential the caller record holds no answer to 12; a missing record 1; a query value no column stores 2; a refused body 2; a repeated query key 1; a request header the handler reads 3 (Accept-Encoding: gzip; Dispatch-Going-Run: 00000000-0000-4000-8000-00000000dead; Dispatch-Trees: 1); a request two layers refuse 8; a required member missing 1; a tour step 2; an Idempotency-Key of no form a route takes 1; an optional query key absent, present or empty 1; an unknown body member 4; an unknown query key 1; the same Idempotency-Key twice 2; the same Idempotency-Key with another body 1; the valid request as each caller 54; the changed ones as cookie 29, session-own 3, session-elsewhere 2, outsider 1, read-only 1, session-other 1
- PUT /api/internal/projects/{key}/fence (2xx 12, 4xx 85): ?session= 2; a body member's odd value 1; a body past its limit 1; a credential the caller record holds no answer to 12; a missing record 1; a query value no column stores 2; a refused body 2; a repeated query key 1; a request header the handler reads 3 (Accept-Encoding: gzip; Dispatch-Going-Run: 00000000-0000-4000-8000-00000000dead; Dispatch-Trees: 1); a request two layers refuse 8; a required member missing 1; a tour step 2; an Idempotency-Key of no form a route takes 1; an optional query key absent, present or empty 1; an unknown body member 1; an unknown query key 1; the same Idempotency-Key twice 2; the same Idempotency-Key with another body 1; the valid request as each caller 54; the changed ones as daemon 23, session-elsewhere 2, outsider 1, read-only 1, session-other 1, session-own 1
- PUT /api/v2/projects/{key}/controller (2xx 25, 4xx 84): ?session= 2; a body member's odd value 4; a body past its limit 1; a body that names another writer than its token's session 2; a credential the caller record holds no answer to 12; a missing record 1; a query value no column stores 2; a refused body 2; a repeated query key 1; a request header the handler reads 3 (Accept-Encoding: gzip; Dispatch-Going-Run: 00000000-0000-4000-8000-00000000dead; Dispatch-Trees: 1); a request two layers refuse 8; a required member missing 1; a tour step 6; a write guarded by what was just read 2; an Idempotency-Key of no form a route takes 1; an optional query key absent, present or empty 1; an unknown body member 4; an unknown query key 1; the same Idempotency-Key twice 2; the same Idempotency-Key with another body 1; the valid request as each caller 52; the changed ones as cookie 29, session-own 3, daemon 2, session-elsewhere 2, outsider 1, read-only 1, session-other 1
- PUT /api/v2/projects/{key}/legion/fence (2xx 12, 4xx 85): ?session= 2; a body member's odd value 1; a body past its limit 1; a credential the caller record holds no answer to 12; a missing record 1; a query value no column stores 2; a refused body 2; a repeated query key 1; a request header the handler reads 3 (Accept-Encoding: gzip; Dispatch-Going-Run: 00000000-0000-4000-8000-00000000dead; Dispatch-Trees: 1); a request two layers refuse 8; a required member missing 1; a tour step 2; an Idempotency-Key of no form a route takes 1; an optional query key absent, present or empty 1; an unknown body member 1; an unknown query key 1; the same Idempotency-Key twice 2; the same Idempotency-Key with another body 1; the valid request as each caller 54; the changed ones as daemon 23, session-elsewhere 2, outsider 1, read-only 1, session-other 1, session-own 1
