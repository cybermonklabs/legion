# #20257: `c4de7292..8d8e0a65`, read on 2 January 2027 between 11:20Z and 11:55Z

All of this is source reading. No test ran here.

## The two commits after the redesign

- `809e3cfd`: the window test `TestARecoveryKeepsTheReceiptThatItWaitedFor` uses the shipped `inTurn`. It replaces the store test of that name, which used a copy. This closes the structure audit's finding about tests. Two sentences in `ARCHITECTURE.md` are right.
- `94b6cb47`: `beginPublication` stores the App id with `confirmed=false` where the row has 0. A refused replacement, a cancelled post and a failed begin no longer leave 0.

## The join `8d8e0a65` (parents `94b6cb47` and `eb50b83d`)

- Three files differ from Git's own merge, and all three are right: `post_plan.go`, `check_writes_test.go`, and `running_holder_test.go` (removed, as in the group).
- 453 up migrations, and no number twice. Besides the baseline, only `20270101063132` and `20270101063133` name the four tables or the function. All four files are the same bytes as at `c4de7292`.
- No statement of the server names the old pair. The names stand only in the row-security classes, the generated list of functions, the table lists and the test harness.
- 15 statements change or delete an attempt. 14 use `inTurn`. `land_writes.go:59` does not, and need not: it deletes its own unsent reservation.

## The correctness audit's follow-up on `94b6cb47`

It answered "changes", with two points. I checked both in the source of the join. Neither blocks.

The stored id has one reader, the filter of `readVerdicts` (`publisher.go:48`): a row counts if its id is the server's App or 0. The check for a run of another App (`post_verdicts.go:255-271`) asks GitHub, and does not use the stored id.

1. **A run of another App can get the server's id.** It needs a change of the App that signs, and then a write that GitHub refuses.
   - With the new App, the row reads as it did with 0. Its next PATCH gets the 403, and the row is deleted.
   - Only a second change, back to the first App, shows a difference: the row is then not read, and that head gets one more run.
   - Spec v12 says that a row without an id counts as a row of the App that the server signs as. The code does that.
2. **One write still leaves 0** (`evaluator_state.go:523`): an observation in which GitHub's latest run is not the stored run, and which adopts no other run.
   - That write also sets `confirmed=false`. So where the head is posted again, the plan creates a run, and that write stores the id.
   - Until then 0 reads as the server's App. No value is lost and no run is added.
   - Spec v12 has the sentence "The new build writes the id with its first write after GitHub has named the App" in its design text, not in R2.
   - Smaller finding for a later change: `check_run_id=any(observation.ids)` in place of `check_run_id=$7`. Those ids are already checked for the App, the head and the name.

## The architect's decision of 11:37Z

The deadlock after a stall of over an hour passes, with no code change. The pull request names it under "Not proven".

## Still needed before a verdict

- implementer-4's run of the join and the controls, and the record of `20270102T112114Z-c4de7292ce36-3234`.
- tester-4's `c-values-kept` on the join.
- The pushed head, compared with `8d8e0a65`, and its new description.
