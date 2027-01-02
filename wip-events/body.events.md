feat(dispatch): one address lists the events of the log, of an issue and of a document (INFRA-10462)

**Outcome:** one address, `GET /api/v2/events`, lists the events of the whole log, of one issue (`?issue=KEY`) or of one document of a project (`?artifact=ID`).

**Why:** INFRA-10462 ends with a small set of final addresses. Today the events of the log, of an issue and of a document have three addresses, whose pages and positions differ. This is the one that stays. Its readers move to it after this change.

**Change:**

- The address is one operation in the new form (`dispatchops/events`), with every filter as an optional field. Its handler is `api/usecases/events.go`. The old entry of the address goes.
- `issue` and `artifact` each choose one list. Without them the answer is the whole log, as before. `artifact` also takes the first 8 or more characters of the id, as the old address does.
- Each page names the page that follows in `next`: an address to send as it stands, and `null` on the last page. It goes on by `after`, `before` or `after_seq`, whichever the request reads by. So a reader that waits for later events keeps its own position, and there is no `page_token`.
- `as_of` answers each list as it was at a past time, and `next` keeps that time. A read-only token that is bound to a past time now gets `200` here, with the list as of that time. Before, this address refused such a token with `403 AS_OF_TOKEN_NOT_SERVED`, and the key `as_of` with `400 QUERY_KEY_UNKNOWN`.
- `ids=<id>,<id>` keeps up to 50 named events, in each list. The whole log stops before an event whose write is still open, so that no reader misses it. A request with `ids` does not stop there: it gives each named event whose own write has ended.
- With `issue` or `artifact` alone: `after_seq` reads by the event's number in its issue or document, and `types` and `exclude_types` choose by type.
- `limit` is 1 to 1000 for the whole log, as before, and 1 to 200 for an issue or a document.
- An issue's page keeps its `ETag` and its kept answer: a second request for an unchanged page reads no event.
- **`GET /api/v2/events` runs its statements as the tables' owner, not on the request pool.** It answers limited members since this change, so it needs one of the two, and it gets a file in `api/testdata/owner-pool-routes/`. The two lists that it replaces, `GET /api/v2/issues/{key}/events` and `GET /api/v2/artifacts/{id}/events`, have such files today. Their files go when those two lists end. So the server's own access checks decide what a reader gets, as they do there, and the row policies do not. `TestTheEventsOfAnOwnerAreTheSameAtBothAddresses`, `TestTheWholeLogKeepsTheEventsThatItsIDsName`, `TestTheEventListOfAnOwnerKeepsTheTypesThatItNames` and `TestTheEventLogLeavesOutTheEventsOfAHiddenProject` hold that. The move to the request pool is a change of its own: a list shows an `event.withheld` row in the place of each event of a hidden child, and some parts of an event have to be read as the owner.
- Its refusals `ARTIFACT_LINKED` and `ARTIFACT_AGENT_OWNED` stay as they are at the old list of a document, with the same lines in `routes/v2/refusalfaults/`. `RESTRICTED_MEMBER` joins the codes that say which right the caller lacks (`v2-refusal-codes-beside.txt`).
- An event of a check result names that result by its id in the list of an issue, also to a reader who cannot see the issue that recorded it. The old list of an issue does so, by a row of `tests/sight/testdata/sight_decided.tsv`, and this address gets the same row. The row holds for the whole address. So the access walk no longer reports such an id in the whole log either, where the row was not needed before.
- A `304` that a handler gives itself names no `Content-Type` (`api/core/requestkit/conditional_reads.go`). The writer took each answer for a `200` and named `application/octet-stream`.
- An operation's answer now goes out as it is encoded (`app/humaconfig`). Huma's JSON was made whole in memory first, and a list with display trees is many times the size of what the server read. Where the encoding or a write fails after the first byte, the connection ends, so a cut answer never passes for a whole one, and the request's line in the access log says why. This is a commit of its own.
- A struct that gives its own schema in place has no component of its own in the OpenAPI document (`platform/routing/registry.go`). An event names the document of its texts by such a struct, and the document would hold that struct's Go fields beside it. This is a commit of its own too.
- The check of staging's stop and resume (`scripts/e2e/lib/staging-stop-resume-check.ts`) reads an issue's events here.

**What it refuses:**

|Request|Answer|
|---|---|
|`issue` with `artifact`, `after` with `after_seq`, `offset` with an issue or a document, `after_seq`, `types` or `exclude_types` without one|`400 INVALID_INPUT`, naming the field|
|`issue=`, `artifact=`, `types=` or `after_seq=` with no value|`400 INVALID_QUERY`, naming the field. A program whose variable is empty does not get the whole log|
|An unknown type|`400 INVALID_INPUT`|
|More than 50 items in `ids`, `types` or `exclude_types`|`400 CAP_EXCEEDED`|
|A position that is no whole number of 0 or more, one above 9223372036854775807, or an `after` above the newest event of the whole log|`400 POSITION_INVALID`, as before|
|With `as_of`, an `after` above the newest event of that time|No refusal: an empty page. A refusal would say how far the log reaches now|
|An `after_seq` above 2147483647, the largest that the store holds|`400 POSITION_INVALID`, with that range in words. A script that sends an event's `id` there sees an error once the ids are past it|
|The whole log, asked for by a limited member|`403 RESTRICTED_MEMBER`, as before|
|An issue or a document that is not there, or that the caller may not see|`404`, the same for both|
|A document of an issue, or a file of an agent's conversation|`400 ARTIFACT_LINKED`, `400 ARTIFACT_AGENT_OWNED`, as at the old address|

**Stands on** #22047, which brings the operations of a module to the server. Its commits are not part of this change.

**What does not change yet:** the two old lists, `GET /api/v2/issues/{key}/events` and `GET /api/v2/artifacts/{id}/events`, still answer.

**What the tests hold:**

|Test|What it holds|
|---|---|
|`TestTheEventsOfAnOwnerAreTheSameAtBothAddresses`|An issue's or a document's events here are those of its old address, for each reader, in one page and page by page|
|`TestEachListOfEventsIsReadWholeByItsNextPages`|Following `next` gives each event once, forward and back, while others write|
|`TestEachListOfEventsAnswersAPastTime`|Each list gives the same events at a past time after a comment was deleted and others were written|
|`TestAnOpenWriteHoldsTheWholeLogBackAndNoListOfAnotherIssue`|The whole log stops before an open write, and an issue's list and `ids` do not|
|`TestTheWholeLogKeepsTheEventsThatItsIDsName`|`ids` gives a reader only the named events that they may see|
|`TestTheEventListOfAnOwnerKeepsTheTypesThatItNames`|`types` and `exclude_types` go by the type that the reader is shown|
|`TestTheListOfEventsRefusesWhatItCannotTake`|An empty `issue` or `artifact` never gives the whole log, and each wrong pair has its refusal|
|`TestTheReadersOfTheWholeLogReadItAsBefore`|The requests of the daemon, of the merge bot's check and of a program that follows the log get what they got before, with `400 POSITION_INVALID` above the newest event|
|`TestTheEventsOfAnOwnerAreReadByItsOwnIndex`|Each statement of an owner's list goes through an index that names the owner, or the key of one event|
|`TestTheEventListOfAnOwnerAnswersItsTagUntilAnEventIsWritten`|The `ETag` answers `304` until an event is written|
|`TestASecondReadOfTheEventsOfAnIssueReadsNoEvent`|A second request for an unchanged page of an issue reads no event|
|`TestAnAnswerWithTreesGoesOutAsItIsEncodedAndNeverEndsAsAPart`|A list with trees goes out in pieces, and one whose encoding fails on the way ends as a cut connection with its cause in the log|

**Each rule broken once, and what the tests then said:**

|The rule taken out|What went red|
|---|---|
|`after` above the newest event is refused|`TestTheReadersOfTheWholeLogReadItAsBefore`: `GET /api/v2/events?after=8&limit=1000 answers 200`; `TestV2LogPositions`: `want 400 POSITION_INVALID`|
|`ids` waits for no open write|`TestAnOpenWriteHoldsTheWholeLogBackAndNoListOfAnotherIssue`: `?ids=7,6,5 while event 6 is open has no answer after 5s`|
|A hidden issue is answered as one that is not there|`TestTheEventsOfAnOwnerAreTheSameAtBothAddresses`: `answers 200 …, want the same refusal`|
|The tag of an issue's page moves with its last event|`TestTheEventListOfAnOwnerAnswersItsTagUntilAnEventIsWritten`: `after a write, with the tag from before it: status=304, want 200`|
|`next` goes on by `after_seq` where the request does|`TestTheEventsOfAnOwnerAreTheSameAtBothAddresses`: `26 events took 27 pages of 9, want 3`|
|An answer goes out as it is encoded|`TestAnAnswerWithTreesGoesOutAsItIsEncodedAndNeverEndsAsAPart`: `the server wrote 2884994 bytes of an answer of 2884994 at once`|
|A cut answer ends the connection|The same test: `the client read status 200, 90154 bytes and <nil>, want 200, a part and unexpected EOF`|
|A struct's schema is stated in place|`TestTheRegistryKeepsTheDocumentsSchemaRules`: `the member is {"$ref":"#/components/schemas/StatedStruct"}`|
|`next` goes on the way that the page reads|`TestTheReadersOfTheWholeLogReadItAsBefore`: `the pages … hold [7 6 5 7 6], want [7 6 5 4 3 2 1]`|
|A wrong pair, an empty value and a page too large for an owner are refused|`TestTheListOfEventsRefusesWhatItCannotTake`: 13 of its requests, for example `?types=issue.created answers 200`|
|`artifact` takes the beginning of an id|The same test: `?artifact=37a4dc17-16d4: status=404`|
|The whole log is for full members|`TestTheEventListOfAnOwnerKeepsTheTypesThatItNames`: `as a restricted member answers 200, want 403 RESTRICTED_MEMBER`|
|An `after_seq` above the largest seq is refused|`TestTheListOfEventsRefusesWhatItCannotTake`: `?issue=TEST-1&after_seq=2147483648 answers 500`|
|The server keeps an issue's page|`TestASecondReadOfTheEventsOfAnIssueReadsNoEvent`: `the second read … read the events again`|
|`ids` keeps to the time of `as_of`|`TestEachListOfEventsAnswersAPastTime`: `answers the events [14 15], want 14 alone`|
|The access log says why an answer was cut|`TestAnAnswerWithTreesGoesOutAsItIsEncodedAndNeverEndsAsAPart`: the request's line names no cause|

## Contract change census

The readers of the two old lists keep their addresses and their answers: the page, the daemon, the `dispatch` command and the scripts.

- The answer gains one key, `next`. No key goes.
- An `after` above the newest event of the whole log stays `400 POSITION_INVALID`, and one equal to it an empty page. So each full member can still find the id of the newest event, also where its project is hidden from them (row 7a of `api/testdata/access_cases.tsv`, unchanged). These programs read the whole log:

|Reader|What it acts on|Change|
|---|---|---|
|The daemon, `ProjectEvent` (`packages/daemon/internal/dispatch/client.go`)|It asks for one event by `after=<id - 1>&limit=1`. It takes `POSITION_INVALID` and an empty page both as "the log does not hold this event yet"|None|
|The merge bot's check (`packages/envoy/cmd/merge-bot-check`)|It reads down from the newest event with `sort=-id` and `before`, 1000 at a time|None|
|A program that follows the log all day|It asks for `sort=-id&limit=1`, and then for `after=<its last id>&limit=1000`|None|
|The expert-path report (`packages/dispatch/scripts/expert-path`)|It reads down with `before`, and stops at a page shorter than its limit|None|

- A read-only token that is bound to a past time got `403 AS_OF_TOKEN_NOT_SERVED` from `GET /api/v2/events?after=0`. It now gets `200`, with `Dispatch-As-Of` and the events of that time.
- `?as_of=yesterday` got `400 QUERY_KEY_UNKNOWN`. It now gets `400 INVALID_AS_OF`.
- The refusal of an unknown key (`?zz=1`, `400 QUERY_KEY_UNKNOWN`) lists the keys that the address takes in `declared`. The list now also holds `after_seq`, `artifact`, `as_of`, `exclude_types`, `ids`, `issue` and `types`.
- Of two faults, another one may be named: a limited member who sends a faulty query for the whole log (`?limit=0`) now gets the `400` of that fault. Before, they got the `403` first. A query without a fault gets the `403`.
- The one caller that moves is the staging check. It acts on status 200 alone, and on no code.
- `getIssueEvents` of the `dispatch` command and of the page still reads the old address of an issue. No command of `dispatch` is bound to this address yet.
- Rollout: the server alone, with no migration. The staging check needs a server that has this change.

## For later

- `list_events` in `packages/envoy/scripts/lib/dispatch-export.sh` must follow `next` before the two old lists end.
- The `410` of the two old lists should name `after_seq`, which is what they call `after`.
- The access log shows `/api/v2/events` for each list, so it does not say which one a request read.

## Verification

@RUNS@

**Checks:** `dispatch results --issue INFRA-10462`, at head `@HEADFULL@`.
