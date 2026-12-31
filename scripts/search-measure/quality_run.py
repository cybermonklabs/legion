"""Run the frozen queries and store ranked answers without query or item text."""

import gzip
import hashlib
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
from collections import Counter
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from pathlib import Path

from dispatch_read import (AnswerMalformed, DispatchRefused, DispatchUnanswered, NoRedirect, ReadOnlyDispatch,
                           SEARCH_QUALITY_VERSION, SEARCH_USER_AGENT, _ProxyConnection, page_of, program_wrong, refusal_of)
from quality_output import (OutputRefused, PublicOutput, choice, commit as checked_commit, fields, message, phrase,
                            token as public_token)
from quality_set import (HALF_CHOICES, REFERENCE_SET_ISSUE, Diagnostic, diagnostic_id, jsonl_object_lines, read_set,
                         select_half, with_diagnostics, worker_query_marker)

MODES = ("full", "keywords_only")
ITEM_KINDS = ("issue", "document", "comment", "message", "ask")
DEGRADED_REASONS = ("embedder_unavailable", "meaning_timeout", "indexes_building", "")
RERANK_FALLBACKS = ("timed_out", "failed")
SEARCH_FILTERS = {"project": "project", "author": "author", "since": "from"}
_UUID = r"[a-fA-F0-9]{8}(?:-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}"
_HEADER_NAME = r"[A-Za-z][A-Za-z0-9-]{0,63}"
_HEADER_VALUE = r"[A-Za-z0-9._-]{1,64}"
MARK_KINDS = ("shape-ends", "step")
MARK_STATES = ("worked", "fell_back", "no_sign")
WORKED_OUTCOMES = ("ok", "reranked")
KEYWORD_FALLBACK_STEP = "keyword_fallback"
_MARK_VALUE = r"[A-Za-z0-9_+-]{1,64}"
_SHAPE = r"[a-z][a-z+-]{0,63}"
_STEP = r"[a-z][a-z0-9_]{0,63}"
_OUTCOME = r"[a-z][a-z_]{0,31}"
_FALLBACK_REASON = r"[a-z][a-z_]{0,63}"
_EMBEDDER = r"[A-Za-z0-9._:/@+-]{1,200}"
_PIPELINE = r"[a-f0-9]{8,64}"
SEARCH_RECORD_STORE_TIMEOUT_S = 30.0
MISSING_RECORD = ("an answered search has no search record 30 s after the last search; no file was written: run "
                  "this mode again, and keep the other mode's files while /healthz names the same commit")
SEARCH_COVERAGE = "/api/v2/search-coverage"
NOT_EVERY_PROJECT = ("Dispatch answers the search coverage only to a credential that sees every project, and this "
                     "credential does not: give one that does")
RECORDS_PAGE = 500
_CLOCK_MARGIN = timedelta(minutes=1)


class RunRefused(ValueError):
    """A run or its input does not have the required shape."""


@dataclass
class SavedRun:
    header: dict
    lines: list[dict]

    @property
    def mode(self):
        return self.header["mode"]


@dataclass(frozen=True)
class PairedHeader:
    """The request header one side of a paired run sends, and where that side's run goes."""

    name: str
    value: str
    label: str
    out_path: Path

    def check(self):
        if (not isinstance(self.name, str) or not re.fullmatch(_HEADER_NAME, self.name)
                or not isinstance(self.value, str) or not re.fullmatch(_HEADER_VALUE, self.value)):
            raise refused("run", "expected a plain request header")


@dataclass(frozen=True)
class Mark:
    """What a search record of one mode shows when a change is at work: its shape ends with a
    value, or it holds a step of that name."""

    mode: str
    kind: str
    value: str

    @property
    def text(self):
        return f"{self.mode}:{self.kind}={self.value}"


def standing_request(line):
    """Return the last successful request, if any."""
    return next((request for request in reversed(line["requests"]) if request["status"] == 200), None)


def _valid_last_status(status):
    return type(status) is int and (status == 200 or 500 <= status < 600)


def _gzip_rows(path, label, *, source=None):
    try:
        with gzip.open(path, "rt", encoding="utf-8") as stream:
            yield from jsonl_object_lines(stream, label, RunRefused, source=source)
    except (EOFError, zlib.error, gzip.BadGzipFile, UnicodeError):
        raise with_diagnostics(RunRefused(f"{label}: invalid gzipped JSON Lines"),
                               Diagnostic(source or "saved run", "invalid gzipped JSON Lines")) from None


def write_saved_run(path, header, lines):
    with gzip.open(path, "wt", encoding="utf-8") as stream:
        stream.write(json.dumps({"saved_run": header}) + "\n")
        for line in lines:
            stream.write(json.dumps(line) + "\n")


def saved_query_reference(qid):
    """Keep a valid set ID verbatim and represent a malformed one without its wording."""
    try:
        return public_token(qid, "saved query id", "query_id")
    except OutputRefused:
        if not isinstance(qid, str) or not qid:
            raise
        digest = hashlib.sha256(qid.encode("utf-8")).hexdigest()
        return message("query-sha256:{}", public_token(digest, "saved query id digest", "sha256"))


def block_reference(row):
    """Preserve equality with a deleted block without retaining its author-controlled ID."""
    raw, digest = row.get("block_id"), row.get("block_sha256")
    if raw is not None:
        if digest is not None or not isinstance(raw, str) or not raw or "\0" in raw:
            raise OutputRefused("invalid saved item block reference")
        digest = hashlib.sha256(raw.encode("utf-8")).hexdigest()
    if digest is None:
        return {}
    return {"block_sha256": public_token(digest, "saved block reference", "sha256")}


def ranking_reference(row):
    kind = choice(row.get("kind"), ITEM_KINDS, "saved item kind")
    identifier = public_token(row.get("id"), "saved item identifier", "issue" if kind == "issue" else "uuid")
    owner = row.get("owner")
    if owner is not None:
        owner = public_token(owner, "saved item owner", "owner")
    return {"id": identifier, "kind": kind, "owner": owner, "block_id": None} | block_reference(row)


def bounded_number(value):
    return value if type(value) is int or (type(value) is float and math.isfinite(value)) else None


def _comparison_header(source, label):
    header = fields(label=label, mode=choice(source["mode"], MODES), set_version=source["set_version"])
    for name in ("started_at", "ended_at"):
        if name in source:
            header.update({choice(name, ("started_at", "ended_at")): public_token(source[name], name, "timestamp")})
    if "program_version" in source:
        header.update(fields(program_version=choice(source["program_version"], (SEARCH_QUALITY_VERSION,),
                                                   "saved run program version")))
    if "commit" in source:
        header.update(fields(commit=checked_commit(source["commit"], "saved run commit")))
    if "half" in source:
        header.update(fields(half=choice(source["half"], HALF_CHOICES, "saved run half")))
    for name in ("limit", "pace_s"):
        if name in source:
            header.update({choice(name, ("limit", "pace_s")): source[name]})

    return PublicOutput().record(header)


def _comparison_request(row):
    receipt = {"status": bounded_number(row.get("status")), "wall_ms": bounded_number(row.get("wall_ms")),
               "took_ms": bounded_number(row.get("took_ms")), "degraded": bool(row.get("degraded"))}
    if row.get("rerank_fallback") is not None:
        receipt["rerank_fallback"] = bool(row["rerank_fallback"])
    if row.get("at") is not None:
        receipt["at"] = public_token(row["at"], "request timestamp", "timestamp")
    return receipt


def write_comparison_run(path, run, label):
    """Write the ranking transport using a public header and explicitly selected ranking fields."""
    header = _comparison_header(run.header, label)

    def result(row, rank):
        return ranking_reference(row) | {"rank": rank, "score": bounded_number(row.get("score"))}

    lines = [{"id": saved_query_reference(line["id"]), "requests": [_comparison_request(row) for row in line["requests"]],
              "results": [result(row, rank) for rank, row in enumerate(line["results"], 1)]} for line in run.lines]
    write_saved_run(path, header, lines)


def read_saved_run(path, *, query_set=None, blind_gate=False, source="saved run") -> SavedRun:
    rows = _gzip_rows(path, "saved run", source=source)
    header = next(rows, (0, {}))[1].get("saved_run")
    if not isinstance(header, dict) or header.get("mode") not in MODES or type(header.get("set_version")) is not int:
        raise with_diagnostics(RunRefused("saved run header: expected a saved_run object with a mode and set_version"),
                               Diagnostic(source, "expected a saved run header with mode and set_version", row=1))
    if blind_gate:
        _comparison_header(header, None)
    aliases = {}
    if header["set_version"] >= 3 and query_set is not None:
        known_ids = {query.id for query in query_set.queries} | query_set.excluded_query_ids
        aliases = {saved_query_reference(qid): qid for qid in known_ids}
        if len(aliases) != len(known_ids):
            raise OutputRefused("saved query references are ambiguous")
    lines = []
    seen = set()
    invalid_statuses = []
    diagnostics = []
    for number, line in rows:
        qid = line.get("id")
        if isinstance(qid, str):
            qid = aliases.get(qid, qid)
            line["id"] = qid
        if not isinstance(qid, str) or not qid or qid in seen:
            raise with_diagnostics(RunRefused(f"saved run line {number}: expected a unique query id"),
                                   Diagnostic(source, "expected a unique query id", row=number))
        seen.add(qid)
        if query_set is not None and not query_set.keeps_query(qid):
            continue
        display_id = diagnostic_id(qid, blind_gate=blind_gate)
        requests, results = line.get("requests"), line.get("results")
        if (not isinstance(requests, list) or not 1 <= len(requests) <= 2
                or any(not isinstance(row, dict) or 'status' not in row for row in requests)):
            raise with_diagnostics(
                RunRefused(f"saved run query {display_id}: expected one or two requests with statuses"),
                Diagnostic(source, "expected one or two requests with statuses", row=number, query_id=qid))
        last = requests[-1]
        status = last["status"]
        if not _valid_last_status(status):
            if status is None:
                failure = "transport error (null status)"
                if not blind_gate:
                    failure = last.get("error") or failure
                problem, http_status = "transport error", None
            else:
                failure = f"HTTP status {status}"
                http_status = status if type(status) is int and 100 <= status <= 599 else None
                problem = f"HTTP status {http_status}" if http_status is not None else "invalid HTTP status"
            invalid_statuses.append(f"saved run query {display_id}: last try {failure}")
            diagnostics.append(Diagnostic(source, problem, row=number, query_id=qid))
            continue
        if (not isinstance(results, list) or any(
                not isinstance(row, dict) or not isinstance(row.get("id"), str)
                or not isinstance(row.get("kind"), str) or type(row.get("rank")) is not int or row["rank"] != rank
                for rank, row in enumerate(results, 1))):
            raise with_diagnostics(RunRefused(f"saved run query {display_id}: expected results in rank order"),
                                   Diagnostic(source, "expected results in rank order", row=number, query_id=qid))
        if results and standing_request(line) is None:
            raise with_diagnostics(RunRefused(f"saved run query {display_id}: results without a 200 answer"),
                                   Diagnostic(source, "results without a 200 answer", row=number, query_id=qid))
        if blind_gate:
            saved_query_reference(qid)
            for request in requests:
                _comparison_request(request)
            for result in results:
                ranking_reference(result)
        lines.append(line)
    if invalid_statuses:
        raise with_diagnostics(RunRefused("\n".join(invalid_statuses)), *diagnostics)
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
    unknown = filters.keys() - SEARCH_FILTERS.keys()
    if unknown:
        raise RunRefused(f"query {qid}: unknown filter {', '.join(sorted(unknown))}")
    for name in SEARCH_FILTERS:
        if filters.get(name) is not None and not isinstance(filters[name], str):
            raise RunRefused(f"query {qid}: expected a string for the {name} filter")
    try:
        text.encode("utf-8")
        for value in filters.values():
            if value is not None:
                value.encode("utf-8")
    except UnicodeError as error:
        raise RunRefused(f"query {qid}: cannot encode search parameters as UTF-8") from error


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


def _wall():
    return datetime.now(timezone.utc)


def _now():
    return _wall().isoformat().replace("+00:00", "Z")


class _ProxyFault(OSError):
    """An answer that dispatch proxy made itself, such as a token the broker refused: not an answer of Dispatch."""


def _proxy_fault_code(payload):
    try:
        code = json.loads(payload).get("code")
    except (ValueError, RecursionError, AttributeError):
        return None
    return code if isinstance(code, str) and re.fullmatch(r"PROXY_[A-Z_]{1,60}", code) else None


class _SearchDispatch(ReadOnlyDispatch):
    """One GET per call: the runner owns retries so it can record every attempt."""

    def __init__(self, base, token):
        super().__init__(base=base, token=token, user_agent=SEARCH_USER_AGENT)
        self.opener = urllib.request.build_opener(NoRedirect())

    def _answer(self, path, headers):
        if self.proxy_socket:
            connection = _ProxyConnection(self.proxy_socket, self.timeout)
            try:
                connection.request("GET", path, headers=headers)
                answer = connection.getresponse()
                payload = answer.read()
            finally:
                connection.close()
            if 200 <= answer.status < 300:
                return answer.status, payload
            code = _proxy_fault_code(payload)
            if code is not None:
                raise _ProxyFault(code)
            raise urllib.error.HTTPError(self.base + path, answer.status, answer.reason, answer.headers,
                                         io.BytesIO(payload))
        request = urllib.request.Request(self.base + path, method="GET",
                                         headers={**headers, "Authorization": "Bearer " + self.token})
        with self.opener.open(request, timeout=self.timeout) as answer:
            return answer.status, answer.read()

    def search(self, parameters, *, result_hook=None, headers=None):
        route = "/api/v2/search-results"
        query = "?" + urllib.parse.urlencode(parameters)
        at, started = _now(), time.monotonic()
        status, error_name, body, results = None, None, {}, []
        try:
            status, payload = self._answer(route + query, {**(headers or {}), "User-Agent": self.user_agent})
            if status == 200:
                body = json.loads(payload)
                results, _ = page_of(body, route)
        except AnswerMalformed as error:
            raise RunRefused(str(error)) from None
        except urllib.error.HTTPError as error:
            status, error_name = error.code, f"{type(error).__name__} {error.code}"
            with error:
                refusal = refusal_of(error)
            if program_wrong(refusal):
                raise RunRefused(f"GET {route} answered {refusal.code}") from None
        except (OSError, http.client.HTTPException) as error:
            status, error_name = None, str(error) if isinstance(error, _ProxyFault) else type(error).__name__
        except (ValueError, RecursionError):
            raise RunRefused("search answered 200 with invalid JSON") from None
        wall_ms = (time.monotonic() - started) * 1000
        candidate_receipt = None
        if status == 200 and result_hook is not None and not parameters.get("keywords_only") and results:
            results, candidate_receipt = result_hook(parameters["q"], parameters.get("project"), results)
        receipt = {
            "at": at, "status": status, "took_ms": body.get("took_ms"), "wall_ms": wall_ms,
            "degraded": body.get("degraded"), "rerank_fallback": body.get("rerank_fallback"), "error": error_name,
        }
        if candidate_receipt is not None:
            receipt["candidate"] = candidate_receipt
        search_id = body.get("search_id")
        if isinstance(search_id, str) and re.fullmatch(_UUID, search_id):
            receipt["search_id"] = search_id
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


def search_token(base_url, bearer_file, label, source):
    """The bearer in bearer_file, or None where the run goes through `dispatch proxy`, which needs
    DISPATCH_PROXY_SOCKET and DISPATCH_URL as the server."""
    if bearer_file is not None:
        return read_search_token(bearer_file, label)
    dispatch_url = os.environ.get("DISPATCH_URL", "").rstrip("/")
    if not os.environ.get("DISPATCH_PROXY_SOCKET") or not dispatch_url or base_url.rstrip("/") != dispatch_url:
        raise refused(source, f"without {label} the searches go through dispatch proxy to DISPATCH_URL")
    return None


def read_search_token(path, label):
    try:
        token = Path(path).read_text(encoding="utf-8").strip()
    except (OSError, UnicodeError) as error:
        raise with_diagnostics(RunRefused(f"{label}: cannot read bearer file {path}"),
                               Diagnostic(label, "cannot read bearer file")) from error
    if not token:
        reason = "bearer file is empty"
        raise with_diagnostics(RunRefused(f"{label}: {reason}"), Diagnostic(label, reason))
    if not all("!" <= character <= "~" for character in token):
        reason = "invalid bearer file contents"
        raise with_diagnostics(RunRefused(f"{label}: {reason}"), Diagnostic(label, reason))
    return token


def _check_output(path):
    path = Path(path).resolve()
    if not path.parent.is_dir():
        raise RunRefused(f"--out: parent directory does not exist: {path.parent}")
    if path.exists() and (not path.is_file() or not os.access(path, os.W_OK)):
        raise RunRefused(f"--out: not a writable file: {path}")
    if not path.exists() and not os.access(path.parent, os.W_OK | os.X_OK):
        raise RunRefused(f"--out: cannot write to {path.parent}")


def refused(source, problem):
    """A refusal whose message is safe to print at a blind sink as it is."""
    return with_diagnostics(RunRefused(f"{source}: {problem}"), Diagnostic(source, problem))


def parse_mark(text, source):
    """A mark of one mode: MODE:shape-ends=SUFFIX or MODE:step=NAME."""
    mode, _, rest = (text or "").partition(":")
    kind, sep, value = rest.partition("=")
    if mode not in MODES or not sep or kind not in MARK_KINDS or not re.fullmatch(_MARK_VALUE, value):
        raise refused(source, "expected MODE:shape-ends=VALUE or MODE:step=NAME")
    return Mark(mode, kind, value)


def mark_state(request, mark):
    """worked: the search's record shows the mark and no fallback; fell_back: it shows the mark,
    and a step outcome other than ok or reranked, a fallback_reason or a keyword_fallback step;
    no_sign: the record does not show the mark, or there is no record."""
    record = (request or {}).get("record")
    if not record:
        return "no_sign"
    steps = [step for step in record.get("steps") or () if isinstance(step, dict)]
    if mark.kind == "shape-ends":
        shown = worked = isinstance(record.get("shape"), str) and record["shape"].endswith(mark.value)
    else:
        outcomes = [step.get("outcome") for step in steps if step.get("name") == mark.value]
        shown, worked = bool(outcomes), all(outcome in WORKED_OUTCOMES for outcome in outcomes)
    if not shown:
        return "no_sign"
    fell_back = (record.get("fallback_reason") is not None
                 or any(step.get("name") == KEYWORD_FALLBACK_STEP for step in steps))
    return "worked" if worked and not fell_back else "fell_back"


def mark_states(run, mark):
    """Each query's state for the mark, read from the record of its last 200 answer."""
    return {line["id"]: mark_state(standing_request(line), mark) for line in run.lines}


def searches(run):
    return [request for line in run.lines for request in line["requests"]]


def pipeline_versions(runs):
    return {request["record"]["pipeline_version"] for run in runs for request in searches(run)
            if request.get("record") and request["record"].get("pipeline_version")}


def server_address(url):
    parts = urllib.parse.urlsplit(url)
    return urllib.parse.urlunsplit((parts.scheme.lower(), parts.netloc.lower(), parts.path.rstrip("/"), "", ""))


def run_start(run):
    """When the run began, or None if its header names no time with a zone."""
    try:
        at = _parse_time(run.header["started_at"])
    except (KeyError, AttributeError, ValueError):
        return None
    return at if at.tzinfo is not None else None


def of_production(run):
    """Whether the run saved what a run with --commit saves: its server, when it began, /healthz
    before and after, the search coverage and its searches' records."""
    return (run_start(run) is not None and isinstance(run.header.get("url"), str)
            and all(isinstance(run.header.get(name), dict) for name in ("healthz", "coverage", "search_records")))


def _shaped(value, pattern):
    return value if isinstance(value, str) and re.fullmatch(pattern, value) else None


def _kept_record(row):
    steps = [{"name": step["name"], "outcome": _shaped(step.get("outcome"), _OUTCOME) or "other"}
             for step in row.get("steps") or () if isinstance(step, dict) and _shaped(step.get("name"), _STEP)]
    fallback = row.get("fallback_reason")
    return {"shape": _shaped(row.get("shape"), _SHAPE), "steps": steps,
            "fallback_reason": None if fallback is None else _shaped(fallback, _FALLBACK_REASON) or "other",
            "embedder": _shaped(row.get("embedder"), _EMBEDDER),
            "pipeline_version": _shaped(row.get("pipeline_version"), _PIPELINE)}


def _rfc3339(at):
    return at.strftime("%Y-%m-%dT%H:%M:%SZ")


def _parse_time(text):
    return datetime.fromisoformat(text.replace("Z", "+00:00"))


def _same_answers(without, with_header):
    both = same = 0
    for left, right in zip(without.lines, with_header.lines, strict=True):
        if standing_request(left) is not None and standing_request(right) is not None:
            both += 1
            same += ([(row["kind"], row["id"]) for row in left["results"]]
                     == [(row["kind"], row["id"]) for row in right["results"]])
    return both, same


class ProductionChecks:
    """The reads around a run with --commit, and the refusals they decide.

    Before the first search the run reads the search coverage, which Dispatch answers only to a
    credential that sees every project, and then /healthz. Once any project is private, Dispatch
    lists the record of a search that names no project only to such a credential or to the session
    that made the search, so another credential would be refused only after the last search.
    Directly after the last search the run reads /healthz again. Dispatch stores a search's record
    after its answer, and gives up after SearchRecordStoreTimeout, 30 s, so the run reads the
    records once, SEARCH_RECORD_STORE_TIMEOUT_S after the last search. Then it reads the coverage
    route again, and saves the /healthz reads and this last coverage read. It refuses a run when a
    /healthz read names another commit than --commit, when an answered search has no record, when
    its searches carry more than one pipeline_version, or when an item may have lacked a current
    vector since before the first search. Dispatch gives that age in whole seconds rounded down,
    so the run counts it from the moment it asked, one second longer.
    """

    def __init__(self, commit, *, marks=(), paired=None):
        self.commit, self.marks, self.paired = checked_commit(commit), tuple(marks), paired
        self.client, self.commits = None, {}

    def _read(self, path, problem, *, not_found=None):
        try:
            answer = self.client.get(path)
        except DispatchRefused as error:
            if not_found is not None and error.status == 404 and error.code == "NOT_FOUND":
                raise refused("run", not_found) from error
            raise refused("run", problem) from error
        except (DispatchUnanswered, OSError, ValueError) as error:
            raise refused("run", problem) from error
        if not isinstance(answer, dict):
            raise refused("run", problem)
        return answer

    def _healthz(self, when):
        commit = self._read("/healthz", "cannot read /healthz").get("commit")
        self.commits[when] = {"commit": _shaped(commit, r"[a-fA-F0-9]{40}")}
        if not isinstance(commit, str) or commit.lower() != self.commit.lower():
            raise refused("run", "/healthz names another commit than --commit")

    def _coverage(self):
        return self._read(SEARCH_COVERAGE, "cannot read the search coverage", not_found=NOT_EVERY_PROJECT)

    def before(self, client):
        self.client = client
        self._coverage()
        self._healthz("before")

    def _attach_records(self, runs):
        wanted = {}
        for request in (request for run in runs for request in searches(run)):
            request["record"] = None
            search_id = request.get("search_id")
            if search_id:
                wanted[search_id] = request
        self._read_records(wanted, _parse_time(runs[0].header["started_at"]))

    def _read_records(self, wanted, start):
        query = {"from": _rfc3339(start - _CLOCK_MARGIN), "to": _rfc3339(_wall() + _CLOCK_MARGIN),
                 "client_prefix": SEARCH_USER_AGENT, "limit": RECORDS_PAGE}
        while wanted:
            page = self._read("/api/v2/search-records?" + urllib.parse.urlencode(query),
                              "cannot read the search records")
            items = [row for row in page.get("items") or () if isinstance(row, dict)]
            for row in items:
                if row.get("id") in wanted:
                    wanted.pop(row["id"])["record"] = _kept_record(row)
            if len(items) < RECORDS_PAGE:
                break
            query["after"] = f"{items[-1].get('searched_at')},{items[-1].get('id')}"

    def after(self, runs):
        self._healthz("after")
        time.sleep(SEARCH_RECORD_STORE_TIMEOUT_S)
        self._attach_records(runs)
        asked_at = _wall()
        coverage = self._coverage()
        read_at = _wall()
        total = coverage.get("total")
        if not isinstance(total, dict) or "oldest_lacking_seconds" not in total:
            raise refused("run", "the search coverage names no total")
        oldest = total["oldest_lacking_seconds"]
        if oldest is not None and bounded_number(oldest) is None:
            raise refused("run", "the search coverage names no total")
        identity = _shaped(coverage.get("identity"), _EMBEDDER)
        saved = {"identity": identity, "failed": bounded_number(total.get("failed")),
                 "lacking": bounded_number(total.get("lacking")), "oldest_lacking_seconds": oldest,
                 "read_at": _rfc3339(read_at)}
        for run in runs:
            rows = searches(run)
            run.header["healthz"] = dict(self.commits)
            run.header["coverage"] = saved
            run.header["search_records"] = {"searches": len(rows), "found": sum(bool(row["record"]) for row in rows)}
        self._print(runs, identity, saved["failed"])
        if len(pipeline_versions(runs)) > 1:
            raise refused("run", "searches carry more than one pipeline_version")
        for run in runs:
            for row, line in enumerate(run.lines, 1):
                if any(request["status"] == 200 and not request["record"] for request in line["requests"]):
                    raise with_diagnostics(RunRefused(f"run: query {line['id']}: {MISSING_RECORD}"),
                                           Diagnostic("run", MISSING_RECORD, row=row,
                                                      query_id=worker_query_marker(line["id"])))
        if oldest is not None and asked_at - timedelta(seconds=oldest + 1) < run_start(runs[0]):
            raise refused("run", "an item may have lacked a current vector since before the first search")

    def _print(self, runs, identity, failed):
        out = PublicOutput(print)
        out.line(message("Embedder: {}", public_token(identity, "embedder", "embedder") if identity else phrase("none")))
        out.line(message("Failed items: {}", failed if type(failed) is int else phrase("unknown")))
        names = (phrase(", without the header"), phrase(", with the header")) if self.paired else (phrase(""),)
        marks = [mark for mark in self.marks if mark.mode == runs[0].mode]
        for run, name in zip(runs, names):
            rows = searches(run)
            out.line(message("Searches with a search record{}: {} of {}", name,
                             sum(bool(row.get("record")) for row in rows), len(rows)))
            for mark in marks:
                counts = Counter(mark_states(run, mark).values())
                out.line(message("Mark {}{}: worked {}, fell back {}, no sign {}",
                                 public_token(mark.text, "mark", "mark"), name,
                                 counts["worked"], counts["fell_back"], counts["no_sign"]))
        if self.paired is None:
            return
        both, same = _same_answers(*runs)
        out.line(message("Queries answered on both sides: {} of {}; with the same ranked items: {}",
                         both, len(runs[0].lines), same))


@dataclass
class _Side:
    label: str
    out_path: Path
    headers: dict | None
    lines: list


def _saved_label(label, fallback):
    try:
        return public_token(label, "saved run label", "answer_label")
    except OutputRefused:
        return fallback


def run_set(set_path, base_url, bearer_file, mode, pace_s, label, out_path, commit=None, settings=None,
            limit=50, retry_wait_s=10.0, *, half="all", set_issue=REFERENCE_SET_ISSUE, result_hook=None,
            checks=None):
    [run] = _answer_set(set_path, base_url, bearer_file, mode, pace_s, label, out_path, None, commit, settings,
                        limit, retry_wait_s, half=half, set_issue=set_issue, result_hook=result_hook, checks=checks)
    return run


def run_paired_set(set_path, base_url, bearer_file, mode, pace_s, label, out_path, paired, commit=None,
                   settings=None, limit=50, retry_wait_s=10.0, *, half="all", set_issue=REFERENCE_SET_ISSUE,
                   result_hook=None, checks=None):
    """Answer each query twice in a row, without and with paired's header, and save two runs.

    The side asked first alternates from query to query, starting without the header, so that a
    cache the first search warms favours neither side. The pace holds between any two searches,
    and a failed search is tried again on its own side alone.
    """
    without, with_header = _answer_set(set_path, base_url, bearer_file, mode, pace_s, label, out_path, paired,
                                       commit, settings, limit, retry_wait_s, half=half, set_issue=set_issue,
                                       result_hook=result_hook, checks=checks)
    return without, with_header


def _answer_set(set_path, base_url, bearer_file, mode, pace_s, label, out_path, paired, commit, settings, limit,
                retry_wait_s, *, half, set_issue, result_hook, checks):
    if paired is not None:
        paired.check()
        if Path(paired.out_path).resolve() == Path(out_path).resolve():
            raise refused("run", "expected another file than --out")
    if commit is not None:
        commit = checked_commit(commit)
    if mode not in MODES:
        raise RunRefused(f"mode: expected one of {', '.join(MODES)}")
    if not all(math.isfinite(wait) and wait >= 0 for wait in (pace_s, retry_wait_s)):
        raise RunRefused("pace and retry wait must be finite nonnegative seconds")
    if type(limit) is not int or not 1 <= limit <= 50:
        raise RunRefused("limit must be an integer from 1 to 50")
    if settings is not None and not isinstance(settings, dict):
        raise RunRefused("settings: expected a JSON object")
    check_search_url(base_url, "--url")
    token = search_token(base_url, bearer_file, "--bearer-file", "run")
    _check_output(out_path)
    if paired is not None:
        _check_output(paired.out_path)
    version, queries = _run_input(set_path, half=half, set_issue=set_issue)
    sides = [_Side(label, Path(out_path), None, [])]
    if paired is not None:
        sides.append(_Side(paired.label, Path(paired.out_path), {paired.name: paired.value}, []))
    if version >= 3:
        for qid, _, _ in queries:
            public_token(qid, "query id", "query_id")
        for side, fallback in zip(sides, (f"run-{mode}", f"run-{mode}-paired")):
            side.label = _saved_label(side.label, fallback)
        settings = None
    dispatch = _SearchDispatch(base_url, token)
    if checks is not None:
        checks.before(dispatch)
    header = {"label": label, "set_version": version, "mode": mode,
              "program_version": SEARCH_QUALITY_VERSION, "started_at": _now(),
              "limit": limit, "pace_s": float(pace_s)}
    if half != "all":
        header["half"] = half
    if commit is not None:
        header["commit"] = commit
    if settings is not None:
        header["settings"] = settings
    if checks is not None:
        header["url"] = server_address(base_url)
    last_start = None

    def ask(side, row, qid, parameters):
        nonlocal last_start
        where = f" ({side.label})" if paired is not None else ""
        options = {"headers": side.headers} if side.headers else {}
        requests, last_end = [], 0.0
        for attempt in range(2):
            ready = last_start + pace_s if last_start is not None else 0.0
            if attempt:
                ready = max(ready, last_end + retry_wait_s)
            remaining = ready - time.monotonic()
            if remaining > 0:
                time.sleep(remaining)
            try:
                last_start, request, results = dispatch.search(parameters, result_hook=result_hook, **options)
            except RunRefused as error:
                raise with_diagnostics(RunRefused(f"query {qid}{where}: {error}"),
                                       Diagnostic("search", "invalid response", row=row,
                                                  query_id=worker_query_marker(qid))) from None
            last_end = last_start + request["wall_ms"] / 1000
            requests.append(request)
            if request["status"] == 200:
                break
        status = request["status"]
        if not _valid_last_status(status):
            failure = request["error"] or f"HTTP status {status}"
            problem = (f"dispatch proxy answered {failure}" if _proxy_fault_code(json.dumps({"code": failure}))
                       else "request failed")
            raise with_diagnostics(RunRefused(f"query {qid}{where}: last try {failure}"),
                                   Diagnostic("search", problem, row=row,
                                              query_id=worker_query_marker(qid), http_status=status))
        if version >= 3:
            for attempt in requests:
                attempt["took_ms"] = bounded_number(attempt["took_ms"])
                degraded = attempt["degraded"]
                if degraded is not None and degraded not in DEGRADED_REASONS:
                    attempt["degraded"] = bool(degraded)
                fallback = attempt["rerank_fallback"]
                if fallback is not None and fallback not in RERANK_FALLBACKS:
                    attempt["rerank_fallback"] = bool(fallback)
            for hit in results:
                reference = ranking_reference(hit)
                score = hit["score"]
                if score is not None and (type(score) not in (int, float) or not math.isfinite(score)):
                    raise OutputRefused("invalid saved item score")
                hit.update(reference)
        return {"id": qid, "requests": requests, "results": results}

    for row, (qid, text, filters) in enumerate(queries, 1):
        parameters = {"q": text, "limit": limit}
        for name, parameter in SEARCH_FILTERS.items():
            value = filters.get(name)
            if value is not None and (name != "project" or value.strip()):
                parameters[parameter] = value
        if mode == "keywords_only":
            parameters["keywords_only"] = "true"
        for side in sides if row % 2 else sides[::-1]:
            side.lines.append(ask(side, row, qid, parameters))
        if row % 25 == 0 or row == len(queries):
            names = ((phrase("Search without the header"), phrase("Search with the header")) if paired is not None
                     else (phrase("Search"),))
            for side, name in zip(sides, names):
                unanswered = sum(line["requests"][-1]["status"] != 200 for line in side.lines)
                if version >= 3:
                    PublicOutput(lambda line: print(line, file=sys.stderr, flush=True)).line(
                        message("{}: {} of {} queries, {} with no 200 answer", name, row, len(queries), unanswered))
                else:
                    print(f"{side.label}: {row} of {len(queries)} queries, {unanswered} with no 200 answer",
                          file=sys.stderr, flush=True)
    header["ended_at"] = _now()
    runs = []
    for side, sent in zip(sides, (False, True)):
        side_header = dict(header, label=side.label)
        if paired is not None:
            side_header["paired_header"] = {"name": paired.name, "value": paired.value, "sent": sent}
        runs.append(SavedRun(side_header, side.lines))
    if checks is not None:
        checks.after(runs)
    for side, run in zip(sides, runs):
        write_saved_run(side.out_path, run.header, run.lines)
    return runs
