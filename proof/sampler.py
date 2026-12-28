"""sampler.py <out.jsonl> <timeline.tsv>: one row per Go tool process, and the machine's memory each second.

A row has the kernel's own peak of the process (VmHWM), so the interval of the samples loses only what a
process adds after its last sample.
"""
import json
import os
import re
import signal
import sys
import time

TICK = os.sysconf("SC_CLK_TCK")
TOOLS = {"compile", "link", "nogo", "builder", "builder_reset"}
rows, done = {}, []
stop = False


def end(*_):
    global stop
    stop = True


signal.signal(signal.SIGTERM, end)
signal.signal(signal.SIGINT, end)


def read(path):
    try:
        with open(path, "rb") as f:
            return f.read()
    except OSError:
        return None


def identity(pid, tool):
    argv = (read(f"/proc/{pid}/cmdline") or b"").decode(errors="replace").split("\0")
    text = list(argv)
    for word in argv:
        for name in (word[1:] if word.startswith("@") else "", word.removeprefix("-param=") if word.startswith("-param=") else ""):
            if name:
                body = read(name if name.startswith("/") else f"/proc/{pid}/cwd/{name}")
                if body:
                    text += body.decode(errors="replace").split("\n")
    package = output = ""
    for at, word in enumerate(text[:-1]):
        if word in ("-p", "-importpath") and not package:
            package = text[at + 1]
        if word in ("-o", "-lo", "-out_fact", "-out_facts") and not output:
            output = text[at + 1]
    verb = argv[1] if tool == "builder" and len(argv) > 1 else ""
    return package, output, verb, sum(w.strip("'\"").endswith(".go") for w in text)


out = open(sys.argv[1], "w", buffering=1)
line = open(sys.argv[2], "w", buffering=1)
last = 0.0
cgroup = "/sys/fs/cgroup"
while not stop:
    now = time.time()
    seen = set()
    live = []
    for pid in os.listdir("/proc"):
        if not pid.isdigit():
            continue
        stat = read(f"/proc/{pid}/stat")
        if not stat:
            continue
        head, _, rest = stat.rpartition(b")")
        comm = head.partition(b"(")[2].decode(errors="replace")
        if comm not in TOOLS:
            continue
        f = rest.split()
        key = (pid, f[19])
        status = read(f"/proc/{pid}/status") or b""
        hwm = re.search(rb"VmHWM:\s+(\d+)", status)
        rss = re.search(rb"VmRSS:\s+(\d+)", status)
        if not hwm:
            continue
        seen.add(key)
        row = rows.get(key)
        if row is None:
            package, output, verb, files = identity(pid, comm)
            row = rows[key] = {"tool": comm, "verb": verb, "p": package, "o": output, "files": files, "start": now}
        elif not row["p"] and not row["o"]:
            row["p"], row["o"], row["verb"], row["files"] = identity(pid, comm)
        row["end"], row["hwm_mb"] = now, int(hwm[1]) // 1024
        row["user"], row["sys"] = int(f[11]) / TICK, int(f[12]) / TICK
        live.append((comm, int(rss[1]) // 1024 if rss else 0))
    for key in [k for k in rows if k not in seen]:
        row = rows.pop(key)
        row["wall"] = round(row["end"] - row["start"], 1)
        out.write(json.dumps(row) + "\n")
        if row["hwm_mb"] >= 1000:
            print(f"PEAK {row['hwm_mb']} MB wall {row['wall']} s cpu {row['user'] + row['sys']:.0f} s files {row['files']} {row['tool']} {row['p']} {row['o'][-100:]}", flush=True)
    if now - last >= 1:
        last = now
        stat = dict(x.split() for x in (read(f"{cgroup}/memory.stat") or b"").decode().splitlines())
        current = (read(f"{cgroup}/memory.current") or b"0").decode().strip()
        java = 0
        for pid in os.listdir("/proc"):
            if pid.isdigit() and b"A-server.jar" in (read(f"/proc/{pid}/cmdline") or b""):
                rss = re.search(rb"VmRSS:\s+(\d+)", read(f"/proc/{pid}/status") or b"")
                java = max(java, int(rss[1]) // 1024 if rss else 0)
        line.write("\t".join(map(str, (round(now, 1), int(current) >> 20, int(stat.get("anon", 0)) >> 20, java,
                                       sum(m for _, m in live), sum(c in ("compile", "link", "nogo") for c, _ in live)))) + "\n")
    time.sleep(max(0.0, 0.1 - (time.time() - now)))
for row in rows.values():
    row["wall"] = round(row["end"] - row["start"], 1)
    row["cut"] = True
    out.write(json.dumps(row) + "\n")
