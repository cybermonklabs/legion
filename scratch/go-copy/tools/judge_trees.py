"""judge_trees.py <head rows> [<base rows>]: what Go writes of each document, read back by both."""
import sys, os, json, collections
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from judge import load, same
from show import t
def good(r):
    """by Go, by the editor"""
    return same(r.get("pm"), r.get("ggw")), same(r.get("pm"), r.get("gwback"))
if __name__ == "__main__":
    head = load(sys.argv[1]); base = load(sys.argv[2]) if len(sys.argv) > 2 else None
    limit = int(sys.argv[3]) if len(sys.argv) > 3 else 15
    c = collections.Counter(); shown = collections.Counter()
    def say(kind, r, b=None):
        c[kind] += 1; shown[kind] += 1
        if shown[kind] <= limit: print(kind, r["id"], t(r.get("pm")), json.dumps(b and b.get("gw")), "->", json.dumps(r.get("gw")), "" if good(r)==("same","same") else t(r.get("gwback")))
    for id, r in head.items():
        g = good(r); c["documents"] += 1; c["head by Go %s, by the editor %s" % g] += 1
        if base is None: continue
        b = base[id]; gb = good(b); c["base by Go %s, by the editor %s" % gb] += 1
        if gb[0] == "same" and b.get("gw") != r.get("gw"): say("CHANGED what Go read back", r, b)
        elif gb[0] != "same" and g == ("same","same"): say("fixed", r, b)
        elif gb[0] != "same" and g[0] == "same": say("FIXED for Go alone", r, b)
        elif gb[0] != "same" and b.get("gw") != r.get("gw"): say("changed, still bad", r, b)
    for k, v in sorted(c.items()): print(v, k)
