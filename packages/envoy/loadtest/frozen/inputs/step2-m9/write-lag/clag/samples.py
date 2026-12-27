"""What c-lag's database server, its pod and its machine do while one case runs.

samples.py record <directory> <the case's database> samples until SIGTERM, and writes:
  small.jsonl     every 50 ms, each on a connection of its own: a select 1, a small read and a small
                  write, with the ms each took
  activity.jsonl  every 20 ms: the backends of the case's database that are not idle, what each waits
                  for and who blocks it; count is true where the backend's transaction has run a
                  statement of the backlink count's worker, and for its parallel workers
  pressure.jsonl  every 100 ms: the pressure totals of the pod (its cgroup) and of the machine, and
                  the pod's CPU throttling, in microseconds; null where the kernel does not say
  load.json       what the sampling itself cost
  ready           made once each of these has its first sample
CLAG_SAMPLES_DSN names a database of the samplers' own on the case's server: a session in the case's
database would read into memory the catalog pages that a cold run must find on disk.

samples.py summary <directory> prints one line for each run that the case's pw.log records, with the
slowest small statement between the comment's answer and the drawn number, or one line for the whole
case where it records none. A run that the check holds to a limit also gets the time in which a small
statement of STALL_MS or more stood, and, where it missed the limit, whether it would have met it
without that time. A miss stays a miss: this says only whether the whole database stood still.

A time is the start of what it names, in UTC as the servers' logs write it. A row with lost is a
statement whose connection ended, or a connection that was refused; one with unfinished is a statement
that had no answer yet when the case ended.
"""

from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import re
import resource
import select
import signal
import subprocess
import sys
import threading
import time


SMALL = {
    "select1": "select 1",
    "read": "select value from small where id = 1",
    "write": "update small set value = value + 1 where id = 1 returning value",
}
# Autovacuum stays off the table so that the samplers add no work of its own to the server's log.
TABLE = """create table if not exists small (id int primary key, value bigint not null) with (fillfactor = 50, autovacuum_enabled = false);
insert into small values (1, 0) on conflict do nothing"""
# pg_blocking_pids locks the whole lock table, so only a backend that waits for a lock is asked about.
# The browser test reads its expected number through psql with the count's own statement.
ACTIVITY = r"""select coalesce(json_agg(json_build_object('pid', pid, 'leader_pid', leader_pid, 'application_name', application_name,
    'backend_type', backend_type, 'state', state, 'wait_event_type', wait_event_type, 'wait_event', wait_event,
    'xact_start', xact_start, 'query_start', query_start,
    'blocking_pids', case when wait_event_type = 'Lock' then pg_blocking_pids(pid) end,
    'count', application_name <> 'psql' and query ~ 'issue_backlink_(count_claims|count_fingerprint_of|issue_marks|issues_owed|marks|mark_queue|queue_take)|(insert into|delete from) public\.issue_backlink_counts|^\s*select (distinct r\.part, r\.credential|to_id, count\(\*\)::int from [^=]*= ''issue'')',
    'query', left(regexp_replace(query, '\s+', ' ', 'g'), 120))), '[]')
  from pg_stat_activity where datname = '{}' and state <> 'idle'"""
PRESSURE = {
    **{"pod_" + kind: Path("/sys/fs/cgroup", kind + ".pressure") for kind in ("cpu", "io", "memory")},
    **{"machine_" + kind: Path("/proc/pressure", kind) for kind in ("cpu", "io", "memory")},
}
RECONNECT_SECONDS = 0.25
STALL_MS = 100
LIMIT_MS = {"c-lag:warm": 1000, "c-lag:cold": 6000, "c-lag:eventless": 1000}
# The runs whose limit does not start at the comment's answer: where it starts, and the limit.
OTHER_START = {"c-lag:recovery:times": ("listening_again_ms", 1000), "c-lag:held-subscribe": ("first_frame_at_ms", 1000)}
STOP = threading.Event()


class Stopped(Exception):
    pass


def now():
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")


def moment(stamp):
    return datetime.fromisoformat(stamp.replace("Z", "+00:00")).timestamp() * 1000


class Session:
    """One psql session, opened again by the first statement after its connection ends."""

    def __init__(self, name):
        self.name, self.psql, self.pid = name, None, None

    def ask(self, sql):
        self.psql.stdin.write(sql.encode() + b";\n")
        answer = b""
        while not answer.endswith(b"\n"):
            if STOP.is_set():
                raise Stopped
            if select.select([self.psql.stdout], [], [], 0.1)[0]:
                part = os.read(self.psql.stdout.fileno(), 65536)
                if not part:
                    raise EOFError("the connection ended")
                answer += part
        return answer.decode()

    def timed(self, sql):
        """The answer of sql, None where it has none, and the row of its time."""
        answer, row, began = None, {"at": now()}, time.monotonic()
        try:
            if self.pid is None:
                self.psql = subprocess.Popen(["psql", "-XqtA", "-v", "ON_ERROR_STOP=1", os.environ["CLAG_SAMPLES_DSN"]], bufsize=0,
                                             env={**os.environ, "PGAPPNAME": "clag-samples-" + self.name, "PGCONNECT_TIMEOUT": "2"},
                                             stdin=subprocess.PIPE, stdout=subprocess.PIPE)
                self.pid = int(self.ask("select pg_backend_pid()"))
                row, began = {"at": now()}, time.monotonic()
            row["pid"] = self.pid
            answer = self.ask(sql)
        except (OSError, EOFError) as error:
            row["lost"] = str(error)
        except Stopped:
            row["lost" if self.pid is None else "unfinished"] = True
        row["ms"] = round((time.monotonic() - began) * 1000, 3)
        if answer is None:
            self.close()
        return answer, row

    def close(self):
        if self.psql is not None:
            self.psql.kill()
            self.psql.wait()
            self.psql.stdin.close()
            self.psql.stdout.close()
        self.psql = self.pid = None


def mark_count(backends, counting):
    """Widens count from the statement to its whole transaction, which counting keeps between samples, and to its parallel workers."""
    counting |= {(backend["pid"], backend["xact_start"]) for backend in backends if backend["count"]}
    counting &= {(backend["pid"], backend["xact_start"]) for backend in backends}
    pids = {pid for pid, _ in counting}
    for backend in backends:
        backend["count"] = backend["pid"] in pids or backend["leader_pid"] in pids


def pressure():
    row = {"at": now()}
    for name, path in PRESSURE.items():
        try:
            row[name] = {kind: int(total) for kind, total in re.findall(r"^(some|full) .*total=(\d+)$", path.read_text(), re.M)}
        except OSError:
            row[name] = None
    try:
        stat = dict(line.split() for line in Path("/sys/fs/cgroup/cpu.stat").read_text().splitlines())
        row["pod_cpu_stat"] = {name: int(stat[name]) for name in ("usage_usec", "nr_throttled", "throttled_usec") if name in stat}
    except OSError:
        row["pod_cpu_stat"] = None
    return row


def record(out, database):
    signal.signal(signal.SIGTERM, lambda *_: STOP.set())
    subprocess.run(["psql", "-Xq", "-v", "ON_ERROR_STOP=1", "-c", TABLE, os.environ["CLAG_SAMPLES_DSN"]], check=True)
    began = time.monotonic()
    writing = threading.Lock()
    costs = {}

    def every(seconds, name, take, file):
        cost = costs[name] = {"samples": 0, "lost": 0, "in_flight_ms": 0}
        while not STOP.is_set():
            start = time.monotonic()
            row = take()
            with writing:
                file.write(json.dumps(row) + "\n")
            cost["samples"] += 1
            cost["lost"] += "lost" in row
            cost["in_flight_ms"] += row.get("ms", 0)
            STOP.wait(max(0, (RECONNECT_SECONDS if "lost" in row else seconds) - (time.monotonic() - start)))

    def small(session, statement):
        return {"statement": statement, **session.timed(SMALL[statement])[1]}

    def activity(session, sql, counting):
        answer, row = session.timed(sql)
        if answer is not None:
            row["backends"] = json.loads(answer)
            mark_count(row["backends"], counting)
        return row

    sessions = {name: Session(name) for name in (*SMALL, "activity")}
    with open(out / "small.jsonl", "w") as smalls, open(out / "activity.jsonl", "w") as backends, open(out / "pressure.jsonl", "w") as pressures:
        with ThreadPoolExecutor(len(sessions) + 1) as pool:
            streams = [pool.submit(every, 0.05, name, lambda name=name: small(sessions[name], name), smalls) for name in SMALL]
            sql, counting = ACTIVITY.format(database.replace("'", "''")), set()
            streams.append(pool.submit(every, 0.02, "activity", lambda: activity(sessions["activity"], sql, counting), backends))
            streams.append(pool.submit(every, 0.1, "pressure", pressure, pressures))
            while not STOP.wait(0.02) and not any(stream.done() for stream in streams):
                if len(costs) == len(streams) and all(cost["samples"] > cost["lost"] for cost in costs.values()):
                    (out / "ready").touch()
                    break
            STOP.wait()
    for session in sessions.values():
        session.close()
    for stream in streams:
        stream.result()
    used = [resource.getrusage(who) for who in (resource.RUSAGE_SELF, resource.RUSAGE_CHILDREN)]
    (out / "load.json").write_text(json.dumps({
        "wall_ms": round((time.monotonic() - began) * 1000), "cpu_ms": round(sum(use.ru_utime + use.ru_stime for use in used) * 1000),
        "streams": {name: {**cost, "in_flight_ms": round(cost["in_flight_ms"])} for name, cost in costs.items()},
    }) + "\n")


def lines(path):
    return path.read_text(errors="replace").splitlines() if path.exists() else []


def stalled(small, start, end):
    """The ms from start to end in which a small statement of STALL_MS or more stood; the three run side by side, so an overlap counts once."""
    total, reached = 0, start
    for row in sorted((row for row in small if "lost" not in row and row["ms"] >= STALL_MS), key=lambda row: row["start"]):
        low, high = max(row["start"], reached), min(row["start"] + row["ms"], end)
        if high > low:
            total, reached = total + high - low, high
    return round(total)


def verdict(small, start, took, limit):
    still = stalled(small, start, start + took)
    said = f" stalled_ms={still} limit_ms={limit} miss={'yes' if took > limit else 'no'}"
    if took > limit:
        said += f" without_stalls_ms={round(took - still)} within_limit_without_stalls={'yes' if took - still <= limit else 'no'}"
    return said


def summary(out):
    small = [json.loads(line) for line in lines(out / "small.jsonl")]
    for row in small:
        row["start"] = moment(row["at"])
    load = json.loads((out / "load.json").read_text())
    counts = {}
    for line in lines(out / "dispatch-a.log"):
        if 'msg="dispatch: backlink count stored"' in line:
            field = dict(re.findall(r"(\w+)=(\S+)", line))
            counts[field["issue"], int(field["generation"])] = moment(field["claimed_at"]), moment(field["committed_at"])

    def say(what, start, end, judged=""):
        inside = [row for row in small if row["start"] <= end and row["start"] + row["ms"] >= start]
        slowest = max((row for row in inside if "lost" not in row), key=lambda row: row["ms"], default=None)
        found = "slowest_small_ms=none" if slowest is None else f"slowest_small_ms={slowest['ms']:g} statement={slowest['statement']} at={slowest['at']}"
        window = "/".join(datetime.fromtimestamp(edge / 1000, timezone.utc).strftime("%H:%M:%S.%f")[:-3] for edge in (start, end))
        print(f"{what} {found} window={window} small_statements={len(inside)} lost={sum('lost' in row for row in inside)} "
              f"sampler_cpu_pct={100 * load['cpu_ms'] / load['wall_ms']:.1f}{judged}")

    records = [json.loads(line) for line in lines(out / "pw.log") if line.startswith("{") and '"check":"c-lag' in line]
    runs = [record for record in records if "count_ms" in record or record["check"] in OTHER_START]
    for run in runs:
        if run["check"] in OTHER_START:
            first, limit = OTHER_START[run["check"]]
            took = run["drawn_at_ms"] - run[first]
            say(f"check={run['check']} from={first} drawn_ms={took}", run[first], run["drawn_at_ms"], verdict(small, run[first], took, limit))
            continue
        claimed, committed = counts[run["issue"], run["generation"]]
        answered = claimed - run["wait_for_worker_ms"]
        say(f"check={run['check']} run={run['run']} count_ms={run['count_ms']} drawn_ms={run['drawing_total_ms']}",
            answered, max(committed, answered + run["drawing_total_ms"]),
            verdict(small, answered, run["drawing_total_ms"], LIMIT_MS[run["check"]]) if run["check"] in LIMIT_MS else "")
    if not runs and small:
        slowest = max((committed - claimed for claimed, committed in counts.values()), default=None)
        say(f"whole-case counts={len(counts)} slowest_count_ms={'none' if slowest is None else format(slowest, '.0f')}",
            small[0]["start"], max(row["start"] + row["ms"] for row in small))


if __name__ == "__main__":
    match sys.argv[1:]:
        case ["record", directory, database]:
            record(Path(directory), database)
        case ["summary", directory]:
            summary(Path(directory))
        case _:
            sys.exit("usage: samples.py record <directory> <database> | samples.py summary <directory>")
