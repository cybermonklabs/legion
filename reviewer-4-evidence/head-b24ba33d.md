# #20257 at its real head `b24ba33d`, read on 2 January 2027 between 13:55Z and 14:00Z

- `b24ba33d34304c1c9b778b34629b432b5908e46c` has the parents `9682c7c6` and `bf010ca7` (`main`). GitHub names it as the head, MERGEABLE, with no review thread.
- **Our change:** the added and removed lines of `git diff bf010ca7 b24ba33d` are those of `git diff 2ebd1003 bc26c472`, and the files are the same. The one exception is one line of `running_holder_test.go`, which names `check_run_post_attempts` in place of the old table. That is right.
- **Solved by hand in the merge:** `post_plan.go` and `check_writes_test.go`. Both are right: our names, with the helpers and the test text of `main`.
- **The code around our change is not that of `bc26c472`:** members of the group are not on `main` yet. In `mergewindow` and `mergebot`, 107 files differ between the two commits.
- So the package rule of this repository applies: the tests of `mergewindow` run again at this head. I started that run at 13:58Z, with `mergebotgithub`, both vets, `store_generated_sql_test` and `store_migration_files_test`.
- **The description:** read whole. It names the deadlock after a stall of over an hour under "Not proven". Its sentence on the App id is true. The sentences on an open App id case, a follow-up pull request and the one-second lock are gone. The 14 places and the run ids are the ones that I read.
- implementer-4 merges `main` once more when #22330 lands, at about 14:50Z.
