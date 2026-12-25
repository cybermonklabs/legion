# Mark model, round 5b: the mark core's records and fan-out's copies

Model directory: `tests/models/mark-protocol-r5/` on `scratch/INFRA-8633-mark-model` (cybermonklabs/legion), module
`mark_copy.qnt`. Archive: `mark-protocol-model-r5b.tar.gz` (this report, the model directory, the evidence and
`SHA256SUMS`).

## Sources

- INFRA-7055's mark contract v3 (`dispatch doc-read --issue INFRA-7055 --artifact mark-contract-md --version 3`).
- INFRA-9512's spec v19 and its copy rules v7, which replace the copy design for every core rule; spec v19 governs where
  they differ.
- INFRA-7055's spec v88, "A marked holder (R11)", for the role service: only its claims' release enters this round.
- `r5b-differences.md` names the source line of every rule that round 5b took, changed or left out.

Round 5a (mechanism v13's booking design, removed by INFRA-6725 v30) is history: no REPORT-r5a is written, and
`mark_protocol.qnt` is not rebuilt, since what contract v3 keeps of it is what `mark_copy.qnt` models.

## Tool

Quint 0.35.0, the release binary `quint-linux-amd64` pinned in `.github/ci-tools.yaml` (sha256
97168714b661bda7383383f1104e1482d2fc5bda245ac8f49d292c17464c0b39, checked), with its Rust evaluator 0.8.0 (sha256
774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51, checked). Every run below is bounded random
simulation or a scripted run; nothing is exhaustive. One quint process ran at a time, in the issue's pod.

## Result

No counterexample against contract v3's rows. Two findings against INFRA-9512's spec v19 and copy rules v7, both
confirmed and decided by INFRA-9512's architect (dispatch://INFRA-8633/comment/1d565e7a-688c-48a8-b022-c1942ff69dea):
Q1, a create's `prior` over a deposed process's live copy, which lost an older binding's tombstone early; and Q2, a
repair of `envoy_fanout` from a backup older than a reconciled repair of `envoy_session_marks`, which brought a deleted
record back, against CR10, and in its inferred cases deleted a later standing record or wrote a refused raise forward.
The model now follows the decision, with each old rule as a fault patch. INFRA-9512's reverse order acts the same under
today's rule and the symmetric one. The earlier focused runs found eight faults of the model, each fixed and listed below.
Every planted fault fails its run with its target property. Round 5b's earlier finding F2 (`taken.<sid>` names N
alone) was found against contract v88; contract v3 has no `taken.<sid>`, so F2 is withdrawn, and its history stands as
contract v3's case `otherBindingReturnTest`, with the control `claims-end-by-n-alone` failing it.

## What the model checks

Actors, state, the fourteen properties and the witnesses are in README.md. In short: two sessions of one partition, their
owners with one last intent each, an operator, a move back, the heads view; the two buckets and `envoy_session_ends`;
fan-out's partition owner with its restarts and takeovers, and the deposed or old process whose record puts and copy
batches can still land; the reconcile beside the core and its gate; the pending view and its fenced decision; the three
sources of case m and end (c); the role service's minimal reader; the full bucket, backups, repairs, forced recoveries
and restores.

## Scripted runs

`quint test mark_copy_test.qnt --main mark_copy_test --max-samples 1 --seed 0x51a7`, all 45 runs together at the final
commit 7db408b2: 45 passing, exit 0 (evidence/r5b/final/test.out, which names the commit). The
deposed-owner cases: `deposedCreateAppliedTest`, `deposedCreateAfterEndTest`, `fencedEndBeatsDeposedRaiseTest`,
`noLiveHeadCaseMTest`, `notOwnerThenDeposedCreateTest`, `plainStartEndWaitsTest`, `crashRaiseBeforeRecordTest`. The
refusals and retries: `refusedRaiseRewritesCopyTest`, `crashRefusedRaiseTakeoverTest`, `endRefusedRetriedTest`,
`endThenRaiseRefusedRestartTest`, `endBOverARefusedFullTest`. The recoveries: `marksRepairRestoresRecordTest`,
`marksRepairDeletesRestoredTest`, `restoreEndsRepublishTest`, `forcedBothKeepsEndTest`,
`fanoutRepairRewritesCopiesTest`, `tombstoneFanoutAloneTest`, `lateMarkAtTombstoneTest`. The rules that round 5b
changed: `activationTermCopyTest`, `notOwnerTest`, `mEndNoHeadTest`, `moveBackCaseMTest`, `sessionEndsCaseCTest`,
`endBOverATest`, `refusedFullUnderGateTest`. One run for each fault, `otherBindingReturnTest`, and the runs of Q1 and
Q2 as decided, the reverse order, the end clock and CR3: `replayOverLiveCopyTest`, `replayOverLiveCopyTwinTest`,
`fanoutRepairAfterMarksRepairTest`, `fanoutRepairTombDeletesLaterTest`, `fanoutRepairRefusedRaiseForwardTest`,
`reverseOrderRepairsTest`, `forwardEndClockTest`, `deposedCopyAcrossRestoreTest`, `deposedCopyAcrossRepairTest`,
`deposedCopyAfterRestoreTakeoverTest` and finding A's `fanoutRepairInsideMarksReconcileTest`.

## Faults

`tools/runcopyfaults.sh` applies each patch of `faults/` to a copy of the model directory and runs its scripted run
(`quint test --match ^<run>$ --max-samples 1 --seed 0x51a7 --verbosity 3`); "caught" means the run exits 1 at an
`expect` of its target property. All 14 caught, at the final commit 7db408b2 (evidence/r5b/final/faults/):

| Fault (the old or control rule) | Run | Property violated |
| --- | --- | --- |
| `copy-batch-without-owner-key` | `deposedCopyRefusedTest` | `noDeposedCopy` |
| `record-put-without-cas` | `deposedRecordRefusedTest` | `versionRises` |
| `fence-ends-with-live-head` | `fencedApplyWithHeadTest` | `caseMOnlyWithoutHead` |
| `fence-applies-without-head` | `fencedCaseMWithoutHeadTest` | `appliedOnlyLive` |
| `fanout-alone-writes-raise-forward` | `fanoutRepairRaiseBackTest` | `refusedNotForward` |
| `missing-record-forward-whatever-changed` | `fanoutRepairKeepsDeletedTest` | `tombstoneHolds` |
| `writeback-tombstone-of-refused-create` | `refusedRetryAnsweredRefusedTest` | `endedIsTrue` |
| `fanout-alone-tombstone-deletes` | `tombstoneFanoutAloneTest` | `believedMarkStands` |
| `claims-end-by-n-alone` | `otherBindingReturnTest` | `claimsKeptWhileStanding` |
| `reconcile-leaves-record-without-copy` (a reconcile reads a record with no copy key and does not rewrite it) | `fanoutRepairRewritesCopiesTest` | `settledAgree` |
| `repair-inside-reconcile-unexempt` (finding A's exemption clause removed) | `fanoutRepairInsideMarksReconcileTest` | `tombstoneHolds` |
| `copy-batch-without-owner-key-after-restore` | `deposedCopyAfterRestoreTakeoverTest` | `noDeposedCopy` |
| `prior-of-live-copy-absent` (Q1's old rule) | `replayOverLiveCopyTest` | `priorKeepsTombstone` |
| `marks-change-by-marks-identity-alone` (Q2's old rule) | `fanoutRepairAfterMarksRepairTest` | `tombstoneHolds` |

## Simulation

`tools/simcopy.sh . final-sim-<seed> <seed> 300 60`, every hold invariant named, at the final commit 7db408b2: seeds
1, 2 and 3, 300 samples of 60 steps each, no violation (exit 0; evidence/r5b/final/sim/). This is bounded random
simulation, not an exhaustive check. Random runs seldom reach the deposed-owner paths: `raiseWrittenBack`,
`reconDeletedRecord` and `endRetryLanded` were reached by none of the 900 traces, and `fencedApplyLanded`,
`pendingSetAgain` and `deposedWriteCopied` were missed by at least one seed each. The scripted runs and the focused
starts cover them.

## Focused simulation of the deposed-owner paths

`mark_copy_focus.qnt` (from `tools/mkcopyfocus.py` and the 45 runs' ITF traces at 7db408b2; regenerating it there left
it unchanged) puts the state of eleven scripted runs, right after a named step, into eleven init actions inside the
deposed-owner, refusal and recovery paths. `tools/focuscopy.sh . <out> 81 200 40` simulates from each, 200 samples of
40 steps, seeds 81 to 91, with every hold invariant: all eleven hold at the final commit 7db408b2 (exit 0;
evidence/r5b/final/focus/), and between them they reach every witness (`raiseWrittenBack` 120 traces from six starts,
`reconDeletedRecord` 97 from `initMarksRepairedTomb`, `endRetryLanded` 16 from three starts, `deposedWriteCopied` 18
from six starts).

Fix 1 below predates the write-back after a compare-and-set refusal (finding B): with that write-back the state it
describes no longer arises, and the relaxed `agree` stays as it is.

The earlier focused runs found eight violations, each a fault of the model, not of the sources; each is fixed, and the
runs named here pass:

1. `settledAgree` (start `initDeposedCreateInFlight`, seed 41): the deposed create lands before the new process's own
   create of the same mark; the new process's record put is refused, fan-out reads again and answers the mark again,
   and its copy keeps one version above the record. No rule rewrites a copy from an older record, and every later
   reconcile branch leaves the same state, so the property now asks for the same state with the copy at the record's
   version or above.
2. `endedIsTrue` (start `initDeposedRaiseInFlight`, seed 43): the ghost that records ends a record took missed an
   ended record written by a deposed flight landing (case m of a process deposed before its write landed). The ghost
   now counts it.
3. `refusedNeverStands` (start `initNoHeadInFlight`, seed 44): at a takeover the replay at P answers S's mark
   `not_owner` with no write; the old process's create then lands before the reconcile's listing, so its copy matches
   the record and the reconcile settles S with nothing. The session's stored retirement, held until S is settled, then
   ends the record with (c), as `retire`'s (m) does after a move back. The property now exempts a mark whose binding
   no live head names, and `notOwnerThenDeposedCreateTest` scripts the whole path to the (c) end.
4. `settledAgree` (start `initDeposedRaiseInFlight`, seed 43, after fix 2): the full bucket refused the record write of
   an end (b) over a recorded end (a) at one N. The model's background retry, its reconcile's forward branch and its
   quiet state knew only an end over a standing record. All three now take every end that `fanEnd` applies;
   `endBOverARefusedFullTest` scripts the retry.
5. `settledAgree` (start `initRefusedRaiseFull`, seed 46): the same gap for an end of N=2 over a record ended at N=1
   (the raise of N=2 was refused full, and the owner then ended N=2), refused full in its turn. Fixed by fix 4.
6. `settledAgree` (start `initDeposedRaiseInFlight`, seed 53): a deposed raise lands between an end's copy and its
   record write, at the version the end's copy took; the end's record write is refused, and fan-out reads again and
   applies the end again. Copy and record then carry one version, and the copy is of the later term, which wins (copy
   rules v7). The model's "end ahead" test now takes the later term at one version.
7. `tombstoneHolds` (start `initMarksRepairedTomb`, seed 59): a repair of `envoy_session_marks` brought back a
   record that fan-out had deleted, and a repair of `envoy_fanout` from the same backup then lost its tombstone before
   the marks reconcile ran, so nothing deletes the record. The copy rules' repair rests on a current copy store, so the
   model counts this loss as the copy's, as under the whole-store restore. The other order (the marks reconcile ends
   first) was Q2.
8. `noDeposedCopy` (starts `initDeposedCreateInFlight`, seed 61, and `initEndAndRaiseRefused`, seed 68): a copy batch
   in flight across a whole-store restore or a repair of `envoy_fanout` landed, because the restart's owner-key write
   took the batch's revision again. The sources draw exactly this: copy rules v7 line 9, "a deposed owner whose copy
   put passed against a restored owner key's revision before its partition was taken over cannot leave a tie that no
   rule settles", and CR3 (line 310), "as a deposed owner's copy put that passed against a restored owner key's
   revision leaves them"; line 151: "After a restore, sequences start again from the backup's". So the model keeps such
   batches, and the ghost `acrossRestore` exempts them from `noDeposedCopy`; the term then settles the tie (CR3). The
   exemption names the batches in flight at the restore and ends when each lands, is refused or is lost; a later
   deposed copy of the same session counts, as copy rules line 16 requires. `deposedCopyAcrossRestoreTest` and
   `deposedCopyAcrossRepairTest` script the two failures' paths: both pass with the exemption and both fail without it
   (QNT508; evidence/r5b/across/). `deposedCopyAfterRestoreTakeoverTest` loses a batch across a repair, then deposes a
   later copy batch of the same session by an ordinary takeover; fault `copy-batch-without-owner-key-after-restore`
   lets that batch land, and `noDeposedCopy` catches it, where an exemption keyed by session (the first form) hid it.

## Q1 and Q2, as INFRA-9512's architect decided them

Both were found by this round, confirmed by a fresh reader against the sources (dispatch://INFRA-8633/comment/97da0ca2-f17f-429c-bf49-ed7e511f7517),
and decided in dispatch://INFRA-8633/comment/1d565e7a-688c-48a8-b022-c1942ff69dea, which is the source until spec v20
and copy rules v8 publish. The model follows the decision; each old rule is kept as a fault patch.

**Q1, a create's `prior` over a live copy.** Spec v19 line 125 named `prior` "absent where no copy stood or the whole
older tombstone". At a takeover the replay at P does not wait for the reconcile (line 135), so the new process can
create over the deposed process's live create copy; the model took `prior` absent (`priorOf`), and a full bucket's
refusal then purged the key: binding 1's tombstone, kept 96 hours so that a late or redelivered mark of binding 1 at or
below its N is answered ended (copy rules line 33, CR6), was gone early. Decided: a create over a live create copy with
no record takes that copy's own `prior`; a key that holds only `pending` counts as no copy, and a tombstone that holds
`pending` counts as a tombstone. `replayOverLiveCopyTest` now ends with binding 1's tombstone on the key;
`replayOverLiveCopyTwinTest` shows the deposed twin covered by the owner's end (a) (CR43). New invariant
`priorKeepsTombstone`; fault `prior-of-live-copy-absent` (the old rule) fails it on `replayOverLiveCopyTest`.

**Q2, a repair of `envoy_fanout` from before a reconciled repair of `envoy_session_marks`.** `marks-identity` lives in
`envoy_fanout` (copy rules line 92), so such a repair rolled it back, fan-out took the repair as a change of both
stores, and the union wrote forward a restored copy whose record the marks reconcile had deleted (against CR10).
Decided: `fanout-identity` in `envoy_session_marks` also holds the marks identity under which partition 0 wrote it;
where it names the current marks identity, `envoy_session_marks` counts as unchanged whatever a present
`marks-identity` says (the model's `fidMid`). `fanoutRepairAfterMarksRepairTest` now runs as `envoy_fanout` alone:
the record stays deleted, its tombstone is written again, and that reconcile stores no restore wake. Fault
`marks-change-by-marks-identity-alone` (the old rule) fails `tombstoneHolds` on that run. The two cases inferred from
Q2 were reached under the old rule and pass under the decision:

- CR11's case, `fanoutRepairTombDeletesLaterTest`: under the old rule, the restored tombstone (version 3) deleted T's
  later standing record (version 1, a create with no copy key), which T's owner had been told was applied; no
  invariant failed only because T's owner held a restore wake. Under the decision the tombstone is rewritten from the
  record, and T's mark stands.
- CR12's case, `fanoutRepairRefusedRaiseForwardTest`: under the old rule, S's refused raise of N=2, caught by the
  backup between its copy and its write-back, was written forward and stood until the owner's end (a) of that N.
  Under the decision it is written back from the record.

**The reverse order (asked by INFRA-9512).** `reverseOrderRepairsTest`: after a backup, S's ended record is deleted
and T is marked; `envoy_fanout` is repaired from the backup and its reconcile ends (`envoy_fanout` alone); then
`envoy_session_marks` is repaired from the same backup, which today's rules read as a change of both stores. The same
run under the symmetric rule (a present `fanout-identity` that differs counts as no change of `envoy_fanout` where
`marks-reconciled` names its current identity) as a scratch patch gives identical ITF traces in all 44 states, though
the readings part at the marks repair (state 36 on: `fanoutChanged` true under today's rule, false under the symmetric
rule; `marksChanged` true in both). They act alike because, while `envoy_session_marks` changed, only one reconcile
branch reads `envoy_fanout`'s change, a record with neither a copy nor a tombstone (CR19), and after `envoy_fanout`'s
reconcile no session is in it. [INFERENCE] One would need the reconcile's tombstone (keep 96 hours) purged before a
marks repair from a backup at most 72 hours old.

## Open findings from the final focused run

The focused run on the decided rules (seeds 81 to 91) found three violations: one is accepted as a loss of two repairs
(A), one led the model to write back on every refusal (spec v19 line 125) and leaves an open question for INFRA-9512 on what the owner is told (B), and one was a gap in a property that a written
rule covers. Their traces are in `evidence/r5b/focus-final/`.

**Finding A, a repair of `envoy_fanout` inside the marks reconcile (`tombstoneHolds`, start `initMarksRepairedTomb`,
seed 89). Accepted by INFRA-9512's architect, with its cost stated, and pinned by CR76, INFRA-9512's case at
dispatch://INFRA-8633/comment/d9d7f5c6-1fa2-423a-8429-bc73e8c1017b, not yet in copy rules v7.** A repair of
`envoy_session_marks` brings back S's deleted, ended
record, and its reconcile deletes it again by its tombstone. Before that reconcile writes `marks-reconciled`,
`envoy_fanout` is repaired from the same backup. `fanout-identity` was then never written under the new marks
identity, so the decided rule counts a change of both stores, and the union writes forward the restored copy, ended
(a): the deleted record comes back, ended, and goes again `EndKeyKeep` after the forward write (spec v19 line 122). A
fresh reader judged it "holds but harmless": a repair of `envoy_fanout` inside an unfinished marks reconcile is a real
change of both stores, the class of fix 7, and reading it as `envoy_fanout` alone would be worse. The identity rule is
unchanged; `repairFanout`'s copy-loss exemption now also covers a session that the unfinished reconcile has already
deleted, as fix 7's covers the earlier order. `fanoutRepairInsideMarksReconcileTest` follows the path (marks repair,
its reconcile deletes S, `envoy_fanout` repaired before `marks-reconciled`), and fault
`repair-inside-reconcile-unexempt`, without that clause, fails `tombstoneHolds` on it.

**Finding B, a record write refused by compare-and-set (`settledAgree`, start `initPlainStartInFlight`, seed 85). The
write-back is in the model; what the owner is told is an open question for INFRA-9512 (below).** At a plain start this process creates S's mark N=2; the deposed
process's create of N=1 lands first, so this process's record write is refused by compare-and-set, and the model
dropped the write with its copy of N=2 as written. Spec v19 line 125: "Where the store refuses the record's write, it
first returns its own copy in `envoy_fanout` to its state before the mark: a create's copy holds `prior` ... a refused
raise rewrites the copy from the record as it stands". The model now writes back a create's or a raise's copy on every
refusal of its record write, a compare-and-set refusal as well as a full bucket, and then answers the mark refused
with its reason, as contract v3 rows 2 and 3 (lines 16-17) answer a mark whose record write is refused for another
reason (spec line 125's own next words, "It then answers refused: full", are for the full bucket; the model's answer
carries no reason). A raise writes back from the record as it then stands, keeping the end its copy holds; the first
rerun found it taken from the record it had read (seeds 83 and 86), which the "as it stands" wording corrects. Where a
refused create's write-back leaves a record with no copy key, fan-out rewrites the copy wherever it reads the record,
"a record with no copy key among them" (spec v19 line 135; contract v3 row 3, line 17), so `quiet` leaves that state
out only while such a read is still owed: a mark of the session not yet taken, an end key not yet answered, or an
answer the owner has not heard. Once none is owed the copy must agree, since copy rules line 67 has a repair of
`envoy_session_marks` alone delete a record with neither a copy nor a tombstone (CR6, CR43). Fault
`reconcile-leaves-record-without-copy`, a reconcile that reads such a record and does not rewrite its copy, fails
`settledAgree` on `fanoutRepairRewritesCopiesTest`. `settledAgree` itself is unchanged.

*Open question for INFRA-9512.* At a takeover the replay at P creates over the deposed process's live copy; the
deposed record put of the same mark lands first; this process's compare-and-set is refused; its write-back removes or
tombstones the copy, and the owner is told refused (model lines 472 and 497 at 7db408b2) while that mark's own record
stands. `refusedNeverStands` lets this pass through the refused answer still on the lane and then the owner's end
intent (lines 1022 and 1024). It fails safe, since the owner's end (a) of that N then ends the mark, but a suspend that
applied is reported refused. For a compare-and-set refusal whose record now holds the same mark, should fan-out answer
refused (contract v3 rows 2 and 3, lines 16-17), as the model does, or answer again from the record (spec v19 line
135, the reanswer case of contract v3 row 3)?

**Fixed: an end intent whose key a restore of `envoy_session_ends` lost (`refusedNeverStands`, start
`initRaiseCopiedCrash`, seed 86).** S's raise of N=2 was refused full, a retry of that N sent before the refusal
reached the owner was applied once room freed, and a restore of `envoy_session_ends` then lost the owner's end (a) of
N=2. The owner still holds that end intent, and "each owner puts its last intents again" on the new identity (contract
v3 row 15, line 29; spec v19 line 305: "At a restore wake, an owner puts its last intent again for every session whose
mark it ended within the age of the oldest admitted backup"). `refusedNeverStands` now also exempts a refused mark
whose owner holds the end intent of that N.

## Open work that this round does not carry

Group C of `r5b-differences.md`, the role service of INFRA-7055's spec v88 "A marked holder (R11)" and contract v3
row 10, is owned by INFRA-9604 (task mark-model). Its inputs from this round:

- The rows (r5b-differences.md, C1 to C10, with their lines): claims under the mark (soft claim refused at every
  presence age, reap and gone test leave the role, a hard claim takes it and raises the epoch, the mark raises no epoch;
  spec v88 line 689, the decision table at line 704, contract v3 row 10 line 24); the end and today's rules at the
  first read that shows ended or absent, with presence (line 689); the fresh fence put for each decision that takes a
  role, which takes nothing at a full bucket (line 689); the answers to sends by caller kind, with the 72-hour keep
  and no extended expiry (table rows 4-7, line 689 "Role mail"); "none waits" with its order, withdrawn by a claim
  (line 689, table row 8); the held wake and the minute pass (table row 9); the cannot-read column (table, last
  column); and a new marks identity, which makes the role service read every mark again before it reaps, with no move
  (line 722).
- Row 12's candidate controls (contract v3 line 27; spec v88 line 689 "The model"): `soft-claim-takes-marked-holder`,
  `reap-takes-marked-holder`, `mark-protects-after-end`, `wake-scoped-by-other-mark`, `same-n-retry-wakes-again`, with
  its two inputs (two marks of one session with different project sets, a same-N retry that rewrites `mark.<sid>`).
- F2's history as contract v3's case: `otherBindingReturnTest` and its property `claimsKeptWhileStanding`, with the
  control `claims-end-by-n-alone`.

## Modelling choices and bounds

- Sessions S and T of one partition; suspend numbers 1 to 2 for each binding, bindings 1 to 2; a tick is 24 hours,
  the stream's age 3 ticks, `EndKeyKeep` and the tombstone keep 4 ticks, time to 10 ticks; at most 3 disruptive events
  (stops, takeovers, repairs, recoveries, a full bucket) and 6 mark messages in a trace.
- One write sequence of the partition owner at a time; the reconcile runs beside it. A forced recovery falls back to a
  lagging replica's point, a prefix of the log. A session comes back under a new binding only once its owner holds no
  intent of the old one; a new binding's suspend numbers start at 1.
- The role service is a minimal reader: claims under a binding, released on a read under a current `marks-reconciled`
  that shows that binding's mark ended, or the record absent; presence is left out. It takes each read's ended state
  into `seenEnd` only so that the N-alone control can be written.
- The record written from a copy (`recOf`, by the reconcile's forward write or an end's retry) takes the write's own
  time as an ended record's clock, as spec v19 line 122 has it ("the record's own clock, which a restore keeps and a
  forward write moves later"); before this round's change it kept the copy's time. `forwardEndClockTest` shows the
  clock at the forward write's time; every other run passes unchanged, since none checked an end clock. Its effect:
  an ended record that a forward write brings back waits `EndKeyKeep` from that write before fan-out deletes it.
- `priorOf` follows the Q1 decision. Before it, the model read spec v19 line 125 as "absent" for a live copy; the
  sentence can also be read as "the state before the mark", which is what the decision chose.
- The applied answer after a create's or raise's record write (`fanAnswer`'s `val ok = liveHead(...)`, line 519 at
  7db408b2, 498 at 6400791e) asks for a live head of the mark's binding (`liveHead`). The spec states that binding test
  only for a pending view's decision (spec v19 line 135); after a plain write it asks for no head test. Loosened to the
  spec (`val ok = not(endStands(...))`, a scratch patch) at 7db408b2, all 45 scripted runs still pass, so no run
  depends on it (evidence/r5b/final/line498-loosened.out).
- Two limits of the `settledAgree` exception (finding B): fault `reconcile-leaves-record-without-copy` disables only
  the reconcile's rewrite of a copy; no fault disables the core's own rewrite (`fanCopyFromRecord`). And `readOwed`
  also counts a mark past the checkpoint that is older than the stream's age, which `fanMark` skips without reading the
  record, so the exception can last up to 72 hours longer than needed; it stays bounded.
- Left out (r5b-differences.md B13): `held.<sid>`, `markheld.<sid>`, unreadable keys, `reconcile-gen` and the fence F,
  `wake-key`, the repair's counts and `restored`, the first turn-on and the marks-off setting, the end key's raw-block
  checks, the contexts' absence rules, the wakes, more than one partition.

## The manifest entry

`manifest-entry.json` in the model directory (id `mark-copy`, owner INFRA-7053, kind quint): the fourteen hold
properties, five witnesses, the faults of `tools/copy-faults.json`, a `ci` depth (limit 5 minutes, seed 0x51a7, 300
samples of 60 steps, timeout 4 minutes) and a `deep` depth (20,000 samples of 80 steps and an exhaustive run).

Limits of the entry. It validates: with the entry added to `tests/models/manifest.json` in a full checkout,
`go -C tools run ./models/cmd/models validate` printed "manifest: valid (26 models)", exit 0, first at 7d33c576 (when
the two changes below were made) and again at 7db408b2 with the 14 faults (evidence/r5b/final/validate.out). It took two
changes: the `ci` limit came down from 10 to 5 minutes (the validator's bound; the simulation timeout to 4 minutes),
and `depths.ci.faults` was removed, since the validator's fault module is a module whose runs each start with one
planted fault and declare a witness `caught_<fault>`, which `mark_copy_focus.qnt` (focused starts) is not.
`manifest.json` is not committed: INFRA-9512's architect takes the model after this round and decides whether and how
it joins the repository's manifest. As the entry stands, CI would run each fault as a patch at `ci` and judge it by
random simulation alone (`ci` has no exhaustive stage), and 300 samples of 60 steps would likely not catch these
faults: each needs a specific sequence (a restore or repair inside a reconcile, a deposed write landing at a given
point, a full bucket at a given step) that the scripted runs drive and random traces seldom reach (the random runs
here reached `raiseWrittenBack`, `reconDeletedRecord` and `endRetryLanded` in none of 900 traces). Two ways it could
join CI: a fault module in the validator's sense, whose runs start with each planted fault and reach `caught_<fault>`
(the focused starts could seed it); or the faults left to `deep`, where the exhaustive stage decides them.

## Commands and their exit statuses

All with the pinned Quint 0.35.0 (`QUINT_HOME` holding its Rust evaluator 0.8.0), one quint process at a time, in the
issue's pod, at the final model unless named otherwise. Paths are relative to `tests/models/mark-protocol-r5/`.

| Command | Exit | Result |
| --- | --- | --- |
| `sha256sum -c` on `quint-linux-amd64` and the evaluator tarball | 0 | both digests match |
| `quint typecheck` of `mark_copy.qnt`, `mark_copy_test.qnt` and `mark_copy_focus.qnt` | 0 | evidence/r5b/final/typecheck.out |
| `quint test mark_copy_test.qnt --main mark_copy_test --max-samples 1 --seed 0x51a7` | 0 | 45 passing (evidence/r5b/final/test.out) |
| `tools/runcopyfaults.sh <out>` (from the repository root) | 0 | 14 faults, each run exit 1, each caught on its target property (evidence/r5b/final/faults/) |
| `tools/focuscopy.sh . <out> 81 200 40` | 0 | 11 starts, every hold invariant holds (evidence/r5b/final/focus/) |
| `tools/simcopy.sh . final-sim-<s> <s> 300 60`, s = 1, 2, 3 | 0 | no violation (evidence/r5b/final/sim/) |
| `quint test ...` with `fanAnswer`'s head test loosened to the spec (scratch) | 0 | 45 passing (evidence/r5b/final/line498-loosened.out) |
| `go -C tools run ./models/cmd/models validate` (repository root, the entry added to `tests/models/manifest.json` in the scratch tree only) | 0 | manifest: valid (26 models) (evidence/r5b/final/validate.out) |
| `quint test ... --match '^reverseOrderRepairsTest$' --out-itf`, model as is and with the symmetric rule (scratch, at aa821efb) | 0, 0 | identical traces, 44 states |
| `quint test ... --match '^deposedCopyAcross(Restore\|Repair)Test$'`, with and without `acrossRestore` (scratch, at a6e1d7f9) | 0, 1 | pass with it, QNT508 without (evidence/r5b/across/) |
| `tools/mkarchive5b.sh <out>` | 0 | `mark-protocol-model-r5b.tar.gz` and its sha256 |

Every output in evidence/r5b/final/ starts with the line naming the commit it ran at, 7db408b2.
