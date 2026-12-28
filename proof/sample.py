"""Peak memory of each sandboxed build step, sampled from /proc until <stop file> exists.

Usage: sample.py <stop file> <report.json> [seconds between samples]
A step is a sandbox process no other sandbox process started, with every process under it. It
is named by the first Bazel output its command line names.
"""
import json, os, re, sys, time

stop, report = sys.argv[1:3]
every = float(sys.argv[3]) if len(sys.argv) > 3 else 0.15
NAME = re.compile(r"bazel-out/[^/]+/bin/([^\s'\"]+)")
peaks, names = {}, {}


def read(pid, what):
    with open("/proc/%s/%s" % (pid, what), "rb") as f:
        return f.read()


def sample():
    processes = {}
    for pid in os.listdir("/proc"):
        if not pid.isdigit():
            continue
        try:
            stat = read(pid, "stat").decode(errors="replace")
            comm, rest = stat[stat.index("(") + 1:stat.rindex(")")], stat[stat.rindex(")") + 2:].split()
            status = read(pid, "status").decode(errors="replace")
        except (OSError, ValueError):
            continue
        memory = dict(re.findall(r"^(Rss(?:Anon|File|Shmem)):\s+(\d+) kB", status, re.M))
        processes[int(pid)] = (int(rest[1]), comm, int(memory.get("RssAnon", 0)), sum(map(int, memory.values())))
    groups = {}
    for pid in processes:
        root, at = None, pid
        while at in processes:
            if processes[at][1].startswith(("linux-sandbox", "process-wrapper")):
                root = at
            at = processes[at][0]
        if root:
            groups.setdefault(root, []).append(pid)
    for root, members in groups.items():
        if root not in names:
            try:
                found = NAME.search(read(root, "cmdline").replace(b"\0", b" ").decode(errors="replace"))
            except OSError:
                continue
            names[root] = found.group(1) if found else "?"
        anon = sum(processes[p][2] for p in members)
        rss = sum(processes[p][3] for p in members)
        peak = peaks.setdefault("%s#%d" % (names[root], root), {"anon_mb": 0, "rss_mb": 0, "first": time.time()})
        peak["last"] = time.time()
        if rss // 1024 > peak["rss_mb"]:
            peak["rss_mb"] = rss // 1024
            top = sorted(((processes[p][3] // 1024, processes[p][1], p) for p in members), reverse=True)[:5]
            peak["at_rss_peak"] = ["%d MB %s %s" % (mb, comm, package(p)) for mb, comm, p in top if mb > 50]
        if anon // 1024 > peak["anon_mb"]:
            peak["anon_mb"] = anon // 1024
        series = peak.setdefault("series", [])
        if not series or time.time() - series[-1][0] >= 2:
            largest = max(members, key=lambda p: processes[p][3])
            series.append([round(time.time(), 1), rss // 1024, anon // 1024, processes[largest][1]])


def package(pid):
    try:
        args = read(pid, "cmdline").decode(errors="replace").split("\0")
    except OSError:
        return ""
    return args[args.index("-p") + 1] if "-p" in args[:-1] else ""


while not os.path.exists(stop):
    begun = time.time()
    sample()
    time.sleep(max(0.02, every - (time.time() - begun)))
with open(report, "w") as f:
    json.dump(peaks, f, indent=1, sort_keys=True)
