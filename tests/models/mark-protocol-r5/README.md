# The mark: mail of an agent that suspends (round 5a)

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

> **History.** The sections above describe round 5a, which modelled mechanism v13's booking design (the
> `limit.<sid>` charge, `taken.<sid>`, the lease's flag and anchor, the gate markers and M4.6). INFRA-6725 v30 removed
> that design, so `mark_protocol.qnt`'s round-5a results are history (dispatch://INFRA-8633/comment/92ab55f5-f067-4b33-a618-10a2d87d0222).
> Round 5b governs, on INFRA-7055's mark contract v3, INFRA-9512's spec v19 and copy rules v7, and INFRA-7055's spec
> v88 (R11).
