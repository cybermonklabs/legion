#!/usr/bin/env python3
"""Tester's throwaway: check that each mutation's anchors hold at a commit.

anchors.py SHA MUTS_DIR -> one line per entry: id ok | id FAIL reason
Edits of one entry apply in order, so each old text is checked against the file as the edits before it left it.
"""
import json, pathlib, subprocess, sys

REPO = "/legion/workspaces/cybermonklabs/legion/infra-9372"
sha, muts = sys.argv[1], pathlib.Path(sys.argv[2])
cache = {}


def at(rel):
    if rel not in cache:
        cache[rel] = subprocess.run(["git", "-C", REPO, "show", f"{sha}:{rel}"], capture_output=True, text=True, check=True).stdout
    return cache[rel]


bad = 0
for path in sorted(muts.glob("*.json")):
    for entry in json.loads(path.read_text()):
        texts, problems = {}, []
        for edit in entry["edits"]:
            rel = edit["file"]
            text = texts.get(rel)
            if text is None:
                try:
                    text = at(rel)
                except subprocess.CalledProcessError:
                    problems.append(f"{rel} absent")
                    continue
            count = text.count(edit["old"])
            if count != 1:
                problems.append(f"{rel} old found {count} times")
                continue
            texts[rel] = text.replace(edit["old"], edit["new"])
        if problems:
            bad += 1
            print(entry["id"], "FAIL", "; ".join(problems))
        else:
            print(entry["id"], "ok")
print("anchor failures:", bad)
