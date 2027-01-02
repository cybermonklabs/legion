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
|The server keeps an issue's page|`TestASecondReadOfTheEventsOfAnIssueReadsNoEvent`: `the second read … read the events again`|
|`ids` keeps to the time of `as_of`|`TestEachListOfEventsAnswersAPastTime`: `answers the events [14 15], want 14 alone`|
|The access log says why an answer was cut|`TestAnAnswerWithTreesGoesOutAsItIsEncodedAndNeverEndsAsAPart`: the request's line names no cause|
