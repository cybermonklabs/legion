# State at 12:07Z, 2 January (read this first; it replaces what stands below)

- **The train's group g0102-5 never lands. g0102-5b replaces it.** My join with it: `04c794870faa60fc40baa93276b425537c5aa686` on `scratch/INFRA-10507-daemon-step-train`. Parents: `ce17082710` and `4553b94076` (#20252's `2a61e79ee0` carried onto the group at `eb50b83d06`). No conflict, the same 50 files, no daemon number twice. The group's ref moved on to `22525e23fb`: six test files, none of mine.
- **Running:** all suites at the join, Job `legion-rt-8t5wn`, run `20270102T114541Z-04c794870faa-085c`, log `join.log`, started 12:05Z.
- **Then:** `launch-check.sh` (`merge.commit` is the join, the base in `cluster-check.sh` is `4553b94076`). Before a launch: delete the old `check.out`.
- **Result at `ce17082710`:** 348 of 361 pass, 13 fail. Eight are in files that #22783 and #22731 repair; the join holds both. Five are not explained: `daemon_step_models_chain_test`, `daemon_test_shard_38` (`TestTheEndOfAWorkersWaitReachesAStoppedWorkerOnceItIsRetried`), `documents:edit_time_test`, `documents:kept_document_test`, `plain:norace_test`.
- **The branch's working copy** stands on `ce17082710`; nothing is pushed to #22780 yet.
- **The launcher in this pod:** its own fetch into the mirror is killed by the memory guard. Fetch the one commit first with `--negotiation-tip` (see `go-join.sh`). `launch-join.sh`'s preparation took 23 minutes.
- **The architect knows:** handoff at about 13:50Z.

# State at 10:50Z, 2 January (read this first)

- **The join:** `533b30f7c2857c6641534b86de144caf303a226f` on `scratch/INFRA-10507-daemon-step-train` = `ce17082710` merged with `2a61e79ee0` (#20252 with the group `train/g0102-5`). Three conflicts solved with `join.py`, both sides kept. The change against `2a61e79ee0` has the same 50 paths. The daemon's lines with a word of the record are the same before and after. This change defines no SQL function, trigger or view.
- **The architect has my answer:** handoff expected at about 12:45Z.
- **Suites at `ce17082710`** (Job `legion-rt-xz9j9`): 11 failures with 18 tests left. Shards 53, 60, 62, 105 and 25 fail in the test files that #22783 repairs; the join holds the repaired `over_eviction_test.go` and `task_end_owed_test.go` (the other three not read yet). Shard 38 ran into the test binary's own deadline. Shard 19: `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost`, 2 notices where it wants 1. Also `daemon_step_models_chain_test`, `documents:edit_time_test`, `documents:kept_document_test`, `plain:norace_test`.
- **Running next:** `launch-join.sh` (all labels at the join, log `join.log`), then `launch-check.sh` (its base is `2a61e79ee0` now, `merge.commit` is the join).
- **Then:** push `ce17082710` to #22780, fill the open places of `body.md`, hand off with the join named.

# INFRA-10507, task daemon-step, implementer-3: notes

- Task branch: `legion/INFRA-10507.daemon-step`, not pushed yet (on GitHub it points at a commit of `main`). The commit for it is the parent of this branch's head, on #20252's head `84b6fc4112afe8742fc174e6369f217b77972009`.
- This scratch branch: the change as it stands in the working copy, and this directory, which never goes to the task's branch.
- `msg.txt` commit message, `files.txt` changed paths, `body.md` pull request body (placeholders `@...@` still open), `reply.md` answer on reviewer-11's thread `abc89e13-fc91-49e3-b022-826102621d96`, to post once the task's branch is pushed.

## Settled

- Migration number `20270102031700`: above `20270101215502`, the newest daemon migration of `main` at `99e9aef180` (04:20Z).
- Old behaviour, run `20270102T040826Z-7b608c32efab-1192` at `7b608c32ef`: the new tests fail for their reasons. They pass on the old code in `TestARecordAppliesToNoReleaseThatItsAuditDoesNotReach` and in the case "a publication is held" of `TestTheDecisionsMigrationHoldsUpNoOtherDaemonWhileItWaitsForARow`.
- Built rollback check, static: 49.1.0, 58.0.0, 59.2.0 and `main` at `b57eb63ef3` hold the same 248 lines; 59.3.0 is the audited release; a tree without the filters is refused.

- The first suites run (Job `legion-rt-d4cgq`, at `9255f63419`, the old base) found two mistakes, both fixed in this branch: the hash in `reviewed.json` (the store check hashes the statements without comments), and `TestEachShippedRecordAcceptsEachOfItsFindingsOnce`, whose made-up repository held none of the record's words.
- Its other failures are repaired on `main`, in the new base: #22171 (`TestParentMoveOfADoneIssueKeepsTheCloseReadFailure`, `TestAForgedDispatchEventAppliesNothing`, `TestStateEventsGolden`) and #22049 (`TestImplementationDependencySwapKeepsIndependentAttestationTargets`). To be confirmed at the new head.
- `TestStepModelsLive/the-chain` ran out of its 55 s, 29 s of them setup. To be run alone at the new head.
- Version 108 of INFRA-6722's spec changes nothing here: R3 and the rule for second copies, both on Dispatch's database.

## Open

- The suites again at the new head, before any push to the task's branch.

- Suites with the change: Job `builds/legion-rt-d4cgq`, run `20270102T040452Z-9255f63419db-e57d`, at `9255f63419`. It holds the only run of the migration's tests: the run in the pod ended with no test result.
- Rollback check against 60.0.1 (`1d79fcb85b0988bfa0a3a69488c5960b57178dd3`): it refused the record that had 59.3.0 as its newest audited release, for two lines of `internal/dispatch/wire.go` that #22054 changed. I read 60.0.1: every file that reads, filters or queues the rows is unchanged, and only the address and two field names of the publication changed. The record now names 60.0.1. The check has to run again with it.
- Then: `go vet -tags e2e` on the changed daemon packages, `//:gazelle_test`, `//:changelog_fragments_test`, push, draft pull request, body, thread answer, handoff.
- After #20252 is on `main`: merge `main`, check the number, the newest release and the words again, mark the pull request ready.
- Delete the branches `scratch/INFRA-10507-daemon-step-red`, `scratch/INFRA-10507-daemon-step-green` and this one at the end.

## As of 05:17Z

- **Deadline:** all of it on GitHub by 08:45Z, and no cluster run started after 08:30Z.
- The old suite run (`9255f63419`, old base) ended: 219 targets, 203 passed, 16 failed. All 12 `store_test` shards passed, which hold the migration's tests; its SQL is the same in the finished commit. `record_test`, `workflow_test`, `pg_test` and `migrations_test` passed.
- Of the 16: 7 were two mistakes of this change, both fixed; 7 were broken on `main` and are repaired by #22171 and #22049; 2 ran out of time and are not explained by a repair: `daemon_step_models_chain_test`, and `TestAMarkTheLaunchCouldNotWriteStaysDue` (`gateway_class_launch_test.go`), which waits for outbox rows of the kind `gateway_class`. This change alters no line that handles such a row.
- The run on the finished commit decides all 16. Its output: `final.out` and `final.log`.

## As of 05:50Z

- The suites on `4523fb85a4aa86f3a1d6a5ed8bf0808d4c8542a1` run in the Job `builds/legion-rt-kn7jv` (manager `theorem-multikueue`, worker `theorem-us-central1`), run `20270102T053525Z-4523fb85a4aa-abee`. Its log goes to `gs://theorem-build-io/out/legion/20270102T053525Z-4523fb85a4aa-abee/pod.log`. The Job was started with `--keep-job`: delete it once its log is read.
- The first launch never made a Job: the pod's memory guard killed its sign-in.
- The working copy stands on that commit.
- I read the whole diff and found nothing to change.
- Next: `cluster-check.sh` on the cluster (`"$LEGION_REMOTE_TEST" --ref <commit> --sh "$(cat cluster-check.sh)"`), after the suites. It runs the rollback check with the new record, a control that the check must refuse, `go vet` and `gofmt`.

## As of 06:00Z

- #20252 moved to `3649c04d487fed345185a6fe4882faab882979d1`, which holds `main` at 61.1.0 (`05d81a8b1ce1220d7fdedc67efd3f5ff7c5bbedc`), and conflicted with this change in `rollback_test.go` (#21560). The commit to push is now the merge `280de12d9909de0ba5e1f7f1256521cc685ec489`: parents `4523fb85a4aa86f3a1d6a5ed8bf0808d4c8542a1` and `3649c04d48`. Against #20252 it has the same 33 paths.
- The suites have to run on the merge: its base adds `outbox.first_attempt_at` and entries of `reviewed.json`. The Job `legion-rt-kn7jv` runs them on `4523fb85a4` and is a fallback only: delete it once the new Job exists.
- The 249 lines that hold one of the record's words are the same in 60.0.1, in 61.1.0 and in #20252's earlier head (read with `git grep`, not yet with the check).
- The check cannot be built in this pod: the memory guard kills the compiler each time.

## As of 06:25Z

- The suites on the merge `280de12d9909de0ba5e1f7f1256521cc685ec489` run in the Job `builds/legion-rt-pc2c8`, run `20270102T060343Z-280de12d9909-2b1c`. Log: `gs://theorem-build-io/out/legion/20270102T060343Z-280de12d9909-2b1c/pod.log`. Delete the Job once its log is read.
- The Job on `4523fb85a4` is deleted. It had run 171 of 239 targets with one failure, `daemon_step_models_chain_test`.
- That test is broken on `main` without this change: #22079 saw the same failure on `main` `1615465c`, and #22551 on `main` `454c76d704`, since #22009. #22549 reverts #22009. Name it in the pull request's body as a known failure of `main`.
- #22521 (MAIN REPAIR of this issue) is another builder's.

## As of 06:48Z

- From the architect (06:37Z): do not move to #20252's new head `12beca156b6d0536faecaab175ec4ed746991c8f`; take the new `main` once, after #20252 has landed, and run the suites then. No cluster run between 07:00Z and 08:30Z before tester-4's two, and none after 08:30Z. Records on GitHub by 08:45Z.
- The merge `280de12d99` has no conflict with that new head.
- Suites on the merge, Job `legion-rt-pc2c8`: 126 of 239 targets done at 06:37Z, one failure, `daemon_test_shard_65` (`TestBlockedIssuesAreNotStartedAgainstScratchDispatch`). It fails by chance on `main` too: 2 of 4 runs at `4cd3655cc9` (#22388). It passed with this change at `9255f63419`.
- The rollback check, its control, `go vet` and `gofmt` run in the Job `legion-rt-qxk6d` (log: `check.log`, and the bucket under the run of `280de12d9909`). Delete both Jobs once their logs are read.

## As of 06:55Z

- The cluster check of `280de12d99` is done (Job `legion-rt-qxk6d`, deleted). `go vet -tags e2e` on the eight changed packages and `gofmt` are clean. The rollback check, `--static`:
  - against 60.0.1 (`1d79fcb85b`): exit 0, both statements accepted by the record;
  - against #20252 at `3649c04d48`: exit 0, "the 249 lines that hold one of its words are the same in both";
  - control, that commit without the filters: refused, 17 lines "only in the audited release";
  - against 61.2.1 (`1fa43df4aa`): refused as no ancestor of the candidate (`main.go:114`). By `git grep` its 249 lines are the same as in 60.0.1. Run it again once `main` is merged.
- Suites on the merge at 06:51Z: 183 of 239 targets, 3 failures, each also seen without this change: `daemon_test_shard_65` (by chance on `main`, #22388), `daemon_step_models_chain_test` (#22549 repairs it), `daemon_test_shard_112` (`TestTheEndOfAWorkersWaitReachesAStoppedWorkerOnceItIsRetried`, repaired on `main` by #22383 at 06:38Z).

## As of 07:10Z: pushed

- `legion/INFRA-10507.daemon-step` is at `280de12d9909de0ba5e1f7f1256521cc685ec489`. The draft pull request is #22780, base `legion/INFRA-10507.step-values`. Its body holds the evidence.
- Suites on that commit: 235 of 239 targets passed. The four failures also happen without this change; the body names each with its repair.
- **Once #20252 is on `main`:** merge the new `main` once (not before, as the architect asked). Then:
  1. the migration's number must still be above `main`'s newest daemon migration, else rename it everywhere (file, header, two tests, `accepted.go`, changelog);
  2. run `cluster-check.sh` with the new base in it: the newest release has to be accepted by the word comparison, else audit that release;
  3. run the suites of `launch2.sh` on the merge;
  4. retarget the pull request to `main`, correct the body's `Chain` line, heads and "Not proven", mark it ready.
- `c-values-kept` is recorded by tester-3, as the architect decided.

## As of 08:16Z: the task started again at the builder's step (plan version 66)

- #20252 is approved at `12beca156b6d0536faecaab175ec4ed746991c8f` and not merged yet. #22780 is a draft at `280de12d9909de0ba5e1f7f1256521cc685ec489`, without conflict. Steps now: implementer:daemon, tester:daemon-test, reviewer:daemon-review, acceptance:owner.
- **New in this task: the nine small findings of review 6588843656 on #20252.** None is started. Read them with `gh api repos/cybermonklabs/legion/pulls/20252/reviews/6588843656` and `/comments`.
  1. `reviewer/record.go`: do not read the spec's text when `record.Document` is set.
  2. `inbox/inboxsql/gates.go`: the constant and `core.GatedStepsWithout` serve only the API's two writes; move them out of the Inbox's SQL.
  3. `inbox/inboxsql/gates.go`: a read of a past time can take `decisions` from an old project event, and then the spec's gate that stood for it is missing.
  4. `dispatch-api-documents.ts`: `DocumentRoleSchema` parses nothing any more; a plain type says the same.
  5. `legion-api.ts`: use `legionDesignStep` in place of its repeat.
  6. `20270101052003_artifacts_decisions_role_cleared.up.sql`: NOT to be done, the task says so, since the migration does not change once it is on `main`.
  7. `project_gated_steps_test.go`: the comment and a title in `issue_design_gate_publish_test.go` tell history; and **the one that matters most**: a case that a PATCH of `proven_sessions` or `default_repository` keeps the project's `gated_steps`.
  8. `displaymodel/advice.go:78` and `api/core/issue_design_gates.go:5` still list `decisions` in two answers.
  9. If `20270101052003` stops on a document, its advice can change which document counts as the issue's decisions document. Same file as 6, so the same reason holds.
  Name in the pull request's description each finding that is not done, and why.
- Order: the findings on this branch, then `main` once after #20252 has landed, then the suites and the rollback check, body, ready, handoff.

## As of 08:42Z: the findings are edited, NOT tested; stopped for the pod change

- The edits are one WIP commit on top of `280de12d99`, on the branch `scratch/INFRA-10507-daemon-step-findings`. The branch of #22780 does not have them. `findings.py` beside these notes makes the same edits on a clean `280de12d99`.
- **Done in it:** 1 (`reviewer/record.go` returns before the read), 2 (`RetiredDecisionsStep` moved to `api/core/project_gated_steps.go`; no BUILD file changes, since each package still imports `inboxsql`), 4 (`DocumentRole` is a plain type), 5 (`legionDesignStep`), 7 (the comment, the title, and the new test `TestAPatchOfAnotherProjectSettingKeepsTheGatedSteps`), 8 (the enum of `SupersededApprovalGate` and `IssueDesignGate`, with five published description files edited by hand).
- **Not done, with the reason for the description:**
  - 3, past project events: no build can write such an event any more, production has none of 338 (reviewer-11's count), and a repair would add again a reader of the old form, which this issue removes. It would show only in reads of a past time.
  - 6 and 9, the hint and the advice in `20270101052003`: that migration does not change once it is on `main`.
- **Still to do for them:**
  1. Read `git show` of the WIP commit once; `gofmt`; biome and typecheck of `packages/contracts` and `packages/dispatch`.
  2. A changelog fragment, if `CONTRIBUTING.md` asks one for the narrower enum of the two answers.
  3. On the cluster: the openapi tests (`internal/dispatch/api/tests/routes`), `tests/projects`, `tests/issuestate`, `tests/documents`, `internal/dispatch/reviewer`, `internal/dispatch/inbox/inboxsql`, and the contracts tests.
  4. The control of the new test: let `writeProjectProvenSessions` or `writeProjectDefaultRepository` also write `gated_steps = '{}'`; the test has to fail.
  5. Then push to the branch of #22780 as a commit with a real message, and delete the scratch branch.
- #20252's newer head also changes `reviewer/record.go` and `inbox/inboxsql`, mostly through `main`: look for conflicts there at the merge.
- No cluster run of mine is going.
- The new test may need a line in `bazel/casecap/fragments/packages/envoy/…/tests/projects/…tsv`, as my new daemon tests did: look how `files.txt` names them.

## As of 09:33Z, on the new pod (7a15f143)

- **The architect's word of 09:16Z:** do not wait for #20252 on `main`. Merge its final head `b4296b2d794783998767776180981f49d06bbb2b` with the findings, run the suites on the cluster, push, hand off. Once #20252 is on `main`, merge `main` once.
- **The candidate is `ce17082710541a10d7de6213a56a152088803082`**, a merge of `23757b3f720200dac57949d020f1aa48fc81ba1d` (the findings, with a real message and a changelog entry, on `280de12d99`) and `b4296b2d79`. No conflict. The daemon's part is the same as at `280de12d99`. It stands under this scratch commit, so the cluster can fetch it. It is NOT yet on the branch of #22780.
- **Runs, one launcher call at a time:** `quick-launch.sh` (the new test, its two controls, the descriptions written again, vet), then `launch-full.sh` (the suites), then `launch-check.sh` (the rollback check; newest release 61.3.1, which the base contains).
- **Then:** `jj` onto the candidate, push the branch, `body.md` with its four open places (SUITES, KNOWN, RELEASES, VERIFICATION), and the handoff. The pull request stays a draft until #20252 is on `main`.
- Delete `scratch/INFRA-10507-daemon-step-findings` and `-wip` after the push.
