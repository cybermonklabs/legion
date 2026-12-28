"""The steps that ran, by mnemonic, read from a Bazel profile: each subprocess and the action around it on the same thread."""
import bisect, collections, gzip, json, sys
events = json.load(gzip.open(sys.argv[1]))["traceEvents"]; actions = collections.defaultdict(list); kinds = collections.defaultdict(lambda: [0, 0.0])
for e in events:
    if e.get("cat") == "action processing": actions[e["tid"]].append((e["ts"], e["ts"] + e["dur"], e.get("args", {}).get("mnemonic", "?")))
for v in actions.values(): v.sort()
for e in events:
    if e["name"] != "subprocess.run": continue
    v = actions[e["tid"]]; i = bisect.bisect_right(v, (e["ts"], float("inf"), "")) - 1
    kind = v[i][2] if i >= 0 and v[i][1] >= e["ts"] else "?"
    kinds[kind][0] += 1; kinds[kind][1] += e["dur"] / 1e6
print("STEPS", sys.argv[2], "ran", sum(k[0] for k in kinds.values()), "added up %.0f s" % sum(k[1] for k in kinds.values()), {k: (n, round(s)) for k, (n, s) in sorted(kinds.items(), key=lambda i: -i[1][1])})
chain = [e for e in events if e.get("cat") == "critical path component"]
print("CHAIN", sys.argv[2], len(chain), "%.0f s" % (sum(e["dur"] for e in chain) / 1e6))
