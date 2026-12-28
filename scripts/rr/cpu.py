#!/usr/bin/env python3
"""cpu.py <test binary> <dir> <runs>: runs a Go test binary in dir, one run after another, and prints the wall
and CPU seconds (user and system, the binary and what it starts) of each run. Scratch, never merged."""
import resource, subprocess, sys, time

binary, cwd, runs = sys.argv[1], sys.argv[2], int(sys.argv[3])
for i in range(runs):
    r0, t0 = resource.getrusage(resource.RUSAGE_CHILDREN), time.time()
    p = subprocess.run([binary, "-test.count=1"], cwd=cwd, capture_output=True, text=True)
    wall, r1 = time.time() - t0, resource.getrusage(resource.RUSAGE_CHILDREN)
    cpu = (r1.ru_utime - r0.ru_utime) + (r1.ru_stime - r0.ru_stime)
    last = (p.stdout + p.stderr).strip().splitlines()[-1:] or ["no output"]
    print("run %d: wall %.1f s, CPU %.1f s, exit %d, %s" % (i + 1, wall, cpu, p.returncode, last[0][:120]))
