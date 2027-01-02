- Fault 1 (a build that still stops a task accepts the former request): the mutant gives the retired route back its former local stop (read the request, authorize the architect, apply the owner's task stop fact); TestRetiredTaskStopLeavesNativeAttemptRunning detects the committed stop event, the recorded fact and the 200 answer.
- Fault 2 (detect each committed stop or release even if the response is lost): the words put this under the former request sent to a build that still stops a task, so it is shown on the retired route, not on the daemon's own release path in TestTaskReleaseClosesBeforeStopAndOpensOnlyAfterDurableEnd. That test was read: it covers a daemon restart after its own committed close, not the former request. checkRetiredTaskStop already plants the lost response. It sends the request once, discards the response, and then checks the state: intake events and facts, outbox, claims, local custody, Dispatch task state and Dispatch writes. It sends the request again only after that check. Fault 1's patch shows the committed stop at that check. 2.patch shows the committed release: the former route's Dispatch release close, while the route still answers 410. The first state check fails on one release/close write, the second on two. The two patches are separate because the words name a stop and a release, and each fails on its own assertion.
- Fault 3 [built_in], existing_case: the subtest launcher_stop_is_unavailable plants the fault itself. It makes the fake runtime's Stop and Release fail for the worker, moves the issue to Backlog, and asserts that the original worker stays Alive with no replacement launch. The case ran and passed (3.case.log). The go test run still ended with rc=1 because the binary's sqlcheck step, which runs after the tests, reported statements sent under a tree scope without treelock.ProjectRead's refusal (update step_starts ... / update step_late_counts ...). That is a failure at package level, not in the case. If the Bazel target runs the same check, the control_case row fails as a target even though the case passes, and the parent should check that.
- Fault 3, Bazel baseline: //packages/daemon/internal/daemon:daemon_test_shard_61 with -test.run=^TestTheAuthorizedBacklogMoveEndsTheOriginalTaskLaunch$ PASSED on the build cluster at 02ad345bd4b4. A plain go test run of the package passes the case, then exits 1 from the package's post-test SQL check (updates of step_starts and step_late_counts under a tree scope without treelock.ProjectRead); the Bazel target does not fail on it.

## Joined scenario test

New file: packages/daemon/internal/daemon/retired_task_stop_joined_test.go (F below).
Test: TestRetireJoinedFormerTaskStopLeavesLiveTasksAndBacklogStillEndsAndReplacesTheLaunch, subtests
native_task and fallback_task (parallel). Real scratch Dispatch (cmd/dispatch on PostgreSQL), fake runtime.
Target: //packages/daemon/internal/daemon:daemon_test_shard_61 (the shard of this check's other daemon rows;
daemon_test srcs is a kept glob and all imports are in deps, so BUILD.bazel does not change).
check_targets.py on check-cases 41027dfc4ff0 with rows.RetireJoined.tsv in place: no failure on this check's
rows.

## Words part and sentence to assertion

| Part | Assertion (F:line) |
|---|---|
| Setup: native task with a live launch; identifiers of task, attempt, launch, binding, session, claim, process, release | F:82, F:86, F:91, F:96, F:108; release id from the product's stopTaskReleaseID (F:157) |
| Setup: fallback (positional plan from the earlier release) with a live step launch | F:248, F:255, F:259, F:262 |
| Run: the former client's request (grantId, issue, task; contract just below the retirement), first reply lost | F:305 (reply lost), then F:327/F:331/F:335 before replay |
| Sentence 1: no stop, no change to claim or result (task, issue log revision, attempts and results, custody, worker and architect claims, local issue, process liveness and runtime stops, Dispatch writes to tasks or releases; fallback also plan tasks, step log, phases, report launches) | F:327 (intake events), F:331 (each subject), F:335 (Dispatch writes) |
| Sentence 1: replay answers the removed route | F:310 (410 ROUTE_REMOVED naming Backlog), then F:327/F:331/F:335 again |
| Sentence 2: the Backlog move stops the original work | F:137 (stop reached and original locator gone), F:145/F:149 (recorded end is the original launch), F:154 (each runtime stop or release of the worker names the original process, compared by value), F:181, F:184 |
| Sentence 3: legitimate release (close, then open after the recorded end, same release id) | F:163, F:166, F:170, F:178 |
| Sentence 3: legitimate replacement (Todo, relaunch notice turn, then one brief with a new binding after the durable exit) | F:203, F:208, F:216, F:222, F:228 |

## Controls

| Fault | Patch | Rows name | Expect | Evidence (round 4, final code) |
|---|---|---|---|---|
| 1 restore the former local stop | existing 1.patch | native_task, fallback_task | task stop committed [0-9]+ intake events, want 0 | run 20270102T130236Z-c7207b6bc9e9-6ca7: both subtests first fail with "task stop committed 1 intake events, want 0 (after the first request, whose reply was lost)" (F:327, reported at the callers F:118 and F:280) |
| 2 restore the release close | existing 2.patch | native_task, fallback_task | task stop changed Dispatch (writes\|task and release state) from | run 20270102T130235Z-455f9759a5a2-649e: both subtests first fail with "task stop changed Dispatch task and release state from" (F:331) |
| 3 normal shutdown unavailable | NEW 3.patch (every runtime stop and release point of the supervisor, and the released-launch direct stop, return an error) | native_task | after the Backlog move the original launch [0-9]+ of attempt \S+ is still alive | run 20270102T130236Z-b93b1887af01-6f7b: native_task fails at F:137 "after the Backlog move the original launch 1 of attempt ... is still alive" (39.4 s, the 25 s wait); fallback_task passes (it has no Backlog part) |

Fault 3 already has the built-in control_case row (launcher_stop_is_unavailable); it stays. 3.patch is
the first patch for that fault, so it uses fault id 3.

## Runs

- Rounds 1 to 3 (RetireJoined): fallback_task passed on both bases; controls 1, 2 and 3 failed at their Expect
  lines; native_task failed first at the Todo replacement (the relaunch notice came before the brief), then at
  F:154.
- F:154 was a test defect, not a second process: the check compared runtime.Locator values with ==, which
  compares the address of the sandbox member. The recorded stop named the same claim and incarnation
  F:154 and the stop filter now compare by value. The replacement step answers the relaunch
  notice turn (message end, agent start, turn end) before it takes the brief.
- Local, check-cases 41027dfc4ff0: native_task and fallback_task pass.
- Round 4 on the build cluster, check-cases 41027dfc4ff0 and origin/main b317e90be3f3, then origin/main
  c3816b2fe3f4 after main moved (it changed the task launch delivery and the supervisor's relaunch path):

| Ref | Run | Result |
|---|---|---|
| cc-base 854d2f62f1f9 | 20270102T130235Z-854d2f62f1f9-feb5 | PASS, Bazel 18.4 s (native_task 16.9 s, fallback_task 13.1 s) |
| main-base d86b834555f5 | 20270102T130236Z-d86b834555f5-6307 | PASS, Bazel 25.7 s (native_task 23.6 s, fallback_task 18.8 s) |
| cc-1 c7207b6bc9e9 | 20270102T130236Z-c7207b6bc9e9-6ca7 | both subtests red at Expect 1 |
| cc-2 455f9759a5a2 | 20270102T130235Z-455f9759a5a2-649e | both subtests red at Expect 2 |
| cc-3 b93b1887af01 | 20270102T130236Z-b93b1887af01-6f7b | native_task red at Expect 3 |
| main2-base 04fc85edf16b | 20270102T131941Z-04fc85edf16b-1db9 | PASS, Bazel 18.8 s (native_task 17.4 s, fallback_task 13.5 s) |

  The main-base and main2-base refs hold the final file. The four check-cases refs hold the same code with the
  earlier two lines of the test's doc comment (no code change, no line shift). check-cases then moved to
  e85ed1b458bd with census marker files alone, so those runs hold for it. go vet is clean on check-cases
  41027dfc4ff0 and on origin/main c3816b2fe3f4; tools/uncomment -check lists nothing.

## Judgment calls (not product gaps)

- The former client is the plugin's TypeScript tool; the Go test sends the same request. Its body fields
  equal the contracts fixture's recorded field paths for this route (grantId, issue, task).
- Fallback case: the removed handler fell back to the local stop fact only when Dispatch served no workflow
  route. The current daemon imports a positional plan into native Dispatch tasks at boot, so the fallback
  copy is a positional run carried over from the earlier release.
- The words do not ask for an order between the release close and the stop, so the test does not assert one.

## Finds

No product gap found. All three sentences hold on both bases.
Observation for the task-release check (not this check's words): on the Backlog path the tree linger can stop
the original process before the daemon asks Dispatch to close the task release (round 3, check-cases,
the round 3 check-cases base run); rounds 1 and 2 saw the close first.

## Build run receipts (round 4)
Artifact: gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz; run, artifact sha256:
- check-cases base: 20270102T130235Z-854d2f62f1f9-feb5 f16a361fd074da27602a253f6c5b056f226b1b933808fbfc5f141d46a76793ec
- main b317e90be3f3 base: 20270102T130236Z-d86b834555f5-6307 b530c8b85a804358350a6dc4ee3de751936014c57c5facd0c6f9776e29644f48
- main c3816b2fe3f4 base: 20270102T131941Z-04fc85edf16b-1db9 d061838f04066c1505562950b8bc54c4b45fb2524ca25072e9fa37331eafe39d
- control 1: 20270102T130236Z-c7207b6bc9e9-6ca7 6208d0dc4a160c9f0f59e1ced849d0538c12ec74ac6b0ca1e3fdaecbd978bf01
- control 2: 20270102T130235Z-455f9759a5a2-649e bd76f6f4a840148eff75dd4b73fbeee2c9447f11e092066e0354194ef9e95666
- control 3: 20270102T130236Z-b93b1887af01-6f7b 8d5bf6f1b62c1d1d36b555c70566fe728289d71fc8301e4598ee7e8bf8207119
