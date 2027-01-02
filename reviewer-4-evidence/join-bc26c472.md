# #20257: the train's commit `bc26c472`, read on 2 January 2027 at 13:03Z

- `bc26c47231c8c09ec8405fdb654600f7467c9cb3` has the parents `9682c7c6` and `2ebd1003`. It replaces `2e093c67`.
- `git diff 2e093c67 bc26c472` is three lines in `mergewindow/journal_tables_test.go`. `TestARefusedChangeOfARunOfTheReleaseBeforeStoresItsApp` now reads the run that GitHub shows at P's head. No product code changed.
- **Correction:** I read this test at `94b6cb47` and did not see that it took the first posted run, which is Q's. It failed on `8d8e0a65`.
- The coming head of #20257 is `9682c7c6a54d564496f319d2cbeb0c7b3a840ebf`: `94b6cb47` and the same three lines.
- **The last control, `0372f37f51376f3e3f8c4cd4c7be191247aa55c3`,** has the parent `9682c7c6`. It changes two lines of product code: `inTurn` without its second condition, and `beginPublication` without the App id.

## The three runs, read by me in their logs at 13:36Z

|Run|Commit|Result|
|---|---|---|
|`20270102T120940Z-bc26c47231c8-8c7a`|`bc26c472`|73 of 78 targets passed, none cached. All of `mergewindow`, `mergebotgithub` and `advisorystore`, and both vets, are green.|
|`20270102T124319Z-bc26c47231c8-bb79`|`bc26c472`|The five others alone: 5 of 5 passed.|
|`20270102T124822Z-0372f37f5137-bd3d`|control `0372f37f`|Exactly two tests fail.|

- **The five:** `store_down_files_5`, `store_down_files_8` and `store_generated_sql_test` gave up before their own deadline, and no test there reports a wrong value. `store_test` parts 7 and 17 have no failed test: each part ended with an error after its tests had passed.
- **The control:** the recovery stores run 1001 and not the receipt's 61, in both tables. P's run 1002 has App 0, not 1.

## Still needed before a verdict

- tester-4's `c-values-kept` at this code.
- The pushed head, assigned by the architect after the group g0102-5b is on `main`, and its new description.
