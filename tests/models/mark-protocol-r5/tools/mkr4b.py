#!/usr/bin/env python3
"""Writes tests/models/mark-protocol-r4/mark_protocol_r4b_test.qnt: round 4b's scripted runs, each checking every
invariant after every step, and tools/r4b-focus-steps.json: for each rare path, the step after which its focused
simulation starts (the ITF state index of the run).

Usage: mkr4b.py
"""
import json

SCRATCH = __file__.rsplit("/tools/", 1)[0]
DIR = SCRATCH + "/tests/models/mark-protocol-r4"
CHUNK = 10

MARK = ['ownerSuspend("S")', 'fanRead("p1")', 'fanCountWrite("p1")', 'fanCreate("p1")', 'rsObserve("S")',
        'rsNwStart("S")', 'rsNwLeases("S")', 'rsNwMark2("S")', 'rsNwFlags("S")', 'rsNwOpen("S")', 'rsNwStored("S")',
        'rsNwAnswer("S")', 'ownerFreeze("S")']
NAMED = ['roleSend("r1")', 'rsLeaseRead(1, 1)', 'rsMarkRead(1, 1)', 'rsLimitRead(1, 1)', 'rsName(1, 1)']
STORE = NAMED + ['rsChargeBatch(1, 1)', 'rsStoreCopy(1, 1)', 'rsSettle(1, 1)']
FOCUS = "FOCUS"

# name: (doc, steps with one FOCUS marker or none, final expectation, target for fault runs or None)
RUNS = {
    "rareStoredUnderExistingChargeTest": (
        "Row 8 (H1-B): the charge lands, the role service restarts before the store, and S's owner resumes; the\n"
        "  /// restarted pass resumes the named record, reads mark.S moved, reads limit.S, finds its own charge and stores\n"
        "  /// under it. Focused start: after rsStart, before the pass.",
        MARK + NAMED + ['rsChargeBatch(1, 1)', 'rsCrash', 'ownerResume("S")', 'fanApplyEnd("oS", "S")', 'rsStart', FOCUS,
                        'rsPass(1, 1)', 'rsRecRead(1, 1)', 'rsResume(1, 1)', 'rsResumeLimit(1, 1)', 'rsStoreCopy(1, 1)',
                        'rsSettle(1, 1)'],
        'storedUnderExistingCharge and lim("S").charges == Set(1) and admOf(1).state == "stored"', None),
    "rareClaimWhileMailWaitsTest": (
        "Row 8 and row 10: T's hard claim of r1 while m waits under S's charge; the charge stays on limit.S.\n"
        "  /// Focused start: after the store settles, before the claim.",
        MARK + STORE + [FOCUS, 'hardClaim("r1", "T")'],
        'claimWhileMailWaits and lim("S").charges.contains(1) and st.holder.get("r1") == "T"', None),
    "rareChargeBatchRefusedTest": (
        "Row 3: the charge batch expects mark.S's last sequence; the mark ends between the name and the batch, so\n"
        "  /// the batch is refused. Focused start: after the name, before the end.",
        MARK + NAMED + [FOCUS, 'ownerResume("S")', 'fanApplyEnd("oS", "S")', 'rsChargeBatch(1, 1)'],
        'chargeBatchRefused and not(lim("S").has) and workOf(1, 1).phase == "rec"', None),
    "rareNameClearedTest": (
        "Row 8: after the refused batch, the attempt reads the record again, finds its name with mark.S moved and\n"
        "  /// no charge of its own on limit.S, and clears the name to decide afresh. Focused start: after the refused\n"
        "  /// batch, before the record is read again.",
        MARK + NAMED + ['ownerResume("S")', 'fanApplyEnd("oS", "S")', 'rsChargeBatch(1, 1)', FOCUS, 'rsRecRead(1, 1)',
                        'rsResume(1, 1)', 'rsResumeLimit(1, 1)', 'rsClear(1, 1)'],
        'nameCleared and admOf(1).nm != st.markSeq.get("S") and workOf(1, 1).phase == "lease"', None),
    "rareBEndWhileMailWaitsTest": (
        "Row 3, row 6 and row 13: S's owner deletes the actor and puts (b) while m waits under S's charge; fan-out\n"
        "  /// applies it. Focused start: after the (b) end key is written, before fan-out applies it.",
        MARK + STORE + ['ownerDelete("S")', FOCUS, 'fanApplyEnd("oS", "S")'],
        'bEndWhileMailWaits and rec("S").endKind == "b" and lim("S").charges.contains(1)', None),
    "faultV84ZeroTest": (
        "v84 row 3's exception (fault v84-zero-without-mark-check): a record named (S, m) never stores; S's mark\n"
        "  /// ends, the record ends at 73 hours owing its key write, the end is taken and the record goes; the owed write\n"
        "  /// then finds limit.S absent and no mark, so it writes nothing. Without the exception it creates limit.S with\n"
        "  /// no record (recordKeepsItsMail).",
        MARK + NAMED + ['rsCrash', 'ownerResume("S")', 'fanApplyEnd("oS", "S")', 'rsStart', 'tick', 'tick',
                        'rsEndAccepting(1)', 'rsApply("S")', 'rsTaken("S")', 'fanRemoveStart("S")', 'fanRemoveCount("S")',
                        'fanCountWrite("p1")', 'fanRemoveFinish("p1")', 'rsOwed(1)'],
        'not(rec("S").has) and not(lim("S").has) and admOf(1).owes == ""', "recordKeepsItsMail"),
    "faultM45Test": (
        "M4.5 (fault m4-5-admit-on-flag-alone): S's mark ends and fan-out applies the end at t=0; the role service\n"
        "  /// has not, so r1's lease still holds S's flag. At t=1 a send to r1 is decided from the leader read of mark.S,\n"
        "  /// ended: today, no charge. Admitting on the flag alone charges limit.S after the end, so the message expires\n"
        "  /// with no end or holder change after its charge (roleExpiryAfterAppliedEnd).",
        MARK + ['ownerResume("S")', 'fanApplyEnd("oS", "S")', 'tick', 'roleSend("r1")'] + ['drive(1, 1)'] * 7
        + ['rsObserve("S")', 'rsApply("S")', 'rsTaken("S")', 'tick', 'tick', 'rsExpireRead(1)', 'rsExpireCommit(1)'],
        'not(st.rmsgs.exists(m => m.id == 1))', "roleExpiryAfterAppliedEnd"),
    "faultM21StaleViewTest": (
        "M2.1 (fault m2-1-none-without-mark-read): the role service's watch shows S's mark N=1 standing while, at\n"
        "  /// the leader, N=1 has ended and N=2 stands. The leader read takes N=2 and answers for it. Taking N from the\n"
        "  /// watch goes on with N=1; M2.3's second leader read then stops it and no answer comes yet. Every invariant\n"
        "  /// holds at every step in both; the last expectation is an observation, not an invariant.",
        ['ownerSuspend("S")', 'fanRead("p1")', 'fanCountWrite("p1")', 'fanCreate("p1")', 'rsObserve("S")',
         'ownerAbandon("S")', 'fanApplyEnd("oS", "S")', 'ownerSuspend("S")', 'fanRead("p1")', 'rsNwStart("S")']
        + ['nwDrive("S")'] * 6,
        'st.rans.get("S").has and st.rans.get("S").n == 2', None),
    "cxDuplicateCopyTest": (
        "Counterexample against v88 row 8 and mechanism v12 (M1.3, M3.1, M3.2, M3.3), the shortest found: a second\n"
        "  /// attempt on one record (replica 2's pass) reads the record while it is `accepting` and named (S, m). Replica 1\n"
        "  /// stores the copy and settles `stored`; S receives it, which settles the record `received` and owes the key\n"
        "  /// write. Replica 2 resumes at m, reads limit.S, still holding this id's charge, finds no copy (it was\n"
        "  /// received) and stores a second one; the owed key write then takes the charge out. A role message waits under\n"
        "  /// S with no charge (chargeHeld false). Every invariant holds after every step before the last.",
        MARK + NAMED + ['rsChargeBatch(1, 1)', 'rsPass(2, 1)', 'rsRecRead(2, 1)', 'rsStoreCopy(1, 1)', 'rsSettle(1, 1)',
                        'ownerResume("S")', 'rsReceive(1)', 'rsResume(2, 1)', 'rsLimitRead(2, 1)', 'rsStoreCopy(2, 1)',
                        'rsOwed(1)'],
        'not(chargeHeld) and st.rmsgs.exists(m => m.id == 1 and m.under == "S") and not(lim("S").charges.contains(1))'
        ' and admOf(1).state == "received"', "CX"),
    "cxDuplicateCopyAfterRestartTest": (
        "The same counterexample as the focused simulation from initStoredUnderExistingCharge found it (seed 11), cut to\n"
        "  /// its core: after a restart and S's end (a), two passes resume the named record; replica 1 stores under the\n"
        "  /// existing charge (H1-B) and settles; S receives the message; replica 2's resume reads mark.S moved and limit.S\n"
        "  /// still holding the charge, and stores a second copy; the owed key write takes the charge out.",
        MARK + NAMED + ['rsChargeBatch(1, 1)', 'rsCrash', 'ownerResume("S")', 'fanApplyEnd("oS", "S")', 'rsStart',
                        'rsPass(1, 1)', 'rsRecRead(1, 1)', 'rsPass(2, 1)', 'rsRecRead(2, 1)', 'rsResume(1, 1)',
                        'rsResumeLimit(1, 1)', 'rsStoreCopy(1, 1)', 'rsSettle(1, 1)', 'rsResume(2, 1)', 'rsReceive(1)',
                        'rsResumeLimit(2, 1)', 'rsStoreCopy(2, 1)', 'rsOwed(1)'],
        'not(chargeHeld) and st.rmsgs.exists(m => m.id == 1 and m.under == "S") and not(lim("S").charges.contains(1))'
        ' and admOf(1).state == "received"', "CX"),
    "cxDuplicateCopyDeliveredTwiceTest": (
        "Finding 1, both harms in one run: the run above, then S receives the second copy too. Before that last step a\n"
        "  /// role message waits under S with no charge; the last step is the holder's second delivery of the same send.",
        MARK + NAMED + ['rsChargeBatch(1, 1)', 'rsPass(2, 1)', 'rsRecRead(2, 1)', 'rsStoreCopy(1, 1)', 'rsSettle(1, 1)',
                        'ownerResume("S")', 'rsReceive(1)', 'rsResume(2, 1)', 'rsLimitRead(2, 1)', 'rsStoreCopy(2, 1)',
                        'rsOwed(1)', 'rsReceive(1)'],
        'not(st.rmsgs.exists(m => m.id == 1)) and admOf(1).state == "received" and not(lim("S").charges.contains(1))', "CX2"),
    "cxDuplicateCopyAssertion": (
        "Finding 1's shortest run, failing on chargeHeld at its last step (rsOwed(1)).",
        MARK + NAMED + ['rsChargeBatch(1, 1)', 'rsPass(2, 1)', 'rsRecRead(2, 1)', 'rsStoreCopy(1, 1)', 'rsSettle(1, 1)',
                        'ownerResume("S")', 'rsReceive(1)', 'rsResume(2, 1)', 'rsLimitRead(2, 1)', 'rsStoreCopy(2, 1)',
                        'rsOwed(1)'],
        'chargeHeld', "chargeHeld"),
    "cxRestoreReceivedTest": (
        "Finding 2, the shortest run: m is stored under S's charge; a backup is taken; T's hard claim takes r1 and T\n"
        "  /// receives m (the record settles `received` and owes the key write); a whole-store restore brings back the copy\n"
        "  /// and limit.S's charge but not the admission record; the role service starts and the owed write takes the charge\n"
        "  /// out: m's copy waits under S with no charge; then T receives it a second time.",
        MARK + STORE + ['takeBackup', 'hardClaim("r1", "T")', 'rsReceive(1)', 'restore("S", "whole")', 'rsStart',
                        'rsOwed(1)', 'rsReceive(1)'],
        'not(st.rmsgs.exists(m => m.id == 1)) and admOf(1).state == "received"', "CX2"),
    "cxRestoreReceivedAssertion": (
        "Finding 2's shortest run, failing on chargeHeld at the owed key write after the restore.",
        MARK + STORE + ['takeBackup', 'hardClaim("r1", "T")', 'rsReceive(1)', 'restore("S", "whole")', 'rsStart',
                        'rsOwed(1)'],
        'chargeHeld', "chargeHeld"),
    "sweepAnchorAtWriteTest": (
        "Finding 3 on the fixed model: a message to r1 is stored as today before S's mark N=1; N=1's \"none waits\"\n"
        "  /// writes its flag on r1 (the message waits, so no freeze); the owner abandons and marks S again with N=2, which\n"
        "  /// takes the standing record; the minute pass reads r1's flag of N=1 as stale at t=0 and writes its anchor at\n"
        "  /// t=2, the time of its write; N=2 ends. The message is not due at t=2; it expires at t=4, 72 hours after the\n"
        "  /// pass's write.",
        ['roleSend("r1")', 'rsLeaseRead(1, 1)', 'rsMarkRead(1, 1)', 'rsToday(1, 1)', 'rsStoreToday(1, 1)', 'rsSettle(1, 1)']
        + MARK[:-1] + ['ownerAbandon("S")', 'ownerSuspend("S")', 'fanRead("p1")', 'rsFlagSweepRead("r1")', 'tick', 'tick',
                       'rsFlagSweep("r1")', 'ownerAbandon("S")', 'fanApplyEnd("oS", "S")', 'expireIfDue(1)', 'commitIfRead(1)',
                       'tick', 'tick', 'rsExpireRead(1)', 'rsExpireCommit(1)'],
        'not(st.rmsgs.exists(m => m.id == 1)) and lease("r1").anchor.get("pa") == 2 and now == 4', None),
    "cxSweepReadTimeAssertion": (
        "The scripted run of the planted fault sweep-anchor-at-read-time (finding 3): the schedule above to t=2, then\n"
        "  /// the expiry pass where it is due. On the model the pass anchors at its write (t=2), nothing is due, and the run\n"
        "  /// passes; with the fault the anchor is the read's t=0, the message expires at t=2, within 72 hours of the pass's\n"
        "  /// write, and the run fails on flaggedMailKept.",
        ['roleSend("r1")', 'rsLeaseRead(1, 1)', 'rsMarkRead(1, 1)', 'rsToday(1, 1)', 'rsStoreToday(1, 1)', 'rsSettle(1, 1)']
        + MARK[:-1] + ['ownerAbandon("S")', 'ownerSuspend("S")', 'fanRead("p1")', 'rsFlagSweepRead("r1")', 'tick', 'tick',
                       'rsFlagSweep("r1")', 'ownerAbandon("S")', 'fanApplyEnd("oS", "S")', 'expireIfDue(1)', 'commitIfRead(1)'],
        'flaggedMailKept and st.rmsgs.exists(m => m.id == 1)', "flaggedMailKept"),
}

HEADER = '''// -*- mode: Bluespec; -*-
/// Round 4b's scripted runs of mark_protocol at the cap of 1 (contract v88, mechanism v12, the r4g model): one run
/// for each rare path the random runs barely reach, and one for each planted fault that had no scripted run. Every
/// run checks every hold invariant after every step. Generated by tools/mkr4b.py.
module mark_protocol_r4b_test {
  import mark_protocol(CAP = 1).* from "./mark_protocol"

  /// A step that changes nothing, for the drivers below once their work is done.
  action stutter: bool = all {
    st' = st, bk' = bk, hasBk' = hasBk, fo' = fo, rs' = rs, ow' = ow, gh' = gh, now' = now, act' = act, budget' = budget,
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
  /// The next step of s's "none waits" reads, or nothing once they are done or stopped.
  action nwDrive(s: str): bool = any {
    rsNwLeases(s), rsNwMark2(s), rsNwFlags(s), rsNwOpen(s), rsNwStored(s), rsNwAnswer(s),
    all { nwOf(s).phase == "", stutter },
  }
'''


def run_text(name, doc, steps, final, target):
    """target None: every invariant after every step. target "CX": every invariant after every step but the last (the
    counterexample's step), then `final`. Any other target: that invariant, then every invariant, after every step."""
    cx = target == "CX"
    if target == "CX2":
        # The counterexample's step is the second-to-last: after it chargeHeld is false; after the last, every invariant.
        plain = [s for s in steps if s != FOCUS]
        lines = ["  /// %s" % doc]
        base = plain[:-2]
        chunks = [base[i:i + CHUNK] for i in range(0, len(base), CHUNK)]
        prev = 'initWith(List("oT"))\n    .expect(allInvariants)'
        for k, chunk in enumerate(chunks):
            body = "".join("\n    .then(%s).expect(allInvariants)" % s for s in chunk)
            lines.append("  action %s_%d = %s%s" % (name, k + 1, prev, body))
            prev = "%s_%d" % (name, k + 1)
        body = "\n    .then(%s).expect(not(chargeHeld))\n    .then(%s).expect(allInvariants)" % (plain[-2], plain[-1])
        lines.append("  run %s = %s%s\n    .expect(%s)" % (name, prev, body, final))
        return "\n".join(lines)
    if cx or not target:
        chk = ".expect(allInvariants)"
    else:
        chk = ".expect(%s)\n    .expect(allInvariants)" % target
    plain = [s for s in steps if s != FOCUS]
    lines = ["  /// %s" % doc]
    chunks = [plain[i:i + CHUNK] for i in range(0, len(plain), CHUNK)]
    prev = 'initWith(List("oT"))\n    %s' % chk
    for k, chunk in enumerate(chunks[:-1]):
        body = "".join("\n    .then(%s)%s" % (s, chk) for s in chunk)
        lines.append("  action %s_%d = %s%s" % (name, k + 1, prev, body))
        prev = "%s_%d" % (name, k + 1)
    last = chunks[-1]
    if cx:
        body = "".join("\n    .then(%s)%s" % (s, chk) for s in last[:-1]) + "\n    .then(%s)" % last[-1]
    else:
        body = "".join("\n    .then(%s)%s" % (s, chk) for s in last)
    lines.append("  run %s = %s%s\n    .expect(%s)" % (name, prev, body, final))
    return "\n".join(lines)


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
    open(DIR + "/mark_protocol_r4b_test.qnt", "w").write("\n".join(out) + "\n")
    json.dump(focus, open(SCRATCH + "/tools/r4b-focus-steps.json", "w"), indent=1)
    print(json.dumps(focus))


if __name__ == "__main__":
    main()
