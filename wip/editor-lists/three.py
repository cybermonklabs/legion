"""three.py <base dir> <before dir> <after dir> <out.jsonl>: each part's rows at the base, at page-writer's head and with the lists.
Each dir holds the parts 000... as run.sh writes them."""
import json, sys, os, collections
from multiprocessing import Pool
sys.path.insert(0, os.environ["TMPDIR"] + "/bundle")
from judge import judge, norm
B, P, H, OUT = sys.argv[1:5]
def part(name):
    rows = [[json.loads(l) for l in open(f"{d}/{name}", encoding="utf-8")] for d in (B, P, H)]
    c, out = collections.Counter(), []
    assert len({len(r) for r in rows}) == 1, name
    for b, p, h in zip(*rows):
        assert b["id"] == p["id"] == h["id"] and b["md"] == h["md"]
        jb, jp, jh = judge(b), judge(p), judge(h)
        c["texts"] += 1
        if (jb is None) != (jh is None): c["stored at one side only"] += 1
        if jh is None: c["refused"] += 1; continue
        alike = jb is not None and all(v == "same" for v in jb.values())
        c["alike at the base"] += alike
        if alike and (b["w"] != h["w"] or b["gw"] != h["gw"] or norm(b["g"]) != norm(h["g"]) or norm(b["pm"]) != norm(h["pm"])): c["ALIKE AND CHANGED"] += 1
        for k in jh:
            c["move", k, jb[k] if jb else None, jp[k], jh[k]] += 1
        ek, gk = "editor text, read by the editor", "editor text, read by Go"
        if p.get("w") != h.get("w") or any(jh[k] != "same" for k in (ek, gk)):
            out.append({"part": name, "id": h["id"], "md": h["md"], "pw": p.get("w"), "w": h.get("w"), "gw": h.get("gw"), "before": [jp[ek], jp[gk]], "after": [jh[ek], jh[gk]], "read": jh["read"], "go": [jh["Go text, read by the editor"], jh["Go text, read by Go"]], "changed": p.get("w") != h.get("w")})
    return c, out
if __name__ == "__main__":
    total = collections.Counter()
    with Pool(3) as pool, open(OUT, "w") as f:
        for c, out in pool.imap(part, sorted(os.listdir(H))):
            total.update(c)
            for o in out: f.write(json.dumps(o) + "\n")
    for k, n in sorted(total.items(), key=str):
        if not (isinstance(k, tuple) and k[2] == k[3] == k[4] == "same"): print(f"{n:7}", *(k if isinstance(k, tuple) else (k,)))
