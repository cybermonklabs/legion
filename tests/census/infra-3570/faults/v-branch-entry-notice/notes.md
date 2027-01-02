- 1: the notice goes only for a scope outcome not told before, so a patch that queues no branch-entry notice is the fault of suppressing the notice of the first approved scope outcome; the one outbox assertion fails with no row.
- 2: the patch keys the told-once record by the approved version, so the unchanged scope of the next approval counts as new and a second notice is queued; the same outbox assertion fails with two rows, the second for version 2.

## Joined scenario test

Test (new file): packages/daemon/internal/daemon/branch_entry_notice_dispatch_test.go,
TestBranchEntryOfATaskThatDoesNotMergeReachesItsArchitectOnceAndHoldsOnlyTheClose. Target
//packages/daemon/internal/daemon:daemon_test_shard_20 (srcs are a glob; Gazelle changes no BUILD file).
Probe refs: base be-cc b0e479cf6794 (check-cases 9a20604a5e99), be-main e75b48059d13 (origin/main 81a9b21091d0),
be-cc-1 e0a4f006d6dd, be-cc-2 7356df446492.

One issue K on a real scratch Dispatch (cmd/dispatch on PostgreSQL), the daemon with its controlled runtime, the
git-backed GitHub stand-in and the real Envoy listener, which relays role messages to K's architect session.
The reader's list asked to extend an envoy gate test; the brief forbids edits to existing tests, so this is a new
daemon-package test that drives the same sequence end to end on real components.

Two small fixtures in the file:
- branchEntryScopedMintGitHub: Dispatch reaches the rig's GitHub through a front that answers a mint for one
  repository with exactly the asked permissions and that one repository, as GitHub does. The rig's shared stand-in
  answers every mint with a fixed wider permission set, which Dispatch's joined-content proof refuses. All other
  requests pass through unchanged.
- branchEntryLand: the protected merge through the signed webhook (as finishFindingMerge), then a wait for
  Dispatch's proof that the joined content landed in the merge commit (workflow_task_carried_heads.landed_sha),
  before the merger reports. Without that wait the merger's report races the proof and gets RUN_REPORT_CONFLICT.

## List items and the assertions that show them (file lines of the newtests copy)

| item | assertion |
|---|---|
| 1 b needs and attests a, a does not merge, b alone merges | :149 Dispatch's plan tasks (a merges=false; b needs and attests a, merges=true); :311 the only merge task is b's generated merger |
| 1 Dispatch's scope of c on a's branch, both versions approved | :197 the approval event of each version exists in Dispatch; :234 (`scoped`, after approval 1 and 2) check c has artifact, branches = [a's branch], compared_nothing and pass_stands no_pull_request_on_branches; :250 version 2 is the same artifact |
| 2 one receipt in the architect session, identity, role, text, c and a | :244 exactly one relayed notice, kind verification-branch-entry, role architect, version 1, exact stored reason naming c, a's branch and a |
| 2 none after the second approval | :255 no relayed notice after approval 2; :360 none after the refused close |
| 3 plan, slots, attempts unchanged; a running, b unstarted | :134 premise (generation 1, a current with no report, no attempt of b); :166 full plan/slots/attempts DeepEqual, :170 a's claim, :173 no task launch, after each approval |
| 4 protected merge admission | :294 Dispatch's gate carries a at b's head and makes b's merger ready; :314 c has no pass at merger start |
| 4 exact delivered b | :321 b's attempt delivered; :328 pull #1 protected, merged, head = b's head, merge = the merge commit; :331 c still has no pass |
| 4 close refused for c | :346 close state open with one blocker CLOSE_CHECK_PENDING whose keys are [c]; :357 the close request refused with CLOSE_CHECK_PENDING |

Barriers: approval N is taken when the daemon's processed_events holds Dispatch's approval event (written after
the notice step in the same reconcile), the outbox holds no queued branch-entry notice of K, and a barrier message
published on the architect role topic comes back through the relay.

## Controls

The diffs are the same as check-cases faults/v-branch-entry-notice/1.patch and 2.patch. 1.BranchEntry.patch and
2.BranchEntry.patch add one alternative to Expect that matches this test's receipt assertion; the old alternative
keeps the existing rows valid. They replace 1.patch and 2.patch.

| fault | first failing message (cluster) |
|---|---|
| 1 (first notice suppressed) | :244 received 0 verification-branch-entry notices after approval 1 (run 20270102T124237Z-e0a4f006d6dd-247f) |
| 2 (dedup keyed to version) | :255 received 1 more verification-branch-entry notices after approval 2 (run 20270102T124238Z-7356df446492-a5ec) |

Base on the cluster with race on: PASS 30.28 s (check-cases), PASS 28.00 s (origin/main).

Build run receipts. Artifact: gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz; run, artifact sha256:
- check-cases base: 20270102T124238Z-b0e479cf6794-47dc 0a167bd1aaddc3975aa89ee3a9395e9b425ffc415c48a9d3b15ae9e62691b10b
- main base: 20270102T124237Z-e75b48059d13-162f 815462c858f5468cebca696178a2faf3046ec71b9101c3c05ee2a034d0ceb02d
- control 1: 20270102T124237Z-e0a4f006d6dd-247f 8409a31af3b3be801242999d23a55e5b8fbfcc12538bcdccac0b40764cbf2b9d
- control 2: 20270102T124238Z-7356df446492-a5ec 8cb71152e7744bc504fecbdb4c03c619b8de39a4f3a43f1691529eaaa1cda1be

## Finds

None.
