# Parent acceptance evidence

Read this before accepting a parent or answering a request for its final integration evidence.
Use `skill://legion-pr-state/references/check-results.md` for qualifying results and required heads.
The parent's final verification round requires its own acceptance step and a pull request.
Without those, follow the assigned task's actual completion path.

1. Require the parent's own qualifying `before_merge` evidence at its pushed required head.
   Each check needing child code identifies its tested base SHA in the observation.
   Verify from history that this base contains every child merge the check needs.
   A child's pass alone is not parent evidence.
2. Distinguish missing integration proof from a missing carry record.
   If the earlier pass tested the needed base but its carry omitted that SHA, ask its deciding worker to repair the record.
   Read the SHA from that earlier result, never the base's current tip.
   This repair needs no new run or phase restart.
3. If evidence is genuinely missing, or its tested base lacks needed child work, use `request_backward_move`.
   Prefer a preceding tester (`testing`), else a preceding reviewer (`reviewing`).
   With neither, explicitly select the step that opened the parent's pull request for needed integration.
   The reason names the closed children and the parent checks needing their code.
   Tell that agent to test a private merge of the parent head and the required base tip.
   Freeze the base at that round's start. Push the temporary integration merge nowhere.
   Record results at the original parent head with that tested base SHA.
4. With neither preceding attesting role, return only for required base integration to that PR-opening step.
   Independently decide the checks afterward at the resulting head.
   Implementation-author passes do not replace that acceptance evidence.
5. Keep a private evidence merge distinct from a pushed issue-branch merge.
   It creates no general base-merge trigger.
   Other pushed merges require `skill://legion-pr-state/references/merge-the-base.md`.
   Tester rounds remain impact-sized. A child's merge alone needs no separate backward move.
   An unrelated later base commit requires no new integration round.
6. Keep the automatic `awaiting_children` route separate.
   The current runtime can hold a whole parent. Its return follows the actual task order, not necessarily testing.
   Do not claim task-selective execution before its code is enabled.
7. If the parent already merged before its last round, move nothing back merely for that round.
   Once needed children close, obtain independent evidence yourself or through a dispatched subagent.
   Read that report with `wait`. Read CI results and apply each check's current placement rules.
   Record a default-branch-tip run at that actual commit.
   It does not replace `before_merge` evidence at another final PR head, notably after a squash.
   Never relabel that run at an older head or use `--at` to manufacture standing.
   Sign off only in `accepting`, with the required evidence satisfied.
8. For proof in another repository, assess freshness since needed children closed and any required deployment yourself.
   A standing-pass answer proves neither dependency timing nor deployment.
   Apply the check's current `when` and placement rules, including default-branch placement where required.
9. Name each check and its result in the acceptance comment before `sign_off`.

After a forward merge of the default branch, each non-CI pass carries to the new head, as `skill://legion-pr-state/references/merge-the-base.md` says.
After a merge of another issue's branch, the finished worker of each deciding step judges the new head without restarting its phase.
It carries unaffected evidence with the original control and reruns affected checks.
No maker-records-results fallback replaces that deciding worker.
