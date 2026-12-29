#!/usr/bin/env python3
"""How often the `signal` gap comes in the second run after an empty store.

Run:  python3 -I plugin/tests/cold.py [--restart] [--plugin <path>] [stores]      (default: 2 stores, about 70 s)

For each store: a new empty store, a run of all units of project/, then a second run with nothing changed. It prints,
for the second run, how many units were kept and which ran, and why. With --restart this process first calls
signal.siginterrupt(SIGINT, False), so that its SIGINT handler has SA_RESTART, as plugin/tests/cases.py does.
--plugin runs another copy of the plug-in (an absolute path), such as one with other marks, for a comparison.
"""
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import time

HERE = os.path.dirname(os.path.abspath(__file__))
AUTHOR = os.path.dirname(os.path.dirname(HERE))
ENGINE = os.path.join(AUTHOR, "bin", "incremental-engine")
PLUGIN = os.path.join(AUTHOR, "plugin", "bun-test-plugin.ts")


def run(store, plugin):
    cmd = [ENGINE, "run", "--watch", "--accept", "plug-in", "--accept", "dir: " + os.path.realpath(tempfile.gettempdir()),
           "--accept", "moved: /proc/meminfo", "--store", store, "--root", "project", "--", "bun", plugin]
    t = time.time()
    r = subprocess.run(cmd, cwd=AUTHOR, env={"PATH": "/usr/local/bin:/usr/bin:/bin"}, capture_output=True,
                       text=True, timeout=110)
    lines = [l for l in r.stdout.splitlines() if l.strip()]
    return r.returncode, time.time() - t, lines


def main(args):
    restart = "--restart" in args
    if restart:
        signal.siginterrupt(signal.SIGINT, False)
    plugin = args[args.index("--plugin") + 1] if "--plugin" in args else PLUGIN
    stores = int(next((a for a in args if a.isdigit()), "2"))
    print(f"plug-in {plugin}", flush=True)
    gaps = 0
    for i in range(stores):
        d = tempfile.mkdtemp(prefix="bun-cold-")
        try:
            rc1, t1, l1 = run(os.path.join(d, "store"), plugin)
            rc2, t2, l2 = run(os.path.join(d, "store"), plugin)
        finally:
            shutil.rmtree(d, ignore_errors=True)
        ran = [l for l in l2 if not l.startswith("kept")]
        n = sum("signal:" in l for l in ran)
        gaps += n
        kept = sum(l.startswith("kept") for l in l2)
        names = " ".join(l.split()[1].rstrip(":") for l in ran)
        print(f"store {i + 1}: first exit {rc1}, {t1:.1f} s, {len(l1)} units; second exit {rc2}, {t2:.1f} s, "
              f"kept {kept}, signal {n}{': ' + names if names else ''}", flush=True)
        for l in ran:
            if "signal:" not in l:
                print("   other: " + l, flush=True)
    print(f"{'with' if restart else 'without'} SA_RESTART in this process: {gaps} signal gaps in "
          f"{stores * 100} unit runs from an empty store")


if __name__ == "__main__":
    main(sys.argv[1:])
