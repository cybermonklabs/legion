#!/usr/bin/env python3
"""anon.py FILE: sample the container's anonymous memory twice a second.
anon.py peak FILE START END: the largest sample between two epoch seconds, less the least one, and itself, in MB."""
import json
import sys
import time

if sys.argv[1] == "peak":
    rows = [json.loads(line) for line in open(sys.argv[2]) if line.endswith("}\n")]
    held = [row["anon"] for row in rows if float(sys.argv[3]) <= row["at"] <= float(sys.argv[4])]
    print("%d over the least, %d" % ((max(held) - min(held)) >> 20, max(held) >> 20) if held else "UNKNOWN")
else:
    with open(sys.argv[1], "a", buffering=1) as out:
        while True:
            stat = dict(line.split() for line in open("/sys/fs/cgroup/memory.stat"))
            out.write(json.dumps({"at": time.time(), "anon": int(stat["anon"])}) + "\n")
            time.sleep(0.5)
