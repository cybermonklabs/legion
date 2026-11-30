"""Run the frozen queries and store ranked answers without query or item text."""

import gzip
import http.client
import json
import math
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import zlib
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path

from dispatch_read import NoRedirect, ReadOnlyDispatch, SEARCH_QUALITY_VERSION, SEARCH_USER_AGENT

MODES = ("full", "keywords_only")


class RunRefused(ValueError):
    """A run or its input does not have the required shape."""


@dataclass
class SavedRun:
    header: dict
    lines: list[dict]

    @property
    def mode(self):
        return self.header["mode"]


def standing_request(line):
    """Return the last successful request, if any."""
    return next((request for request in reversed(line["requests"]) if request["status"] == 200), None)


def _valid_last_status(status):
    return type(status) is int and (status == 200 or 500 <= status < 600)


def _gzip_rows(path, label):
    try:
        with gzip.open(path, "rt", encoding="utf-8") as stream:
            for number, line in enumerate(stream, 1):
                try:
                    row = json.loads(line)
                except (ValueError, RecursionError):
                    raise RunRefused(f"{label} line {number}: invalid JSON") from None
                if not isinstance(row, dict):
                    raise RunRefused(f"{label} line {number}: expected an object")
                yield row
    except (EOFError, zlib.error, gzip.BadGzipFile, UnicodeError):
        raise RunRefused(f"{label}: invalid gzipped JSON Lines") from None


def write_saved_run(path, header, lines):
    with gzip.open(path, "wt", encoding="utf-8") as stream:
        stream.write(json.dumps({"saved_run": header}) + "\n")
        for line in lines:
            stream.write(json.dumps(line) + "\n")


def read_saved_run(path) -> SavedRun:
    rows = iter(_gzip_rows(path, "saved run"))
    header = next(rows, {}).get("saved_run")
    if not isinstance(header, dict) or header.get("mode") not in MODES or type(header.get("set_version")) is not int:
        raise RunRefused("saved run header: expected a saved_run object with a mode and set_version")
    lines = []
    seen = set()
    invalid_statuses = []
    for number, line in enumerate(rows, 2):
        qid = line.get("id")
        if not isinstance(qid, str) or not qid or qid in seen:
            raise RunRefused(f"saved run line {number}: expected a unique query id")
        requests, results = line.get("requests"), line.get("results")
        if (not isinstance(requests, list) or not 1 <= len(requests) <= 2
                or any(not isinstance(row, dict) or 'status' not in row for row in requests)):
            raise RunRefused(f"saved run query {qid}: expected one or two requests with statuses")
        seen.add(qid)
        last = requests[-1]
        status = last["status"]
        if not _valid_last_status(status):
            if status is None:
                failure = last.get("error") or "transport error (null status)"
            else:
                failure = f"HTTP status {status}"
            invalid_statuses.append(f"saved run query {qid}: last try {failure}")
            continue
        if (not isinstance(results, list) or any(
                not isinstance(row, dict) or not isinstance(row.get("id"), str)
                or not isinstance(row.get("kind"), str) or row.get("rank") != rank
                for rank, row in enumerate(results, 1))):
            raise RunRefused(f"saved run query {qid}: expected results in rank order")
        if results and standing_request(line) is None:
            raise RunRefused(f"saved run query {qid}: results without a 200 answer")
        lines.append(line)
    if invalid_statuses:
        raise RunRefused("\n".join(invalid_statuses))
    return SavedRun(header, lines)


def read_baseline_answers(path) -> dict[str, SavedRun]:
    by_query = {}
    for number, row in enumerate(_gzip_rows(path, "baseline"), 1):
        qid, mode = row.get("id"), row.get("mode")
        if not isinstance(qid, str) or mode not in (*MODES, "full_rerun"):
            raise RunRefused(f"baseline line {number}: expected a query id and mode")
        attempts = by_query.setdefault(qid, {})
        if mode in attempts:
            raise RunRefused(f"baseline query {qid}: duplicate {mode} answer")
        attempts[mode] = row

    runs = {mode: SavedRun({"label": f"baseline-{mode}", "mode": mode, "set_version": 1}, []) for mode in MODES}
    for qid, attempts in by_query.items():
        for mode, run in runs.items():
            first = attempts.get(mode)
            if first is None:
                continue
            rows = [first]
            if mode == "full" and first["status"] != 200 and "full_rerun" in attempts:
                rows.append(attempts["full_rerun"])
            line = {"id": qid, "results": [], "requests": [
                {"at": row["ts"], "status": row["status"], "took_ms": row["took_ms"],
                 "wall_ms": None, "degraded": row["degraded"], "error": None}
                for row in rows
            ]}
            if standing_request(line) is not None:
                for rank, (key, owner) in enumerate(rows[-1]["results"], 1):
                    kind, _, item_id = key.partition(":")
                    line["results"].append({"kind": "document" if kind == "doc" else kind,
                                            "id": item_id, "owner": owner, "rank": rank,
                                            "score": None, "block_id": None})
            run.lines.append(line)
    return runs


def _run_input(path):
    rows = iter(_gzip_rows(path, "set"))
    meta = next(rows, {}).get("meta")
    version = meta.get("version") if isinstance(meta, dict) else None
    if type(version) is not int or version < 1:
        raise RunRefused("set header: expected a positive integer meta.version")
    queries = []
    seen = set()
    for number, row in enumerate(rows, 2):
        qid, text, filters = row.get("id"), row.get("text"), row.get("filters")
        if not isinstance(qid, str) or not qid or qid in seen:
            raise RunRefused(f"set line {number}: expected a unique query id")
        if not isinstance(text, str) or not isinstance(filters, dict):
            raise RunRefused(f"query {qid}: expected text and filters")
        unknown = filters.keys() - {"project"}
        if unknown:
            raise RunRefused(f"query {qid}: unknown filter {', '.join(sorted(unknown))}")
        seen.add(qid)
        queries.append((qid, text, filters))
    return version, queries


def _now():
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


class _SearchDispatch(ReadOnlyDispatch):
    """One GET per call: the runner owns retries so it can record every attempt."""

    def __init__(self, base, token):
        super().__init__(base=base, token=token, user_agent=SEARCH_USER_AGENT)
        self.opener = urllib.request.build_opener(NoRedirect())

    def search(self, parameters):
        path = "/api/v1/search/results?" + urllib.parse.urlencode(parameters)
        request = urllib.request.Request(self.base + path, method="GET", headers={
            "Authorization": "Bearer " + self.token, "User-Agent": self.user_agent,
        })
        at, started = _now(), time.monotonic()
        status, error_name, body = None, None, None
        try:
            with self.opener.open(request, timeout=self.timeout) as answer:
                status = answer.status
                if status == 200:
                    body = json.load(answer)
        except urllib.error.HTTPError as error:
            status, error_name = error.code, f"{type(error).__name__} {error.code}"
            error.close()
        except (OSError, http.client.HTTPException) as error:
            status, error_name = None, type(error).__name__
        except (ValueError, RecursionError):
            raise RunRefused("search answered 200 with invalid JSON") from None
        wall_ms = (time.monotonic() - started) * 1000
        if status == 200 and not isinstance(body, dict):
            raise RunRefused("search answered 200 without an object")
        body = body or {}
        return started, {
            "at": at, "status": status, "took_ms": body.get("took_ms"), "wall_ms": wall_ms,
            "degraded": body.get("degraded"), "error": error_name,
        }, [_result(row, rank) for rank, row in enumerate(body.get("results") or [], 1)]


def _result(row, rank):
    owner = row.get("owner") or {}
    return {"id": str(row["id"]), "kind": row["kind"],
            "owner": owner.get("key") or (owner.get("project") if row["kind"] == "document" else None),
            "rank": rank, "score": row.get("rank"), "block_id": row.get("block_id")}


def run_set(set_path, base_url, bearer_file, mode, pace_s, label, out_path, commit=None, settings=None,
            limit=50, retry_wait_s=10.0):
    if mode not in MODES:
        raise RunRefused(f"mode: expected one of {', '.join(MODES)}")
    if not all(math.isfinite(wait) and wait >= 0 for wait in (pace_s, retry_wait_s)):
        raise RunRefused("pace and retry wait must be finite nonnegative seconds")
    if type(limit) is not int or not 1 <= limit <= 50:
        raise RunRefused("limit must be an integer from 1 to 50")
    if settings is not None and not isinstance(settings, dict):
        raise RunRefused("settings: expected a JSON object")
    version, queries = _run_input(set_path)
    token = Path(bearer_file).read_text(encoding="utf-8").strip()
    if not token:
        raise RunRefused("bearer file is empty")
    if not base_url:
        raise RunRefused("base URL is empty")
    dispatch = _SearchDispatch(base_url, token)
    header = {"label": label, "set_version": version, "mode": mode,
              "program_version": SEARCH_QUALITY_VERSION, "started_at": _now(),
              "limit": limit, "pace_s": float(pace_s)}
    if commit is not None:
        header["commit"] = commit
    if settings is not None:
        header["settings"] = settings
    lines = []
    last_start = None
    for qid, text, filters in queries:
        parameters = {"q": text, "limit": limit}
        if filters.get("project") is not None:
            parameters["project"] = filters["project"]
        if mode == "keywords_only":
            parameters["keywords_only"] = "true"
        requests = []
        for attempt in range(2):
            # Searches start at least pace_s apart; a retry also waits retry_wait_s after the
            # failed request ended, so a request that ran into the server's own bound is not
            # sent again at once.
            ready = last_start + pace_s if last_start is not None else 0.0
            if attempt:
                ready = max(ready, last_end + retry_wait_s)
            remaining = ready - time.monotonic()
            if remaining > 0:
                time.sleep(remaining)
            last_start, request, results = dispatch.search(parameters)
            last_end = last_start + request["wall_ms"] / 1000
            requests.append(request)
            if request["status"] == 200:
                break
        status = request["status"]
        if not _valid_last_status(status):
            failure = request["error"] or f"HTTP status {status}"
            raise RunRefused(f"query {qid}: last try {failure}")
        lines.append({"id": qid, "requests": requests, "results": results})
        if len(lines) % 25 == 0 or len(lines) == len(queries):
            # A production run lasts hours and writes its file only at the end: say how far it is,
            # with counts alone, since a query's text must not reach a log.
            unanswered = sum(line["requests"][-1]["status"] != 200 for line in lines)
            print(f"{label}: {len(lines)} of {len(queries)} queries, {unanswered} with no 200 answer",
                  file=sys.stderr, flush=True)
    header["ended_at"] = _now()
    write_saved_run(out_path, header, lines)
    return SavedRun(header, lines)
