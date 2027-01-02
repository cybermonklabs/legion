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
