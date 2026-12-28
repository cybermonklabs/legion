"""waits.py <name> <profile.gz> <directory of the build>: how full the four places of a build were, and its large steps."""
import gzip
import json
import re
import sys
from pathlib import Path

name, profile, folder = sys.argv[1], sys.argv[2], Path(sys.argv[3])
events = json.load(gzip.open(profile))["traceEvents"]
runs = sorted((e["ts"] / 1e6, (e["ts"] + e["dur"]) / 1e6, e["tid"]) for e in events if e.get("name") == "subprocess.run" and "dur" in e)
locks = [(e["ts"] / 1e6, (e["ts"] + e["dur"]) / 1e6, e["tid"], e["name"].partition(": ")[2]) for e in events
         if e.get("name", "").startswith("Acquiring resources for") and "dur" in e]
if not runs:
    print("RESULT", name, "ran no step")
    sys.exit()
begin = min([r[0] for r in runs] + [w[0] for w in locks])
finish = max(r[1] for r in runs)
moments = sorted([(a, 1, 0) for a, _, _ in runs] + [(b, -1, 0) for _, b, _ in runs] + [(a, 0, 1) for a, *_ in locks] + [(b, 0, -1) for _, b, *_ in locks])
at, running, waiting, share, idle = begin, 0, 0, {}, 0.0
for t, r, w in moments:
    share[running] = share.get(running, 0) + t - at
    if running < 4 and waiting:
        idle += t - at
    at, running, waiting = t, running + r, waiting + w
print("RESULT", name, f"steps {len(runs)}, execution {finish - begin:.0f} s, processor places empty while a step waited {idle:.0f} s, seconds by number of running steps",
      {k: round(v) for k, v in sorted(share.items()) if v >= 0.5})
rows = []
for a, b, tid, what in locks:
    own = [r for r in runs if r[2] == tid and r[0] >= b - 0.01]
    if own:
        rows.append((own[0][1] - own[0][0], b - a, a - begin, own[0][0] - begin, what))
waited = {}
large = [r for r in rows if re.search(r"/api\.(a|recompile)|api_test_(inner|vet)\.internal", r[4])]
for took, wait, ready, start, what in sorted(large, key=lambda r: r[2]):
    print(f"LARGE {name} ready at {ready:5.0f} s, waited {wait:5.0f} s, ran {start:5.0f} to {start + took:5.0f} s ({took:4.0f} s)  {what[-110:]}")
timeline = [line.split("\t") for line in (folder / "timeline.tsv").read_text().splitlines()]
if timeline:
    print("RESULT", name, "peak MB: machine without file cache", max(int(r[2]) for r in timeline), "with it", max(int(r[1]) for r in timeline),
          "Bazel server", max(int(r[3]) for r in timeline), "Go tools together", max(int(r[4]) for r in timeline))
