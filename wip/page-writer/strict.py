"""strict.py <judge.py's directory> <rows directory>: texts whose page spelling read back right at the base, and what the head does with them."""
import sys, os, json, collections
sys.path.insert(0, sys.argv[1]); from judge import load, judge, same
root = sys.argv[2]; c = collections.Counter(); named = []
ED, GO = "editor text, read by the editor", "editor text, read by Go"
for name in sorted(os.listdir(f"{root}/base")):
    base, head = load(f"{root}/base/{name}"), load(f"{root}/head/{name}")
    for id, b in base.items():
        h = head[id]; jb, jh = judge(b), judge(h)
        c["texts"] += 1
        if b.get("w") != h.get("w"): c["page's bytes differ"] += 1
        if jb is None or jh is None: continue
        for key in (ED, GO):
            if jb[key] == "same" and jh[key] != "same": c[f"WORSE {key}"] += 1; named.append((key, id, b["md"], b["w"], h["w"]))
            if jb[key] != "same" and jh[key] == "same": c[f"better {key}"] += 1
        if jb[ED] == jb[GO] == "same":
            c["read back right at the base"] += 1
            if b["w"] != h["w"]: c["READ BACK RIGHT AND CHANGED"] += 1; named.append(("changed", id, b["md"], b["w"], h["w"]))
for k, v in sorted(c.items()): print(f"{v:7} {k}")
for n in named[:15]: print(*(json.dumps(x)[:150] for x in n), sep="\n   ")
