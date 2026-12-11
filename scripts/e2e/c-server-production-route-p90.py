"""c-server-production's read of Dispatch's request log.

Usage: python3 route_p90.py START END   (RFC 3339, END exclusive; a full UTC day is the check's unit)

For each of the six routes it reads the production request log in Cloud Logging, as the pod
(gcloud logging read, the project LOGGING_PROJECT names, namespace dispatch, container envoy-dispatch),
and prints the count, the 50th, 90th and 99th percentile of the handler's server time
(elapsed_ms), and the database time, connection wait and calls at the 90th percentile.

  web app   a request whose log line carries web_build= (the page's own build), the check's cohort
  all       every caller, for the sixth route, the ask read for all callers

A route with fewer than 20 web-app requests in the window is pending and names its count.
"""
import os
import re
import subprocess
import sys

START, END = sys.argv[1], sys.argv[2]
PROJECT = os.environ["LOGGING_PROJECT"]
ROUTES = [
    ("open an ask", "GET", "/api/v1/asks/{id}", True),
    ("answer an ask", "POST", "/api/v1/asks/{id}/answer", True),
    ("read comments", "GET", "/api/v1/issues/{key}/comments", True),
    ("post a comment", "POST", "/api/v1/issues/{key}/comments", True),
    ("Send", "POST", "/api/v1/agents/{session_id}/messages", True),
    ("open an ask, all callers", "GET", "/api/v1/asks/{id}", False),
]


def read(method, route, web):
    query = ('resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" '
             'AND timestamp>="%s" AND timestamp<"%s" AND textPayload:"method=%s route=%s "' % (START, END, method, route))
    if web:
        query += ' AND textPayload:"web_build="'
    out = subprocess.run(["gcloud", "logging", "read", query, "--project=%s" % PROJECT, "--limit=200000",
                          "--format=value(textPayload)"], check=True, capture_output=True, text=True).stdout
    return [line for line in out.splitlines() if "elapsed_ms=" in line]


def num(line, key):
    m = re.search(r"\b" + key + r"=(\d+)", line)
    return int(m.group(1)) if m else 0


def q(values, p):
    values = sorted(values)
    return values[min(len(values) - 1, int(round(p * (len(values) - 1))))]


print("window %s to %s (end exclusive)" % (START, END))
for label, method, route, web in ROUTES:
    lines = read(method, route, web)
    cohort = "web app" if web else "all callers"
    if len(lines) < 20:
        print("%-26s %-11s %s %s: n=%d, fewer than 20: pending" % (label, cohort, method, route, len(lines)))
        continue
    el = [num(l, "elapsed_ms") for l in lines]
    print("%-26s %-11s %s %s: n=%d p50=%d p90=%d p99=%d | db_ms p90=%d db_wait_ms p90=%d db_calls p90=%d | over 100 ms: %d" % (
        label, cohort, method, route, len(lines), q(el, .5), q(el, .9), q(el, .99),
        q([num(l, "db_ms") for l in lines], .9), q([num(l, "db_wait_ms") for l in lines], .9),
        q([num(l, "db_calls") for l in lines], .9), sum(1 for e in el if e > 100)))
