#!/usr/bin/env python3
"""command.py <branch> <base commit> <file of run.sh> [<path in the tree>=<file> ...]: one commit on top of the base whose
tenfold/run.sh the waiting Job runs. Only for branches whose name begins with legion/INFRA-7364.ten."""
import json, subprocess, sys
def api(method, path, body=None):
    r = subprocess.run(["gh", "api", "-X", method, "repos/cybermonklabs/legion/" + path] + (["--input", "-"] if body else []), input=json.dumps(body) if body else None, text=True, capture_output=True, cwd="/tmp")
    if r.returncode: raise SystemExit("%s %s: %s %s" % (method, path, r.stdout[:400], r.stderr[:400]))
    return json.loads(r.stdout)
branch, base, run = sys.argv[1:4]
assert branch.startswith("legion/INFRA-7364.ten"), branch
files = {"tenfold/run.sh": run, **dict(x.split("=", 1) for x in sys.argv[4:])}
tree = api("POST", "git/trees", {"base_tree": api("GET", "git/commits/" + base)["tree"]["sha"], "tree": [{"path": p, "mode": "100644", "type": "blob", "content": open(f).read()} for p, f in files.items()]})["sha"]
before = [x["object"]["sha"] for x in api("GET", "git/matching-refs/heads/" + branch) if x["ref"] == "refs/heads/" + branch]
commit = api("POST", "git/commits", {"message": "scratch: a measurement with production's rows, never to merge\n\nOmp-Session: 01a2bde5-4a09-7971-b05b-2b61b011955d\nLegion-Role: implementer", "tree": tree, "parents": [base] + before})["sha"]
if before: api("PATCH", "git/refs/heads/" + branch, {"sha": commit, "force": False})
else: api("POST", "git/refs", {"ref": "refs/heads/" + branch, "sha": commit})
print(commit)
