import json, os, sys, collections
sys.path.insert(0, sys.argv[1]); from judge import judge, same
root = open("rows-all.path").read().strip()
key = lambda r: (r["id"], r["md"])
head = {key(r): r for r in map(json.loads, open("bom.head", encoding="utf-8"))}
base, old = {}, {}
for side, into in (("base", base), ("head", old)):
    for name in os.listdir(f"{root}/{side}"):
        for l in open(f"{root}/{side}/{name}", encoding="utf-8"):
            if "\ufeff" in l or "\\ufeff" in l:
                r = json.loads(l)
                if key(r) in head: into[key(r)] = r
c = collections.Counter()
for k, b in base.items():
    h, j = head[k], judge(b)
    c["texts"] += 1
    right = j is not None and j["editor text, read by the editor"] == j["editor text, read by Go"] == "same"
    c["read back right at the base"] += right
    c["of them changed at 0c2ef44a2e"] += right and old[k].get("w") != b.get("w")
    c["of them changed with the repair"] += right and h.get("w") != b.get("w")
    c["page's bytes differ from the base, any text"] += h.get("w") != b.get("w")
    was, now = same(b.get("pm"), b.get("wback")), same(h.get("pm"), h.get("wback"))
    c["worse in the editor with the repair"] += was == "same" and now != "same"
    c["better in the editor with the repair"] += was != "same" and now == "same"
for k, v in c.items(): print(f"{v:5} {k}")
