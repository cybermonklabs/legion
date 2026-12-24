#!/usr/bin/env python3
"""Read the keyword step's times of one copy-run build's searches from the copy's search_records.

Every search of the present that a build answers stores a search record with its steps, the
keyword read among them (step `bm25_read`, with its `path` and `us`), as production's records do;
INFRA-7302's A26 reads the same step from production's records. The copy run serves its builds one
after another on one database and clears server_processes after each, so while this script runs,
the build it runs under is the one row of server_processes with its commit, and the records since
that row's started_at are this build's. With --before-label, the records before it are read too,
under that label: run as the second build, those are the first build's alone.

It prints one JSON object per line and no item text: the window, then for each mode (full or
keywords_only) the step's p50, p95, p99 and maximum in ms, nearest rank (percentile_disc), by route
and kind list, by route alone, by the read's path (narrow or wide) and over the mode. Records that
read around an index still being built (a `search_indexes` step) are counted apart and left out of
the times, as A26 leaves them out.

What this measures: the queries the copy run sent, one at a time at the scorer's pace, on an idle
copy. It does not show production's query mix, concurrency or writes.

Exit status: 0 when this build's window holds keyword reads, 1 when it holds none, 2 when the
window cannot be read.
"""

import argparse
import http.client
import json
import os
import re
import shutil
import sys
import time
from pathlib import Path
from urllib.parse import urlsplit

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))
import pg  # noqa: E402  scripts/search-measure/pg.py of the build's own tree

# A search's record is stored after its answer, up to 30 seconds later (quality_candidates.py
# waits the same before it reads a day), so the last searches of this build need that long.
SETTLE_SECONDS = 35
# The copy run's PostgreSQL 18 (copy_run_job.py PG_BIN), for an image whose PATH holds no psql.
PG_BIN = "/usr/lib/postgresql/18/bin"
SHA = re.compile(r"[0-9a-f]{40}")


class Refused(Exception):
    pass


def served_commit(url):
    parts = urlsplit(url or "")
    if parts.scheme != "http" or parts.hostname is None or parts.port is None:
        raise Refused(f"expected the copy run's loopback server URL, http://host:port, got {url!r}")
    connection = http.client.HTTPConnection(parts.hostname, parts.port, timeout=30)
    try:
        connection.request("GET", "/healthz")
        with connection.getresponse() as response:
            status, body = response.status, response.read()
    except (OSError, http.client.HTTPException) as exc:
        raise Refused(f"/healthz answered no response ({type(exc).__name__})") from None
    finally:
        connection.close()
    try:
        commit = json.loads(body).get("commit") if status == 200 else None
    except (ValueError, AttributeError):
        commit = None
    if not isinstance(commit, str) or not SHA.fullmatch(commit):
        raise Refused(f"/healthz named no commit SHA (HTTP {status})")
    return commit


def server_started_at(dsn, commit):
    found = pg.rows(dsn, "select min(started_at)::text as at, count(*) as processes "
                         f"from public.server_processes where commit = '{commit}'")
    if not found or found[0]["at"] is None:
        raise Refused(f"server_processes holds no process of {commit}: this build's window has no start")
    return found[0]["at"]


def window_counts(dsn, window):
    return pg.rows(dsn, f"""select count(*) as records,
       count(*) filter (where exists (select from jsonb_array_elements(r.steps) x(step)
                                      where x.step->>'name' = 'bm25_read')) as with_bm25_read
  from public.search_records r where {window}""")[0]


def step_times(dsn, window):
    return pg.rows(dsn, f"""with r as (
  select r.keywords_only, r.source,
         coalesce((select string_agg(k, ',' order by k) from jsonb_array_elements_text(r.filters->'kinds') k),
                  'no kind filter') as kinds,
         coalesce(b.step->>'path', 'none') as path, (b.step->>'us')::bigint as us, b.step->>'outcome' as outcome,
         exists (select from jsonb_array_elements(r.steps) y(step) where y.step->>'name' = 'search_indexes')
           as around_index
    from public.search_records r
    join lateral (select x.step from jsonb_array_elements(r.steps) x(step)
                   where x.step->>'name' = 'bm25_read' limit 1) b on true
   where {window})
select case when keywords_only then 'keywords_only' else 'full' end as mode,
       case when grouping(source) = 1 then 'all' else source end as route,
       case when grouping(kinds) = 1 then 'all' else kinds end as kinds,
       case when grouping(path) = 1 then 'all' else path end as path,
       count(*) filter (where not around_index) as n,
       count(*) filter (where around_index) as around_index,
       count(*) filter (where not around_index and outcome <> 'ok') as not_ok,
       percentile_disc(0.5) within group (order by us) filter (where not around_index) as p50_us,
       percentile_disc(0.95) within group (order by us) filter (where not around_index) as p95_us,
       percentile_disc(0.99) within group (order by us) filter (where not around_index) as p99_us,
       max(us) filter (where not around_index) as max_us
  from r
 group by grouping sets ((keywords_only, source, kinds), (keywords_only, source), (keywords_only, path), (keywords_only))
 order by 1, grouping(source), 2, grouping(kinds), 3, 4""")


def ms(us):
    return None if us is None else round(us / 1000.0, 1)


def emit(row):
    print(json.dumps(row, sort_keys=True), flush=True)


def report(dsn, label, commit, window, started_at):
    counts = window_counts(dsn, window)
    emit({"kind": "window", "label": label, "commit": commit, "server_started_at": started_at, **counts})
    measured = 0
    for row in step_times(dsn, window):
        emit({"kind": "steps", "label": label, "mode": row["mode"], "route": row["route"], "kinds": row["kinds"],
              "path": row["path"], "n": row["n"], "around_index": row["around_index"], "not_ok": row["not_ok"],
              "p50_ms": ms(row["p50_us"]), "p95_ms": ms(row["p95_us"]), "p99_ms": ms(row["p99_us"]),
              "max_ms": ms(row["max_us"])})
        if row["route"] == row["kinds"] == row["path"] == "all":
            measured += row["n"]
    return measured


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--url", default=os.environ.get("COPY_RUN_URL"),
                        help="the server's URL; the copy run sets COPY_RUN_URL")
    parser.add_argument("--database-url", default=os.environ.get("DATABASE_URL"),
                        help="the copy's database; the copy run sets DATABASE_URL")
    parser.add_argument("--before-label",
                        help="also read the records before this build's server started, under this label")
    parser.add_argument("--settle", type=float, default=SETTLE_SECONDS,
                        help="seconds to wait for the last searches' records to be stored")
    args = parser.parse_args(argv)
    try:
        if not args.database_url:
            raise Refused("no database URL: pass --database-url or set DATABASE_URL")
        if args.settle < 0:
            raise Refused("--settle must not be negative")
        if shutil.which("psql") is None and Path(PG_BIN, "psql").exists():
            os.environ["PATH"] = os.pathsep.join((PG_BIN, os.environ.get("PATH", os.defpath)))
        commit = served_commit(args.url)
        started_at = server_started_at(args.database_url, commit)
        time.sleep(args.settle)
        start = f"(select min(started_at) from public.server_processes where commit = '{commit}')"
        if args.before_label:
            report(args.database_url, args.before_label, None, f"r.searched_at < {start}", None)
        measured = report(args.database_url, "own", commit, f"r.searched_at >= {start}", started_at)
    except (Refused, SystemExit) as exc:
        emit({"kind": "refused", "reason": str(exc)})
        return 2
    return 0 if measured else 1


if __name__ == "__main__":
    sys.exit(main())
