"""rest.py <head> <base>: differences once a used definition's title over lines (cause 29) is set aside."""
import json, re, sys, copy
sys.path[:0] = ["/legion/scratch/tmp/rev3/probe/repair-probe"]
from judge import norm, same
def load(p): return {r["id"]: r for r in map(json.loads, open(p, encoding="utf-8"))}
def flat(n):
    n = copy.deepcopy(n)
    def go(x):
        if isinstance(x, dict):
            for k in ("title", "linkTitle"):
                if isinstance(x.get(k), str): x[k] = re.sub(r"\n[ \t]+", "\n", x[k])
            for v in x.values(): go(v)
        elif isinstance(x, list):
            for v in x: go(v)
    go(n); return n
head, base = load(sys.argv[1]), load(sys.argv[2])
src = open("/legion/scratch/tmp/rev3/tools/compare.py").read().split("head, base = load")[0]
ns = {}; exec(src.replace("from judge import norm, same", ""), ns); show = ns["show"]
rows = []
for id, h in head.items():
    b = base[id]
    if not h.get("g"): continue
    g, pm = flat(h["g"]), h.get("pm") and flat(h["pm"])
    s = same(g, pm)
    if s == "same": continue
    was = same(flat(b["g"]), b.get("pm") and flat(b["pm"]))
    rows.append((was != "same", len(h["md"]), id, s, was, h["md"], show(g), show(pm) if pm else h.get("err")))
rows.sort()
print(len(rows), "left")
for broken, _, id, s, was, md, g, pm in rows[:40]:
    print("\n%s head %s, base %s %s\n   go   %s\n   head %s" % (id, s, was, json.dumps(md, ensure_ascii=False), g, pm))
