# #20257 at its real head `b24ba33d`, read on 2 January 2027 between 13:55Z and 14:00Z

- `b24ba33d34304c1c9b778b34629b432b5908e46c` has the parents `9682c7c6` and `bf010ca7` (`main`). GitHub names it as the head, MERGEABLE, with no review thread.
- **Our change:** the added and removed lines of `git diff bf010ca7 b24ba33d` are those of `git diff 2ebd1003 bc26c472`, and the files are the same. The one exception is one line of `running_holder_test.go`, which names `check_run_post_attempts` in place of the old table. That is right.
- **Solved by hand in the merge:** `post_plan.go` and `check_writes_test.go`. Both are right: our names, with the helpers and the test text of `main`.
- **The code around our change is not that of `bc26c472`:** members of the group are not on `main` yet. In `mergewindow` and `mergebot`, 107 files differ between the two commits.
- So the package rule of this repository applies: the tests of `mergewindow` run again at this head. I started that run at 13:58Z, with `mergebotgithub`, both vets, `store_generated_sql_test` and `store_migration_files_test`.
- **The description:** read whole. It names the deadlock after a stall of over an hour under "Not proven". Its sentence on the App id is true. The sentences on an open App id case, a follow-up pull request and the one-second lock are gone. The 14 places and the run ids are the ones that I read.
- implementer-4 merges `main` once more when #22330 lands, at about 14:50Z.

## Tests at this head

- **My run `20270102T135849Z-b24ba33d3430-04a0`, read in its log:** 9 of 10 targets passed: `mergewindow_test` (4 parts), `mergewindow_check_states_test`, `mergebotgithub_test`, `store_migration_files_test` and both vets. `store_generated_sql_test` gave up before its deadline and reported no wrong value.
- **`ci`, run 53306725458, green:** its event file (artifact 18469997378) holds `store_generated_sql_test` as PASSED, not from a cache. The ten parts of the down files ran there too.
- **Open:** the larger package tests, which the architect started at 14:21Z by the label `full-ci`, and tester-4's `c-values-kept`.
- **Agreed with the architect at 14:23Z:** after the second merge of `main`, with #22330, I run `mergewindow` once at the new head, because `running_holder_test.go` is solved by hand there.

## After `Full CI` and the corrected description (14:35Z to 14:50Z)

- **`Full CI` at this head, run 53309884547:** 37 of 38 targets passed. `store_test_shard_2` failed on `TestTheWayBackFindsTheProjectsVectorsByThePrimaryKey/mixed_and_vacuumed` alone. Its log shows the graph pass stop three seconds earlier with "no connection of the shared pool came within the bound", `in_flight=0 pending=7`. `jobs` discards the list of graphs that the pass built. None of our 37 files concerns vectors. I run that part alone at this head.
- **The corrected description, read whole:** its new points agree with the source. `TestTwoBuildsWriteOneAttemptInTurn` has 18 cases, rolls each back and compares no values.
- **A second failed `merge-bot` check, by reading:** `PostCheck` now answers `CheckPostNotSent` for a refused reservation. `postPlannedFailure` then clears the attempt time, so the next pass posts without a look. A run that appears later than `CheckCreateSettledAfter` (2 minutes) then gets a second one. `main` posts twice in that case too, and clears the time for a refused token and a refused connection already. Not from the move of the journal, so no finding against R2. The repair belongs in the caller.

## `c-values-kept` at this head, by tester-4

- **Result `4054e4ca-6ae4-4d3e-ad13-9e684668afba`, read whole.** It ran beside v102.3.0 and v107.3.1. The head pins `42f3fd732f` (v102.3.0) as `ROLLBACK_FLOOR_COMMIT`, so these are the oldest and the newest release that count. Production's v107.0.0 did not run; the tester compared its source.
- **Its five logs, read by me:** each exited 0. Three ran at `b24ba33d`. The two with whole servers ran at `533dbfbc`, which adds only the tester's test to it.
- **Failures in the logs:** in `d104` (21 controls) and `7ca7` (2 controls), each failed test stands in a block marked `CONTROL FAILED AS IT MUST`.
