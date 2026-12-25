#!/usr/bin/env python3
"""Writes mark_protocol_r5a_test.qnt beside this tools directory: round 5a's scripted runs of mark_protocol at the cap of
1 (mechanism v13's gate, the closed marker and the owed close, the purge, M4.6's move after each kind of recovery, the
two recovery cases of dispatch://INFRA-7053/comment/300f20a4-53f1-4bb3-910d-29f02c0a37ee, T2, and finding F1), each
checking every hold invariant after every step, and tools/r5a-focus-steps.json: for each run with a FOCUS marker, the
step after which its focused simulation starts (the ITF state index of the run).

Usage: mkr5a.py
"""
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from mkr4b import FOCUS, MARK, NAMED, STORE, run_text  # noqa: E402

TOOLS = os.path.dirname(os.path.abspath(__file__))
DIR = os.path.dirname(TOOLS)

# S marked and its roles flagged, its owner not yet frozen, so S can still receive role mail.
MARKNF = MARK[:-1]
# limit.S full: a session copy counted under the mark and message 1 stored under S's charge.
FULL = MARKNF + ['sendMsg("S")', 'fanRead("p1")'] + STORE
SEND2 = ['roleSendAt("r1", 1)', 'rsLeaseRead(1, 2)', 'rsMarkRead(1, 2)', 'rsLimitRead(1, 2)', 'rsName(1, 2)']
RACE2 = ['rsReceive(1)', 'rsOwed(1)', 'rsPass(2, 2)', 'rsRecRead(2, 2)', 'rsResume(2, 2)', 'rsLimitRead(2, 2)',
         'rsName(2, 2)']
PURGEABLE = MARKNF + STORE + ['rsReceive(1)', 'rsOwed(1)'] + ['tick'] * 5

# name: (doc, steps with one FOCUS marker or none, final expectation, target for fault runs or None)
RUNS = {
    "gateBlocksSecondCopyTest": (
        "Round 4's finding 1 on mechanism v13 (M3.6): replica 2's pass reads the record `accepting` and named; replica 1\n"
        "  /// stores the copy by the gate batch and settles; S receives it. Replica 2 resumes at m, reads limit.S still\n"
        "  /// holding this id's charge and sends the batch, which expects the gate at o; the gate is past o, so the batch is\n"
        "  /// refused, the attempt reads the gate and finds the record settled, so the attempt ends. One copy. Target of\n"
        "  /// faults store-outside-gate(-no-id-record).",
        MARK + NAMED + ['rsChargeBatch(1, 1)', 'rsPass(2, 1)', 'rsRecRead(2, 1)', FOCUS, 'rsStoreCopy(1, 1)', 'rsSettle(1, 1)',
                        'ownerResume("S")', 'rsReceive(1)', 'rsResume(2, 1)', 'rsLimitRead(2, 1)', 'rsStoreCopy(2, 1)',
                        'rsOwed(1)'],
        'gh.stores.get(1) == 1 and admOf(1).state == "received" and not(lim("S").charges.contains(1)) and not(hasWork(2, 1))',
        "oneCopyPerSend"),
    "closedMarkerWinsTest": (
        "M3.6, Close: replica 1 decides a refusal at the cap from limit.S full; S receives message 1 and its charge is\n"
        "  /// released; replica 2 reads the record named, finds room and writes the name again. Replica 1's refusal puts\n"
        "  /// the closed marker, expecting the gate's last open marker, and its compare-and-set then fails; replica 2's charge\n"
        "  /// lands, its batch is refused at the gate, it follows the closed marker and settles the refusal, and the owed key\n"
        "  /// write releases its charge. No copy lands.",
        FULL + SEND2 + RACE2 + [FOCUS, 'rsChargeBatch(1, 2)', 'rsChargeBatch(2, 2)', 'rsStoreCopy(2, 2)', 'rsOwed(2)'],
        'admOf(2).state == "refused" and gh.stores.get(2) == 0 and closePutStale and followedClosed'
        ' and not(lim("S").charges.contains(2))', None),
    "refusalCloseOwedRaceTest": (
        "M3.6, Close, while ENVOY_MAILBOXES is full: replica 1's refusal at the cap cannot put the closed marker, and its\n"
        "  /// own compare-and-set fails because replica 2 wrote the record (step d) after replica 1's read; replica 2\n"
        "  /// charges, stores once the stream has room, and settles. Target of fault refusal-close-owed-stale-revision.",
        FULL + SEND2 + RACE2 + ['mailboxFills', FOCUS, 'rsChargeBatch(1, 2)', 'rsChargeBatch(2, 2)', 'mailboxDrains',
                                'rsStoreCopy(2, 2)', 'rsSettle(2, 2)'],
        'admOf(2).state == "stored" and gh.stores.get(2) == 1', "copyOnlyWhileWaiting"),
    "closeOwedTest": (
        "M3.6, Close: a refusal at the cap while ENVOY_MAILBOXES refuses the closed marker settles by its own\n"
        "  /// compare-and-set and owes the close; once the stream has room the pass puts the closed marker at the\n"
        "  /// record's o.",
        FULL + SEND2 + ['mailboxFills', FOCUS, 'rsChargeBatch(1, 2)', 'rsOwed(2)', 'mailboxDrains', 'rsOwedClose(2)'],
        'admOf(2).state == "refused" and not(admOf(2).owesClose) and hasMk(st, 2, "closed") and closeOwed and owedClosePut',
        None),
    "endClosesGateTest": (
        "Row 8 and M3.6: at 73 hours the minute pass ends a named record that never stored; it puts the closed marker\n"
        "  /// that records `lost` first, then settles and owes its key write.",
        MARK + NAMED + ['tick', 'tick', 'rsEndAccepting(1)', 'rsOwed(1)'],
        'admOf(1).state == "ended" and hasMk(st, 1, "closed") and endClosePut', None),
    "endCloseOwedTest": (
        "Row 8 and M3.6: the 73-hour end while ENVOY_MAILBOXES is full owes the close, which the pass puts later.",
        MARK + NAMED + ['tick', 'tick', 'mailboxFills', 'rsEndAccepting(1)', 'rsOwed(1)', 'mailboxDrains', 'rsOwedClose(1)'],
        'admOf(1).state == "ended" and hasMk(st, 1, "closed") and endCloseOwed and owedClosePut', None),
    "purgeWindowTest": (
        "Item 4: a send that no name covered ends at 73 hours (`lost`); its sender, whose answer was lost on the way,\n"
        "  /// sends again under the same id within 72 hours of the answer. The purge waits W after the answer, so the\n"
        "  /// record is still there and answers `lost` again. Target of fault purge-before-window, whose purge comes\n"
        "  /// first, so the resend is a new record that is stored as today and answers otherwise.",
        ['roleSend("r1")', 'tick', 'tick', 'rsEndAccepting(1)', 'tick', FOCUS, 'purgeIfDue(1, 1)', 'senderResend(1, 1)']
        + ['drive(1, 1)'] * 6,
        'admOf(1).state == "ended" and resendAnswered', "retryHearsAnswer"),
    "purgeTest": (
        "M3.6, Delete: a received record that owes nothing is purged W after its answer: the purge counts the gate, reads\n"
        "  /// it, counts it again, deletes its open marker and then its stored marker, counts 0 and deletes the record.",
        PURGEABLE + [FOCUS, 'rsPurgeStart(1, 1)', 'rsPurgeRead(1, 1, 0)', 'rsPurgeCountAfterRead(1, 1)', 'rsPurgeDelete(1, 1)',
                     'rsPurgeDelete(1, 1)', 'rsPurgeFinish(1, 1)'],
        'admOf(1).state == "none" and gateOf(st, 1) == Set() and purgeDone', None),
    "concurrentPurgeTest": (
        "M3.6, Delete: two replicas purge the same record. Replica 1's read skips the stored marker (a filtered read can\n"
        "  /// skip one record); replica 2 reads both markers and deletes the open marker; replica 1's count after its read\n"
        "  /// then equals what it read, so its read looks complete, but its count after its last delete is 1, so it leaves\n"
        "  /// the record; replica 2 deletes the stored marker and purges. Target of fault purge-on-certified-read.",
        PURGEABLE + [FOCUS, 'rsPurgeStart(1, 1)', 'rsPurgeStart(2, 1)', 'rsPurgeRead(1, 1, 2)', 'rsPurgeRead(2, 1, 0)',
                     'rsPurgeCountAfterRead(2, 1)', 'rsPurgeDelete(2, 1)', 'rsPurgeCountAfterRead(1, 1)', 'rsPurgeDelete(1, 1)',
                     'rsPurgeFinish(1, 1)', 'rsPurgeDelete(2, 1)', 'rsPurgeFinish(2, 1)'],
        'admOf(1).state == "none" and gateOf(st, 1) == Set() and purgeLeft and purgeDone and purgeReadSkipped',
        "purgedGateEmpty"),
    "marksRepairAfterEndTest": (
        "INFRA-7055's case for envoy_session_marks (300f20a4): S's mark N=1 ends and the backup is taken before the role\n"
        "  /// service applies that end; the end is applied and taken, S is marked again with N=2 and its roles get N=2's\n"
        "  /// flag, and a role message is stored under S. The repair of envoy_session_marks alone brings back N=1, ended\n"
        "  /// and not yet taken. M4.6's move turns N=2's flags into anchors at its own time before the end's apply step; the\n"
        "  /// end is applied again and taken; the message expires 72 hours after the move. Target of control\n"
        "  /// serve-before-m46-after-marks-repair.",
        MARK + ['ownerResume("S")', 'fanApplyEnd("oS", "S")', 'takeBackup', 'rsObserve("S")', 'rsApply("S")', 'rsTaken("S")',
                'ownerSuspend("S")', 'fanRead("p1")', 'rsObserve("S")', 'rsNwStart("S")', 'rsNwLeases("S")', 'rsNwMark2("S")',
                'rsNwFlags("S")', 'rsNwOpen("S")', 'rsNwStored("S")', 'rsNwAnswer("S")', 'ownerFreeze("S")']
        + NAMED + ['rsChargeBatch(1, 1)', 'rsStoreCopy(1, 1)', 'rsSettle(1, 1)', 'repairMarks', FOCUS, 'fanRebuild', 'rsStart',
                   'rsApply("S")', 'rsTaken("S")', 'tick', 'tick', 'expireIfDue(1)', 'commitIfRead(1)'],
        'rec("S").n == 1 and not(rec("S").standing) and repairedEndApplied', "flaggedMailKept"),
    "mailboxesRepairAcceptingTest": (
        "INFRA-7055's case for ENVOY_MAILBOXES (300f20a4): the backup is taken before message 2's gate opens; message 2 is\n"
        "  /// named (S, m) with o at the stream's next sequence; the repair of ENVOY_MAILBOXES alone takes the stream back to\n"
        "  /// the backup, so the open marker is gone and its sequence is given out again. M4.6's reconcile publishes the open\n"
        "  /// marker again and the record takes it. Then replica 1 decides a refusal at the cap while replica 2 finds room\n"
        "  /// after message 1 is received: the closed marker lands above o, replica 2's batch is refused at the gate and\n"
        "  /// follows the closed marker. Target of control serve-without-reconcile-after-mailboxes-repair.",
        FULL + ['roleSendAt("r1", 1)', 'takeBackup', 'rsLeaseRead(1, 2)', 'rsMarkRead(1, 2)', 'rsLimitRead(1, 2)', 'rsName(1, 2)',
                'repairMailboxes', FOCUS, 'rsStart', 'rsPass(1, 2)', 'rsRecRead(1, 2)', 'rsResume(1, 2)', 'rsLimitRead(1, 2)',
                'rsName(1, 2)'] + RACE2 + ['rsChargeBatch(1, 2)', 'rsChargeBatch(2, 2)', 'rsStoreCopy(2, 2)', 'rsOwed(2)'],
        'admOf(2).state == "refused" and gh.stores.get(2) == 0 and movePublishesOpen', "copyOnlyWhileWaiting"),
    "repairLeasesAdoptsGateTest": (
        "A repair of envoy_role_leases alone takes message 1's record back to `accepting` with no decision while its gate\n"
        "  /// holds its open marker; the move leaves the record as it is; the next attempt's open step publishes under the\n"
        "  /// stable id, gets the duplicate answer naming the first marker, verifies it and takes it.",
        MARK + ['roleSend("r1")', 'takeBackup', 'rsLeaseRead(1, 1)', 'rsMarkRead(1, 1)', 'rsLimitRead(1, 1)',
                'rsName(1, 1)', 'repairLeases', FOCUS, 'rsStart', 'rsPass(1, 1)', 'rsRecRead(1, 1)', 'rsLeaseRead(1, 1)',
                'rsMarkRead(1, 1)', 'rsLimitRead(1, 1)', 'rsName(1, 1)', 'rsChargeBatch(1, 1)', 'rsStoreCopy(1, 1)',
                'rsSettle(1, 1)'],
        'admOf(1).state == "stored" and openDuplicate and gh.stores.get(1) == 1', None),
    "emptyMailboxesT1Test": (
        "A recovery that leaves ENVOY_MAILBOXES empty while message 1 is `stored`: the move finds the record `stored` with\n"
        "  /// no copy, and row 8's minute pass releases its charge. The holder never gets the message and nobody is told:\n"
        "  /// T1, a known fault of v13 that INFRA-7055's version 15 fixes.",
        MARK + STORE + ['emptyMailboxes', FOCUS, 'rsStart', 'rsPassGone(1)', 'rsOwed(1)'],
        'admOf(1).state == "gone" and knownT1StoredCopyDropped and not(lim("S").charges.contains(1))', None),
    "emptyLeasesTest": (
        "A recovery that leaves envoy_role_leases empty: message 1's record is gone and its copy waits; the move rebuilds\n"
        "  /// a record from the copy, naming no session, and the sweep releases the charge (row 15's harm clause).",
        MARK + STORE + ['emptyLeases', FOCUS, 'rsStart'],
        'admOf(1).state == "stored" and admOf(1).ns == "" and moveRebuildsFromCopy and not(lim("S").charges.contains(1))', None),
    "emptyMarksTest": (
        "A recovery that leaves envoy_session_marks empty: S's record and limit.S are gone; the move turns S's flags into\n"
        "  /// anchors at its own time.",
        MARK + ['emptyMarks', FOCUS, 'fanRebuild', 'rsStart'],
        'not(rec("S").has) and not(lim("S").has) and not(lease("r1").flag.has) and lease("r1").anchor.get("pa") >= 0', None),
    "forcedRecoveryTest": (
        "A forced recovery after a lost quorum: ENVOY_MAILBOXES goes back to the backup's point (before message 1's gate\n"
        "  /// opened), envoy_role_leases to the quorum point (the record named, o = 1) and envoy_session_marks stays current\n"
        "  /// (the charge held). The move publishes the open marker again; the send stores once more under its charge.",
        MARK + ['roleSend("r1")', 'takeBackup', 'rsLeaseRead(1, 1)', 'rsMarkRead(1, 1)', 'rsLimitRead(1, 1)', 'rsName(1, 1)',
                'rsChargeBatch(1, 1)', 'quorumPoint', 'rsStoreCopy(1, 1)', 'rsSettle(1, 1)', 'forcedRecoveryIn((0, 1, 2))', FOCUS,
                'rsStart', 'rsPass(1, 1)', 'rsRecRead(1, 1)', 'rsResume(1, 1)', 'rsLimitRead(1, 1)', 'rsStoreCopy(1, 1)',
                'rsSettle(1, 1)'],
        'admOf(1).state == "stored" and gh.stores.get(1) == 2 and movePublishesOpen', None),
    "knownT2Test": (
        "T2, a known fault of mechanism v13 that INFRA-7055's version 15 fixes (e7fd5c19): a message to r1 is stored as\n"
        "  /// today at t=0; S is marked and its \"none waits\" reads write N=1's flag on r1, so the message is protected from\n"
        "  /// t=0. At t=1 a recovery leaves envoy_role_leases empty: the flag is gone, and v13's move writes no anchor for the\n"
        "  /// role's retained mail. At t=2 the message expires, within 72 hours after the end of the flag's protection,\n"
        "  /// which row 12 forbids. The model records such an expiry as T2 (knownT2AnchorLost) instead of failing.",
        ['roleSend("r1")', 'rsLeaseRead(1, 1)', 'rsMarkRead(1, 1)', 'rsToday(1, 1)', 'rsStoreToday(1, 1)', 'rsSettle(1, 1)']
        + MARKNF + ['tick', 'emptyLeases', 'rsStart', 'tick', 'expireIfDue(1)', 'commitIfRead(1)'],
        'knownT2AnchorLost and not(st.rmsgs.exists(m => m.id == 1)) and admOf(1).state == "expired"', None),
    "f1NoORecordAdoptsGateTest": (
        "Finding F1 of round 5a against mechanism v13: limit.S is full; message 2's record commits and the backup is\n"
        "  /// taken; message 2 is named (S, m), its gate opens, and the refusal at the cap puts the closed marker (`limit`)\n"
        "  /// and settles. A repair of envoy_role_leases takes the record back to `accepting` with no name and no o. v13's\n"
        "  /// move leaves such a record as it is; S's mark then ends, an attempt decides `today`, which takes no open step,\n"
        "  /// and stores the copy by v70's store while the gate holds the closed marker: the sender heard the refusal and\n"
        "  /// the message is accepted, against item 5. The model's fix settles the record to the closed marker in the move,\n"
        "  /// so every later step stutters. Target of fault v13-no-o-record-ignores-gate, which fails at the store.",
        FULL + ['roleSendAt("r1", 1)', 'takeBackup', 'rsLeaseRead(1, 2)', 'rsMarkRead(1, 2)', 'rsLimitRead(1, 2)',
                'rsName(1, 2)', 'rsChargeBatch(1, 2)', 'repairLeases', FOCUS, 'rsStart', 'ownerAbandon("S")',
                'fanApplyEnd("oS", "S")']
        + ['if (admOf(2).state == "accepting") %s else stutter' % a for a in
           ['rsPass(1, 2)', 'rsRecRead(1, 2)', 'rsLeaseRead(1, 2)', 'rsMarkRead(1, 2)', 'rsToday(1, 2)', 'rsStoreToday(1, 2)']],
        'admOf(2).state == "refused" and gh.stores.get(2) == 0 and moveNoOSettlesToClosed', "copyOnlyWhileWaiting"),
}

HEADER = '''// -*- mode: Bluespec; -*-
/// Round 5a's scripted runs of mark_protocol at the cap of 1 (mechanism v13 with INFRA-7055's recovery cases): the
/// copy's gate, the closed marker and the owed close, the purge, M4.6's move after each kind of recovery, the two
/// recovery cases of dispatch://INFRA-7053/comment/300f20a4-53f1-4bb3-910d-29f02c0a37ee, T2, and finding F1. Every run
/// checks every hold invariant after every step; a run with a target checks it first, for the planted fault or control
/// that must fail it. Generated by tools/mkr5a.py.
module mark_protocol_r5a_test {
  import mark_protocol(CAP = 1).* from "./mark_protocol"

  /// A step that changes nothing, for the drivers below once their work is done.
  action stutter: bool = all {
    st' = st, bk' = bk, hasBk' = hasBk, cp' = cp, hasCp' = hasCp, fo' = fo, rs' = rs, ow' = ow, gh' = gh, now' = now, act' = act,
    budget' = budget,
  }
  /// The next step of attempt (rep, id), whichever phase it is in (the phases exclude each other), or nothing once the
  /// attempt is gone: the same schedule then runs in a patched tree whose attempt takes other steps.
  action drive(rep: int, id: int): bool = any {
    rsRecRead(rep, id), rsLeaseRead(rep, id), rsMarkRead(rep, id), rsDecFlag(rep, id), rsLimitRead(rep, id),
    rsName(rep, id), rsChargeBatch(rep, id), rsStoreCopy(rep, id), rsSettle(rep, id), rsToday(rep, id),
    rsStoreToday(rep, id), rsResume(rep, id), rsResumeLimit(rep, id), rsClear(rep, id),
    all { not(hasWork(rep, id)), stutter },
  }
  /// The expiry pass's read of message id where it is due, or nothing; then its commit where it read, or nothing.
  action expireIfDue(id: int): bool = any { rsExpireRead(id), all { not(gRsExpireRead(id)), stutter } }
  action commitIfRead(id: int): bool = any { rsExpireCommit(id), all { not(rs.exp.exists(x => x._1 == id)), stutter } }
  /// The purge's start where the record is purgeable, or nothing.
  action purgeIfDue(rep: int, id: int): bool = any { rsPurgeStart(rep, id), all { not(gRsPurgeStart(rep, id)), stutter } }
'''


def main():
    out = [HEADER]
    focus = {}
    for name, (doc, steps, final, target) in RUNS.items():
        out.append(run_text(name, doc, steps, final, target))
        out.append("")
        if FOCUS in steps:
            k = steps.index(FOCUS)
            focus[name] = {"state": k, "next": steps[k + 1]}
    out.append("}")
    open(DIR + "/mark_protocol_r5a_test.qnt", "w").write("\n".join(out) + "\n")
    json.dump(focus, open(TOOLS + "/r5a-focus-steps.json", "w"), indent=1)
    print(len(RUNS), "runs")


if __name__ == "__main__":
    main()
