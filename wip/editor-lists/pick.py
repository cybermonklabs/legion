import sys, tarfile, json, collections
sys.path.insert(0, sys.argv[1]); from judge import same
out = open(sys.argv[2], "w"); c = collections.Counter(); names = collections.Counter()
with tarfile.open(fileobj=sys.stdin.buffer, mode="r|gz") as t:
    for m in t:
        if not m.isfile(): continue
        side = "head" if "/head/" in "/" + m.name else "base"
        if names.total() < 12: print(m.name)
        names[(side, m.name.rsplit("/", 1)[-1].split("-")[0].split(".")[0][:12])] += 1
        if side != "head" or m.size == 0: continue
        for line in t.extractfile(m):
            try: r = json.loads(line)
            except ValueError: break
            if not isinstance(r, dict) or "id" not in r: break
            if "wback" not in r or "g" not in r: continue
            verdict = same(r.get("pm"), r.get("wback")); c[verdict] += 1
            if verdict != "same" and r.get("g"):
                out.write(json.dumps({"id": r["id"], "md": r["md"], "w": r.get("w"), "v": verdict, "pm": r.get("pm"), "wback": r.get("wback")}) + "\n")
print(c); print(names.most_common(8))
