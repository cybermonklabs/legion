"""c-model's manifest part at a head (reads files of the worktree only).

Usage: python3 manifest_check.py <repo worktree at the head>
Checks, each printed PASS or FAIL with what it read:
- the manifest entry dispatch-fence's dir, its go_tests package (module + package) and the package
  of formal_model_dispatch_fence (T) are each under a path that .dispatch/architecture/dispatch-legion.md
  lists in its front matter's paths;
- the entry's code names the files of legion that hold the fence's transaction step (TransactionStep,
  which takes the gate shared: pg_advisory_xact_lock_shared on FenceGateNamespace) and the raise
  (RaiseFence, which takes the gate exclusively: raiseGate's pg_advisory_xact_lock on FenceGateNamespace);
- the go_tests entry has postgres true, and a hold property names it (go_test).
Exit 0 when every check passes.
"""
import json
import os
import re
import sys

repo = sys.argv[1]
os.chdir(repo)
results = []


def check(ok, what):
    results.append(ok)
    print("PASS" if ok else "FAIL", what)


front = open(".dispatch/architecture/dispatch-legion.md").read().split("---")[1]
m = re.search(r"^paths:\s*\[(.*)\]\s*$", front, re.M)
paths = [p.strip() for p in m.group(1).split(",")] if m else []
print("dispatch-legion.md paths:", paths)


def under(p):
    return [q for q in paths if p == q or p.startswith(q.rstrip("/") + "/")]


entry = [e for e in json.load(open("tests/models/manifest.json"))["models"] if e.get("id") == "dispatch-fence"]
check(len(entry) == 1, f"the manifest has one dispatch-fence entry ({len(entry)})")
e = entry[0]
print("entry:", json.dumps({k: e.get(k) for k in ("dir", "code", "properties", "go_tests")}))
check(bool(under(e["dir"])), f"dir {e['dir']} under a listed path: {under(e['dir'])}")
T_PKG = "packages/envoy/internal/dispatch/legion/fencemodel"
t_build = open(os.path.join(T_PKG, "BUILD.bazel")).read()
check('name = "formal_model_dispatch_fence"' in t_build and bool(under(T_PKG)),
      f"formal_model_dispatch_fence is in {T_PKG}/BUILD.bazel, under a listed path: {under(T_PKG)}")
for g in e.get("go_tests", []):
    pkg = os.path.normpath(os.path.join(g["module"], g["package"]))
    check(bool(under(pkg)), f"go_tests {g['name']} package {pkg} under a listed path: {under(pkg)}")
    check(g.get("postgres") is True, f"go_tests {g['name']} postgres true: {json.dumps(g)}")
    holds = [p for p in e.get("properties", []) if p.get("kind") == "hold" and p.get("go_test") == g["name"]]
    check(bool(holds), f"a hold property names go_tests {g['name']}: {holds}")
code = e.get("code", [])
print("code:", code)
step = raise_ = None
for f in code:
    if not f.startswith("packages/envoy/internal/dispatch/legion/"):
        continue
    src = open(f).read()
    for name, pat in (("TransactionStep", r"\nfunc TransactionStep\("), ("RaiseFence", r"\nfunc RaiseFence\(")):
        mm = re.search(pat, src)
        if mm:
            line = src[: mm.start() + 1].count("\n") + 1
            print(f"   {f}:{line}: func {name}")
            if name == "TransactionStep":
                step = f
            else:
                raise_ = f
    if "pg_advisory_xact_lock_shared($1, hashtext($2::text))" in src:
        line = src[: src.index("pg_advisory_xact_lock_shared($1, hashtext($2::text))")].count("\n") + 1
        print(f"   {f}:{line}: the step's shared take of the gate (FenceGateNamespace)")
    mm = re.search(r"raiseGate\s*=\s*`select pg_advisory_xact_lock\(\$1, hashtext\(\$2::text\)\)`", src)
    if mm:
        print(f"   {f}:{src[: mm.start()].count(chr(10)) + 1}: the raise's exclusive take of the gate (raiseGate)")
check(step is not None, f"code names the file of legion's transaction step: {step}")
check(raise_ is not None, f"code names the file of legion's raise: {raise_}")
print("RESULT", "PASS" if all(results) else "FAIL")
sys.exit(0 if all(results) else 1)
