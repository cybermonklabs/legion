#!/usr/bin/env python3
"""Negative controls for the two INFRA-6331 readers on the kind arm's evidence.

Usage: python3 -I kind-reader-controls.py <drivers dir> <checkout of HEAD> <positive evidence dir> <scratch dir>

Each control copies the positive kind evidence (report.json and requests/), makes one change
a blind reader would miss, runs the reader, and requires exit 1 with a FAIL line:
  role-file-first      the tester's repository layer moved to the start of its system text (read-role-captures)
  precedence-reversed  the tester's precedence line reversed in the request and the report (read-role-captures)
  unread-role-file     the tester's repository layer removed from its request (read-role-captures)
  ask-offered          an ask tool added to the implementer's first request (read-skills-and-tools)
  start-text           the superpowers start text put in the reviewer's first request (read-skills-and-tools)
  unfiltered-row       ce-strategy added to the implementer's listed skills in report.json (read-skills-and-tools)
A last run of each reader on the unchanged copy must exit 0.
"""

import json
import pathlib
import shutil
import subprocess
import sys

PRECEDENCE = ("for that repository's work it applies over the text above, except where it would change your task, "
              "your handoff or your `legion` operations")
REVERSED = ("the text above applies over it for that repository's work, except where it would change your task, "
            "your handoff or your `legion` operations")


def system_text(data):
    system = data.get("system", "")
    if isinstance(system, str):
        return system
    return "\n".join(item.get("text", "") for item in system if item.get("type") == "text")


def edit_system(data, change):
    system = data.get("system", "")
    if isinstance(system, str):
        data["system"] = change(system)
        return
    done = False
    for item in system:
        if item.get("type") == "text" and not done:
            new = change(item["text"])
            if new != item["text"]:
                item["text"], done = new, True
    if not done:
        raise SystemExit("no system block changed")


def main():
    drivers, checkout, positive, scratch = map(pathlib.Path, sys.argv[1:5])
    readers = {"roles": drivers / "read-role-captures.py", "skills": drivers / "read-skills-and-tools.py"}
    results = []

    def copy(name):
        target = scratch / name
        target.mkdir(parents=True)
        shutil.copy2(positive / "report.json", target / "report.json")
        shutil.copytree(positive / "requests", target / "requests")
        return target

    def row_of(target, leg, launch):
        rows = json.loads((target / "report.json").read_text())
        [row] = [r for r in rows if r["leg"] == leg and r["launch"] == launch]
        return rows, row

    def request(target, row):
        path = target / "requests" / pathlib.Path(row["firstRequest"]).name
        return path, json.loads(path.read_text())

    def run(name, reader, target, want):
        proc = subprocess.run([sys.executable, "-I", str(readers[reader]), str(checkout), str(target)],
                              capture_output=True, text=True)
        out = proc.stdout + proc.stderr
        fails = [line for line in out.splitlines() if line.startswith("FAIL") or '"kind": "FAIL"' in line]
        ok = proc.returncode == want and (want == 0 or fails)
        results.append({"control": name, "reader": readers[reader].name, "exit": proc.returncode, "want": want,
                        "outcome": "as expected" if ok else "NOT AS EXPECTED", "fail_lines": [f[:400] for f in fails[:3]]})
        print(json.dumps(results[-1]))

    # role-file-first
    t = copy("role-file-first")
    rows, row = row_of(t, "rebuilt", "tester")
    path, data = request(t, row)
    layer = row["prompt"]["repositoryFile"]
    edit_system(data, lambda s: layer + "\n\n" + s.replace(layer, "", 1) if layer in s else s)
    path.write_text(json.dumps(data))
    run("role-file-first", "roles", t, 1)

    # precedence-reversed
    t = copy("precedence-reversed")
    rows, row = row_of(t, "rebuilt", "tester")
    path, data = request(t, row)
    edit_system(data, lambda s: s.replace(PRECEDENCE, REVERSED))
    path.write_text(json.dumps(data))
    row["prompt"]["repositoryFile"] = row["prompt"]["repositoryFile"].replace(PRECEDENCE, REVERSED)
    (t / "report.json").write_text(json.dumps(rows))
    run("precedence-reversed", "roles", t, 1)

    # unread-role-file
    t = copy("unread-role-file")
    rows, row = row_of(t, "rebuilt", "tester")
    path, data = request(t, row)
    layer = row["prompt"]["repositoryFile"]
    edit_system(data, lambda s: s.replace(layer, "", 1))
    path.write_text(json.dumps(data))
    run("unread-role-file", "roles", t, 1)

    # ask-offered
    t = copy("ask-offered")
    rows, row = row_of(t, "rebuilt", "implementer")
    path, data = request(t, row)
    data.setdefault("tools", []).append({"name": "ask", "description": "Ask the user a question.",
                                         "input_schema": {"type": "object"}})
    path.write_text(json.dumps(data))
    run("ask-offered", "skills", t, 1)

    # start-text
    t = copy("start-text")
    rows, row = row_of(t, "rebuilt", "reviewer")
    path, data = request(t, row)
    edit_system(data, lambda s: s + "\n<EXTREMELY_IMPORTANT>\nYou have superpowers.\n</EXTREMELY_IMPORTANT>\n")
    path.write_text(json.dumps(data))
    run("start-text", "skills", t, 1)

    # unfiltered-row
    t = copy("unfiltered-row")
    rows, row = row_of(t, "rebuilt", "implementer")
    row["skills"]["listed"] = sorted(set(row["skills"]["listed"]) | {"ce-strategy"})
    (t / "report.json").write_text(json.dumps(rows))
    run("unfiltered-row", "skills", t, 1)

    # unchanged copy: both readers pass
    t = copy("unchanged")
    run("unchanged", "roles", t, 0)
    run("unchanged", "skills", t, 0)

    bad = [r for r in results if r["outcome"] != "as expected"]
    print(json.dumps({"verdict": "pass" if not bad else "fail", "controls": len(results), "not_as_expected": len(bad)}))
    sys.exit(1 if bad else 0)


if __name__ == "__main__":
    main()
