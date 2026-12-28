"""What a build ran and how long each big step waited: its execution log, profile and memory samples.

Usage: report.py <execution log> <profile> <memory.json>
"""
import collections, gzip, json, os, re, sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import execlog

rows = list(execlog.spawns(sys.argv[1]))
local = [r for r in rows if not r["hit"]]
print("STEPS %d, from the cache %d, run here %d" % (len(rows), len(rows) - len(local), len(local)))
if local:
    t0 = min(r["start"] for r in local if r.get("start"))
    ends = [(r["start"] + r["total"] - t0, r) for r in local if r.get("start")]
    end, last = max(ends, key=lambda e: e[0])
    print("LAST %.0f s after the first step here: %s %s" % (end, last["mnemonic"], last["label"]))
    count, seconds = collections.Counter(), collections.Counter()
    for r in local:
        count[r["mnemonic"]] += 1
        seconds[r["mnemonic"]] += r.get("wall", 0)
    for name, s in seconds.most_common(20):
        print("KIND %5d %7.0f s %s" % (count[name], s, name))
    for r in sorted(local, key=lambda r: -r.get("wall", 0))[:30]:
        print("STEP starts %6.0f runs %5.0f s %s %s" % (r.get("start", t0) - t0, r.get("wall", 0), r["mnemonic"], r["label"]))
events = json.load(gzip.open(sys.argv[2]))["traceEvents"]
print("CATEGORIES", collections.Counter(e.get("cat") for e in events if e.get("ph") == "X").most_common(40))
waits = [e for e in events if e.get("ph") == "X" and re.search("cquir", e["name"]) and e["dur"] > 20e6]
for e in sorted(waits, key=lambda e: -e["dur"])[:60]:
    print("WAIT %6.0f s from %6.0f %s %s" % (e["dur"] / 1e6, e["ts"] / 1e6, e["name"][:160], json.dumps(e.get("args", {}))[:200]))
for name, p in sorted(json.load(open(sys.argv[3])).items(), key=lambda kv: -kv[1]["rss_mb"])[:40]:
    print("PEAK resident %d MB, anonymous %d MB, %.0f s: %s" % (p["rss_mb"], p["anon_mb"], p["last"] - p["first"], name))
