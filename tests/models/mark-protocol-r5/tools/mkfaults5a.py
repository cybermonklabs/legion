#!/usr/bin/env python3
"""Writes round 5a's planted faults and controls (faults/<name>.patch) and the variant with no id record for role copies
(variants/no-copy-id-record.patch) as unified diffs of mark_protocol.qnt, each applying with -p1 from the repository
root. Each is a list of (old text, new text) replacements, each of whose old text must occur exactly once, so a model
change that moves a fault's lines fails here instead of producing a patch that does not apply.

Usage: mkfaults5a.py
"""
import difflib
import os

TOOLS = os.path.dirname(os.path.abspath(__file__))
DIR = os.path.dirname(TOOLS)
REL = "tests/models/mark-protocol-r5/mark_protocol.qnt"

# name: (one line of rule, [(old, new), ...])
FAULTS = {
    "store-outside-gate": (
        "fault 1, M3.6 Store: the copy is stored by v70's store under its id, not by the gate batch; the server's id record is on",
        [("      else if (batchLands(st, id, a.o))\n        emit(A(\"rsStoresUnderCharge\", w.h, id), withBatch(st, id, a, w.h, now),",
          "      else if (not(ddKnows(st, \"copy\", id, 0, now)))\n        emit(A(\"rsStoresUnderCharge\", w.h, id), withPlainCopy(st, id, a, w.h, now),")]),
    "refusal-close-owed-stale-revision": (
        "fault 4, M3.6 Close: a refusal that owes its close settles by its own compare-and-set from a revision older than a racing charge's step d",
        [("          // and owes the close.\n          if (a.rev == w.rrev and a.state == \"accepting\")",
          "          // and owes the close.\n          if (true)")]),
    "purge-before-window": (
        "fault 5, item 4: the purge comes one tick (36 hours) after the record's answer, sooner than the duplicate window W",
        [("      and not(SESSIONS.exists(s => lim(s).charges.contains(id))) and now >= a.at + W",
          "      and not(SESSIONS.exists(s => lim(s).charges.contains(id))) and now >= a.at + 1")]),
    "owed-close-rewrites-outcome": (
        "fault 6, M3.6 Close: an owed close that finds the gate past o takes the outcome of the gate's last closed marker into the settled record",
        [("        emit(A(\"rsOwedCloseClears\", a.ns, id), setAdm(st, id, { ...a, owesClose: false }),",
          "        emit(A(\"rsOwedCloseClears\", a.ns, id), setAdm(st, id, if (hasMk(st, id, \"closed\")) "
          "settledTo({ ...a, owesClose: false }, lastMk(st, id, \"closed\").outcome, a.at) else { ...a, owesClose: false }),")]),
    "purge-on-certified-read": (
        "fault 8, M3.6 Delete: the purge deletes its record where its read looked complete against the gate's count taken after the read",
        [("      if (gateOf(st, id) == Set() and purgeable(id))\n        emit(A(\"rsPurgesRecord\"",
          "      if ((gateOf(st, id) == Set() or p.cert) and purgeable(id))\n        emit(A(\"rsPurgesRecord\"")]),
    "serve-before-m46-after-marks-repair": (
        "control, INFRA-7055's condition: after a repair of envoy_session_marks the role service serves with no M4.6 move",
        [("      if (rs.moveFor == Set())\n        emit(A(\"roleServiceStarts\"",
          "      if (rs.moveFor.contains(\"repairMarks\"))\n        emit(A(\"roleServiceStarts\", \"\", 0), st, fo, "
          "{ ...rsIdle(st.epoch), view: SESSIONS.mapBy(s => viewOf(rec(s))) }, ow, gh)\n"
          "      else if (rs.moveFor == Set())\n        emit(A(\"roleServiceStarts\"")]),
    "serve-without-reconcile-after-mailboxes-repair": (
        "control, INFRA-7055's condition: after a repair of ENVOY_MAILBOXES the move runs with no reconcile of records and gates",
        [("    val x = moveStore(st, now, true)", "    val x = moveStore(st, now, not(rs.moveFor.contains(\"repairMailboxes\")))")]),
    "v13-no-o-record-ignores-gate": (
        "finding F1, v13's M4.6: the move leaves an unsettled record that names no o as it is while its gate holds a closed or "
        "stored marker, so a today decision stores the copy by v70's store",
        [("    else if (a.state == \"accepting\" and hasMk(x, id, \"stored\")) \"moveNoOStoredNoCopyLost\"\n"
          "    else if (a.state == \"accepting\" and hasMk(x, id, \"closed\")) \"moveNoOSettlesToClosed\"\n", "")]),
}
VARIANT = (
    "variant: the server keeps no id record for role copies, so a second store of a copy is never refused as a duplicate",
    [("    { ...x1, mbSeq: q, rmsgs: x1.rmsgs.union(Set({ id: id, role: a.role, proj: a.proj, at: t, under: u, seq: q })),\n"
      "      dd: x1.dd.union(Set({ key: \"copy\", id: id, g: 0, seq: q, at: t })) }",
      "    { ...x1, mbSeq: q, rmsgs: x1.rmsgs.union(Set({ id: id, role: a.role, proj: a.proj, at: t, under: u, seq: q })) }"),
     ("    { ...x, mbSeq: q, rmsgs: x.rmsgs.union(Set({ id: id, role: a.role, proj: a.proj, at: t, under: u, seq: q })),\n"
      "      dd: x.dd.union(Set({ key: \"copy\", id: id, g: 0, seq: q, at: t })) }",
      "    { ...x, mbSeq: q, rmsgs: x.rmsgs.union(Set({ id: id, role: a.role, proj: a.proj, at: t, under: u, seq: q })) }"),
     ("    x.gates.filter(k => k.kind == \"open\").map(k => { key: \"gate\", id: k.id, g: k.g, seq: k.seq, at: k.at })\n"
      "      .union(x.rmsgs.union(x.kept).map(m => { key: \"copy\", id: m.id, g: 0, seq: m.seq, at: m.at }))",
      "    x.gates.filter(k => k.kind == \"open\").map(k => { key: \"gate\", id: k.id, g: k.g, seq: k.seq, at: k.at })")])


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
    src = open(os.path.join(DIR, "mark_protocol.qnt")).read()
    for name, (rule, reps) in FAULTS.items():
        patch(name, rule, reps, src, "faults")
    patch("no-copy-id-record", VARIANT[0], VARIANT[1], src, "variants")
    print(len(FAULTS), "faults and 1 variant")


if __name__ == "__main__":
    main()
