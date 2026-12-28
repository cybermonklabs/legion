#!/usr/bin/env python3
"""stalls.py FILE DIRECTORY: each second, how long the container waited on disk, CPU and memory, the disk under
DIRECTORY, the processes blocked on it, and the test shards that run side by side.
stalls.py report FILE START END: the worst seconds between two epoch seconds, and what ran in them."""
import collections
import json
import os
import re
import sys
import time

CGROUP = "/sys/fs/cgroup/"


def pressure(kind):
    found = {}
    try:
        for line in open(CGROUP + kind + ".pressure"):
            word, *rest = line.split()
            found[word] = int(rest[-1].split("=")[1]) / 1e6
    except OSError:
        return None
    return found


def cpu():
    rows = dict(line.split() for line in open(CGROUP + "cpu.stat"))
    return {"used": int(rows["usage_usec"]) / 1e6, "throttled": int(rows.get("throttled_usec", 0)) / 1e6}


def memory():
    stat = dict(line.split() for line in open(CGROUP + "memory.stat"))
    found = {key: int(stat[key]) >> 20 for key in ("anon", "file", "shmem", "file_dirty", "file_writeback")}
    found["refault"] = int(stat.get("workingset_refault_file", 0))
    found["major"] = int(stat.get("pgmajfault", 0))
    found["limit"] = open(CGROUP + "memory.max").read().strip()
    found["current"] = int(open(CGROUP + "memory.current").read()) >> 20
    found["at_limit"] = int(dict(line.split() for line in open(CGROUP + "memory.events"))["max"])
    return found


def node():
    cells = [int(cell) for cell in open("/proc/stat").readline().split()[1:]]
    tick = os.sysconf("SC_CLK_TCK")
    return {"used": (sum(cells[:3]) + cells[5] + cells[6]) / tick, "iowait": cells[4] / tick, "steal": cells[7] / tick, "load": float(open("/proc/loadavg").read().split()[0])}


def own_io():
    found = {"read_mb": 0, "write_mb": 0}
    try:
        for line in open(CGROUP + "io.stat"):
            values = dict(item.split("=") for item in line.split()[1:] if "=" in item)
            found["read_mb"] += int(values.get("rbytes", 0)) / 1048576
            found["write_mb"] += int(values.get("wbytes", 0)) / 1048576
    except OSError:
        return None
    return found


def disk(device):
    for line in open("/proc/diskstats"):
        cells = line.split()
        if "%s:%s" % (cells[0], cells[1]) == device:
            return {"reads": int(cells[3]), "read_ms": int(cells[6]), "read_mb": int(cells[5]) / 2048, "write_mb": int(cells[9]) / 2048, "writes": int(cells[7]), "write_ms": int(cells[10]), "in_flight": int(cells[11]), "busy_ms": int(cells[12]),
                    "flushes": int(cells[18]) if len(cells) > 18 else None, "flush_ms": int(cells[19]) if len(cells) > 19 else None}
    return None


def processes():
    shards, blocked, postgres = collections.Counter(), collections.Counter(), 0
    for pid in filter(str.isdigit, os.listdir("/proc")):
        base = "/proc/" + pid + "/"
        try:
            stat = open(base + "stat").read()
            name, state = stat[stat.index("(") + 1:stat.rindex(")")], stat[stat.rindex(")") + 2]
            if name == "postgres":
                postgres += 1
            if state == "D":
                blocked[name + ":" + open(base + "wchan").read()] += 1
            if name in ("test-setup.sh", "process-wrapper", "bash", "tee"):
                environ = open(base + "environ", "rb").read().split(b"\0")
                values = dict(item.split(b"=", 1) for item in environ if item.startswith((b"TEST_TARGET=", b"TEST_SHARD_INDEX=")) and b"=" in item)
                if b"TEST_TARGET" in values:
                    shards[values[b"TEST_TARGET"].decode().split(":")[-1] + "#" + values.get(b"TEST_SHARD_INDEX", b"-").decode()] = 1
        except (OSError, ValueError):
            continue
    return sorted(shards), dict(blocked), postgres


def sample(path, directory):
    number = os.stat(directory).st_dev
    device = "%d:%d" % (os.major(number), os.minor(number))
    with open(path, "a", buffering=1) as out:
        while True:
            shards, blocked, postgres = processes()
            out.write(json.dumps({"at": time.time(), "io": pressure("io"), "cpu": pressure("cpu"), "memory": pressure("memory"), "held": memory(), "node": node(), "own_io": own_io(), "used": cpu(),
                                  "disk": disk(device), "device": device, "shards": shards, "blocked": blocked, "postgres": postgres}) + "\n")
            time.sleep(1)


def report(path, start, end):
    rows = [json.loads(line) for line in open(path) if line.endswith("}\n")]
    rows = [row for row in rows if start <= row["at"] <= end]
    if len(rows) < 2 or rows[0]["disk"] is None:
        print("UNKNOWN: %d samples, disk %s" % (len(rows), rows[0]["disk"] if rows else None))
        return
    steps = []
    for a, b in zip(rows, rows[1:]):
        took = b["at"] - a["at"]
        rate = lambda one, key: (b[one][key] - a[one][key]) / took
        done = lambda key, ms: (b["disk"][ms] - a["disk"][ms]) / max(1, b["disk"][key] - a["disk"][key])
        wait = {kind: None if a[kind] is None or b[kind] is None else 100 * (b[kind].get("some", 0) - a[kind].get("some", 0)) / took for kind in ("io", "cpu", "memory")}
        steps.append(dict(at=b["at"], used=rate("used", "used"), throttled=rate("used", "throttled"), busy=100 * rate("disk", "busy_ms") / 1000,
                          read_ms=done("reads", "read_ms"), write_ms=done("writes", "write_ms"), read_mb=rate("disk", "read_mb"), write_mb=rate("disk", "write_mb"),
                          refault=rate("held", "refault") / 256, node_used=rate("node", "used"), node_wait=rate("node", "iowait"), steal=rate("node", "steal"), load=b["node"]["load"],
                          own_read=rate("own_io", "read_mb") if a["own_io"] else -1, own_write=rate("own_io", "write_mb") if a["own_io"] else -1, in_flight=b["disk"]["in_flight"], blocked_n=sum(b["blocked"].values()), blocked=b["blocked"],
                          at_limit=b["held"]["at_limit"] - a["held"]["at_limit"], held=b["held"], shards=b["shards"], postgres=b["postgres"], **wait))
    mean = lambda group, key: sum(step[key] for step in group) / len(group)
    seen = [kind for kind in ("io", "cpu", "memory") if steps[0][kind] is not None]
    pressure_of = lambda group: "waited " + ", ".join("%s %.0f %%" % (kind, mean(group, kind)) for kind in seen) if seen else "pressure UNKNOWN (no pressure files)"
    line = lambda group: "%s; %.1f CPUs used of the node's %.1f, throttled %.2f, stolen %.1f, load %.0f; disk busy %.0f %%, read %.0f MB/s of %.1f ms, write %.0f MB/s of %.1f ms (this container: read %.0f, write %.0f; -1 is unknown); read back in %.0f MB/s; %.1f processes blocked, %.0f postgres" % (
        pressure_of(group), mean(group, "used"), mean(group, "node_used"), mean(group, "throttled"), mean(group, "steal"), mean(group, "load"), mean(group, "busy"), mean(group, "read_mb"), mean(group, "read_ms"), mean(group, "write_mb"), mean(group, "write_ms"), mean(group, "own_read"), mean(group, "own_write"),
        mean(group, "refault"), mean(group, "blocked_n"), mean(group, "postgres"))
    print("%d s: %s" % (len(steps), line(steps)))
    top = max(steps, key=lambda step: step["held"]["current"])["held"]
    print("  memory: limit %s, at most %d MB held (anon %d, file %d, shared %d), dirty at most %d MB, reached the limit %d times" % (
        top["limit"], top["current"], top["anon"], top["file"], top["shmem"], max(step["held"]["file_dirty"] for step in steps), sum(step["at_limit"] for step in steps)))
    groups = collections.defaultdict(list)
    for step in steps:
        groups[len(step["shards"])].append(step)
    for count in sorted(groups):
        print("  %2d tests side by side, %4d s: %s" % (count, len(groups[count]), line(groups[count])))
    waits = collections.Counter()
    for step in steps:
        waits.update(step["blocked"])
    print("  blocked in, process-seconds: %s" % ", ".join("%s %d" % pair for pair in waits.most_common(10)))
    for step in sorted(steps, key=lambda step: -step["blocked_n"])[:6]:
        print("  worst %s: %s; reached the limit %d times, dirty %d MB; blocked %s; beside each other: %s" % (
            time.strftime("%H:%M:%SZ", time.gmtime(step["at"])), line([step]), step["at_limit"], step["held"]["file_dirty"],
            dict(collections.Counter(step["blocked"]).most_common(4)), " ".join(shard.replace("dispatch_", "").replace("_test", "") for shard in step["shards"])[:260]))


if sys.argv[1] == "report":
    report(sys.argv[2], float(sys.argv[3]), float(sys.argv[4]))
else:
    sample(sys.argv[1], sys.argv[2])
