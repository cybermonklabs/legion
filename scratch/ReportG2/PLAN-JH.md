# JoinedHeadKept plan (ReportG2, worktree e, branch -> push HEAD:infra-6532/progress-e-wip)

## Rulings (ProgressProof, 2026-12-19) -- all accepted, all DONE in Fact.lean unless noted
- (B): drop acceptance_releases' `hJ` by a KeptAll field JoinedHeadKept, proved over every event and write.
- readyMove: needs = []. joinAnswer: attests -> head ≠ "". engineMove: start premise needs = [];
  `implements old = false -> t.jh = old.jh ∨ t.jh ≠ ""`; named gap G `(taskAt s i).wait ≠ WaitJoin`
  (ClassifyJoinWait trigger (1); LEGION 11:10:53Z signOffRefusal: when ProgressProof relays SignoffJoinedHead's new
  head, MERGE it into e (fast-forward of signoff-joined-head b29379af) and DROP this gap by its theorem).
- G7 passHead: implements old = false -> passed = true.
- startRun: `∃ t ∈ s.tasks, t.id = r.task ∧ t.at = r.place ∧ running ∧ wait ""` (separate conjunct; CloseG2 also
  changes startRun in worktree c).
- runStarted (both): `∀ t, ¬ Unstarted t → wait = WaitJoin ∨ needs = []` AND `∀ r ∈ s.runs, ∀ t, t.id = r.task →
  ¬ Unstarted t ∧ t.wait ≠ WaitJoin`.
- replan: plan contract (L) noImplementer; AND `∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) →
  ∀ r ∈ s.runs, r.task ≠ t'.id`. newRun: implements noPlanTask = true. defaultPlanAtClose: line.any implements.
- reviewHandler/roundSettle: named gap G, FIRST JOIN only: `wait = WaitJoin → (∀ r ∈ s.runs, r.task ≠ id) →
  handler leaves tasks`. LEGION ruled 11:30:16Z option (a) FirstJoinRejoin (infra-6532/first-join-rejoin on 1921529e):
  when relayed, MERGE into e and DROP this gap by its theorem. (2a) fidelity; (2b) unreachable (approveAttestation).
- Input contract ReadsCommit (L): new separate FactLoads field `readsCommit` (DONE, c3dde932).
- STOP rule: any route that breaks a release lemma or registered theorem: STOP and report.

## Commits on -wip so far
b8c1cf9c witness readyMove_unjoined; 17882e74 narrowings; c3dde932 ReadsCommit; ... 3a5b...(LastAccept by places);
f38e8956 merge 9610de69 first-join-rejoin (joined_waits restated joined_rejoins + joined_waits_old_false);
1506175c gap dropped on reviewHandler/roundSettle, JG/JGt admit WaitAttestation (ProgressProof yes), fj_moves restated;
418a8aff modules.bzl. Acceptance at 418a8aff green (reported to ProgressProof 2026-12-19 ~14:15Z).

## Definitions (ProgressJoinedHead.lean, namespace Workflow.Progress.JoinedHead)
LastAccept u (by places); Reads a u := a ∧ implements u = false ∧ LastAccept u;
JGt a u := Reads a u → jh ≠ "" ∨ (WaitJoin ∧ running) ∨ (WaitAttestation ∧ running) ∨ Unstarted ∨ done ∨ verifying;
RunJ; InputsJ a s := ∀ u ∈ tasks, Reads a u → jh = "" → joinedInputs = [] (UNCOMMITTED, added 14:2xZ);
JoinedHeadKept s := contract ∧ RunJ ∧ (∀ u, JGt) ∧ InputsJ.

## Walk (scratch/ReportG2/jh/walk-wip.lean, target Cores/Workflow/ProgressJoinedHeadWalk.lean)
TaskJH a i T: shape; Reads → (¬Unjoined T → a.jh ≠ "") ∧ T.jh = a.jh ∧ T.inputs = a.inputs ∧ RefJH a's task.
Heads FROZEN for read tasks: keepAttestations (only core head writer) is anchored: the report walk starts at
takenSt (anchor_takenSt, AnchorOut). Event level: TaskOut / JHOut / AnchorOut; jhOut_ofR, JHOut.kept,
step_joinedHeadKept. settlePass moves only implementing or joinedCurrent tasks (hasHead_of_current,
joinInputs_heads, RefJH).

## State at the stop (e-wip after 25121a6e; date -u at commit)
- Merged origin/infra-6532/progress 43fbfcde (replan: ours' hI/hR≤/hJI then theirs' rows-kept/within-line;
  HeadsNarrowed.replan h1..h12; HeadsRoutes +2 args; KeptAll fields ... frame, joinedHead, pull; noPlan_releases).
- Finding (sent to ProgressProof): merged joinIds makes joinedCurrent vacuous (JC.lean vacuous_current, kernel-checked).
  Fix applied: JGt/Unjoined attestation case = WaitAttestation ∧ running ∧ firstAttesting ≤ at ∧ attestedInputs s u at ≠ [].
  Unjoined now takes the reference state (Unjoined a T). hasHead_of_current uses joinIds_of_attested + waitGuard.
- Walk split: Cores/Workflow/ProgressJoinedHeadWalk.lean (stepping walk) + ProgressJoinedHeadEvents.lean (events,
  review writes). scratch/ReportG2/jh/walk-wip.lean is the old draft (delete once green).
- TaskJH lemmas take every equality explicitly (autoParams blocked expected-type propagation).
- Last Walk build (w2.log, before the merge) had 3 errors, all edited since: enter's run-head closer (hasHead_of_entered
  with named holdsStart args), engineFinishPass (forIn_counter proof: name clash + counter var). w3.log = post-merge build.

## Remaining (in order)
1. Walk green (w3.log), then Events: compile; expected spots: anchor lemmas' TaskOut, jhOut_report RerunSafe,
   step_joinedHeadKept/JHOut.kept (kept_of_parts), engineSettleReview/settleOut line bounds.
2. Writes: new Cores/Workflow/ProgressJoinedHeadWrites.lean from scratch/ReportG2/jh/writes.lean: kept_congr (needs
   attestedInputs_congr, out), kept_withTask via kept_of_parts + rerunSafe_withTask (map_set_eq helper), PassedJ per
   write, RerunSafe per write (endTasks → ended; openChange/newRun/readmit runs = [] ; runStarted no done task;
   engineMove: taskAt has a head), replan via Heads.implInputs_replan (as replan_failHeld) with StartsKept s,
   reviewHandler/roundSettle RerunSafe via Heads.reviewHandler_ended (CalmAs) / reviewHandler_outOfWorkflow /
   JHOut.doneNoRun, the new replan premises; factOf_joinedHeadKept with KeptAll's starts; update factOf_keptAll's call.
3. acceptance_releases: derive hJ from JoinedHeadKept (drop hJ); register Walk/Events/Writes (modules.bzl generate,
   step-workflow.json, README), guards; acceptance (both entries + archives, TestLean_ both, names both ways, go test,
   generate -check).

## State at 2026-12-19 19:05Z (date -u); e-wip 5583ba2c
- Go tests removed from e and pushed (494d0498; they live on progress-contract-tests 85cf6333).
- CarriedJ dropped: the 8th conjunct is `RerunSafe s` (out ∨ Heads.EndedState ∨ DoneNoRun), defined in
  ProgressJoinedHead. m6.log: ProgressJoinedHead, ProgressRelease, Faults.ProgressVersionOverEnded (v2c: m needs a)
  and the walk's imports built, 96/96 jobs, 0 errors.
- The walk was edited after its last compile. Errors of the compile started ~19:00Z (older text): jh/w-1904.log.
  Known fixes: `MergedNeverBack.firstAttesting_of_line` does not exist (prove firstAttesting depends on the line
  alone); the `keepGen` call at ~1066 has a wrong arity; `attested_ok` unknown (engineReturnAttested); startsJH_of_kept's
  passedHead case; the heartbeat timeout at ~2554 (afterTaken_ow's repeat-first chain).
- writes.lean not yet ported to PassedJ/RerunSafe: each write needs its output's RerunSafe and PassedJ.

## State at 2026-12-19 ~18:50Z (merge of 05e22ad4 resolved in e's tree, UNCOMMITTED; UU entries need `git add`)
Decisions (ProgressProof yes): (i) RunJ reads runs at or before the place; (ii) JGt attestation disjunct carries
`firstAttesting u ≤ u.at`; (iii) PassedJ; (iv) CarriedJ (carried unmerged, no head -> no run); step_joinedHeadKept takes
`RerunSafe s` (out ∨ Heads.EndedState ∨ DoneNoRun), to be derived from HeadsInv+Shape+PassedJ+CarriedJ at KeptAll level.
Probe scratch/ReportG2/RR.lean: done-attester rerun moves a done head-less x back to WaitJoin at 1 with its old run.
Edited, NOT yet compiled: ProgressJoinedHead (JGt/RunJ/PassedJ/CarriedJ, 8 conjuncts, routes, not_runJ),
Fact (run premises in <= form), ProgressHeads:7036 (versionChange Nodup named), ProgressRelease:1140 (extra binder),
ProgressKeptAll:113 (.2.2.2.2.2.1), walk-wip.lean header (Unjoined, RefJH, TaskJH with runs/done clause, keepGen/keepAt/
keep/rejoinBack/rejoinWaiting, firstAttesting_le*, RunsJH with place, RejoinOK + rejoinOK_of_{hasHead,mem,done},
guarded rejoinAttester/returnLacking/settlePass/rerunDone/settleAttestations, TaskOut/JHOut/AnchorOut, jhOut_ofR,
RerunSafe/doneNoRun_anchor/afterTaken_ow, jhOut_report, step_jhOut, JHOut.kept, step_joinedHeadKept, startsJH_of_kept).
Last m3.log build (before these edits): only ProgressHeads failed (versionChange positional, fixed since).

## Remaining
1. Build ProgressJoinedHead/ProgressHeads/ProgressRelease/HeadsRoutes/VersionOverEnded; then compile the walk and fix
   (anchor_same/anchor_put/anchor_keepAttestations/anchor_takenSt/AnchorOut.hasHead/jhOut_same need the new TaskOut;
   engineWait/engineRejoinAttester/engineReturnAttested need hf via firstAttesting_le_attested; ended-closer uses
   need `isDone t`; EnterJH.headed callers drop hji; 963/2242/2304 old errors).
2. writes.lean: every write keeps the 8 conjuncts (PassedJ, CarriedJ new); factOf_joinedHeadKept supplies RerunSafe.
3. Copy walk/writes into Cores/Workflow as ProgressJoinedHeadWalk/Writes; register; guards; KeptAll field.
4. acceptance_releases' hJ from JoinedHeadKept; acceptance (names-both-ways.sh + testlean-e.sh); commit + push -wip.
Private PG for Go tests: service reportg2-pg on 127.0.0.1:56491 (LEGION_TEST_PG_DSN=postgres://postgres@127.0.0.1:56491/postgres).
