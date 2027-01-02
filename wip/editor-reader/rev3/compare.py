"""compare.py <head rows> <base rows> [limit]: what the editor reads otherwise than the server, at head and at base."""
import collections
import json
import sys

sys.path.insert(0, "/legion/scratch/tmp/rev3/probe/repair-probe")
from judge import norm, same


def load(path):
    return {r["id"]: r for r in map(json.loads, open(path, encoding="utf-8"))}


def show(node):
    if "text" in node:
        links = [m["attrs"].get("href") + (" " + json.dumps(m["attrs"]["title"]) if m["attrs"].get("title") else "") for m in node.get("marks") or [] if m["type"] == "link"]
        others = [m["type"] for m in node.get("marks") or [] if m["type"] != "link"]
        return json.dumps(node["text"], ensure_ascii=False) + ("(%s)" % ",".join(links) if links else "") + ("{%s}" % ",".join(others) if others else "")
    attrs = {k: v for k, v in (node.get("attrs") or {}).items() if k != "blockId" and v not in (None, False, "") and k not in ("label", "listType", "order", "level")}
    return node["type"] + (json.dumps(attrs, ensure_ascii=False) if attrs else "") + "[" + " ".join(show(c) for c in node.get("content") or []) + "]"


head, base = load(sys.argv[1]), load(sys.argv[2])
limit = int(sys.argv[3]) if len(sys.argv) > 3 else 1000
count, shown = collections.Counter(), []
for id, h in head.items():
    b = base[id]
    count["texts"] += 1
    if not h.get("g"):
        count["refused by Go"] += 1
        if h.get("pm") is None and b.get("pm") is not None:
            shown.append((len(h["md"]), "ENGINE NOW THROWS (Go refuses too)", h, b))
        continue
    now, before = same(h["g"], h.get("pm")), same(b["g"], b.get("pm"))
    count["head: " + now] += 1
    count["base: " + before] += 1
    if before == "same" and now != "same":
        shown.append((len(h["md"]), "BROKEN BY THE CHANGE", h, b))
    elif now != "same":
        shown.append((len(h["md"]), "still " + now, h, b))
for key, value in sorted(count.items()):
    print("%7d %s" % (value, key))
kinds = collections.Counter(kind for _, kind, _, _ in shown)
print(dict(kinds))
shown.sort(key=lambda row: (row[1] != "BROKEN BY THE CHANGE", row[0]))
for _, kind, h, b in shown[:limit]:
    print("\n%s %s %s" % (kind, h["id"], json.dumps(h["md"], ensure_ascii=False)))
    print("   go   ", show(h["g"]) if h.get("g") else h.get("gwriteerr"))
    print("   head ", show(h["pm"]) if h.get("pm") else h.get("err"))
    print("   base ", show(b["pm"]) if b.get("pm") else b.get("err"))
