#!/usr/bin/env python3
import argparse
import datetime
import json
import os
from pathlib import Path
import re
import sys
import time


READ_LIMIT = 65536
PROCESS_LIMIT = 512
SCAN_LIMIT = 8192
STATUS_FIELDS = {
    "Tgid", "Pid", "PPid", "TracerPid", "Uid", "Gid", "NStgid", "NSpid",
    "Threads", "FDSize", "VmPeak", "VmSize", "VmLck", "VmPin", "VmHWM",
    "VmRSS", "RssAnon", "RssFile", "RssShmem", "VmData", "VmStk", "VmExe",
    "VmLib", "VmPTE", "VmSwap", "HugetlbPages", "voluntary_ctxt_switches",
    "nonvoluntary_ctxt_switches", "Cpus_allowed_list", "Mems_allowed_list",
}
STAT_FIELDS = (
    "ppid", "pgrp", "session", "tty_nr", "tpgid", "flags", "minflt",
    "cminflt", "majflt", "cmajflt", "utime", "stime", "cutime", "cstime",
    "priority", "nice", "num_threads", "itrealvalue", "starttime", "vsize",
    "rss", "rsslim", "startcode", "endcode", "startstack", "kstkesp",
    "kstkeip", "signal", "blocked", "sigignore", "sigcatch", "wchan",
    "nswap", "cnswap", "exit_signal", "processor", "rt_priority", "policy",
    "delayacct_blkio_ticks", "guest_time", "cguest_time", "start_data",
    "end_data", "start_brk", "arg_start", "arg_end", "env_start", "env_end",
    "exit_code",
)


def utc():
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


def unavailable(error):
    return {"unavailable": type(error).__name__, "errno": getattr(error, "errno", None)}


def read_probe(path):
    try:
        with open(path, "rb") as source:
            data = source.read(READ_LIMIT + 1)
        if len(data) > READ_LIMIT:
            return {"unavailable": "read_limit", "limit_bytes": READ_LIMIT}
        return {"raw": data.decode("utf-8", errors="replace")}
    except OSError as error:
        return unavailable(error)


def unescape_mount(value):
    return re.sub(r"\\([0-7]{3})", lambda match: chr(int(match[1], 8)), value)


def resolve_cgroups():
    membership = read_probe("/proc/self/cgroup")
    mounts = read_probe("/proc/self/mountinfo")
    result = {"membership": membership, "mounts": [], "errors": []}
    if "raw" not in membership or "raw" not in mounts:
        result["mountinfo"] = {key: value for key, value in mounts.items() if key != "raw"}
        return result
    parsed_mounts = []
    for line in mounts["raw"].splitlines():
        fields = line.split()
        try:
            separator = fields.index("-")
            filesystem = fields[separator + 1]
            if filesystem not in {"cgroup", "cgroup2"}:
                continue
            parsed_mounts.append((filesystem, unescape_mount(fields[3]),
                                  unescape_mount(fields[4]), fields[separator + 3].split(",")))
        except (ValueError, IndexError):
            result["errors"].append("malformed_cgroup_mount")
    for line in membership["raw"].splitlines():
        try:
            hierarchy, controller_text, group = line.split(":", 2)
            controllers = set(controller_text.split(",")) if controller_text else set()
        except ValueError:
            result["errors"].append("malformed_membership")
            continue
        found = False
        for filesystem, mount_root, mountpoint, options in parsed_mounts:
            if (hierarchy == "0" and filesystem != "cgroup2") or (
                    hierarchy != "0" and (filesystem != "cgroup" or not controllers.intersection(options))):
                continue
            if group == "/":
                relative = ""
            elif mount_root == "/":
                relative = group.lstrip("/")
            elif group == mount_root or group.startswith(mount_root.rstrip("/") + "/"):
                relative = group[len(mount_root):].lstrip("/")
            else:
                result["errors"].append("membership_outside_mount_root")
                continue
            if ".." in Path(relative).parts:
                result["errors"].append("unsafe_membership_path")
                continue
            result["mounts"].append({"version": 2 if filesystem == "cgroup2" else 1,
                                     "controllers": sorted(controllers), "membership": group,
                                     "mount_root": mount_root, "path": str(Path(mountpoint) / relative)})
            found = True
        if not found:
            result["errors"].append("unresolved_hierarchy_" + hierarchy)
    return result


def counters_for(name, raw):
    counters = {}
    if name.endswith("pressure") or name.startswith("/proc/pressure/"):
        for line in raw.splitlines():
            fields = line.split()
            if fields:
                for field in fields[1:]:
                    if field.startswith("total=") and field[6:].isdigit():
                        counters[fields[0] + ".total"] = int(field[6:])
    elif name == "io.stat":
        for line in raw.splitlines():
            fields = line.split()
            if fields:
                for field in fields[1:]:
                    key, _, value = field.partition("=")
                    if value.isdigit():
                        counters[fields[0] + "." + key] = int(value)
    elif name in {"cpu.stat", "cpuacct.stat", "memory.events", "memory.events.local",
                  "memory.failcnt", "cpuacct.usage", "memory.stat"} or name.startswith("blkio."):
        for line in raw.splitlines():
            fields = line.split()
            if len(fields) == 1 and fields[0].isdigit():
                counters["value"] = int(fields[0])
            elif len(fields) >= 2 and fields[-1].isdigit():
                key = ".".join(fields[:-1])
                if name != "memory.stat" or re.search(r"(^|_)(pg|workingset|thp|numa|swap|zswp)", key):
                    counters[key] = int(fields[-1])
    return counters


class Resources:
    def __init__(self):
        self.layout = resolve_cgroups()
        self.first = {}
        self.previous = {}

    def probe(self, path, name):
        result = read_probe(path)
        if "raw" in result:
            counters = counters_for(name, result["raw"])
            result["counters"] = counters
            first = self.first.setdefault(path, counters.copy())
            previous = self.previous.get(path, counters)
            result["delta_previous"] = {key: value - previous[key] for key, value in counters.items()
                                        if key in previous and value >= previous[key]}
            result["delta_start"] = {key: value - first[key] for key, value in counters.items()
                                     if key in first and value >= first[key]}
            result["counter_resets"] = [key for key, value in counters.items()
                                        if key in previous and value < previous[key]]
            self.previous[path] = counters
        return result

    def sample(self):
        files = {}
        for mount in self.layout["mounts"]:
            names = {"cpu.stat", "cpu.max", "memory.current", "memory.max", "memory.events",
                     "memory.stat", "io.stat", "cpu.pressure", "io.pressure", "memory.pressure"}
            if mount["version"] == 1:
                controllers = set(mount["controllers"])
                if controllers.intersection({"cpu", "cpuacct"}):
                    names.update({"cpu.cfs_quota_us", "cpu.cfs_period_us", "cpuacct.usage", "cpuacct.stat"})
                if "memory" in controllers:
                    names.update({"memory.usage_in_bytes", "memory.limit_in_bytes", "memory.failcnt",
                                  "memory.oom_control"})
                if "blkio" in controllers:
                    names.update({"blkio.throttle.io_service_bytes", "blkio.throttle.io_serviced"})
            for name in sorted(names):
                path = str(Path(mount["path"]) / name)
                files[path] = self.probe(path, name)
        for kind in ("cpu", "io", "memory"):
            path = "/proc/pressure/" + kind
            files[path] = self.probe(path, path)
        return files


def process_stat(pid):
    probe = read_probe(f"/proc/{pid}/stat")
    if "raw" not in probe:
        return probe
    try:
        fields = probe["raw"][probe["raw"].rindex(")") + 2:].split()
        result = {"state": fields[0]}
        result.update({key: int(value) for key, value in zip(STAT_FIELDS, fields[1:])})
        if "starttime" not in result:
            raise ValueError("short_stat")
        return result
    except (ValueError, IndexError):
        return {"unavailable": "malformed_stat"}


class Processes:
    def __init__(self, root_pids):
        self.uid = os.getuid()
        self.known = {}
        for root_pid in root_pids:
            root = process_stat(root_pid)
            if "starttime" not in root or os.stat(f"/proc/{root_pid}").st_uid != self.uid:
                raise ValueError("runner_identity_unavailable")
            self.known[root_pid] = root["starttime"]
        self.root_pids = root_pids

    def executable(self, pid):
        path = f"/proc/{pid}/exe"
        try:
            executable = os.readlink(path)
            info = os.stat(path)
            return {"path": executable, "device": info.st_dev, "inode": info.st_ino,
                    "mtime_ns": info.st_mtime_ns, "size": info.st_size,
                    "sha256_unavailable": "deferred_until_after_target"}
        except OSError as error:
            return unavailable(error)

    def sample(self):
        table = {}
        errors = []
        scanned = 0
        try:
            with os.scandir("/proc") as entries:
                for entry in entries:
                    if not entry.name.isdigit():
                        continue
                    scanned += 1
                    if scanned > SCAN_LIMIT:
                        errors.append({"unavailable": "proc_scan_limit", "limit": SCAN_LIMIT})
                        break
                    try:
                        if entry.stat(follow_symlinks=False).st_uid != self.uid:
                            continue
                        pid = int(entry.name)
                        info = process_stat(pid)
                        if "starttime" in info:
                            table[pid] = info
                    except OSError:
                        continue
        except OSError as error:
            return {"processes": [], "errors": [unavailable(error)]}
        selected = {pid for pid, start in self.known.items()
                    if pid in table and table[pid]["starttime"] == start}
        children = {}
        for pid, info in table.items():
            children.setdefault(info["ppid"], []).append(pid)
        queue = list(selected)
        while queue:
            for pid in children.get(queue.pop(), []):
                if pid not in selected:
                    selected.add(pid)
                    queue.append(pid)
        self.known.update({pid: table[pid]["starttime"] for pid in selected})
        if len(selected) > PROCESS_LIMIT:
            errors.append({"unavailable": "process_sample_limit", "found": len(selected), "limit": PROCESS_LIMIT})
        processes = []
        for pid in sorted(selected)[:PROCESS_LIMIT]:
            info = table[pid]
            self.known[pid] = info["starttime"]
            status_probe = read_probe(f"/proc/{pid}/status")
            if "raw" in status_probe:
                status_probe = {key: value.strip() for line in status_probe["raw"].splitlines()
                                for key, separator, value in [line.partition(":")]
                                if separator and key in STATUS_FIELDS}
            processes.append({"pid": pid, "ppid": info["ppid"], "state": info["state"],
                              "starttime": info["starttime"], "stat": info,
                              "exe": self.executable(pid), "status": status_probe,
                              "cgroup": read_probe(f"/proc/{pid}/cgroup"),
                              "io": read_probe(f"/proc/{pid}/io"),
                              "schedstat": read_probe(f"/proc/{pid}/schedstat")})
            after = process_stat(pid)
            if after.get("starttime") != info["starttime"]:
                processes[-1] = {"pid": pid, "starttime": info["starttime"],
                                 "unavailable": "identity_changed_during_sample"}
        self.known = {pid: start for pid, start in self.known.items()
                      if pid in table and table[pid]["starttime"] == start}
        return {"processes": processes, "errors": errors, "own_uid": self.uid,
                "runner_pids": self.root_pids, "selected_count": len(selected)}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--output", required=True)
    parser.add_argument("--stop", required=True)
    parser.add_argument("--ready", required=True)
    parser.add_argument("--root-pid", type=int, action="append", required=True)
    parser.add_argument("--max-seconds", type=float, default=21600)
    args = parser.parse_args()
    if not 0 < args.max_seconds <= 21600:
        parser.error("max-seconds must be greater than 0 and at most 21600")
    start = time.monotonic()
    resources = Resources()
    processes = Processes(args.root_pid)
    errors_seen = len(resources.layout["errors"])
    if not resources.layout["mounts"] or "raw" not in resources.layout["membership"]:
        errors_seen += 1
    with open(args.output, "x", encoding="utf-8", buffering=1) as output:
        def emit(value):
            nonlocal errors_seen
            errors_seen += len(value.get("errors", []))
            if value.get("event") == "sample_error":
                errors_seen += 1
            value.update({"monotonic": time.monotonic(), "utc": utc()})
            encoded = json.dumps(value, sort_keys=True, separators=(",", ":"))
            if len(encoded.encode("utf-8")) > 4 * 1024 * 1024:
                value["processes"] = []
                value.setdefault("errors", []).append({"unavailable": "sample_volume_limit",
                                                       "limit_bytes": 4 * 1024 * 1024})
                errors_seen += 1
                encoded = json.dumps(value, sort_keys=True, separators=(",", ":"))
            output.write(encoded + "\n")
            output.flush()
        emit({"event": "start", "cgroups": resources.layout, "max_seconds": args.max_seconds,
              "clock_ticks_per_second": os.sysconf("SC_CLK_TCK"), "page_size": os.sysconf("SC_PAGE_SIZE"),
              "limits": {"probe_bytes": READ_LIMIT, "processes": PROCESS_LIMIT, "proc_scan": SCAN_LIMIT},
              "executable_hashing": "deferred_until_after_target"})
        index = 0
        deadline = start + args.max_seconds
        while True:
            began = time.monotonic()
            try:
                emit({"event": "sample", "index": index, "elapsed": began - start,
                      "resources": resources.sample(), **processes.sample()})
            except Exception as error:
                emit({"event": "sample_error", "index": index, **unavailable(error)})
            if index == 0:
                Path(args.ready).touch(exist_ok=False)
            index += 1
            if Path(args.stop).exists() or time.monotonic() >= deadline:
                reason = "stop_file" if Path(args.stop).exists() else "max_seconds"
                if reason != "stop_file":
                    errors_seen += 1
                emit({"event": "end", "reason": reason, "errors_seen": errors_seen,
                      "samples": index, "elapsed": time.monotonic() - start})
                break
            delay = min(deadline - time.monotonic(), max(0, began + 1 - time.monotonic()))
            if delay > 0:
                time.sleep(delay)
    return 86 if errors_seen else 0


if __name__ == "__main__":
    sys.exit(main())
