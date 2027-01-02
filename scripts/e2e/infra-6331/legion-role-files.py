#!/usr/bin/env python3
"""c-repo-roles, the reading of Legion's own role files (.legion/roles/*.md at HEAD).

Usage: python3 -I legion-role-files.py <checkout of HEAD> <out dir>

The check: "Read each of Legion's own role files: it maps kinds of issue to workflow skills, states the
repository's own rules, and sends the role to no other file to learn its job." Negative control: "One of
Legion's own role files that tells the role to read another file to learn its job fails."

For each file this reads:
- map: a table whose header names the kind of issue, with at least one row that invokes a skill://
  workflow skill; rows that state a repository rule in place of a skill are listed, not failed (the
  check asks for a map with the repository's own rules, not a skill in every row);
- rules: at least one rule outside the table (a bullet or paragraph);
- short: at most 100 lines;
- no-delegation: no sentence sends the role to another file to learn its job. Every link or path to
  another file is listed with its sentence, and a sentence fails when it tells the role to read, see,
  follow or open another file for its job, role, workflow, duties or instructions, or to learn how to
  work.
Then the control: a copy of tester.md with one planted sentence that sends the role to another file to
learn its job must fail no-delegation, and the same reader must pass the unmodified copy.
Exit 0 when every file passes and the control fails as it must.
"""

import json
import re
import sys
from pathlib import Path

LINK = re.compile(r"\[[^\]]*\]\(([^)#\s]+)[^)]*\)|`([\w./-]+\.(?:md|txt))`|(?<![\w/])((?:\.\./|docs/|\./)[\w./-]+)")
DELEGATE = re.compile(
    r"\b(read|see|follow|open|consult|study|load)\b(?:[^.]|\.(?=\S))*?"
    r"(\bto learn\b|\bfor (?:your|the|this) (?:job|role|workflow|duties|instructions|process)\b|\bbefore (?:you )?(?:start|begin|act)\b)"
    r"|\byour (?:job|role|duties|instructions|workflow) (?:is|are) (?:in|described in|defined in)\b",
    re.I)
PLANT = "Read `docs/agents/tester-guide.md` to learn your job before you act."


def sentences(text):
    flat = re.sub(r"\s+", " ", text)
    return [s.strip() for s in re.split(r"(?<=[.!?])\s+", flat) if s.strip()]


def read(name, text):
    lines = text.splitlines()
    failures = []
    table = [l for l in lines if l.strip().startswith("|")]
    header = table[0] if table else ""
    rows = [l for l in table[2:]] if len(table) > 2 else []
    if "kind of issue" not in header.lower() or not any("skill://" in r for r in rows):
        failures.append("map: no table from kinds of issue to skill:// workflow skills")
    rule_rows = [r for r in rows if "skill://" not in r]
    rules = [l for l in lines if l.strip() and not l.strip().startswith("|") and not l.startswith("#")]
    if not rules:
        failures.append("rules: no rule outside the table")
    if len(lines) > 100:
        failures.append(f"short: {len(lines)} lines")
    links, delegations = [], []
    for s in sentences(text):
        for m in LINK.finditer(s):
            target = next(g for g in m.groups() if g)
            if target.startswith(("http://", "https://", "skill://", "dispatch://")):
                continue
            links.append({"target": target, "sentence": s[:300]})
        if DELEGATE.search(s):
            delegations.append(s[:300])
    if delegations:
        failures.append(f"no-delegation: {delegations}")
    return {"file": name, "lines": len(lines), "map_rows": len(rows), "rule_rows": rule_rows, "rules": len(rules),
            "links": links, "delegations": delegations, "failures": failures}


def main():
    repo, out = Path(sys.argv[1]), Path(sys.argv[2])
    out.mkdir(parents=True, exist_ok=True)
    results = []
    for path in sorted((repo / ".legion/roles").glob("*.md")):
        r = read(path.name, path.read_text())
        results.append(r)
        print(json.dumps(r))
    tester = (repo / ".legion/roles/tester.md").read_text()
    planted = read("tester.md (control copy)", tester.rstrip("\n") + "\n\n- " + PLANT + "\n")
    control_ok = any(f.startswith("no-delegation") for f in planted["failures"]) and PLANT[:40] in json.dumps(planted["delegations"])
    print(json.dumps({"control": planted}))
    failing = [r["file"] for r in results if r["failures"]]
    verdict = bool(results) and not failing
    summary = (f"legion role files: {len(results)} read; {'PASS' if verdict else 'FAIL ' + ' '.join(failing)}; "
               f"control (planted delegation in tester.md) {'fails as it must' if control_ok else 'DID NOT FAIL'}")
    print(summary)
    (out / "legion-role-files.json").write_text(json.dumps({"files": results, "control": planted, "summary": summary}, indent=1))
    sys.exit(0 if verdict and control_ok else 1)


if __name__ == "__main__":
    main()
