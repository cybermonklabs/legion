#!/usr/bin/env python3
"""Second reader of the role-profile proof's captured first requests (c-repo-roles, tmux or kind).

Usage: python3 -I read-role-captures.py <checkout of HEAD> <evidence dir> [<evidence dir> ...]

An evidence dir is ROLE_PROFILE_TMUX_EVIDENCE_DIR or ROLE_PROFILE_KIND_EVIDENCE_DIR of an
unmodified run: report.json and requests/. For each captured first request this reads,
independently of the driver's own checks:
- a scratch role file: its marker is present once, it is its own role's marker, the layer opens
  with the repository heading and holds the precedence line, and it comes after Legion's role text
  and before the addressing;
- a launch with no role file: no repository heading and no marker;
- a launch in Legion's own repository: the layer is .legion/roles/<role>.md of HEAD, whole, and
  two repository-only phrases of that file are in the layer and in no other part of the request
  and not in the same launch without role files;
- each controller reference read: the .omp and .claude skills are offered and the reference file's
  marker is in the read's answer.
Whether a launch should have a layer comes from its leg, not from report.json: every launch of the
scratch legs (rebuilt, rebuilt-replace, rebuilt-overlay) has one, no launch of rebuilt-no-role-files
has one, and a launch of rebuilt-legion-role-files has one when HEAD has .legion/roles/<role>.md. A
launch of another leg fails, so a new leg is read on purpose, not passed by default.
Prints one JSON line per request and a summary; exits 1 on any failure.
"""

import hashlib
import json
import pathlib
import re
import subprocess
import sys

ROLE_HEADING = "## Your repository's guidance for this role"
PRECEDENCE = ("for that repository's work it applies over the text above, except where it would change your task, "
              "your handoff or your `legion` operations")
# Two phrases per Legion role file of HEAD that the shipped generic prompt does not hold.
OWN = {
    "architect": ("Architecture sources:", "Find a test result by Bazel label"),
    "planner": ("The package guides link their", "Give the step the [pod bounds]"),
    "implementer": ("semantic-line-breaks.ts", "No pull request label changes these filters."),
    "tester": ("internal/dispatch/pmdoc` read `+Inf` times", "Use `skill://legion-fast-feedback`."),
    "reviewer": ("Approve when the merge train's four terms hold.", "In this repository these terms replace the CI rules of step 5"),
    "merger": ("Choose the route from those rules before handling an open pull request", "A pull request from a fork waits for a route."),
}
SCRATCH_LEGS = ("rebuilt", "rebuilt-replace", "rebuilt-overlay")


def sha(data):
    return hashlib.sha256(data).hexdigest()


def squash(text):
    return re.sub(r"\s+", "", text)


def load(directory, name):
    path = directory / "requests" / pathlib.Path(name).name
    raw = path.read_bytes()
    return path.name, raw, json.loads(raw)


def system_text(data):
    system = data.get("system", "")
    if isinstance(system, str):
        return system
    return "\n".join(item.get("text", "") for item in system if item.get("type") == "text")


def main():
    checkout = pathlib.Path(sys.argv[1])
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=checkout, text=True).strip()
    failures = []
    for directory in map(pathlib.Path, sys.argv[2:]):
        rows = json.loads((directory / "report.json").read_text())
        by_leg = {(row["leg"], row["launch"]): row for row in rows}
        runtimes = {row.get("runtime") for row in rows}
        counts = {"fixture_roles": 0, "own_roles": 0, "no_role_file": 0, "references": 0}

        def fail(case, why):
            failures.append(f"{case}: {why}")
            print(json.dumps({"kind": "FAIL", "case": case, "why": why}))

        for row in rows:
            case = f"{row.get('runtime')}/{row['leg']}/{row['launch']}"
            if not row.get("firstRequest"):
                fail(case, "no first request captured")
                continue
            path, raw, data = load(directory, row["firstRequest"])
            system = system_text(data)
            prompt = row.get("prompt") or {}
            layer = prompt.get("repositoryFile") or ""
            leg = row["leg"]
            if leg in SCRATCH_LEGS:
                expected = True
            elif leg == "rebuilt-no-role-files":
                expected = False
            elif leg == "rebuilt-legion-role-files":
                expected = subprocess.run(["git", "cat-file", "-e", f"{head}:.legion/roles/{row['role']}.md"],
                                          cwd=checkout, capture_output=True).returncode == 0
            else:
                fail(case, f"leg {leg} is not one this reader knows; read it and add it")
                continue
            if bool(layer) != expected:
                fail(case, f"the leg should give {'a' if expected else 'no'} repository layer; report.json gives {'one' if layer else 'none'}")
                continue
            role = row["role"]
            skills = row.get("repositorySkills")
            if skills:
                for harness in (".omp", ".claude"):
                    entry = skills.get(harness) or {}
                    if not entry.get("offered") or entry.get("isError") or entry.get("skill") not in skills.get("listed", []) \
                            or entry.get("skill", "\0") not in system:
                        fail(case, f"{harness} skill not offered: {entry}")
                        continue
                    turn, content, _ = load(directory, entry["request"])
                    marker = f"role-profile-repo-skill-reference {harness[1:]} {entry['skill'].split('-')[-1]}"
                    if marker.casefold() not in content.decode("utf-8", "replace").casefold():
                        fail(case, f"{harness} reference read lacks '{marker}'")
                        continue
                    counts["references"] += 1
                    print(json.dumps({"kind": "reference", "case": case, "request": turn, "marker": marker, "sha256": sha(content)}))
            if not layer:
                if ROLE_HEADING in system or "role-profile-repo-role " in system:
                    fail(case, "a launch with no role file holds a repository layer or marker")
                    continue
                counts["no_role_file"] += 1
                print(json.dumps({"kind": "no-role-file", "case": case, "request": path, "sha256": sha(raw)}))
                continue
            if system.count(layer) != 1 or not layer.startswith(ROLE_HEADING):
                fail(case, "the layer is not in the request once under the repository heading")
                continue
            if PRECEDENCE not in layer:
                fail(case, "the layer lacks the precedence line")
                continue
            preceding, _, after = system.partition(layer)
            role_bytes = prompt.get("roleBytes", 0)
            if role_bytes <= 0 or len(preceding.encode()) < role_bytes:
                fail(case, f"Legion's role text ({role_bytes} bytes) does not come before the layer")
                continue
            if prompt.get("addressing", "\0") not in after:
                fail(case, "the addressing does not follow the layer")
                continue
            if row["leg"] != "rebuilt-legion-role-files":
                markers = re.findall(r"role-profile-repo-role (\S+) (\S+)", system)
                if len(markers) != 1 or markers[0][0] != role:
                    fail(case, f"markers {markers}, want one of the role {role}")
                    continue
                counts["fixture_roles"] += 1
                print(json.dumps({"kind": "fixture-role", "case": case, "request": path, "sha256": sha(raw), "marker": " ".join(markers[0])}))
                continue
            source = subprocess.check_output(["git", "show", f"{head}:.legion/roles/{role}.md"], cwd=checkout).decode()
            body = layer.split("\n\n", 2)[2] if layer.count("\n\n") >= 2 else ""
            if squash(body) != squash(source):
                fail(case, f"the layer is not .legion/roles/{role}.md of {head} whole")
                continue
            baseline = by_leg.get(("rebuilt", row["launch"]))
            baseline_system = system_text(load(directory, baseline["firstRequest"])[2]) if baseline else ""
            bad = [p for p in OWN.get(role, ()) if p not in body or p in preceding or p in after or p in baseline_system]
            if bad or role not in OWN:
                fail(case, f"repository-only guidance not only in the layer: {bad or 'no phrases for ' + role}")
                continue
            counts["own_roles"] += 1
            print(json.dumps({"kind": "own-role", "case": case, "request": path, "sha256": sha(raw),
                              "source": f".legion/roles/{role}.md", "source_sha256": sha(source.encode()), "phrases": OWN[role]}))
        print(json.dumps({"kind": "summary", "evidence": str(directory), "runtimes": sorted(map(str, runtimes)),
                          "rows": len(rows), "counts": counts}))
    print(json.dumps({"kind": "verdict", "failures": len(failures)}))
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
