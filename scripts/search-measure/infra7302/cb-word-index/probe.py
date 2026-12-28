#!/usr/bin/env python3
"""Prints the table of cb-word-index's probe (job.sh, INFRA7302_WI_PROBE): one column a phase.

Reads probe.jsonl, what the probe ran on (printed above the table), the readings probe.sql took
before and after each phase, the Job container's calibrations and the samples taken during each
phase, and the phases' present logs, whose PRESENT_RESULT lines give each statement's times. A row
whose source could not be read shows "gap", and each gap's error is printed under the table. Exit 0
where it printed the table, 2 where the readings cannot be read.
"""

import argparse
import datetime
import json
import statistics
import sys


def median(values):
    values = [value for value in values if value is not None]
    return statistics.median(values) if values else None


def instant(text):
    return datetime.datetime.fromisoformat(text)


def file_text(reading, path, gaps):
    entry = reading["files"].get(path, {})
    if entry.get("gap") is not None:
        gaps.add(f"{path}: {entry['gap']}")
        return None
    return entry.get("text")


def keyed(text):
    """The lines of a flat keyed file, cpu.stat's form, as numbers by key."""
    values = {}
    for line in (text or "").splitlines():
        parts = line.split()
        if len(parts) == 2:
            values[parts[0]] = float(parts[1])
    return values


def pressure_total(text, kind):
    for line in (text or "").splitlines():
        if line.startswith(kind + " "):
            for field in line.split()[1:]:
                key, _, value = field.partition("=")
                if key == "total":
                    return float(value)
    return None


def node_cpu(text):
    for line in (text or "").splitlines():
        parts = line.split()
        if parts and parts[0] == "cpu":
            return [float(value) for value in parts[1:]]
    return None


def node_busy(before, after):
    """The node's busy share and steal share between two /proc/stat cpu lines."""
    if not before or not after:
        return None, None
    deltas = [b - a for a, b in zip(before, after)]
    total = sum(deltas[:8])
    if total <= 0:
        return None, None
    idle = deltas[3] + deltas[4]
    return 1 - idle / total, deltas[7] / total


def stat_rows(reading, view, gaps):
    rows = reading["stats"].get(view)
    if isinstance(rows, dict):
        gaps.add(f"pg_stat {view}: {rows.get('gap')}")
        return None
    return rows


def delta(before, after, key):
    if before is None or after is None or before.get(key) is None or after.get(key) is None:
        return None
    return after[key] - before[key]


def summed(rows, key):
    return sum(row.get(key) or 0 for row in rows) if rows is not None else None


def calibration(reading, gaps):
    """Each calibration run's wall time, and its time on a CPU and waiting for one, in ms."""
    calib = reading.get("calibration") or {}
    if calib.get("schedstat_gap"):
        gaps.add(f"/proc/self/schedstat: {calib['schedstat_gap']}")
    walls, on_cpu, waits = [], [], []
    for run in calib.get("runs") or []:
        walls.append(run["ms"])
        if run.get("schedstat_before") and run.get("schedstat_after"):
            first = [float(value) for value in run["schedstat_before"].split()]
            last = [float(value) for value in run["schedstat_after"].split()]
            on_cpu.append((last[0] - first[0]) / 1e6)
            waits.append((last[1] - first[1]) / 1e6)
    return walls, on_cpu, waits


def read_results(paths):
    times = {}
    for path in paths:
        with open(path, encoding="utf-8", errors="replace") as log:
            for line in log:
                at = line.find("PRESENT_RESULT ")
                if at < 0:
                    continue
                record = json.loads(line[at + len("PRESENT_RESULT "):])
                timed = [value for value in record["times_ms"] if value > 0]
                if timed:
                    times[(record["phase"], record["search"], record["scope"], record["shape"])] = statistics.median(timed)
    return times


def ratios(times, phase, first, keep):
    values = []
    for (at, search, scope, shape), p50 in times.items():
        if at != first or not keep(shape, p50):
            continue
        other = times.get((phase, search, scope, shape))
        if other is not None:
            values.append(other / p50)
    return values


def number(value, form):
    return "gap" if value is None else format(value, form)


def pair(values, form=".1f"):
    return "/".join(number(value, form) for value in values)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("readings", help="probe.jsonl")
    parser.add_argument("logs", nargs="+", help="the phases' present logs")
    args = parser.parse_args()
    try:
        records = [json.loads(line) for line in open(args.readings, encoding="utf-8") if line.strip()]
        times = read_results(args.logs)
    except (OSError, ValueError, KeyError) as error:
        print(f"cannot read the readings: {error}", file=sys.stderr)
        return 2
    phases = []
    for record in records:
        if record["kind"] == "identity":
            print("ran on: " + ", ".join(f"{key} {value}" for key, value in record.items() if key != "kind"))
        elif record["phase"] not in phases:
            phases.append(record["phase"])
    gaps = set()
    columns = {}
    for phase in phases:
        own = [record for record in records if record.get("phase") == phase]
        readings = {record["at"]: record for record in own if record["kind"] == "reading"}
        jobs = {record["at"]: record for record in own if record["kind"] == "job_calibration"}
        samples = [record for record in own if record["kind"] == "sample"]
        before, after = readings.get("before"), readings.get("after")
        if before is None or after is None:
            columns[phase] = {"readings": "missing " + ", ".join(at for at in ("before", "after") if at not in readings)}
            continue
        column = {}
        seconds = (instant(after["read_at"]) - instant(before["read_at"])).total_seconds()
        column["window s"] = number(seconds, ".0f")
        sidecar = [calibration(reading, gaps) for reading in (before, after)]
        column["pg calibration p50 ms, before/after"] = pair(median(runs[0]) for runs in sidecar)
        column["  on a CPU p50 ms"] = pair(median(runs[1]) for runs in sidecar)
        column["  waiting for a CPU p50 ms"] = pair(median(runs[2]) for runs in sidecar)
        job = [(jobs.get(at) or {}).get("runs") or [] for at in ("before", "after")]
        column["job calibration p50 ms, before/after"] = pair(median([run["ms"] for run in runs]) for runs in job)
        column["  its CPU time p50 ms"] = pair(median([run["cpu_ms"] for run in runs]) for runs in job)
        first = phases[0]
        statements = ratios(times, phase, first, lambda shape, p50: shape != "request")
        heavy = ratios(times, phase, first, lambda shape, p50: shape != "request" and p50 >= 10)
        requests = ratios(times, phase, first, lambda shape, p50: shape == "request")
        column[f"statements' p50 / {first}'s, median (n)"] = f"{number(median(statements), '.3f')} ({len(statements)})"
        column[f"  of those >= 10 ms in {first} (n)"] = f"{number(median(heavy), '.3f')} ({len(heavy)})"
        column[f"requests' p50 / {first}'s, median (n)"] = f"{number(median(requests), '.3f')} ({len(requests)})"

        texts = {path: (file_text(before, path, gaps), file_text(after, path, gaps)) for path in before["files"]}
        v2 = [keyed(text) for text in texts["/sys/fs/cgroup/cpu.stat"]]
        v1 = [keyed(text) for text in texts["/sys/fs/cgroup/cpu/cpu.stat"]]
        usage_ns = None
        if texts["/sys/fs/cgroup/cpu.stat"][0] is not None:
            usage_ns = delta(*v2, "usage_usec")
            usage_ns = None if usage_ns is None else usage_ns * 1000
        elif texts["/sys/fs/cgroup/cpuacct/cpuacct.usage"][0] is not None:
            first_ns, last_ns = (float(text) for text in texts["/sys/fs/cgroup/cpuacct/cpuacct.usage"])
            usage_ns = last_ns - first_ns
        column["sidecar CPU used, cores"] = number(None if usage_ns is None else usage_ns / 1e9 / seconds, ".2f")
        throttled_periods, throttled_ms = delta(*v2, "nr_throttled"), delta(*v2, "throttled_usec")
        throttled_ms = None if throttled_ms is None else throttled_ms / 1000
        if throttled_periods is None and v1[0]:
            throttled_periods = delta(*v1, "nr_throttled")
            throttled_ns = delta(*v1, "throttled_time")
            throttled_ms = None if throttled_ns is None else throttled_ns / 1e6
        column["sidecar throttled periods/ms"] = f"{number(throttled_periods, '.0f')}/{number(throttled_ms, '.1f')}"
        shares = []
        for kind in ("some", "full"):
            stalls = [pressure_total(text, kind) for text in texts["/sys/fs/cgroup/cpu.pressure"]]
            shares.append(None if None in stalls else (stalls[1] - stalls[0]) / 1e6 / seconds * 100)
        column["sidecar CPU pressure some/full, %"] = pair(shares, ".2f")
        stalls = [pressure_total(text, "some") for text in texts["/proc/pressure/cpu"]]
        column["node CPU pressure some, %"] = number(None if None in stalls else (stalls[1] - stalls[0]) / 1e6 / seconds * 100, ".2f")
        busy, steal = node_busy(*(node_cpu(text) for text in texts["/proc/stat"]))
        column["node busy/steal share, %"] = pair((None if share is None else share * 100 for share in (busy, steal)), ".1f")
        cpus = [node_cpu(sample["files"].get("/proc/stat", {}).get("text")) for sample in samples]
        busy_samples = [node_busy(cpus[at], cpus[at + 1])[0] for at in range(len(cpus) - 1)]
        busy_samples = [value * 100 for value in busy_samples if value is not None]
        column["node busy share per 5 s, min-max %"] = (
            f"{min(busy_samples):.0f}-{max(busy_samples):.0f}" if busy_samples else "gap")
        loads = [(text or "").split()[:1] for text in texts["/proc/loadavg"]]
        column["node load 1 min, before-after"] = "-".join(load[0] for load in loads) if all(loads) else "gap"
        memory = texts["/sys/fs/cgroup/memory.current"][1] or texts["/sys/fs/cgroup/memory/memory.usage_in_bytes"][1]
        column["sidecar memory after, MiB"] = number(None if memory is None else float(memory) / 2**20, ".0f")

        databases = [stat_rows(reading, "database", gaps) for reading in (before, after)]
        database = [rows[0] if rows else None for rows in databases]
        for key in ("blks_read", "blks_hit"):
            column[f"{key} delta"] = number(delta(*database, key), ".0f")
        column["temp_files/temp_bytes delta"] = pair((delta(*database, key) for key in ("temp_files", "temp_bytes")), ".0f")
        io = [stat_rows(reading, "io", gaps) for reading in (before, after)]
        io_moved = []
        for key in ("reads", "writes", "extends"):
            values = [summed(rows, key) for rows in io]
            io_moved.append(None if None in values else values[1] - values[0])
        column["pg_stat_io reads/writes/extends delta"] = pair(io_moved, ".0f")
        checkpointer = [(stat_rows(reading, "checkpointer", gaps) or [None])[0] for reading in (before, after)]
        timed, requested = delta(*checkpointer, "num_timed"), delta(*checkpointer, "num_requested")
        column["checkpoints timed+requested"] = number(None if None in (timed, requested) else timed + requested, ".0f")
        bgwriter = [(stat_rows(reading, "bgwriter", gaps) or [None])[0] for reading in (before, after)]
        column["buffers written by checkpointer/bgwriter"] = pair(
            (delta(*checkpointer, "buffers_written"), delta(*bgwriter, "buffers_clean")), ".0f")

        tables = [stat_rows(reading, "tables", gaps) for reading in (before, after)]
        events = []
        if None not in tables:
            first_rows = {row["relid"]: row for row in tables[0]}
            for row in tables[1]:
                old = first_rows.get(row["relid"], {})
                for key in ("autovacuum_count", "autoanalyze_count"):
                    moved = (row.get(key) or 0) - (old.get(key) or 0)
                    if moved:
                        events.append(f"{row['relname']} {key.split('_')[0]} {moved}")
        column["autovacuum+autoanalyze events"] = "gap" if None in tables else (", ".join(events) or "0")
        working = [sample for sample in samples if sample.get("autovacuum")]
        names = sorted({worker["query"] for sample in working for worker in sample["autovacuum"] if worker.get("query")})
        column["samples with an autovacuum worker"] = f"{len(working)}/{len(samples)}" + (f": {'; '.join(names)}" if names else "")
        columns[phase] = column

    rows = []
    for column in columns.values():
        for name in column:
            if name not in rows:
                rows.append(name)
    for record in records:
        if record["kind"] == "reading":
            print("sidecar backend's " + (file_text(record, "/proc/self/status", gaps) or "Cpus_allowed_list: not listed"))
            break
    width = max(len(name) for name in rows)
    print(f"{'':<{width}}  " + "  ".join(f"{phase:>14}" for phase in phases))
    for name in rows:
        print(f"{name:<{width}}  " + "  ".join(f"{columns[phase].get(name, ''):>14}" for phase in phases))
    for gap in sorted(gaps):
        print("gap: " + gap)
    return 0


if __name__ == "__main__":
    sys.exit(main())
