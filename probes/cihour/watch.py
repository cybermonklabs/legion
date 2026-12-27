#!/usr/bin/env python3
"""Every few seconds: what the container's CPUs, memory and disk do, and which threads of Bazel's server run.

Usage: watch.py OUT.jsonl SECONDS OUTPUT_BASE
Threads are summed by name without their numbers: "GC Thread", "G1 Conc", "C2 CompilerThre" and the
rest, so garbage collection has a figure of its own. Pressure totals are the kernel's, for this
container alone: the microseconds in which some, or all, of its tasks waited for a CPU, for memory or
for the disk. Memory of the largest processes is read too, for the links.
"""
import collections
import json
import os
import re
import sys
import time

TICK = os.sysconf("SC_CLK_TCK")
CGROUP = "/sys/fs/cgroup/"


def read(path):
    try:
        with open(path) as file:
            return file.read()
    except OSError:
        return ""


def pairs(path, wanted=None):
    out = {}
    for line in read(path).splitlines():
        word, _, value = line.partition(" ")
        if value.strip().isdigit() and (wanted is None or word in wanted):
            out[word] = int(value)
    return out


def pressure(kind):
    out = {}
    for line in read(CGROUP + kind + ".pressure").splitlines():
        total = re.search(r"total=(\d+)", line)
        if total:
            out[line.split()[0]] = int(total[1])
    return out


def disk():
    out = collections.Counter()
    for line in read(CGROUP + "io.stat").splitlines():
        for word in line.split()[1:]:
            name, _, value = word.partition("=")
            if name in ("rbytes", "wbytes", "rios", "wios"):
                out[name] += int(value)
    return dict(out)


def server(base):
    pid = read(os.path.join(base, "server/server.pid.txt")).strip()
    return pid if pid and os.path.isdir(f"/proc/{pid}") else None


def threads(pid):
    out = {}
    try:
        names = os.listdir(f"/proc/{pid}/task")
    except OSError:
        return out
    for tid in names:
        text = read(f"/proc/{pid}/task/{tid}/stat")
        if text:
            rest = text[text.rindex(")") + 2:].split()
            out[tid] = (text[text.index("(") + 1:text.rindex(")")], int(rest[11]) + int(rest[12]))
    return out


def largest():
    rows = []
    for entry in os.listdir("/proc"):
        if entry.isdigit():
            status = read(f"/proc/{entry}/status")
            rss = re.search(r"VmRSS:\s+(\d+)", status)
            anon = re.search(r"RssAnon:\s+(\d+)", status)
            if rss and int(rss[1]) > 200_000:
                rows.append((int(rss[1]) // 1024, int(anon[1]) // 1024, status.split("\n", 1)[0].split("\t")[1]))
    return sorted(rows, reverse=True)[:6]


def main(path, every, base):
    before, pid_before = {}, None
    with open(path, "a", buffering=1) as out:
        while True:
            at, pid = time.time(), server(base)
            now = threads(pid) if pid else {}
            if pid != pid_before:
                before, pid_before = {}, pid
            use = collections.Counter()
            for tid, (name, ticks) in now.items():
                spent = ticks - before.get(tid, (name, 0))[1]
                if spent > 0:
                    use[re.sub(r"[#\-_]*\d+.*$", "", name)] += spent / TICK
            before = now
            net = [line.split() for line in read("/proc/net/dev").splitlines()[2:]]
            out.write(json.dumps({
                "at": round(at, 2), "server": use.most_common(12),
                "cpu": pairs(CGROUP + "cpu.stat"),
                "memory": int(read(CGROUP + "memory.current") or 0),
                "kinds": pairs(CGROUP + "memory.stat", {"anon", "file", "kernel", "shmem", "file_mapped",
                                                         "slab_reclaimable", "slab_unreclaimable", "pagetables"}),
                "events": pairs(CGROUP + "memory.events"),
                "swap": read(CGROUP + "memory.swap.current").strip(),
                "pressure": {kind: pressure(kind) for kind in ("cpu", "io", "memory")},
                "disk": disk(),
                "received": sum(int(n[1]) for n in net if not n[0].startswith("lo")),
                "largest": largest()}) + "\n")
            time.sleep(max(0.05, every - (time.time() - at)))


if __name__ == "__main__":
    main(sys.argv[1], float(sys.argv[2]), sys.argv[3])
