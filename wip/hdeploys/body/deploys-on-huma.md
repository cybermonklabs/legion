**Outcome:** a change to a deploy route of Dispatch is made in one place: what `GET` and `POST /api/v2/deploys` take, answer and refuse is one Go declaration each, and a caller gets the answer it got before.

**Why:** every `/api/v2` route moves to Huma operations (INFRA-10462), so that the server, its published document and a typed Go client come from one declaration. Before, each of these two routes had a row, a query type and a handler that wrote the response by hand.

**Change:**

- `packages/envoy/dispatchops/deploys` declares the two operations, each with one input and one answer. `deploys.List.Call` and `deploys.Create.Call` are the typed client of both.
- The handlers in `api/delivery/deploy_operations.go` take the input and return the answer. What decides a deploy, `recordDeploy` and `deploysIn`, is as it was.
- Both stay at their served addresses, so the decoder of `/api/v2` still reads the request there, with the same refusals.
- The refusal of a token that may only record deploys lists its routes by path and method. The list had followed the order in which the server holds the routes, and a route of a module comes after the others there. So the sentence stays as it was.

No migration, no setting, and no other route changes. `GET /deploys` still pages by `limit` and `offset`, and answers no `next`.

**Proven by:** @PROVEN@

**Not proven:** @NOTPROVEN@

## Contract change census

@DOC@ The same requests get the same answers, so no caller changes:

|Caller|What it sends|Change|
|---|---|---|
|The `dispatch` command, `packages/envoy-client`: `dispatch deploy` and `dispatch deploys`|`POST /api/v2/deploys`; `GET` with `repo`, `limit=200` and `offset`|None|
|agent-infra, `legion/experiment/dispatchapi.py`|`GET /api/v2/deploys?repo=…`, by pages|None|
|The tool `dispatch_deploy` of a going run, `internal/dispatch/goingtools`|`POST /api/v2/deploys`|None|
|`GET /api/v1/deploys`|A route of its own, which reads through the same `deploysIn`|None|

No workflow of this repository posts a deploy: searched for `v2/deploys` and `dispatch deploy` in `.github`, `scripts`, `tools`, `packages` and `docs`.

## Verification

|Check|Run|Result|
|---|---|---|
@RUNS@

**Checks:** `dispatch results --issue INFRA-10462`, at head `@HEAD@`.
