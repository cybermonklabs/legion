#!/usr/bin/env python3
# changed-e443.py <pkg>: test functions #12513's e443618b push adds or edits in packages/envoy/<pkg>:
# those 6bdf1cbd edits over 7c891f37, those e443618b edits over its merge 878a8f62, and those the merge
# resolves (the merge's body differs from both parents').
import re, subprocess, sys
repo = "/legion/workspaces/cybermonklabs/legion/infra-9352"
pkg = sys.argv[1]
def files(a, b):
    out = subprocess.run(["git", "-C", repo, "diff", "--name-only", a, b, "--", f"packages/envoy/{pkg}"], capture_output=True, text=True).stdout.split()
    return [f for f in out if f.endswith("_test.go") and "/" not in f[len(f"packages/envoy/{pkg}/"):]]
def funcs(rev, f):
    out = subprocess.run(["git", "-C", repo, "show", f"{rev}:{f}"], capture_output=True, text=True).stdout
    found, cur = {}, None
    for line in out.splitlines():
        m = re.match(r"^func (Test\w+)\(", line)
        if m:
            cur = m.group(1); found[cur] = []
        elif cur:
            found[cur].append(line)
    return {k: "\n".join(v) for k, v in found.items()}
names = set()
for a, b in (("7c891f37c4", "6bdf1cbdbc"), ("878a8f6260", "e443618b5b")):
    for f in files(a, b):
        x, y = funcs(a, f), funcs(b, f)
        names |= {n for n in y if x.get(n) != y[n]}
for f in set(files("6bdf1cbdbc", "878a8f6260")) & set(files("00940de753", "878a8f6260")):
    m, o, t = funcs("878a8f6260", f), funcs("6bdf1cbdbc", f), funcs("00940de753", f)
    names |= {n for n in m if o.get(n) != m[n] and t.get(n) != m[n]}
print("|".join(sorted(names)))
