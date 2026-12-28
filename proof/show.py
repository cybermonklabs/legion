"""show.py <processes.jsonl>...: the Go tool processes above 700 MB of each build."""
import json
import sys
from pathlib import Path

for name in sys.argv[1:]:
    rows = [json.loads(line) for line in open(name)]
    print("==", Path(name).parent.name, len(rows), "processes")
    for r in sorted(rows, key=lambda r: -r.get("hwm_mb", 0)):
        if r.get("hwm_mb", 0) < 700:
            break
        print(f"{r['hwm_mb']:6} MB  wall {r['wall']:6.1f} s  cpu {r['user'] + r['sys']:6.1f} s  files {r['files']:5}  {r['tool']} {r['verb']} {r['p']}  {r['o'][-110:]}")
