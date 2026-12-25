#!/usr/bin/env python3
"""Writes round 5b's planted faults of mark_copy (faults/copy-<name>.patch) and its variants (variants/copy-*.patch)
as unified diffs of mark_copy.qnt that apply with -p1 from the repository
root, and tools/copy-faults.json: for each fault, the control of the copy design it plants, the property it violates and
the scripted run of mark_copy_test.qnt that fails on it.

Usage: mkcopyfaults.py
"""
import difflib
import json
import os

TOOLS = os.path.dirname(os.path.abspath(__file__))
DIR = os.path.dirname(TOOLS)
REL = "tests/models/mark-protocol-r5/mark_copy.qnt"

KIND = 'val kind = if (ownKey(s).has and ownKey(s).g == pv.g and ownKey(s).n == pv.n) "a"'

# name: (the control of the design it plants, the property it violates, its scripted run, [(old, new)])
FAULTS = {
    "copy-batch-without-owner-key": (
        "a copy put outside the batch with the owner key, so a deposed owner's copy put lands after a takeover "
        "(the design's control, `Checks`, last list)",
        "noDeposedCopy", "deposedCopyRefusedTest",
        [("f.copies.get(s).rev == expRev and f.okRev == okRev", "f.copies.get(s).rev == expRev")]),
    "record-put-without-cas": (
        "a record put without compare-and-set, so a deposed owner's late record put leaves a record older than its copy",
        "versionRises", "deposedRecordRefusedTest",
        [("    m.recs.get(s).rev == expRev and (not(m.recs.get(s).has) or r.ver > m.recs.get(s).ver)\n", "    true\n")]),
    "fence-ends-with-live-head": (
        "a takeover that writes an ended state where the replay at P decides that the mark applies, which ends a mark "
        "that it has just applied",
        "caseMOnlyWithoutHead", "fencedApplyWithHeadTest",
        [(KIND + ' else if (liveHead(s, pv.g)) "" else "m"', KIND + ' else "m"')]),
    "fence-applies-without-head": (
        "a takeover that applies the mark where the leader listing finds no live head for a written-back create's session",
        "appliedOnlyLive", "fencedCaseMWithoutHeadTest",
        [(KIND + ' else if (liveHead(s, pv.g)) "" else "m"', KIND + ' else ""')]),
    "fanout-alone-writes-raise-forward": (
        "a reconcile that, under a new identity of envoy_fanout alone, writes a raise newer than its record forward, "
        "after which the refused raise stands",
        "refusedNotForward", "fanoutRepairRaiseBackTest",
        [('else if (mc and not(plain)) "forward"', 'else if (not(plain)) "forward"')]),
    "missing-record-forward-whatever-changed": (
        "a reconcile that writes a missing record forward whatever store changed, which brings M5 back after the "
        "envoy_fanout repair",
        "tombstoneHolds", "fanoutRepairKeepsDeletedTest",
        [("if (plain or (fc and not(mc))) (if (c.hasPrior)", "if (plain) (if (c.hasPrior)")]),
    "writeback-tombstone-of-refused-create": (
        "a write-back that writes a tombstone at a higher version, after which the owner's retry at the same N is "
        "answered ended",
        "endedIsTrue", "refusedRetryAnsweredRefusedTest",
        [("wb: fromPrior(priorOf(c), NOPEND), msg: true", "wb: tombOf(nr, ver + 1, w.fo.term, now), msg: true")]),
    "fanout-alone-tombstone-deletes": (
        "a reconcile that deletes the record beside a newer tombstone after a new identity of envoy_fanout alone, which "
        "copy rules v7 line 55 forbids, so a later mark's standing record goes",
        "believedMarkStands", "tombstoneFanoutAloneTest",
        [('        if (c.key == "tomb") (if (fc and not(mc) and not(plain)) "copy" else "delete")\n',
          '        if (c.key == "tomb") "delete"\n')]),
}

VARIANTS = {}

FAULTS["claims-end-by-n-alone"] = (
    "a role service that matches an end by N alone: it takes the ended state of binding 1's mark N, which it read, as "
    "the end of binding 2's standing mark of the same N (contract v3's case for F2's history)",
    "claimsKeptWhileStanding", "otherBindingReturnTest",
    [("    val release = (r.has and r.ended and r.g == c.g) or not(r.has)\n",
      "    val release = (r.has and r.ended and r.g == c.g) or not(r.has)\n"
      "      or (w.rs.seenEnd.get(s).has and w.rs.seenEnd.get(s).n == r.n)\n")])
FAULTS["reconcile-leaves-record-without-copy"] = (
    "a reconcile that reads a record with no copy key and does not rewrite the copy (spec v19 line 135: wherever "
    "fan-out reads a record with no copy key it rewrites the copy from the record), so no read is owed and the record "
    "stays without a copy",
    "settledAgree", "fanoutRepairRewritesCopiesTest",
    [('      if (mc and not(fc) and not(plain)) "delete" else "copy"\n', '      if (mc and not(fc) and not(plain)) "delete" else ""\n')])
FAULTS["repair-inside-reconcile-unexempt"] = (
    "repairFanout's copy-loss exemption without its clause for a record that the unfinished marks reconcile already "
    "deleted (finding A, CR76)",
    "tombstoneHolds", "fanoutRepairInsideMarksReconcileTest",
    [("          and (deletedRec(s, w.mk.recs.get(s))\n"
      "               or (w.fn.recMid != w.mk.id and deletedRec(s, bk.mk.recs.get(s)) and not(w.mk.recs.get(s).has))))) }),\n",
      "          and (deletedRec(s, w.mk.recs.get(s))))) }),\n")])
FAULTS["copy-batch-without-owner-key-after-restore"] = (
    "the copy put outside the owner-key batch, after a batch across a repair of envoy_fanout: a deposed owner's copy "
    "put lands after an ordinary takeover (copy rules v7 line 16), which an exemption keyed by session would hide",
    "noDeposedCopy", "deposedCopyAfterRestoreTakeoverTest",
    [("f.copies.get(s).rev == expRev and f.okRev == okRev", "f.copies.get(s).rev == expRev")])
FAULTS["prior-of-live-copy-absent"] = (
    "the rule before the Q1 decision: a create over a live create copy takes no prior, so a refused create's "
    "write-back drops the older binding's tombstone that copy held (dispatch://INFRA-8633/comment/"
    "1d565e7a-688c-48a8-b022-c1942ff69dea)",
    "priorKeepsTombstone", "replayOverLiveCopyTest",
    [('    else if (c.key == "live" and c.hasPrior) c.prior\n', '')])
FAULTS["marks-change-by-marks-identity-alone"] = (
    "the rule before the Q2 decision: a change of envoy_session_marks read from marks-identity alone, so a repair of "
    "envoy_fanout from before a reconciled repair of envoy_session_marks counts as a change of both stores and writes "
    "a deleted record forward (dispatch://INFRA-8633/comment/1d565e7a-688c-48a8-b022-c1942ff69dea)",
    "tombstoneHolds", "fanoutRepairAfterMarksRepairTest",
    [("  def marksChanged: bool = w.fn.midSeen != w.mk.id and w.mk.fidMid != w.mk.id\n",
      "  def marksChanged: bool = w.fn.midSeen != w.mk.id\n")])


def patch(name, rule, reps, src, sub):
    new = src
    for old, rep in reps:
        assert new.count(old) == 1, "%s: %r occurs %d times" % (name, old[:60], new.count(old))
        new = new.replace(old, rep)
    diff = difflib.unified_diff(src.splitlines(True), new.splitlines(True), "a/" + REL, "b/" + REL)
    os.makedirs(os.path.join(DIR, sub), exist_ok=True)
    with open(os.path.join(DIR, sub, name + ".patch"), "w") as f:
        f.write("# %s: %s.\n" % (name, rule))
        f.writelines(diff)


def main():
    src = open(os.path.join(DIR, "mark_copy.qnt")).read()
    table = []
    for name, (rule, prop, run, reps) in FAULTS.items():
        patch(name, rule, reps, src, "faults")
        table.append({"name": name, "control": rule, "violates": prop, "run": run})
    for name, (rule, reps) in VARIANTS.items():
        patch(name, rule, reps, src, "variants")
    json.dump(table, open(os.path.join(TOOLS, "copy-faults.json"), "w"), indent=1)
    print(len(FAULTS), "faults and", len(VARIANTS), "variant")


if __name__ == "__main__":
    main()
