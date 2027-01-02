#!/usr/bin/env python3
"""Independent reader of the role-profile proof's report for c-skills-per-role and
c-start-text-and-ask-tool.

Usage: python3 -I read-skills-and-tools.py <checkout of HEAD> <evidence dir> [<evidence dir> ...]

For each launch of the legs 'rebuilt' and 'rebuilt-legion-role-files' in report.json:
- c-skills-per-role: every skill of the role's row in packages/pi-shared/src/role-skills.json is
  listed; no skill of a community package (superpowers, compound-engineering, read from the
  pinned archives the manifest names) outside the row is listed; the control rows hold
  (architect: brainstorming and ce-strategy; tester: no brainstorming; implementer:
  ce-simplify-code and no ce-strategy). The task agents offered are printed per role.
- c-start-text-and-ask-tool: the first request holds no superpowers start text (its marker
  lines) and offers no ask tool (ask, AskUserQuestion).
Prints one JSON line per launch and a verdict; exits 1 on any failure.
"""

import io
import json
import pathlib
import re
import sys
import tarfile
import urllib.request

START_MARKERS = ("superpowers:using-superpowers bootstrap", "You have superpowers.", "<EXTREMELY_IMPORTANT>")
ASK_TOOLS = ("ask", "AskUserQuestion")
MANIFEST = "packages/pi-legion/package.json"


def community_skills(checkout):
    manifest = json.loads((checkout / MANIFEST).read_text())
    skills = {}
    for name in manifest.get("bundledDependencies", []):
        url = manifest["dependencies"][name]
        data = urllib.request.urlopen(url, timeout=120).read()
        names = set()
        with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as tar:
            for member in tar.getmembers():
                m = re.match(r"[^/]+/(?:.*/)?skills/([^/]+)/SKILL\.md$", member.name)
                if m and member.isfile():
                    names.add(m.group(1))
        skills[name] = names
    return skills


def first_request(directory, name):
    path = directory / "requests" / pathlib.Path(name).name
    raw = path.read_text(errors="replace")
    return raw, json.loads(raw)


def main():
    checkout = pathlib.Path(sys.argv[1])
    table = json.loads((checkout / "packages/pi-shared/src/role-skills.json").read_text())
    community = community_skills(checkout)
    every_community = set().union(*community.values())
    failures = []
    for directory in map(pathlib.Path, sys.argv[2:]):
        rows = json.loads((directory / "report.json").read_text())
        for row in rows:
            if row["leg"] not in ("rebuilt", "rebuilt-legion-role-files"):
                continue
            case = f"{row.get('runtime')}/{row['leg']}/{row['launch']}/{row.get('backend')}"
            role = row["role"]
            why = []
            # Claude Code lists a plugin's skill as "<plugin>:<skill>" (superpowers:executing-plans,
            # compound-engineering:ce-simplify-code, legion:legion-retro); Oh My Pi lists the bare name.
            listed = {s.rsplit(":", 1)[-1] for s in (row.get("skills") or {}).get("listed", [])}
            want = set()
            for source, names in (table.get(role) or {}).items():
                want |= set(names)
            missing = sorted(want - listed)
            if missing:
                why.append(f"row skills not listed: {missing}")
            extra = sorted((listed & every_community) - want)
            if extra:
                why.append(f"community skills outside the row listed: {extra}")
            if role == "architect" and not {"brainstorming", "ce-strategy"} <= listed:
                why.append("the architect lacks brainstorming or ce-strategy")
            if role == "tester" and "brainstorming" in listed:
                why.append("the tester lists brainstorming")
            if role == "implementer" and ("ce-simplify-code" not in listed or "ce-strategy" in listed):
                why.append("the implementer lacks ce-simplify-code or lists ce-strategy")
            raw, data = first_request(directory, row["firstRequest"])
            start = [m for m in START_MARKERS if m in raw]
            if start:
                why.append(f"the first request holds the superpowers start text: {start}")
            tools = sorted({t.get("name") for t in data.get("tools", []) if isinstance(t, dict)} | set(row.get("tools") or []))
            asks = [t for t in tools if t in ASK_TOOLS]
            if asks:
                why.append(f"the first request offers {asks}")
            agents = sorted(a.get("name") for a in (row.get("agents") or []) if isinstance(a, dict))
            print(json.dumps({"case": case, "role": role, "skills": sorted(listed), "agents": agents, "tools": tools,
                              "start_text": start, "failures": why}))
            failures += [f"{case}: {w}" for w in why]
    for f in failures:
        print("FAIL " + f)
    print(json.dumps({"verdict": "pass" if not failures else "fail", "failures": len(failures),
                      "community": {k: len(v) for k, v in community.items()}}))
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
