**Outcome:** a program that reads Dispatch as it stood at a past time can do so at `/api/v2` for the last four reads that only `/api/v1` answered: the search, the event log, an issue's events and a document's events.

**Why:** `/api/v1` ends on 5 January (INFRA-10462). Until now these four refused `as_of` with `400 QUERY_KEY_UNKNOWN`, and refused a read-only token that carries a cut with `403 AS_OF_TOKEN_NOT_SERVED`.

**Change:**

- `GET /api/v2/search-results`, `GET /api/v2/events`, `GET /api/v2/issues/{key}/events` and `GET /api/v2/artifacts/{id}/events` take `as_of`, and answer a token with a cut as of its cut. The rows, their order, their pages and what each reader may see are those of the `/api/v1` form at the same time. `Dispatch-As-Of` names the time, and `Dispatch-As-Of-Absent` names each member that the records of that time do not give.
- A search at a time that the keyword index does not hold yet is `409 AS_OF_SEARCH_NOT_FILLED`, as at `/api/v1`.
- The answers at the present do not change.
- `asof.InSnapshot` opens the transaction of the three event reads at a past time. The context of each statement chooses its time, as it does on the pool, so these reads and their `/api/v1` forms agree.
- The first commit is for every team that moves such a read: `core.EventPageAtTheCut`, `asof.EventLogFields` and `asof.SearchFields` take the place of the list in the answer, because `/api/v2` puts its rows under `items`.

The answer differs from `/api/v1` at a past time in five places:

|Read|`/api/v2`|`/api/v1`|Example|
|---|---|---|---|
|An issue's events, before the issue was made|`404 ISSUE_NOT_FOUND`, as for an issue that is not there now|An empty list|`GET /api/v2/issues/ACME-7/events?as_of=<the day before ACME-7>`|
|An issue's or a document's events after a `seq` that the log had not reached then|`400 POSITION_INVALID`, as at the present|An empty list|`GET /api/v2/issues/ACME-7/events?after=40&as_of=<a time when its last seq was 31>`|
|The event log after an id that the log had not reached then|An empty page, though the present read answers `400 POSITION_INVALID`|An empty list|`GET /api/v2/events?after=90000&as_of=<a time when the newest id was 80000>`|
|The payload of an issue event|Holds `eligible` and `unmet_blockers`, as at the present|Leaves both out|`items[0].payload.eligible` of an `issue.created` event|
|The search|Refuses `to` and a second `project` with `400 AS_OF_NOT_SERVED`|Has neither parameter|`GET /api/v2/search-results?q=ledger&to=2026-12-31T00:00:00Z&as_of=<a time>`|

**Proven by:**

- `TestTheV2LogsAndSearchAtAPastTimeAnswerWhatV1Answers` reads each of the four at one time at both addresses, and wants the same rows.
- `TestTheV2LogsAndSearchAtAPastTimeStayTheSameAfterALaterEvent` writes after that time and wants the same answer again.
- `TestTheV2LogsAtATimeBeforeTheirOwner`, `TestTheV2LogsStopAtTheCut` and `TestTheV2SearchAtAPastTimeRefusesTheFormsItDoesNotAnswerThen` hold the differences in the table above.
- `TestEventListsNameNothingOfAHiddenProject` now asks every list of events at a past time too, at both addresses, and wants of each what it wants at the present.
- `TestAnEventReadAtAPastTimeIsOneAnswer` changes the records beside a read that runs, and wants one answer.
- Without the change the tests of each of the four reads are red: `400 QUERY_KEY_UNKNOWN` (run `20270102T084142Z-d69e1da613cc-fa55`).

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

One test changed what it wants: `TestV2EventPagesAnswerACutAsTheIssueRoute` is now `TestV2EventPagesRefuseACutThatTheIssueRouteAnswers`. Before, `GET /api/v2/events/pages` and an issue's events both refused a past time; now the second answers it, and the first still refuses.

|Check|Run|Result|
|---|---|---|
|Gazelle, both `go vet`, dead code, unused code, both OpenAPI documents, `packages/contracts`, the client's types|`20270102T094306Z-9cce4a1793d1-a431`|`Executed 12 out of 12 tests: 12 tests pass.`|
|The tests of the routes, with the four reads beside their `/api/v1` forms|`20270102T094314Z-9cce4a1793d1-24e5`|`Executed 10 out of 10 tests: 10 tests pass.`|
|What each kind of reader may see (`tests/sight`)|`20270102T094315Z-9cce4a1793d1-99e4`|`Executed 7 out of 7 tests: 7 tests pass.`|
|The walk over every route as a reader who may not see a project, parts 1 to 6|`20270102T094306Z-9cce4a1793d1-06f9`|`Executed 6 out of 6 tests: 6 tests pass.`|
|The same walk, parts 7 to 12|`20270102T094313Z-9cce4a1793d1-2a04`|`Executed 6 out of 6 tests: 6 tests pass.`|
|The walk over every route as a limited member, 12 parts|`20270102T094316Z-9cce4a1793d1-b813`|`Executed 12 out of 12 tests: 12 tests pass.`|
|The tests of access, requests and issues|`20270102T094311Z-9cce4a1793d1-1d50`|`Executed 13 out of 13 tests: 13 tests pass.`|
|The tests of the search|`20270102T094313Z-9cce4a1793d1-f524`|`Executed 14 out of 14 tests: 14 tests pass.`|
|The tests of documents, round trips, `core`, `searchkit` and `asof`|`20270102T094315Z-9cce4a1793d1-74d5`|`Executed 14 out of 14 tests: 12 tests pass and 2 fail locally.` No test failed: one test in each of the two parts of `tests/documents` took 65 and 67 seconds, over the cap of 60 seconds|
|`tests/documents` again, alone|not started|running|
|What each kind of caller gets from every read|`20270102T094312Z-9cce4a1793d1-937a`|`Executed 10 out of 10 tests: 10 tests pass.`|
|The declarations of every route, 24 parts, before the last change|`20270102T083137Z-28ea316d4909-ebd3`, `20270102T083137Z-28ea316d4909-3c75`|`Executed 12 out of 12 tests: 12 tests pass.` in each|
|Control: the tests with the four routes as they are on main|`20270102T084142Z-d69e1da613cc-fa55`|8 of 12 parts fail, each of the four reads among them|
|Control: each statement of an event read sees the newest records|`20270102T084204Z-1b34229938d4-711c`|`TestAnEventReadAtAPastTimeIsOneAnswer` fails for the log, an issue and a document|
|Control: the three event reads without `asof.InSnapshot`|`20270102T094314Z-4205171f878b-8c81`|`TestEventListsNameNothingOfAHiddenProject` fails: the attempt of a recorded step run is 1 at `/api/v2`, and 2 at `/api/v1`|

**Checks:** `dispatch results --issue INFRA-10462`, at head `9cce4a1793d18c87aaa2101b6481b72218a64bcc`.
