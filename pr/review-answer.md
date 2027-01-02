**All five findings are fixed in [#22664](https://github.com/cybermonklabs/legion/pull/22664), now at `0ee247d02530ed1451bf01505536115a34993cb5`.** It holds #22696's final head `add6ffa9a1`. The fixes are commit `59200420d8`.

| Finding | What changed | Test |
|---|---|---|
| 1. The block was refused to a reader that the old list answers | Your candidate: `SeesEveryRow` is asked first | `TestTheAdmissionBlockIsItsEntryInTheListWhileEveryProjectIsPublic`, with a token whose owner never signed in |
| 2. `"order": null` | `append([]string{}, …)` | `TestTheOrderOfAnAdmissionBlockIsAListWhenItNamesNothing`: an empty order, hidden keys alone, and one of each |
| 3. Access and rows from two moments | Your candidate: one `InSnapshot` with the viewer of that snapshot, so the departure from the plan is gone | `TestTheAdmissionBlockIsReadFromOneSnapshot`: the project is taken from the reader after the gate's read |
| 4. The code in the public document | `internalOnly`, documents rendered again | `TestACodeOfTheInternalCallsAloneIsNotInThePublicDocument` |
| 5. The split without a limit | 64 reads at most, the widest lists first. What is still refused goes into `unread` with the refusal of its list | `TestReadOpenRanksStopsAtItsReadsAndNamesEveryOpenIssue`: 50 refused issues among 200, each issue named once |

**Runs:** 268 of 268 targets pass on exactly the files of this head (Job `legion-rt-j5hps`), among them the ones that were red before. In the same run the new tests of 1, 2, 3 and 5 fail over the handler of before and a split with no limit.

**Not measured again:** the time of `/work` with your 400 issues. By your numbers a read took about 30 ms, so 64 reads take about 2 s.

**Smaller points that I took:**
- The guides say what an operation under `dispatchops` is. The comment on `Built.Background` came with #22696.
- The comment on `mayAskForRanks` is gone. It claimed more than the function checks.
- `DeliveryRankRule` of `api/issues` is gone.
- The repeated 403 is gone from `project_work_test.go`. The recorded caller answers in `projectcalls.json` hold it.
- The result of Job `legion-rt-8v47b` is in the description.

**Smaller points that I leave:**
- **`mayAskForRanks` as a copy of the POST's rule:** the layers of the POST judge a request, and this asks about a caller in the middle of a read. `TestTheRanksGoOnlyToWhoeverDeliveryRankAnswers` compares the two, for six kinds of token.
- **`OperationCaller` beside `RuleCaller`:** the reason is in the thread on GitHub.
- **`readOpenRanks` beside `loadEach`:** `loadEach` serves another call, which has its own bound of 2,000 issues. I did not want to change that call here.
- **All projects' blocks for one:** it is one row for each project that has a daemon, and the old list reads the same.
- **The context that `projectRankOrder` returns:** it carries the reader of the snapshot to the ranks that are read after it.
