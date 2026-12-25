#!/usr/bin/env python3
"""Prints an ITF trace of the round-4 mark_protocol (contract v84 with INFRA-7055's mechanism v10) as one line per
step: the action, then the state it leaves.

Usage: trace4.py <trace.itf.json> [--full | --compact]
"""
import json
import sys


def val(v):
    if isinstance(v, dict):
        if "#bigint" in v:
            return int(v["#bigint"])
        if "#map" in v:
            return {key(k): val(x) for k, x in v["#map"]}
        if "#set" in v:
            return sorted((val(x) for x in v["#set"]), key=repr)
        if "#tup" in v:
            return tuple(val(x) for x in v["#tup"])
        return {k: val(x) for k, x in v.items()}
    if isinstance(v, list):
        return [val(x) for x in v]
    return v


def key(k):
    k = val(k)
    if isinstance(k, tuple):
        return ".".join(str(x) for x in k)
    return k


def rec_str(r):
    if not r["has"]:
        return "-"
    state = "standing" if r["standing"] else "ended(%s,N=%d,by=%s,at=%d)" % (r["endKind"], r["endN"], r["endBy"], r["endAt"])
    return "N=%d,%s,%s,%s" % (r["n"], r["owner"], "+".join(r["projects"]), state)


def adm_str(a):
    dec = {"": "-", "today": "today"}.get(a["dec"], "%s@%d" % (a["ns"], a["nm"]))
    extra = ("open" if a["open"] else "") + (",owes:%s" % a["owes"] if a["owes"] else "")
    return "%s/%s/%s/r%d%s" % (a["proj"], a["state"], dec, a["rev"], "," + extra if extra else "")


def flag_str(f):
    return "flag(%s,%s,N%d,%s)" % (f["s"], f["owner"], f["n"], "+".join(f["projects"])) if f["has"] else ""


def lease_str(l):
    anchors = ",".join("%s@%d" % (p, t) for p, t in sorted(l["anchor"].items()) if t >= 0)
    parts = [x for x in (flag_str(l["flag"]), "anchor " + anchors if anchors else "") if x]
    return "r%d%s" % (l["rev"], "".join("," + x for x in parts))


def summary(s):
    st = s["st"]
    parts = ["t=%d" % s["now"], "count=%d" % st["count"]]
    pend = {p: "%s:%s" % (e["op"], e["sid"]) for p, e in st["pending"].items() if e["has"]}
    if pend:
        parts.append("pending=%s" % pend)
    for sid in ("S", "T"):
        r = rec_str(st["recs"][sid])
        if r != "-":
            parts.append("mark.%s=[%s,m%d]" % (sid, r, st["markSeq"][sid]))
    ends = {k: "N=%d,%s,%s@%d" % (e["n"], e["kind"], e["by"], e["at"]) for k, e in st["ends"].items() if e["has"]}
    if ends:
        parts.append("end=%s" % ends)
    taken = {k: e["n"] for k, e in st["taken"].items() if e["has"]}
    if taken:
        parts.append("taken=%s" % taken)
    lims = {k: "u%d,c%s,r%d" % (e["units"], e["charges"], e["rev"]) for k, e in st["limits"].items() if e["has"]}
    if lims:
        parts.append("limit=%s" % lims)
    kept = [("%s#%d%s" % (c["sid"], c["seq"], "g" if c["gap"] else "")) for c in st["copies"] if c["never"]]
    if kept:
        parts.append("kept=%s" % kept)
    if st["rmsgs"]:
        parts.append("rmsgs=%s" % ["%d:%s/%s/%s@%d" % (m["id"], m["role"], m["proj"], m["under"] or "-", m["at"]) for m in st["rmsgs"]])
    adm = {k: adm_str(a) for k, a in st["adm"].items() if a["state"] != "none"}
    if adm:
        parts.append("adm=%s" % adm)
    parts.append("leases=%s" % {r: "%s:%s" % (st["holder"][r] or "-", lease_str(l)) for r, l in st["lease"].items()})
    wake = [k for k, w in st["wake"].items() if w]
    if wake:
        parts.append("wake=%s" % wake)
    rans = {k: "%s,N%d,o%d" % ("none" if a["none"] else "waits", a["n"], a["order"]) for k, a in st["rans"].items() if a["has"]}
    if rans:
        parts.append("rans=%s" % rans)
    rs = s["rs"]
    work = ["%d/%d:%s" % (w["rep"], w["id"], w["phase"]) for w in rs["work"]]
    if work:
        parts.append("work=%s" % work)
    nw = {k: "%s,N%d" % (w["phase"], w["fl"]["n"]) for k, w in rs["nw"].items() if w["phase"]}
    if nw:
        parts.append("nw=%s" % nw)
    ow = s["ow"]
    parts.append("owner=%s" % {k: "%s/N%d%s" % (ow["phase"][k], ow["n"][k], "/gone" if ow["gone"][k] else "") for k in ow["phase"]})
    down = [p for p, u in s["fo"]["up"].items() if not u]
    if down:
        parts.append("fanoutDown=%s" % down)
    if not rs["up"]:
        parts.append("roleSvcDown")
    parts.append("stream=%d entries, cursor=%s" % (len(st["stream"]), st["cursor"]))
    return "  ".join(parts)


def main():
    path = sys.argv[1]
    full = "--full" in sys.argv
    compact = "--compact" in sys.argv
    with open(path) as f:
        itf = json.load(f)
    # An instance module prefixes each variable, as in mark_protocol_c1::mark_protocol::st.
    states = [{k.split("::")[-1]: val(x) for k, x in s.items()} for s in itf["states"]]
    labels = []
    for i, s in enumerate(states):
        a = s["act"]
        label = "%s(%s%s)" % (a["name"], a["sid"], "" if a["n"] == 0 else ",%d" % a["n"])
        labels.append(label)
        if not compact:
            print("%2d %-34s %s" % (i, label, summary(s) if full else ""))
    if compact:
        print(" -> ".join(labels[1:]))
        print("final: %s" % summary(states[-1]))


if __name__ == "__main__":
    main()
