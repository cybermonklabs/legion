#!/usr/bin/env python3
"""climits_report.py: one report of c-limits, c-boot-read and c-v1-same from the Jobs that ran them.

  climits_report.py --part L-V=DIR --part L-B=DIR --part L-H=DIR --part L-C=DIR
  climits_report.py --one DIR

Each DIR holds one Job's kept outputs: its phase archives unpacked (NN-<phase>/...), its
verdicts-NN.txt files and, where kept, its log (pod.log). --part names the four Jobs of a frozen
head (parts.sh); --one today's one Job, which ran every phase. Prints:
  JOB      each Job and the copy it restored (object, generation, sha256, lineage), from its
           template phase's copy-restored.json, or "no copy" for a Job that seeded its own
  CHECK    each check's verdict line and the Job that gave it (c-limits, c-boot-read,
           c-boot-read-windows, c-v1-same, c-limits-negative-control)
  VERDICT  every verdict line of every Job
  ROW      the base's window beside the head's (L-B's base-load beside L-H's head-load, its fill
           window and its 30 minutes), one line per report row: count, p50, p95, p99, 5xx
  KEY-MATCH the control judge's condition c over the two Jobs: the control report's latency
           verdict keys (p95, p99, cohort-p99, each subject, with multiplicity) against the head
           report's, PASS or FAIL with each key missing or extra
Exits 1 when the key match fails or a report it needs is not there, else 0.
"""
import argparse
import glob
import json
import os
import re
import sys
from collections import Counter

CHECKS = ("c-limits", "c-boot-read", "c-boot-read-windows", "c-v1-same", "c-limits-negative-control")
LATENCY = {"p95", "p99", "cohort-p99"}
VERDICT = re.compile(r"(?:^|\s)[A-Z]+-VERDICT (\S+) (PASS|FAIL)\b(.*)$")


def phase_dir(root, phase):
    """The unpacked directory of PHASE in ROOT (NN-<phase>), or None."""
    found = sorted(glob.glob(os.path.join(root, "[0-9][0-9]-" + phase)))
    return found[-1] if found else None


def verdict_lines(root):
    """The Job's verdict lines: its last verdicts-NN.txt, which holds every verdict so far, else its log's."""
    files = sorted(glob.glob(os.path.join(root, "verdicts-[0-9][0-9].txt")))
    source = files[-1] if files else os.path.join(root, "pod.log")
    if not os.path.exists(source):
        return []
    lines = []
    with open(source, errors="replace") as f:
        for line in f:
            m = VERDICT.search(line.rstrip("\n"))
            if m:
                lines.append((m.group(1), m.group(2), m.group(3).strip()))
    seen, unique = set(), []
    for line in lines:
        if line not in seen:
            seen.add(line)
            unique.append(line)
    return unique


def copy_of(root):
    d = phase_dir(root, "template")
    path = d and os.path.join(d, "copy-restored.json")
    if not path or not os.path.exists(path):
        return "no copy (the Job seeded its own template)"
    with open(path) as f:
        c = json.load(f)
    lineage = c.get("lineage") or {}
    migrated = ", ".join(lineage.get("migrated_by") or []) or "no base"
    return (f"{c['object']}#{c['generation']} sha256={c['sha256']} seeded at {lineage.get('seeded_base')}, "
            f"migrated since by {migrated}")


def report(root, phase, window):
    d = root and phase_dir(root, phase)
    path = d and os.path.join(d, window, "issue-reads-report.json")
    if not path or not os.path.exists(path):
        return None, f"{phase}/{window}"
    with open(path) as f:
        return json.load(f), path


def fmt(row):
    if row is None:
        return "none"
    return f"count={row['count']} p50={row['p50_ms']} p95={row['p95_ms']} p99={row['p99_ms']} 5xx={row['count_5xx']}"


def latency_keys(rep):
    return Counter((v["check"], v["subject"]) for v in rep["verdicts"] if v["check"] in LATENCY)


def main():
    ap = argparse.ArgumentParser(usage=__doc__)
    ap.add_argument("--part", action="append", default=[], metavar="L-X=DIR")
    ap.add_argument("--one", metavar="DIR")
    a = ap.parse_args()
    if bool(a.one) == bool(a.part):
        sys.exit("give --one DIR, or --part L-V=DIR --part L-B=DIR --part L-H=DIR --part L-C=DIR")
    if a.one:
        jobs = {"one Job": a.one}
        role = dict.fromkeys(("L-V", "L-B", "L-H", "L-C"), a.one)
    else:
        jobs = dict(p.split("=", 1) for p in a.part)
        missing = {"L-V", "L-B", "L-H", "L-C"} - jobs.keys()
        if missing:
            sys.exit(f"no Job given for {', '.join(sorted(missing))}")
        role = jobs
    ok = True
    for name, root in jobs.items():
        print(f"JOB {name} {root}: {copy_of(root)}")
    given = {}
    for name, root in jobs.items():
        for check, status, detail in verdict_lines(root):
            print(f"VERDICT {name} {check} {status} {detail}".rstrip())
            if check in CHECKS:
                given.setdefault(check, []).append((name, status, detail))
    for check in CHECKS:
        for name, status, detail in given.get(check, [("no Job", "NONE", "no verdict line")]):
            print(f"CHECK {check} {status} ({name}) {detail}".rstrip())

    base, base_src = report(role["L-B"], "base-load", "step")
    fill, _ = report(role["L-H"], "head-load", "fill")
    head, head_src = report(role["L-H"], "head-load", "step")
    control, control_src = report(role["L-C"], "control-load", "step")
    if base is None or head is None:
        print(f"ROWS-UNREAD the base's window ({base_src}) or the head's ({head_src}) has no report")
        ok = False
    else:
        print(f"ROWS base {base_src} beside head {head_src}" + ("" if fill is None else " and its fill window"))
        rows = {}
        for which, rep in (("base", base), ("fill", fill), ("head", head)):
            for row in (rep or {}).get("rows", []):
                rows.setdefault((row["kind"], row["name"]), {})[which] = row
        for (kind, name), got in sorted(rows.items()):
            line = f"ROW {kind} {name}: base {fmt(got.get('base'))} | head {fmt(got.get('head'))}"
            if fill is not None:
                line += f" | head fill {fmt(got.get('fill'))}"
            print(line)

    if control is None or head is None:
        print(f"KEY-MATCH FAIL c latency coverage matches head: no report to compare ({control_src}, {head_src})")
        ok = False
    else:
        print(f"KEY-MATCH-REPORTS control {control_src}, head {head_src}")
        hk, ck = latency_keys(head), latency_keys(control)
        problems = []
        for label, diff in (("missing", hk - ck), ("extra", ck - hk)):
            problems.extend(f"{label} {n} x {c} {s}" for (c, s), n in sorted(diff.items()))
        if not hk:
            problems.append("head report has no latency coverage")
        if problems:
            print("KEY-MATCH FAIL c latency coverage matches head: " + "; ".join(problems))
            ok = False
        else:
            print(f"KEY-MATCH PASS c latency coverage matches head: {sum(hk.values())} keys including multiplicities")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
