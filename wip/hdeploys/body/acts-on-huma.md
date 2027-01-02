**Outcome:** a change to the list of a priority's acts is made in one place: what `GET /api/v2/priorities/{id}/acts` takes, answers and refuses is one Go declaration, and a reader gets the answer it got before.

**Why:** every `/api/v2` route moves to Huma operations (INFRA-10462), so that the server, its published document and a typed Go client come from one declaration. This one was left in the old form when the other four operations of the priorities moved.

**Change:**

- `priorities.ListActs` in `packages/envoy/dispatchops/priorities` declares the operation, beside the other four, with one input and one answer. `priorities.ListActs.Call` is its typed client.
- The handler takes the input and returns the page. The acts come from `priorityActsOf`, the one reader that `GET /api/v1/priorities/{id}/history` uses too.
- The route stays at its served address, so the decoder of `/api/v2` still reads the request there, with the same refusals.
- `limit` stays 1 to 200 with 50 as the default, and `limit=0` is still refused.

No migration, no setting, and no other route changes. The list still pages by `limit` and `offset`, and answers no `next`.

**Proven by:** @PROVEN@

**Not proven:** @NOTPROVEN@

## Contract change census

@DOC@ The same requests get the same answers, so no caller changes:

|Caller|What it sends|Change|
|---|---|---|
|The web page, `packages/dispatch/web/src/api/client.ts`|`GET /api/v2/priorities/{id}/acts` with `limit` and `offset`|None|
|`GET /api/v1/priorities/{id}/history`|A route of its own, which reads through the same `priorityActsOf`|None|

@CENSUS@

## Verification

|Check|Run|Result|
|---|---|---|
@RUNS@

**Checks:** `dispatch results --issue INFRA-10462`, at head `@HEAD@`.
