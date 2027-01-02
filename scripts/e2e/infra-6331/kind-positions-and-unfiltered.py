#!/usr/bin/env python3
"""Two readings of the kind arm's evidence for the INFRA-6331 report.

Usage: python3 -I kind-positions-and-unfiltered.py <checkout of HEAD> <positive evidence> <control evidence>

1. Per launch with a repository layer (positive evidence): byte offsets in the system text of the end
   of Legion's role text (roleBytes), the repository heading, the role marker, the precedence line and
   the addressing, so the order role text < heading < marker and precedence < addressing can be read.
2. Per omp launch of the unfiltered-community-skills control: which model-invocable community skills
   (SKILL.md without disable-model-invocation: true, in the top-level skills/ root of the pinned archives
   packages/pi-legion/package.json names; test fixtures and .agents/ skills are not in that root) it lists and which it misses.
"""

import io
import json
import pathlib
import re
import sys
import tarfile
import urllib.request

ROLE_HEADING = "## Your repository's guidance for this role"
PRECEDENCE = ("for that repository's work it applies over the text above, except where it would change your task, "
              "your handoff or your `legion` operations")


def system_text(data):
    system = data.get("system", "")
    if isinstance(system, str):
        return system
    return "\n".join(item.get("text", "") for item in system if item.get("type") == "text")


def model_invocable(checkout):
    manifest = json.loads((checkout / "packages/pi-legion/package.json").read_text())
    out = {}
    for name in manifest.get("bundledDependencies", []):
        data = urllib.request.urlopen(manifest["dependencies"][name], timeout=120).read()
        may, hidden = set(), set()
        with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as tar:
            for member in tar.getmembers():
                m = re.match(r"[^/]+/skills/([^/]+)/SKILL\.md$", member.name)  # the package's top-level skills/ root, the one the control loads
                if not (m and member.isfile()):
                    continue
                text = tar.extractfile(member).read().decode("utf-8", "replace")
                front = text.split("---", 2)[1] if text.startswith("---") else ""
                (hidden if re.search(r"^disable-model-invocation:\s*true\s*$", front, re.M) else may).add(m.group(1))
        out[name] = (may, hidden)
    return out


def main():
    checkout, positive, control = map(pathlib.Path, sys.argv[1:4])
    rows = json.loads((positive / "report.json").read_text())
    print("leg\tlaunch\trole\tsystem_bytes\trole_text_end\theading_at\tmarker_at\tmarker\tprecedence_at\taddressing_at\torder_ok")
    for row in rows:
        prompt = row.get("prompt") or {}
        layer = prompt.get("repositoryFile") or ""
        if not layer:
            continue
        data = json.loads((positive / "requests" / pathlib.Path(row["firstRequest"]).name).read_text())
        system = system_text(data).encode()
        at = lambda s: system.find(s.encode()) if s else -1
        heading, precedence, addressing = at(ROLE_HEADING), at(PRECEDENCE), at(prompt.get("addressing", ""))
        m = re.search(rb"role-profile-repo-role (\S+) (\S+)", system)
        marker_at, marker = (m.start(), m.group(0).decode()) if m else (-1, "")
        role_end = prompt.get("roleBytes", 0)
        order = role_end <= heading < precedence < addressing and (marker_at == -1 or heading < marker_at < addressing)
        print("\t".join(map(str, [row["leg"], row["launch"], row["role"], len(system), role_end, heading, marker_at,
                                  marker or "-", precedence, addressing, order])))
    print()
    invocable = model_invocable(checkout)
    for name, (may, hidden) in invocable.items():
        print(f"{name}: {len(may)} model-invocable, {len(hidden)} with disable-model-invocation: {sorted(hidden)}")
    may_all = set().union(*(v[0] for v in invocable.values()))
    hidden_all = set().union(*(v[1] for v in invocable.values()))
    for row in json.loads((control / "report.json").read_text()):
        if row["leg"] not in ("rebuilt", "rebuilt-legion-role-files") or row.get("backend") != "omp":
            continue
        listed = {s.rsplit(":", 1)[-1] for s in (row.get("skills") or {}).get("listed", [])}
        print(json.dumps({"case": f"{row['leg']}/{row['launch']}", "model_invocable_listed": len(may_all & listed),
                          "model_invocable_total": len(may_all), "missing": sorted(may_all - listed),
                          "hidden_listed": sorted(hidden_all & listed)}))


if __name__ == "__main__":
    main()
