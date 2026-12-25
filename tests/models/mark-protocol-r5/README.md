# The mark core's records and fan-out's copies (round 5b): `mark_copy.qnt`

`mark_copy.qnt` checks the mark core of root R18 as INFRA-7055's mark contract v3, INFRA-9512's spec v19 and
INFRA-9512's copy rules v7 state it (the copy rules replace the copy design for every core rule; spec v19 governs where
they differ). `r5b-differences.md` names the source line of each rule that round 5b took, changed or left out. Contract
v3 removed rows 4, 6, 8, 9, 11 and 13 (INFRA-6725 v30), so the model holds no `limit.<sid>`, `taken.<sid>`, charge,
flag, anchor or gate marker. The role service is a minimal reader of `mark.<sid>` for contract v3's new-binding case;
the full role-service model of INFRA-7055's spec v88 "A marked holder (R11)" is INFRA-9604's (task mark-model).

## Actors and state

- Two sessions, S and T, of one partition. Each has an owner with one last intent (a mark of N, or an end), which
  suspends, retries, resumes or abandons (end (a)), deletes its actor (end (b)), and republishes its last intent at its
  own restart or on the restore wake; a session can come back under a new binding, whose suspend numbers start at 1.
- An operator that reads `mark.<sid>` and puts (b) under the `.op` key; a move back of a session (`retire`).
- The heads view: a live head names the session's binding; the session can retire its own contexts.
- `envoy_session_marks`: `mark.<sid>` with its version, the writer's term and its revision; `fanout-identity`.
  `envoy_fanout`: `markcopy.<sid>` (absent, a live copy with `prior`, `pending` and a held end, a tombstone, or a key
  that holds only `pending`); `marks-identity`; `marks-reconciled`; the partition's owner key (its revision and term
  counter, which every activation raises); the checkpoint. `envoy_session_ends`: the owner's key and the `.op` key.
- Fan-out's partition owner: one write sequence at a time (copy batch with the owner key, then the record, then the
  answer); a refused create or raise writes its copy back before it answers; ends retried until they land; the
  reconcile at a start, a takeover or a new identity, beside the core, with its gate; the pending view and its fenced
  decision; the three sources of case m (a move back, a mark that meets no live head over a standing record, and the
  fenced decision over a write-back's pending view with no record); end (c) from the session's own retirement; the
  `not_owner` refusal; the record's delete (tombstone first) and the tombstone's purge after 96 hours.
- The deposed or old process: a record put or a copy batch issued before a takeover or a stop can still land later,
  be refused, or be lost.
- The role service's minimal reader: claims under a binding, released only on a read of `mark.<sid>` under a current
  `marks-reconciled` that shows that binding's mark ended, or the record absent.
- The environment: time (a tick is 24 hours), a full marks bucket, backups, a repair of either bucket from a backup
  (the marks bucket's at most 72 hours old), an empty marks bucket, forced recoveries of either or both buckets to a
  lagging replica's point, the whole-store restore, and a restore of `envoy_session_ends`.

## Properties

| Property | Kind | Meaning |
| --- | --- | --- |
| `settledAgree` | hold | Outside every write in progress, a record and its copy hold the same state, the copy at the record's version or above. A record newer than its copy, or one with no copy key, is left out only while a read that rewrites its copy is still owed (a mark of the session not yet taken, an unanswered end key, or an answer the owner has not heard; spec v19 line 135, contract v3 row 3). |
| `appliedOnlyLive` | hold | A mark is answered applied, and a fenced decision applies it, only where a live head names its owner and binding and no end of that N stands. |
| `endedIsTrue` | hold | A mark answered ended names an end a record took, an end key of that N, or a record or tombstone of a newer binding. |
| `believedMarkStands` | hold | A mark the owner was told applied, and has not ended, stands while the marks are current. |
| `clearedEndHolds` | hold | An end the owner saw answered leaves no standing mark of its N or below. |
| `refusedNeverStands` | hold | A mark answered refused or `not_owner` stands only while the owner's end of its N is still to apply (its key unanswered, or its intent still held after a restore of `envoy_session_ends` lost the key: contract v3 line 29, spec v19 line 305), after a new marks identity, or while no live head names its binding (a deposed create can land after the replay at P answered `not_owner` with no write; the session's retirement (c) or `retire`'s (m), held until the reconcile settles the session, then ends it: `notOwnerThenDeposedCreateTest`). |
| `tombstoneHolds` | hold | A record fan-out deleted does not come back, but where a recovery of `envoy_fanout` lost the copy's writes (a forced recovery, the whole-store restore, or a repair of each store from an old backup, so that the copy store is not current). |
| `claimsKeptWhileStanding` | hold | Contract v3 row 10: the role service never takes another state as the end of a standing mark of the claims' binding. |
| `recordAfterKey` | hold | A record ended by (a) or (b) never goes before its end key. |
| `versionRises` | hold | No write lowers a record's version. |
| `noDeposedCopy` | hold | A copy batch of a process that no longer holds the owner key never lands, but for a batch that was in flight across a restore, repair or forced recovery of `envoy_fanout`, until it lands, is refused or is lost: the new stream's sequences start again from the backup's, so it can land on a reused owner-key revision, as copy rules v7 line 9 and CR3 (line 310) draw, and the term settles it. A later deposed copy of the same session counts (copy rules line 16). |
| `caseMOnlyWithoutHead` | hold | A fenced decision writes case m only where no live head names the owner and binding. |
| `refusedNotForward` | hold | A refused mark's copy is written forward only after a new marks identity. |
| `priorKeepsTombstone` | hold | A create over a live create copy keeps the older tombstone that copy holds as its `prior` (Q1 as decided, dispatch://INFRA-8633/comment/1d565e7a-688c-48a8-b022-c1942ff69dea). |

Witnesses: `deposedWriteCopied`, `fencedEndLanded`, `fencedApplyLanded`, `createWrittenBack`, `raiseWrittenBack`,
`refusedWriteBack`, `forwardUnderGate`, `reconDeletedRecord`, `tombstoneGone`, `restoreWakeRepublished`,
`pendingSetAgain`, `endRetryLanded`, `deposedLanded`, `mEndNoHead`, `notOwner`, `refusedFullUnderGate`,
`otherBindingReleased`.

## Runs, faults and focused starts

- `mark_copy_test.qnt` (from `tools/mkcopyruns.py`): the check cases that still apply, rewritten where the sources
  change them, among them the deposed-owner cases (`deposedCreateAppliedTest`, `deposedCreateAfterEndTest`,
  `fencedEndBeatsDeposedRaiseTest`, `noLiveHeadCaseMTest`, `notOwnerThenDeposedCreateTest`, `plainStartEndWaitsTest`,
  `crashRaiseBeforeRecordTest`) and the new rules (`activationTermCopyTest`, `notOwnerTest`, `mEndNoHeadTest`,
  `moveBackCaseMTest`, `sessionEndsCaseCTest`, `endBOverATest`, `endBOverARefusedFullTest`, `refusedFullUnderGateTest`,
  `tombstoneFanoutAloneTest`); one run for each fault; contract v3's case for F2's history, `otherBindingReturnTest`:
  binding 1's mark ends and its claims go; binding 2, whose suspend numbers start again at 1, takes the kept record
  again with N=1; its claims stay while that mark stands; its end releases them; the record goes; and
  `replayOverLiveCopyTest` with `replayOverLiveCopyTwinTest` (Q1 as decided), `fanoutRepairAfterMarksRepairTest`,
  `fanoutRepairTombDeletesLaterTest` and `fanoutRepairRefusedRaiseForwardTest` (Q2 as decided, with its two inferred
  cases), `reverseOrderRepairsTest` (INFRA-9512's reverse order), `forwardEndClockTest` (spec v19 line 122) and
  `deposedCopyAcrossRestoreTest`, `deposedCopyAcrossRepairTest` and `deposedCopyAfterRestoreTakeoverTest` (CR3 and
  copy rules line 16), and `fanoutRepairInsideMarksReconcileTest` (finding A, CR76). Every run checks every invariant
  after every step.
- `faults/*.patch` named in `tools/copy-faults.json` (from `tools/mkcopyfaults.py`): each plants one control of the
  sources, with the property it violates and the run that fails on it; `claims-end-by-n-alone` is the v3 case's control.
  `tools/runcopyfaults.sh` applies each in a copy and runs its run.
- `mark_copy_focus.qnt` (from `tools/mkcopyfocus.py` and the runs' ITF traces): init actions inside the deposed-owner,
  refusal and recovery paths; `tools/focuscopy.sh` simulates from each.

## Commands (in this directory; the pinned Quint in `QUINT`, `QUINT_HOME` set)

```
$QUINT typecheck mark_copy.qnt
$QUINT test mark_copy_test.qnt --main mark_copy_test --max-samples 1 --seed 0x51a7
tools/simcopy.sh . sim 7 800 60 <out dir>
tools/focuscopy.sh . <out dir> 31 200 40
(cd ../../.. && tests/models/mark-protocol-r5/tools/runcopyfaults.sh <out dir>)
```

## What this model leaves out

- `held.<sid>` and `markheld.<sid>`, unreadable keys, `reconcile-gen` and the fence F, `wake-key` and
  `first_wake_owed`, the repair's counts and the copy's `restored` field, the first turn-on and the marks-off setting,
  the end key's raw-block checks, the contexts' absence rules and the wakes (r5b-differences.md, B13).
- One partition: partition 0's gate records collapse into one reconcile.
- Presence: the role service's minimal reader releases claims on the read alone.
- Exhaustive checking: simulation, focused simulation and scripted runs only.

# Round 5a (history): `mark_protocol.qnt`

> Round 5a modelled mechanism v13's booking design (the `limit.<sid>` charge, `taken.<sid>`, the lease's flag and
> anchor, the gate markers and M4.6), which INFRA-6725 v30 removed (dispatch://INFRA-8633/comment/92ab55f5-f067-4b33-a618-10a2d87d0222).
> Its results are history and govern nothing. After contract v3's cut, what is left of `mark_protocol.qnt` (the record,
> the ends and the owner) is what `mark_copy.qnt` already models on the governing sources, so it is not rebuilt. The
> sections below describe round 5a as it was.

## The mark: mail of an agent that suspends (round 5a)

This model checks the mark protocol of root R18: the mark contract's rows as round 4's model drew them at contract
version 88 (dispatch://INFRA-7053/artifact/mark-contract-md, content token
`sha256:66dc856866823e3483abbfa80ba4b972b48b1e463ea5fe70f2e011e7cdb53682`), with the role service's part from INFRA-7055's
mechanism version 13 (dispatch://INFRA-7055/artifact/role-service-mark-mechanism-md), and row 15's recovery cases from
INFRA-7055's rulings on contract v89 (dispatch://INFRA-7053/comment/300f20a4-53f1-4bb3-910d-29f02c0a37ee and
dispatch://INFRA-7053/comment/e7fd5c19-ed9c-452f-8059-a3c1812b8e19). It grew from round 4b2's model
(`tests/models/mark-protocol-r4` in dispatch://INFRA-8633/artifact/mark-protocol-model-r4b2-tar-gz); `r5a-STATE.md`
says what was rebuilt after the first round 5a's files were lost.

## Actors and state

- **The owner** of each session S and T: suspends (a mark with N+1 on ENVOY_NOTIFICATIONS), retries, resumes (end (a)),
  abandons, deletes the actor (end (b)), rewrites its marks after a restore, and freezes the agent on row 2's answers.
- **Fan-out**, one process for each partition: applies marks at their position, keeps the count key with its
  per-partition pending entry and the cap, stores copies after P with `Nats-TTL: never`, applies ends, writes (c), and
  removes a record once nothing kept under it remains. It can stop for longer than the stream's age and restart.
- **The operator**, which reads `mark.*` and `end.*.*` and writes end (b).
- **The role service** (INFRA-7055's mechanism v13), with two replicas that can work one record at once: the admission
  record with its open key and decision (M1), the "none waits" answer (M2), the name (S, m) and the charge in
  `limit.<sid>` (M3), **the copy's gate** on ENVOY_MAILBOXES (M3.6: the open marker under a stable id, the gate batch
  that stores the stored marker and the copy together, the closed marker that decides a refusal or the 73-hour end, the
  owed close while the stream is full), the copies kept until the sweep, the purge of settled records after the
  duplicate window W, the flag and anchor in each lease (M4), restarts, and **M4.6's move** after every recovery.
- **Senders**: a role send, a retry within 72 hours of the send, and one more send within 72 hours of a lost answer.
- **Changes of holder**: hard and soft claims, the reap and the presence path.
- **Recoveries** (row 15): a backup and a second, later quorum point; a repair of each of the three stores alone
  (`repairMarks`, `repairMailboxes`, `repairLeases`); a recovery that leaves each empty (`emptyMarks`,
  `emptyMailboxes`, `emptyLeases`); a forced recovery after a lost quorum, each store from its own point in each of six
  orders (`forcedRecovery`); the whole-store restore as one cut (`restore`). Each holds the writers, stops every
  connection, and runs the move before any role-service replica serves. ENVOY_MAILBOXES can refuse writes for want of
  room (`mailboxFills`, `mailboxDrains`).

Bounds: two sessions, two roles, two projects, two partitions, two role messages, two replicas, suspend numbers up to
3, eight sources, eight ticks of 36 hours (the stream's age is 2, W is 3), four disruptive events in a trace and two
recoveries. `mark_protocol_c1` fixes the cap at 1, `mark_protocol_c2` at 2.

## Properties

Round 4's hold invariants stay (see `mark_protocol.qnt`, section Invariants). Round 5a adds:

| Property | Kind | Meaning |
| --- | --- | --- |
| `oneCopyPerSend` | hold | Row 12 (v13): a copy lands once for each publication id, and once more for each recovery that took the send back. |
| `copyOnlyWhileWaiting` | hold | M3.6: a copy lands only while its record is `accepting` and its gate holds no stored or closed marker. |
| `retryHearsAnswer` | hold | M3.6 and item 1: a same-id retry hears the answer the sender heard; only row 15's harm clause (an accepted send ending `lost`), a lost hour, v70's rule for a send whose record named no gate, or v70's recovery exception for a send whose outcome a recovery lost with no closed or stored marker and no copy allows a change. |
| `purgedGateEmpty` | hold | M3.6, Delete: a purge leaves no marker of its send. |
| `noChargeWithoutMessage` | violate | False between a charge and its store; the model checks that the simulator finds it. |

Row 15's out-of-step cases exempt, for a send whose writes a recovery took back in one store while the others stayed
(`gh.oosIds`), one copy without its charge (which no longer keeps its session's record), one more copy for each recovery
that took the send back (`gh.recovered`), and an answer that ends `lost`; for a session whose `limit.<sid>`, record, end
keys or copies a recovery took back (`gh.oosSessions`), the session's byte bound, the copy count, the
record-keeps-its-mail rule and `noEndLost` (such an end is lost, and the mark stands until its owner or an operator ends
it again, which `operatorEndsAbandonedMark` checks). For mail stored at or before such a recovery (`gh.oosAt`), M4.6's
anchor replaces row 10's applied end in `roleExpiryAfterAppliedEnd`. A send whose recorded outcome a recovery lost with
no closed or stored marker and no copy (`gh.noEvidence`) may get a different answer, and a send of which a recovery left
no copy and no closed or stored marker may be decided once more. A store as today counts against
`markedHolderAnswers` only once the owner has seen the marks bucket's epoch, and a recovery resets the "none waits" read
of each record it changed. REPORT-r5a.md gives the trace and the rule of each.

T1, T2 and T4 (dispatch://INFRA-7053/comment/e7fd5c19-ed9c-452f-8059-a3c1812b8e19) are faults of v13 that INFRA-7055's
version 15 fixes; the model records them (`knownT1StoredCopyDropped`, `knownT2AnchorLost`, `knownT4GateOfPurgedSend`)
instead of failing on them. It draws T3's trigger (the move after a repair of `envoy_session_marks`), which v13 lacks.

**Finding F1.** v13's M4.6 leaves an unsettled record that names no gate as it is ("its open step adopts what its gate
holds"), but a `today` decision takes no open step, so a lease recovery that takes a refused gated record back before
its name lets a later `today` store land beside the closed marker. The model draws the fix (`moveNoOSettlesToClosed`,
`moveNoOStoredNoCopyLost`); the fault `v13-no-o-record-ignores-gate` restores v13's rule.

Witnesses name each path of the gate, the purge, the resend and the move (section Witnesses).

## Faults and controls

| Patch | Rule it breaks | Scripted run that must fail |
| --- | --- | --- |
| `store-outside-gate` | M3.6 Store: v70's store under the copy's id in place of the gate batch, with the server's id record | `gateBlocksSecondCopyTest` |
| `store-outside-gate` on `variants/no-copy-id-record` | the same, with no id record for role copies | `gateBlocksSecondCopyTest` |
| `refusal-close-owed-stale-revision` | M3.6 Close: a full-stream refusal settles from a stale revision | `refusalCloseOwedRaceTest` |
| `purge-before-window` | item 4: the purge one tick after the answer, sooner than W | `purgeWindowTest` |
| `owed-close-rewrites-outcome` | M3.6 Close: an owed close that finds the gate past o takes the closed marker's outcome | none (simulation) |
| `purge-on-certified-read` | M3.6 Delete: the purge deletes its record on a read that looked complete | `concurrentPurgeTest` |
| `serve-before-m46-after-marks-repair` | control: no move after a repair of `envoy_session_marks` | `marksRepairAfterEndTest` |
| `serve-without-reconcile-after-mailboxes-repair` | control: no reconcile of gates after a repair of ENVOY_MAILBOXES | `mailboxesRepairAcceptingTest` |
| `v13-no-o-record-ignores-gate` | finding F1: v13's rule | `f1NoORecordAdoptsGateTest` |

`tools/mkfaults5a.py` writes the patches from the current model.

## Commands

Everything runs through `tools/r5a-job.sh` at the repository root, in a builds Job:

```sh
"$LEGION_REMOTE_TEST" --ref <commit> --owner engineering --project infra-8633 --cpus 8 --mem 24Gi --deadline 36000 \
  --out r5a.log --sh 'OUT=/work/out/r5a JOBS=7 bash tests/models/mark-protocol-r5/tools/r5a-job.sh'
tests/models/mark-protocol-r5/tools/unpack-evidence.sh r5a.log tests/models/mark-protocol-r5/evidence/r5a
```

It installs Quint 0.35.0 and its Rust evaluator 0.8.0, each held to `.github/ci-tools.yaml`'s digest, and runs, in
order: the typechecks; `quint test` of `mark_protocol_test.qnt` (round 4's runs), `mark_protocol_cap2_test.qnt`,
`mark_protocol_r4b_test.qnt` (round 4b's carried runs, written by `tools/mkr4b.py`) and `mark_protocol_r5a_test.qnt`
(round 5a's runs, written by `tools/mkr5a.py`); the focused starts (`tools/mkfocus5a.py` writes
`mark_protocol_r5a_focus.qnt` from the scripted runs' ITF traces), each checked against its run's state and then
simulated 1,000 x 60 with every hold invariant; the global witness run (seed 7, 1,000 x 100) and the coverage gate
(`tools/gate5a.py`); each fault and control; the variant; the expected violation; and the passing runs (cap 1, seeds 1 and
2 at 1,000 x 100, seed 3 at 2,000 x 60; cap 2, seed 4 at 1,000 x 100). `tools/lists5a.py` reads the hold invariants
and witnesses from the model. `tools/tracediff.py` prints an ITF trace as each step's changes.

## What the model leaves out

- Generation copies, the `from` chain and records of more than one generation for one send (faults 2 and 7 of the
  mechanism need them); per-replica serving during the move; certified gate reads other than the purge's.
- The server restarting without a recovery; today's refusals that depend on the holder.
- How the lease generation is chosen after a recovery that leaves `envoy_role_leases` empty: it counts on from 0.
- The full stream refuses the role service's writes only, not fan-out's.
- Legacy actions (M1.6), the open-key read's bound (M1.7), byte sizes, alerts, and more than two sessions, roles,
  projects or role messages.
- Exhaustive checking: `quint run` draws random traces, so a pass proves nothing about traces it did not draw.
