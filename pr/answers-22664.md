# Answers to the review of #22664 (fill in the commit after the push)
GitHub, one reply for each thread, then resolve it:
- order: null -> <commit>: `append([]string{}, ...)`. `TestTheOrderOfAnAdmissionBlockIsAListWhenItNamesNothing` stores an order of two issues, an empty one and one with no issue that the answer shows.
- ADMISSION_BLOCK_NOT_FOUND -> <commit>: `internalOnly`; the documents are rendered again.
- split without a limit -> <commit>: 64 reads at most (`MaxOpenRankReads`), widest lists first. What is still refused goes into `unread` with the refusal of its list. `TestReadOpenRanksStopsAtItsReadsAndNamesEveryOpenIssue`.
Dispatch, reply to 17e7d320: all five, and the points that I leave:
- left: mayAskForRanks as a copy of the POST's rule (the POST's layers ask a request, not a caller), OperationCaller beside RuleCaller (#22550 and the kit use it too), readOpenRanks beside loadEach (loadEach serves another call, one issue at a time, up to 2,000), all projects' blocks (one row for each project), projectRankOrder's context (it carries the reader of the snapshot).
- taken: the guides, the comment on mayAskForRanks (removed), DeliveryRankRule of api/issues (removed), the repeated 403 (removed: caller_answers/projectcalls.json holds it). Built.Background comes with #22696's final head.
GitHub, fourth thread (operation_caller.go:14, smaller): kept. `RuleCaller` also holds Session and Viewer. An operation has read neither when it asks for its caller, so a `RuleCaller` from here would carry two empty fields that say "has none". `ciphertoken.Presented` and `ProjectOfCaller` take an `*http.Request` from every other caller, so the small one that holds the headers keeps their form.
