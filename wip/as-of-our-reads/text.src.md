**Outcome:** a program that reads Dispatch as it stood at a past time can do so at `/api/v2` for the last four reads that only `/api/v1` answered: the search, the event log, an issue's events and a document's events.

**Why:** `/api/v1` ends on 5 January (INFRA-10462). Until now these four refused `as_of` with `400 QUERY_KEY_UNKNOWN`, and refused a read-only token that carries a cut with `403 AS_OF_TOKEN_NOT_SERVED`.

**Change:**

- `GET /api/v2/search-results`, `GET /api/v2/events`, `GET /api/v2/issues/{key}/events` and `GET /api/v2/artifacts/{id}/events` take `as_of`, and answer a token with a cut as of its cut. The rows, their order, their pages and what each reader may see are those of the `/api/v1` form at the same time. `Dispatch-As-Of` names the time, and `Dispatch-As-Of-Absent` names each member that the records of that time do not give.
- A search at a time that the keyword index does not hold yet is `409 AS_OF_SEARCH_NOT_FILLED`, as at `/api/v1`.
- The answers at the present do not change.
- The first commit is for every team that moves such a read: `core.EventPageAtTheCut`, `asof.EventLogFields` and `asof.SearchFields` take the place of the list in the answer, because `/api/v2` puts its rows under `items`.

The answer differs from `/api/v1` at a past time in five places:

|Read|`/api/v2`|`/api/v1`|Example|
|---|---|---|---|
|An issue's events, before the issue was made|`404 ISSUE_NOT_FOUND`, as for an issue that is not there now|An empty list|`GET /api/v2/issues/ACME-7/events?as_of=<the day before ACME-7>`|
|An issue's or a document's events after a `seq` that the log had not reached then|`400 POSITION_INVALID`, as at the present|An empty list|`GET /api/v2/issues/ACME-7/events?after=40&as_of=<a time when its last seq was 31>`|
|The event log after an id that the log had not reached then|An empty page, though the present read answers `400 POSITION_INVALID`|An empty list|`GET /api/v2/events?after=90000&as_of=<a time when the newest id was 80000>`|
|The payload of an issue event|Holds `eligible` and `unmet_blockers`, as at the present|Leaves both out|`items[0].payload.eligible` of an `issue.created` event|
|The search|Refuses `to` and a second `project` with `400 AS_OF_NOT_SERVED`|Has neither parameter|`GET /api/v2/search-results?q=ledger&to=2026-12-31T00:00:00Z&as_of=<a time>`|

**Proven by:** @PROVEN@

**Not proven:** the time that these reads take on production's event log, and a search at a past time on production's index. The reads send the statements of their `/api/v1` forms, which production answers today. No program in this repository sends `as_of` to the four addresses yet: the `dispatch` command and the scripts move in pull requests of their own.

## Contract change census

An answer at the present keeps each member, so no reader has to change. Searched for the four addresses and their `/api/v1` forms in `packages`, `scripts`, `skills` and `tools`:

|Reader|How it reads|Change|
|---|---|---|
|`packages/daemon/internal/dispatch/lists.go`|An issue's events at the present, at `/api/v2`|None|
|`skills/legion-goal-check/SKILL.md`|An issue's events at the present, at `/api/v2`|None|
|`tools/instruction-analysis/pull.py`|The event log with `as_of`, at `/api/v1`|None here. It can now move to `/api/v2/events`|
|`scripts/e2e/dispatch-historical-search-two-builds.sh`|The search with `as_of`, at `/api/v1`|None here|
|The web app (`packages/dispatch/web/src/api/client.ts`)|An issue's events at the present, at `/api/v1`|None|
|The `/api/v2` OpenAPI document|Names `as_of` and the refusals of each of the four routes|Generated again. A search hit still requires `href` and `snippet`, which an answer at a past time can leave out|
|`GET /api/v2/events/pages`|Its pages equal those of an issue's events at the present|It still refuses `as_of` and a token with a cut, and its description says so|
|The server guide, `docs/site/src/content/docs/dispatch/server/reads-at-a-past-time.md`|Tells what a read at a past time refuses|Names the refusals of the search and of the two kinds of event reads|

- Producers: `listEventLogV2`, `listIssueEventsV2`, `listArtifactEventsV2` and `searchResultsV2`.
- New values: `409 AS_OF_SEARCH_NOT_FILLED` on `/api/v2`, for a search at a past time alone.
- Rollout: the server alone, no migration.

## Verification

@RUNS@

**Checks:** `dispatch results --issue INFRA-10462`, at head `@HEAD@`.
