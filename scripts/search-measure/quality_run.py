"""Run the frozen queries and store ranked answers without query or item text."""

import gzip
import http.client
import io
import json
import math
import os
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import zlib
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path

from dispatch_read import (NoRedirect, ProxyConnection, ReadOnlyDispatch, SEARCH_QUALITY_VERSION, SEARCH_USER_AGENT,
                           proxy_socket_for)
from quality_set import HALF_CHOICES, REFERENCE_SET_ISSUE, jsonl_object_lines, read_set, select_half

MODES = ("full", "keywords_only")
# Each filter a set query may carry, as a person's search record holds it (searchRecordFiltersOf,
# through quality_candidates.py), and the /api/v1/search/results parameter that replays it:
# project and number_project as the route reads them (search), status, author, and since as
# updated_since (parseSearchFilters), kinds as one kind parameter each (parseSearchKinds), and as_of,
# the cut (asOfGate). A record's until and several projects (projects, project_count) have no
# /api/v1 form - the route takes one project and no end of a window - so a query that carries one
# is refused rather than run as a different search than the person made.
REPLAYED_FILTERS = {"project": "project", "number_project": "number_project", "status": "status",
                    "author": "author", "since": "updated_since", "kinds": "kind", "as_of": "as_of"}
# The route's kind vocabulary (searchIndexedKinds) and project key (contracts.ProjectKeyPattern).
SEARCH_KINDS = ("issue", "document", "comment", "ask", "message")
PROJECT_KEY = re.compile(r"[A-Z][A-Z0-9]{1,9}")
# RFC 3339 as Go's time.RFC3339 parses it: an upper-case T, seconds, an optional fraction, and Z or
# a numeric offset with a colon. datetime.fromisoformat alone also takes forms Go refuses.
RFC3339 = re.compile(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?(Z|[+-]\d\d:\d\d)")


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
            yield from jsonl_object_lines(stream, label, RunRefused)
    except (EOFError, zlib.error, gzip.BadGzipFile, UnicodeError):
        raise RunRefused(f"{label}: invalid gzipped JSON Lines") from None


def write_saved_run(path, header, lines):
    with gzip.open(path, "wt", encoding="utf-8") as stream:
        stream.write(json.dumps({"saved_run": header}) + "\n")
        for line in lines:
            stream.write(json.dumps(line) + "\n")


def read_saved_run(path, *, query_set=None) -> SavedRun:
    rows = _gzip_rows(path, "saved run")
    header = next(rows, (0, {}))[1].get("saved_run")
    if not isinstance(header, dict) or header.get("mode") not in MODES or type(header.get("set_version")) is not int:
        raise RunRefused("saved run header: expected a saved_run object with a mode and set_version")
    lines = []
    seen = set()
    invalid_statuses = []
    for number, line in rows:
        qid = line.get("id")
        if not isinstance(qid, str) or not qid or qid in seen:
            raise RunRefused(f"saved run line {number}: expected a unique query id")
        seen.add(qid)
        if query_set is not None and not query_set.keeps_query(qid):
            continue
        requests, results = line.get("requests"), line.get("results")
        if (not isinstance(requests, list) or not 1 <= len(requests) <= 2
                or any(not isinstance(row, dict) or 'status' not in row for row in requests)):
            raise RunRefused(f"saved run query {qid}: expected one or two requests with statuses")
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


def baseline_label(mode):
    return f"baseline-{mode}"


def read_baseline_answers(path, *, query_set=None) -> dict[str, SavedRun]:
    return _read_baseline(path, query_set=query_set)


def read_baseline_data(data, *, query_set=None):
    """Read the baseline directly from a downloaded artifact."""
    return _read_baseline(io.BytesIO(data), query_set=query_set)


def _read_baseline(path, *, query_set=None):
    by_query = {}
    for number, row in _gzip_rows(path, "baseline"):
        qid = row.get("id")
        if not isinstance(qid, str) or not qid:
            raise RunRefused(f"baseline line {number}: expected a query id and mode")
        if query_set is not None and not query_set.keeps_query(qid):
            continue
        mode = row.get("mode")
        if mode not in (*MODES, "full_rerun"):
            raise RunRefused(f"baseline line {number}: expected a query id and mode")
        if (not {"ts", "status", "took_ms", "degraded"} <= row.keys()
                or (row["status"] is not None and type(row["status"]) is not int)):
            raise RunRefused(f"baseline query {qid} ({mode}): invalid answer")
        attempts = by_query.setdefault(qid, {})
        if mode in attempts:
            raise RunRefused(f"baseline query {qid}: duplicate {mode} answer")
        attempts[mode] = row

    runs = {mode: SavedRun({"label": baseline_label(mode), "mode": mode, "set_version": 1}, []) for mode in MODES}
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
                hits = rows[-1].get("results")
                if not isinstance(hits, list) or any(
                        not isinstance(hit, list) or len(hit) != 2 or not isinstance(hit[0], str)
                        or (hit[1] is not None and not isinstance(hit[1], str)) for hit in hits):
                    raise RunRefused(f"baseline query {qid} ({mode}): invalid results")
                for rank, (key, owner) in enumerate(hits, 1):
                    kind, _, item_id = key.partition(":")
                    line["results"].append({"kind": "document" if kind == "doc" else kind,
                                            "id": item_id, "owner": owner, "rank": rank,
                                            "score": None, "block_id": None})
            run.lines.append(line)
    return runs


def check_search_query(qid, text, filters):
    if not qid:
        raise RunRefused("set: query id is empty")
    if not isinstance(text, str) or not isinstance(filters, dict):
        raise RunRefused(f"query {qid}: expected text and filters")
    unknown = filters.keys() - REPLAYED_FILTERS.keys()
    if unknown:
        raise RunRefused(f"query {qid}: unknown filter {', '.join(sorted(unknown))}")
    # A null filter names nothing, as a record's null project does. Any other value is one the route
    # takes, since a value it refuses answers 400 and stops the run part way.
    named = {name: value for name, value in filters.items() if value is not None}
    for name, value in named.items():
        if name == "kinds":
            if not (isinstance(value, list) and value
                    and all(isinstance(kind, str) and kind in SEARCH_KINDS for kind in value)):
                raise RunRefused(f"query {qid}: expected the kinds filter as a list of {', '.join(SEARCH_KINDS)}")
        elif not isinstance(value, str):
            raise RunRefused(f"query {qid}: expected a {name} string")
        elif name in ("project", "number_project") and not PROJECT_KEY.fullmatch(value):
            raise RunRefused(f"query {qid}: the {name} filter must be a project key")
        elif name in ("since", "as_of") and not _rfc3339(value):
            raise RunRefused(f"query {qid}: the {name} filter must be an RFC 3339 time")
    try:
        text.encode("utf-8")
        for value in named.values():
            for part in value if isinstance(value, list) else [value]:
                part.encode("utf-8")
    except UnicodeError as error:
        raise RunRefused(f"query {qid}: cannot encode search parameters as UTF-8") from error


def _rfc3339(value):
    match = RFC3339.fullmatch(value)
    if match is None:
        return False
    moment, fraction, offset = match.groups()
    try:
        # fromisoformat reads at most microseconds; the route keeps nanoseconds, so only the range of
        # each field is checked here.
        datetime.fromisoformat(moment + (fraction or "")[:7] + ("+00:00" if offset == "Z" else offset))
    except ValueError:
        return False
    return True


def _run_input(path, *, half="all", set_issue=REFERENCE_SET_ISSUE):
    if half not in HALF_CHOICES:
        raise RunRefused("half: expected all or tuning")
    data = Path(path).read_bytes()
    rows = iter(_gzip_rows(io.BytesIO(data), "set"))
    meta = next(rows, (0, {}))[1].get("meta")
    version = meta.get("version") if isinstance(meta, dict) else None
    if type(version) is not int or version < 1:
        raise RunRefused("set header: expected a positive integer meta.version")
    canonical = any(name in meta for name in ("judge_model", "judge_prompt", "grades", "held_out_rule", "class_rule",
                                             "frozen_at", "based_on"))
    if not canonical:
        rows = list(rows)
        canonical = any(any(name in row for name in ("held_out", "part", "class", "context")) for _, row in rows)
    if canonical:
        query_set = select_half(read_set(data, set_issue), half)
        queries = [(query.id, query.text, query.filters) for query in query_set.queries]
        for qid, text, filters in queries:
            check_search_query(qid, text, filters)
        return query_set.version, queries
    if half != "all":
        raise RunRefused("half tuning requires a canonical set with authoritative held_out selection")
    # Copy-runner inputs intentionally carry only meta.version and query id/text/filters.
    queries = []
    seen = set()
    for number, row in rows:
        qid, text, filters = row.get("id"), row.get("text"), row.get("filters")
        if not isinstance(qid, str) or not qid or qid in seen:
            raise RunRefused(f"set line {number}: expected a unique query id")
        check_search_query(qid, text, filters)
        seen.add(qid)
        queries.append((qid, text, filters))
    return version, queries


def _now():
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


class _SearchDispatch(ReadOnlyDispatch):
    """One GET per call: the runner owns retries so it can record every attempt.

    With no token it reads DISPATCH_URL through `dispatch proxy` (ReadOnlyDispatch), which adds
    the session's broker token, so the request names no bearer."""

    def __init__(self, base, token):
        super().__init__(base=base, token=token, user_agent=SEARCH_USER_AGENT)
        self.opener = urllib.request.build_opener(NoRedirect())

    def _answer(self, path):
        """The status and the parsed body of a 200, else the error name, as one GET answered."""
        if self.proxy_socket:
            # The proxy follows no redirect; any answer outside 2xx is named as urllib's opener
            # names it on the bearer route, so both routes record an attempt alike.
            connection = ProxyConnection(self.proxy_socket, self.timeout)
            try:
                connection.request("GET", path, headers={"User-Agent": self.user_agent})
                answer = connection.getresponse()
                status = answer.status
                if status == 200:
                    return status, json.load(answer), None
                answer.read()
            finally:
                connection.close()
            return status, None, None if 200 <= status < 300 else f"HTTPError {status}"
        request = urllib.request.Request(self.base + path, method="GET", headers={
            "Authorization": "Bearer " + self.token, "User-Agent": self.user_agent,
        })
        try:
            with self.opener.open(request, timeout=self.timeout) as answer:
                return answer.status, json.load(answer) if answer.status == 200 else None, None
        except urllib.error.HTTPError as error:
            error.close()
            return error.code, None, f"{type(error).__name__} {error.code}"

    def search(self, parameters, *, result_hook=None):
        # doseq: a list filter (kinds) goes as one parameter per value, as the route reads kind.
        path = "/api/v1/search/results?" + urllib.parse.urlencode(parameters, doseq=True)
        at, started = _now(), time.monotonic()
        try:
            status, body, error_name = self._answer(path)
        except (OSError, http.client.HTTPException) as error:
            status, body, error_name = None, None, type(error).__name__
        except (ValueError, RecursionError):
            raise RunRefused("search answered 200 with invalid JSON") from None
        wall_ms = (time.monotonic() - started) * 1000
        if status == 200 and not isinstance(body, dict):
            raise RunRefused("search answered 200 without an object")
        body = body or {}
        results = body.get("results") or []
        candidate_receipt = None
        if status == 200 and result_hook is not None and not parameters.get("keywords_only") and results:
            results, candidate_receipt = result_hook(parameters["q"], parameters.get("project"), results)
        receipt = {
            "at": at, "status": status, "took_ms": body.get("took_ms"), "wall_ms": wall_ms,
            "degraded": body.get("degraded"), "error": error_name,
        }
        if candidate_receipt is not None:
            receipt["candidate"] = candidate_receipt
        return started, receipt, [_result(row, rank) for rank, row in enumerate(results, 1)]


def _result(row, rank):
    owner = row.get("owner") or {}
    return {"id": str(row["id"]), "kind": row["kind"],
            "owner": owner.get("key") or (owner.get("project") if row["kind"] == "document" else None),
            "rank": rank, "score": row.get("rank"), "block_id": row.get("block_id")}


def valid_server_url(url: str) -> bool:
    try:
        parts = urllib.parse.urlsplit(url)
        return (parts.scheme in ("http", "https") and bool(parts.hostname)
                and parts.username is None and parts.password is None
                and "?" not in url and "#" not in url
                and (parts.port is None or parts.port > 0)
                and all("!" <= character <= "~" for character in url))
    except ValueError:
        return False


def check_search_url(url, label):
    if not valid_server_url(url):
        raise RunRefused(f"{label}: expected an HTTP(S) server URL")


def read_search_token(path, label):
    try:
        token = Path(path).read_text(encoding="utf-8").strip()
    except (OSError, UnicodeError) as error:
        raise RunRefused(f"{label}: cannot read bearer file {path}") from error
    if not token:
        raise RunRefused(f"{label}: bearer file is empty")
    if not all("!" <= character <= "~" for character in token):
        raise RunRefused(f"{label}: invalid bearer file contents")
    return token


def _check_output(path):
    path = Path(path).resolve()
    if not path.parent.is_dir():
        raise RunRefused(f"--out: parent directory does not exist: {path.parent}")
    if path.exists() and (not path.is_file() or not os.access(path, os.W_OK)):
        raise RunRefused(f"--out: not a writable file: {path}")
    if not path.exists() and not os.access(path.parent, os.W_OK | os.X_OK):
        raise RunRefused(f"--out: cannot write to {path.parent}")


def run_set(set_path, base_url, bearer_file, mode, pace_s, label, out_path, commit=None, settings=None,
            limit=50, retry_wait_s=10.0, *, half="all", set_issue=REFERENCE_SET_ISSUE, result_hook=None):
    if mode not in MODES:
        raise RunRefused(f"mode: expected one of {', '.join(MODES)}")
    if not all(math.isfinite(wait) and wait >= 0 for wait in (pace_s, retry_wait_s)):
        raise RunRefused("pace and retry wait must be finite nonnegative seconds")
    if type(limit) is not int or not 1 <= limit <= 50:
        raise RunRefused("limit must be an integer from 1 to 50")
    if settings is not None and not isinstance(settings, dict):
        raise RunRefused("settings: expected a JSON object")
    check_search_url(base_url, "--url")
    # With no bearer file, the run reads DISPATCH_URL through `dispatch proxy`, which adds the
    # session's broker token; it never falls back to a token from the environment.
    if bearer_file is not None:
        token = read_search_token(bearer_file, "--bearer-file")
    elif proxy_socket_for(base_url):
        token = None
    else:
        raise RunRefused("--bearer-file: required unless --url is DISPATCH_URL under `dispatch proxy` "
                         "(DISPATCH_PROXY_SOCKET)")
    _check_output(out_path)
    version, queries = _run_input(set_path, half=half, set_issue=set_issue)
    dispatch = _SearchDispatch(base_url, token)
    header = {"label": label, "set_version": version, "mode": mode,
              "program_version": SEARCH_QUALITY_VERSION, "started_at": _now(),
              "limit": limit, "pace_s": float(pace_s)}
    if half != "all":
        header["half"] = half
    if commit is not None:
        header["commit"] = commit
    if settings is not None:
        header["settings"] = settings
    lines = []
    last_start = None
    for qid, text, filters in queries:
        parameters = {"q": text, "limit": limit}
        for name, parameter in REPLAYED_FILTERS.items():
            if filters.get(name) is not None:
                parameters[parameter] = filters[name]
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
            try:
                last_start, request, results = dispatch.search(parameters, result_hook=result_hook)
            except RunRefused as error:
                raise RunRefused(f"query {qid}: {error}") from None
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
