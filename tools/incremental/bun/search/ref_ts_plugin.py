#!/usr/bin/env python3
"""ref_ts_plugin.py --mode naive|watched [--takes N]: a small plug-in for `bun test` files, only to try walk.py
before the real TypeScript plug-in exists. It is not the plug-in under test.

  naive    each test file is a unit whose known questions are its own file alone, called all, and the plug-in
           vouches for the run. That is wrong on purpose (imports, data, programs, variables are left out): the
           search must find its wrong keeps. A planted fault.
  watched  the same units, nothing called all, and each run is marked so that `incremental-engine run --watch`
           sees what the unit used: the engine's general recorder decides alone. A wrong keep here is the engine's.
"""

import json
import os
import re
import subprocess
import sys
import threading
import urllib.parse

TEST = re.compile(r".*(?:\.(?:test|spec)|_(?:test|spec))\.[cm]?[jt]sx?$")


def find_tests(root="."):
    out = []
    for top, dirs, files in os.walk(root):
        dirs[:] = sorted(d for d in dirs if d != "node_modules" and not d.startswith("."))
        for f in sorted(files):
            if TEST.match(f):
                out.append(os.path.relpath(os.path.join(top, f), root))
    return sorted(out)


def mark(kind, unit):
    base = os.environ.get("INCREMENTAL_MARK")
    if base:
        name = "".join(c if re.match(r"[A-Za-z0-9._-]", c) else "%%%02X" % ord(c) for c in unit)
        os.path.exists(os.path.join(base, kind, name))


def main():
    mode = sys.argv[sys.argv.index("--mode") + 1]
    takes = int(sys.argv[sys.argv.index("--takes") + 1]) if "--takes" in sys.argv else 1
    lock = threading.Lock()

    def say(msg):
        with lock:
            sys.stdout.write(json.dumps(msg) + "\n")
            sys.stdout.flush()

    say({"plugin": {"speaks": 3, "name": f"ref-ts-{mode}", "version": "1", "takes": takes}})

    def answer(q):
        if isinstance(q, dict) and "units" in q:
            return {"value": [{"unit": t} for t in find_tests()]}
        if isinstance(q, dict) and "may_keep" in q:
            return {"answer": "yes", "rests_on": [], "complete": True}
        if isinstance(q, dict) and "asks" in q:
            return {"value": {"asks": [{"file": q["asks"]}], "complete": mode == "naive"}, "rests_on": [], "complete": True}
        return None

    def run(req):
        for u in req["units"]:
            unit = u["unit"]
            mark("begin", unit)
            p = subprocess.run(["bun", "test", "./" + unit], stdin=subprocess.DEVNULL, capture_output=True, text=True)
            mark("end", unit)
            ran = {"unit": unit, "ended": "done" if p.returncode == 0 else "failed", "outputs": {}}
            if p.returncode != 0:
                ran["word"] = (p.stderr or "")[-300:]
            if mode == "naive":
                ran["observed_by"] = "plug-in"
            say({"ran": ran})
        say({"done": req["id"]})

    threads = []
    for line in sys.stdin:
        msg = json.loads(line)
        if "answer" in msg:
            say({"answers": [answer(q) for q in msg["answer"]["questions"]]})
        elif "run" in msg:
            if takes > 1:
                t = threading.Thread(target=run, args=(msg["run"],), daemon=True)
                t.start()
                threads.append(t)
            else:
                run(msg["run"])
    for t in threads:
        t.join()


if __name__ == "__main__":
    main()
