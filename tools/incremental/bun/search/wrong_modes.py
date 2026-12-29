#!/usr/bin/env python3
"""wrong_modes.py RUN_DIR: for each wrong keep of a walk, the mode of the file that the unit writes (out/tNNN.txt) in
the step's copies, read from modes.json (written by freeze() before it made everything readable) or, where freeze did
not change it, from the file itself."""
import json
import os
import re
import stat
import sys

run = sys.argv[1]
modes = json.load(open(os.path.join(run, "modes.json")))
for line in open(os.path.join(run, "steps.jsonl")):
    r = json.loads(line)
    for w in r["wrong"]:
        m = re.search(r"t(\d{3})\.test\.ts", w["unit"])
        rel = f"out/t{m.group(1)}.txt"
        d = f"steps/{r['step']:04d}"
        res = []
        for side in ("before", "after-incremental", "nothing", "plain"):
            key = f"{d}/{side}/{rel}"
            p = os.path.join(run, key)
            if key in modes:
                v = modes[key] + " (modes.json)"
            elif os.path.lexists(p):
                v = oct(stat.S_IMODE(os.lstat(p).st_mode))[2:].rjust(4, "0")
            else:
                v = "absent"
            res.append(f"{side}={v}")
        print(r["step"], "|", r["edit"][:80], "|", w["unit"], w["classes"], "|", rel, " ".join(res))
