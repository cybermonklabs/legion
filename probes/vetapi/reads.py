"""reads.py <aquery text before> <after>: the findings directories that each report is made of, before and after."""
import re, sys
def read(p):
    out, target, cfg = {}, None, None
    for l in open(p, errors="replace"):
        if m := re.match(r"\s+Target: (\S+)", l): target = m[1]
        elif m := re.match(r"\s+Outputs: \[(.*)\]", l): out[re.search(r"([^/]+)\.log", m[1])[1]] = ins
        elif m := re.match(r"\s+Inputs: \[(.*)\]", l): ins = {re.sub(r"^bazel-out/", "", f) for f in m[1].split(", ") if f.endswith("_nogo")}
    return out
b, a = read(sys.argv[1]), read(sys.argv[2])
if not b or not a or not all(b.values()) or not all(a.values()): print("UNKNOWN: nothing read", {k: len(v) for k, v in b.items()}, {k: len(v) for k, v in a.items()})
for k in sorted(set(b) | set(a)):
    x, y = b.get(k, set()), a.get(k, set()); print(k, len(x), "before,", len(y), "after")
    for f in sorted(x - y): print("   gone", f)
    for f in sorted(y - x): print("   new ", f)
