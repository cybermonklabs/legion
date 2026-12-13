"""c-server-production's read of Dispatch's request log.

Usage: LOGGING_PROJECT=<project of the container logs> python3 c-server-production-route-p90.py START END
       (RFC 3339, END exclusive; a full UTC day is the check's unit)

For each of the six routes it reads the production request log in Cloud Logging, as the pod
(gcloud logging read, the project LOGGING_PROJECT names, namespace dispatch, every container),
and prints the count, the 50th, 90th and 99th percentile of the handler's server time
(elapsed_ms), and the database time, connection wait and calls at the 90th percentile.

  web app       a request whose log line carries web_build= (the page's own build), the check's cohort
  all callers   every caller, for the sixth route, the ask read for all callers

A route with fewer than 20 lines that carry a number in elapsed_ms is pending and names its count.
Each percentile is the value at rank ceil(p n) of the n values in ascending order, counting from 1.
A route whose read reaches the 200000-entry limit may be cut short: it is incomplete and prints no
percentiles. A route whose gcloud read fails is not read and prints gcloud's error on its line. The
script prints every route, then exits 2 if it could not measure one of them, and 0 otherwise. A
line without a value for a database column is left out of that column, which names how many lines
it left out; a column with no values prints n/a. A run without exactly two arguments, or with an
unset or empty LOGGING_PROJECT, is refused with exit 2 before any read.
"""
import os
import re
import subprocess
import sys

ROUTES = [
    ("open an ask", "GET", "/api/v1/asks/{id}", True),
    ("answer an ask", "POST", "/api/v1/asks/{id}/answer", True),
    ("read comments", "GET", "/api/v1/issues/{key}/comments", True),
    ("post a comment", "POST", "/api/v1/issues/{key}/comments", True),
    ("Send", "POST", "/api/v1/agents/{session_id}/messages", True),
    ("open an ask, all callers", "GET", "/api/v1/asks/{id}", False),
]
READ_LIMIT = 200000  # gcloud logging read --limit: a read that returns this many entries may have been cut


def read(project, start, end, method, route, web):
    """Every entry gcloud printed for the route in the window, one per line, before any filter, and
    None; or, where the read failed, None and gcloud's error on one line."""
    query = ('resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" '
             f'AND timestamp>="{start}" AND timestamp<"{end}" AND textPayload:"method={method} route={route} "')
    if web:
        query += ' AND textPayload:"web_build="'
    try:
        ran = subprocess.run(["gcloud", "logging", "read", query, f"--project={project}", f"--limit={READ_LIMIT}",
                              "--format=value(textPayload)"], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    except OSError as error:
        return None, f"gcloud could not start: {error}"
    if ran.returncode != 0:
        return None, f"gcloud exited {ran.returncode}: {' '.join(ran.stderr.split()) or 'no error output'}"
    sys.stderr.write(ran.stderr)
    return ran.stdout.splitlines(), None


def num(line, key):
    m = re.search(r"\b" + key + r"=(\d+)", line)
    return int(m.group(1)) if m else None


def q(values, percent):
    """The value at rank ceil(percent/100 × n) of the n values in ascending order, counting from 1: the
    nearest rank that the press record and p90_rank in packages/envoy/scripts/dispatch-acceptance/lib.sh use."""
    values = sorted(values)
    return values[(percent * len(values) + 99) // 100 - 1]


def column(lines, key):
    """KEY p90=VALUE over the lines that carry the key (n/a if none does), and how many lines it left out."""
    values = [value for value in (num(line, key) for line in lines) if value is not None]
    text = f"{key} p90={q(values, 90) if values else 'n/a'}"
    if len(values) < len(lines):
        text += f" ({len(lines) - len(values)} left out)"
    return text


def main(argv) -> int:
    if len(argv) != 2:
        print("usage: LOGGING_PROJECT=<project of the container logs> python3 c-server-production-route-p90.py START END",
              file=sys.stderr)
        return 2
    project = os.environ.get("LOGGING_PROJECT", "")
    if not project:
        print("required environment variable LOGGING_PROJECT is unset or empty", file=sys.stderr)
        return 2
    start, end = argv
    print(f"window {start} to {end} (end exclusive)")
    unmeasured = False
    for label, method, route, web in ROUTES:
        entries, error = read(project, start, end, method, route, web)
        cohort = "web app" if web else "all callers"
        head = f"{label:<26} {cohort:<11} {method} {route}:"
        if error is not None:
            print(f"{head} not read, {error}")
            unmeasured = True
            continue
        if len(entries) >= READ_LIMIT:
            print(f"{head} incomplete, the read reached the {READ_LIMIT}-entry limit")
            unmeasured = True
            continue
        lines, el = [], []
        for line in entries:
            elapsed = num(line, "elapsed_ms")
            if elapsed is not None:
                lines.append(line)
                el.append(elapsed)
        if len(lines) < 20:
            print(f"{head} n={len(lines)}, fewer than 20: pending")
            continue
        print(f"{head} n={len(lines)} p50={q(el, 50)} p90={q(el, 90)} p99={q(el, 99)} | "
              f"{column(lines, 'db_ms')} {column(lines, 'db_wait_ms')} {column(lines, 'db_calls')} | "
              f"over 100 ms: {sum(1 for e in el if e > 100)}")
    return 2 if unmeasured else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
