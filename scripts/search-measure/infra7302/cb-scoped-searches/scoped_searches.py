#!/usr/bin/env python3
"""Time cb-scoped-searches' five searches against one Dispatch server of a copy run.

Each search is sent as `dispatch search` sends it: a request carrying a kind goes to
GET /api/v1/search/results, any other to GET /api/v1/search, in the full search (no
keywords_only). It is sent as a reader of the search's project, by the trusted identity header
the copy run's server reads (DISPATCH_IDENTITY=header:X-Dispatch-User), with no bearer: the Job's
bearer is the server's own credential, and the check asks for a reader's answer. Each search runs
once warm and then 20 times, one request at a time. A run passes when it answers HTTP 200 (its
matches or an empty result); a search passes when all 20 runs pass, their nearest-rank p95 is at
most 1,000 ms and none takes more than 2,500 ms, each timed by this client from sending the
request to reading the whole answer. The output is one JSON object per line and holds no item
text: counts, times, statuses and codes only, so the copy run may frame it (snippet_safe).

Exit status: 0 when all five searches pass, 1 when any fails, 2 when the run cannot be made.
"""

import argparse
import http.client
import json
import math
import os
import sys
import time
from fractions import Fraction
from urllib.parse import urlencode, urlsplit

RUNS = 20
P95_LIMIT_MS = 1000.0
MAX_LIMIT_MS = 2500.0
REQUEST_TIMEOUT_S = 30.0

SEARCHES = (
    {"label": "S1", "project": "INFRA", "kind": "issue", "limit": 1, "query": '"ztxbnqdrpcykwhvf"',
     "command": "dispatch search --project INFRA --kind issue --limit 1 --query '\"ztxbnqdrpcykwhvf\"'"},
    {"label": "S2", "project": "INFRA", "kind": "issue", "limit": 1, "query": '"zzqvpqoxstewmvtc 7c9556d9"',
     "command": "dispatch search --project INFRA --kind issue --limit 1 --query '\"zzqvpqoxstewmvtc 7c9556d9\"'"},
    {"label": "S3", "project": "LINUX", "kind": None, "limit": 5, "query": "4918f46b",
     "command": "dispatch search --project LINUX --query '4918f46b' --limit 5"},
    {"label": "S4", "project": "LINUX", "kind": None, "limit": 5, "query": "ReaderFrame printk",
     "command": "dispatch search --project LINUX --query 'ReaderFrame printk' --limit 5"},
    {"label": "S5", "project": "INFRA", "kind": None, "limit": 5, "query": "search",
     "command": "dispatch search --project INFRA --query 'search' --limit 5"},
)

# A keyword-only read of a common word in each project, before the timed runs: a reader whose
# probe answers no row reads none of the project, and its timings would measure an empty search.
PROBE_QUERY = "issue"


class Refused(Exception):
    pass


def percentile(values, fraction):
    """Nearest-rank percentile of sorted values, the rule of scripts/search-measure/analyze.py."""
    rank = math.ceil(Fraction(str(fraction)) * len(values))
    return values[max(0, min(len(values) - 1, rank - 1))]


def request_path(search, *, keywords_only=False):
    params = [("q", search["query"]), ("project", search["project"])]
    if search["kind"] is not None:
        params.append(("kind", search["kind"]))
    params.append(("limit", str(search["limit"])))
    if keywords_only:
        params.append(("keywords_only", "true"))
    route = "/api/v1/search/results" if search["kind"] is not None or keywords_only else "/api/v1/search"
    return route + "?" + urlencode(params)


class Server:
    def __init__(self, url, reader):
        parts = urlsplit(url)
        if parts.scheme != "http" or parts.hostname is None or parts.port is None:
            raise Refused(f"expected the copy run's loopback server URL, http://host:port, got {url!r}")
        self.host, self.port, self.reader = parts.hostname, parts.port, reader

    def get(self, path, *, as_reader=True):
        headers = {"Accept": "application/json"}
        if as_reader:
            headers["X-Dispatch-User"] = self.reader
        connection = http.client.HTTPConnection(self.host, self.port, timeout=REQUEST_TIMEOUT_S)
        started = time.monotonic()
        try:
            connection.request("GET", path, headers=headers)
            with connection.getresponse() as response:
                status, body = response.status, response.read()
            error = None
        except (OSError, http.client.HTTPException) as exc:
            status, body, error = None, b"", type(exc).__name__
        finally:
            connection.close()
        return status, body, error, (time.monotonic() - started) * 1000.0


def answer_fields(status, body, error):
    try:
        decoded = json.loads(body) if body else None
    except ValueError:
        decoded = None
    answer = decoded if isinstance(decoded, dict) else {}
    code = answer.get("code") if isinstance(answer.get("code"), str) else None
    if code is None and b"SEARCH_TIMEOUT" in body:
        code = "SEARCH_TIMEOUT"
    results = answer.get("results")
    return {
        "status": status,
        "code": code,
        "transport_error": error,
        "took_ms": answer.get("took_ms"),
        "results": len(results) if isinstance(results, list) else None,
        "total": answer.get("total"),
        "degraded": answer.get("degraded"),
    }


def emit(row):
    print(json.dumps(row, sort_keys=True), flush=True)


def served_commit(server):
    status, body, error, _ = server.get("/healthz", as_reader=False)
    try:
        commit = json.loads(body).get("commit") if status == 200 else None
    except (ValueError, AttributeError):
        commit = None
    if not isinstance(commit, str):
        raise Refused(f"/healthz named no commit (HTTP {status}, {error or 'no transport error'})")
    return commit


def probe_reader(server, project):
    probe = {"project": project, "kind": None, "limit": 1, "query": PROBE_QUERY}
    status, body, error, _ = server.get(request_path(probe, keywords_only=True))
    fields = answer_fields(status, body, error)
    emit({"kind": "reader_probe", "project": project, "reader": server.reader, **fields})
    if status != 200 or not fields["results"]:
        raise Refused(f"reader {server.reader} read no {project} row with a keyword-only search of "
                      f"{PROBE_QUERY!r} (HTTP {status}, code {fields['code']}); the timings would not be a reader's")


def time_search(server, search):
    path = request_path(search)
    runs = []
    for index in range(RUNS + 1):
        status, body, error, wall_ms = server.get(path)
        row = {"kind": "run", "search": search["label"], "run": index, "warm": index == 0,
               "wall_ms": round(wall_ms, 1), **answer_fields(status, body, error)}
        emit(row)
        if index:
            runs.append(row)
    walls = sorted(row["wall_ms"] for row in runs)
    failed = [row["run"] for row in runs if row["status"] != 200]
    timeouts = [row["run"] for row in runs if row["code"] == "SEARCH_TIMEOUT"]
    p50, p95, peak = percentile(walls, "0.5"), percentile(walls, "0.95"), walls[-1]
    misses = []
    if failed:
        misses.append(f"runs {failed} did not answer HTTP 200")
    if timeouts:
        misses.append(f"runs {timeouts} answered SEARCH_TIMEOUT")
    if p95 > P95_LIMIT_MS:
        misses.append(f"p95 {p95} ms is over {P95_LIMIT_MS:.0f} ms")
    if peak > MAX_LIMIT_MS:
        misses.append(f"maximum {peak} ms is over {MAX_LIMIT_MS:.0f} ms")
    summary = {"kind": "search", "search": search["label"], "command": search["command"], "path": path,
               "runs": len(runs), "p50_ms": p50, "p95_ms": p95, "max_ms": peak,
               "took_ms_max": max((row["took_ms"] for row in runs if isinstance(row["took_ms"], (int, float))),
                                  default=None),
               "verdict": "fail" if misses else "pass", "misses": misses}
    emit(summary)
    return not misses


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--url", default=os.environ.get("COPY_RUN_URL"),
                        help="the server's URL; the copy run sets COPY_RUN_URL")
    parser.add_argument("--reader", required=True,
                        help="the login the X-Dispatch-User header names, a reader of INFRA and LINUX")
    args = parser.parse_args(argv)
    try:
        if not args.url:
            raise Refused("no server URL: pass --url or set COPY_RUN_URL")
        server = Server(args.url, args.reader)
        emit({"kind": "build", "commit": served_commit(server), "reader": args.reader,
              "runs_per_search": RUNS, "p95_limit_ms": P95_LIMIT_MS, "max_limit_ms": MAX_LIMIT_MS})
        for project in sorted({search["project"] for search in SEARCHES}):
            probe_reader(server, project)
    except Refused as exc:
        emit({"kind": "refused", "reason": str(exc)})
        return 2
    passed = [time_search(server, search) for search in SEARCHES]
    verdict = "pass" if all(passed) else "fail"
    emit({"kind": "verdict", "verdict": verdict, "searches": len(SEARCHES), "passed": sum(passed)})
    return 0 if verdict == "pass" else 1


if __name__ == "__main__":
    sys.exit(main())
