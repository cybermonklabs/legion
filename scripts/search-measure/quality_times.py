"""Time a request header: ask each search without it and with it, one directly after the other."""

import hashlib
import json
import os
import random
import re
import statistics
import sys
import time
import unicodedata
import urllib.error
from collections import Counter, deque
from dataclasses import dataclass

from analyze import percentile
from dispatch_read import SEARCH_QUALITY_VERSION, DispatchRefused, DispatchUnanswered
from quality_output import PublicOutput, choice, commit as checked_commit, join, message, phrase
from quality_output import token as public_token
from quality_run import (DEGRADED_REASONS, MODES, RERANK_FALLBACKS, RunRefused, _now, _run_input, _SearchDispatch,
                         bounded_number, check_search_url, refused, search_parameters, search_token, server_address)
from quality_score import BOOTSTRAP_RESAMPLES
from quality_set import REFERENCE_SET_ISSUE, jsonl_object_lines

ARMS = ("off", "on")
ROUNDS = (1, 2)
RESULTS_KEPT = 20
STOP_WINDOW = 20
STOP_FAILURES = 3
STOPPED = "3 or more failures in the last 20 requests"
INVALID_ANSWER = "invalid answer"
KEYS_ALONE = "keys alone"
LENGTH_BUCKETS = ((12, "1-12"), (24, "13-24"), (48, "25-48"), (None, "49+"))
GROUPS = ("all", KEYS_ALONE, *(label for _, label in LENGTH_BUCKETS))
LINE_FIELDS = frozenset(("search", "arm", "round", "order", "at", "wall_ms", "took_ms", "status", "error",
                         "rerank_fallback", "degraded", "search_record", "chars", "keys_alone", "results"))
SOURCE = "paired-times"
_WRITTEN_KEY = re.compile(r"([A-Za-z][A-Za-z0-9]{1,9})-([0-9]{1,9})")
_COMMIT = re.compile(r"[a-fA-F0-9]{40}")
_GROUP_NAMES = {"all": phrase("all"), KEYS_ALONE: phrase("keys alone, the control"),
                "1-12": phrase("1-12 characters"), "13-24": phrase("13-24 characters"),
                "25-48": phrase("25-48 characters"), "49+": phrase("49 characters or more")}


@dataclass
class PairedTimes:
    header: dict
    lines: list[dict]
    end: dict | None


def _continues(character):
    category = unicodedata.category(character)
    return category[0] in "LM" or category in ("Nd", "Pc")


def _is_word_character(character):
    category = unicodedata.category(character)
    return category[0] == "L" or category == "Nd"


def _has_word_character(text):
    return any(map(_is_word_character, text))


def keys_alone(text):
    """Whether text is written as issue keys alone, the form of a search that Dispatch may leave in its own order.

    Dispatch does so only when each key names a project that exists and that the caller can read, which the
    client cannot see.
    """
    found = False
    for word in text.split():
        last = 0
        for match in _WRITTEN_KEY.finditer(word):
            start, end = match.span()
            before, after = start > 0 and _continues(word[start - 1]), end < len(word) and _continues(word[end])
            if before or after or not int(match[2]):
                continue
            if _has_word_character(word[last:start]):
                return False
            found, last = True, end
        if _has_word_character(word[last:]):
            return False
    return found


def length_bucket(chars):
    """The bucket of a search text of chars characters."""
    return next(label for most, label in LENGTH_BUCKETS if most is None or chars <= most)


def first_arm(search_id):
    """The arm asked first in round 1: on when the first byte of the SHA-256 of the search id is odd."""
    return "on" if hashlib.sha256(search_id.encode("utf-8")).digest()[0] % 2 else "off"


def pair_order(search_id, round_):
    """The two arms of one search in the order a round asks them; round 2 asks them the other way."""
    order = ("on", "off") if first_arm(search_id) == "on" else ("off", "on")
    return order if round_ == 1 else order[::-1]


class _TimedDispatch(_SearchDispatch):
    def _answer(self, path, headers):
        try:
            return super()._answer(path, headers)
        except urllib.error.URLError as error:
            if isinstance(error.reason, TimeoutError):
                raise TimeoutError(str(error.reason)) from None
            raise


def _healthz(dispatch):
    try:
        answer = dispatch.get("/healthz")
    except (DispatchRefused, DispatchUnanswered, OSError, ValueError):
        raise refused(SOURCE, "cannot read /healthz") from None
    commit = answer.get("commit") if isinstance(answer, dict) else None
    return commit.lower() if isinstance(commit, str) and _COMMIT.fullmatch(commit) else None


def _selected(queries, query_ids):
    if query_ids is None:
        return queries
    wanted, chosen = list(query_ids), set(query_ids)
    if not wanted or len(chosen) != len(wanted) or not chosen <= {qid for qid, _, _ in queries}:
        raise refused(SOURCE, "--query-ids must name each query once, and only queries of the set")
    return [query for query in queries if query[0] in chosen]


def _line(qid, text, arm, round_, order, receipt, results):
    error, fallback, degraded = receipt["error"], receipt["rerank_fallback"], receipt["degraded"]
    return {"search": qid, "arm": arm, "round": round_, "order": order, "at": receipt["at"],
            "wall_ms": receipt["wall_ms"], "took_ms": bounded_number(receipt["took_ms"]),
            "status": receipt["status"], "error": "timeout" if error == "TimeoutError" else error,
            "rerank_fallback": fallback if fallback is None or fallback in RERANK_FALLBACKS else "other",
            "degraded": degraded if degraded is None or isinstance(degraded, str) else "other",
            "search_record": receipt.get("search_id"), "chars": len(text), "keys_alone": keys_alone(text),
            "results": [{"kind": str(row["kind"]), "id": row["id"]} for row in results[:RESULTS_KEPT]]}


def _is_5xx(status):
    return type(status) is int and 500 <= status <= 599


def _write(stream, record):
    stream.write(json.dumps(record) + "\n")
    stream.flush()


def _progress(number, total, recent):
    PublicOutput(lambda text: print(text, file=sys.stderr, flush=True)).line(
        message("Requests: {} of {}, failures in the last 20: {}", number, total, sum(recent)))


def _check_out(path):
    if not os.path.isdir(os.path.dirname(os.path.abspath(path))):
        raise refused(SOURCE, "--out is in a directory that does not exist")
    if os.path.exists(path):
        raise refused(SOURCE, "--out names a file that exists: give a new file")


def run_paired_times(set_path, base_url, bearer_file, paired, out_path, *, mode="full", limit=50, half="all",
                     set_issue=REFERENCE_SET_ISSUE, query_ids=None, gap_s=6.0, client_timeout_s=60.0,
                     stop_on_failures=False, commit=None):
    """Ask each search of the set without and with paired's header, one directly after the other, in two rounds,
    and write one JSON line for each request to out_path, a new file.

    The arm asked first in round 1 follows from the search's id, and round 2 asks the other first. The client
    sends one request at a time and none of them again, and each starts gap_s seconds or more after the answer
    before it, or after the client gave up on that answer: Dispatch may then still run the request before. A
    request that gets no search answer with status 200 is written as a failure, and the run goes on; with
    stop_on_failures it stops at the first request after which 3 or more of the last 20 failed. With commit,
    /healthz must name it before the first search, and the end line keeps what /healthz names after the last,
    or null if it cannot be read.
    """
    paired.check()
    if mode not in MODES:
        raise RunRefused(f"mode: expected one of {', '.join(MODES)}")
    if type(limit) is not int or not 1 <= limit <= 50:
        raise refused(SOURCE, "--limit must be an integer from 1 to 50")
    if bounded_number(gap_s) is None or gap_s < 0:
        raise refused(SOURCE, "expected finite nonnegative seconds")
    if bounded_number(client_timeout_s) is None or client_timeout_s <= 0:
        raise refused(SOURCE, "the client timeout must be positive and finite")
    check_search_url(base_url, "--url")
    _check_out(out_path)
    token = search_token(base_url, bearer_file, "--bearer-file", SOURCE)
    version, queries = _run_input(set_path, half=half, set_issue=set_issue)
    queries = _selected(queries, query_ids)
    for qid, _, _ in queries:
        public_token(qid, "query id", "query_id")
    dispatch = _TimedDispatch(base_url, token)
    dispatch.timeout = client_timeout_s
    if commit is not None:
        commit = checked_commit(commit).lower()
        if _healthz(dispatch) != commit:
            raise refused(SOURCE, "/healthz names another commit than --commit")
    plan = [(qid, text, filters, round_, order, arm) for round_ in ROUNDS for qid, text, filters in queries
            for order, arm in enumerate(pair_order(qid, round_), 1)]
    header = {"started_at": _now(), "program_version": SEARCH_QUALITY_VERSION, "url": server_address(base_url),
              "header": {"name": paired.name, "value": paired.value}, "mode": mode, "limit": limit, "half": half,
              "set_version": version, "searches": len(queries), "rounds": len(ROUNDS), "gap_s": float(gap_s),
              "client_timeout_s": float(client_timeout_s), "stop_on_failures": stop_on_failures, "commit": commit}
    try:
        stream = open(out_path, "x", encoding="utf-8")
    except OSError:
        raise refused(SOURCE, "cannot create the file that --out names") from None
    lines, recent, stopped, last_end = [], deque(maxlen=STOP_WINDOW), None, None
    with stream:
        _write(stream, {"paired_times": header})
        for number, (qid, text, filters, round_, order, arm) in enumerate(plan, 1):
            if last_end is not None and (remaining := last_end + gap_s - time.monotonic()) > 0:
                time.sleep(remaining)
            headers = {paired.name: paired.value} if arm == "on" else None
            at, started = _now(), time.monotonic()
            try:
                _, receipt, results = dispatch.search(search_parameters(text, filters, mode, limit), headers=headers)
            except RunRefused:
                receipt, results = {"at": at, "wall_ms": (time.monotonic() - started) * 1000, "took_ms": None,
                                    "status": None, "error": INVALID_ANSWER, "rerank_fallback": None,
                                    "degraded": None}, []
            last_end = time.monotonic()
            lines.append(_line(qid, text, arm, round_, order, receipt, results))
            _write(stream, lines[-1])
            recent.append(receipt["status"] != 200)
            if stop_on_failures and sum(recent) >= STOP_FAILURES:
                stopped = STOPPED
                break
            if number % STOP_WINDOW == 0:
                _progress(number, len(plan), recent)
        if stopped is not None or len(lines) % STOP_WINDOW:
            _progress(len(lines), len(plan), recent)
        end = {"ended_at": _now(), "requests": len(lines), "stopped": stopped}
        if commit is not None:
            try:
                end["healthz_after"] = _healthz(dispatch)
            except RunRefused:
                end["healthz_after"] = None
        _write(stream, {"paired_times_end": end})
    return PairedTimes(header, lines, end)


def _commit_changed(times):
    commit = times.header.get("commit")
    return commit is not None and times.end.get("healthz_after") != commit


def run_faults(times):
    """Why a run that came to its end is no good measure: each reason as the text of a refusal."""
    reasons = (
        (times.end["stopped"] is not None, f"stopped at {STOPPED}"),
        (_commit_changed(times), "/healthz names another commit after the last search, or cannot be read"),
        (not all(any(line["arm"] == arm and line["status"] == 200 for line in times.lines) for arm in ARMS),
         "an arm has no answer with status 200"))
    return [text for applies, text in reasons if applies]


def _is_line(row):
    return (set(row) == LINE_FIELDS and isinstance(row["search"], str) and row["arm"] in ARMS
            and type(row["round"]) is int and row["round"] in ROUNDS
            and (row["status"] is None or type(row["status"]) is int)
            and all(row[name] is None or isinstance(row[name], str) for name in ("error", "degraded"))
            and bounded_number(row["wall_ms"]) is not None
            and row["rerank_fallback"] in (None, *RERANK_FALLBACKS, "other")
            and type(row["chars"]) is int and row["chars"] >= 0 and type(row["keys_alone"]) is bool)


def read_times(path):
    """Read a file that run_paired_times wrote, whole or cut short: a last line without its newline is left out."""
    header, lines, end = None, [], None
    try:
        with open(path, encoding="utf-8") as stream:
            whole = (line for line in stream if line.endswith("\n"))
            for number, row in jsonl_object_lines(whole, "paired times", RunRefused):
                if number == 1:
                    header = row.get("paired_times")
                    if not isinstance(header, dict):
                        raise refused(SOURCE, "expected a paired times file")
                elif end is None and isinstance(row.get("paired_times_end"), dict) and len(row) == 1:
                    end = row["paired_times_end"]
                elif end is None and _is_line(row):
                    lines.append(row)
                else:
                    raise refused(SOURCE, "expected a paired times file")
    except (OSError, UnicodeError):
        raise refused(SOURCE, "cannot read the file") from None
    if header is None:
        raise refused(SOURCE, "expected a paired times file")
    return PairedTimes(header, lines, end)


def _median(ordered):
    return float(statistics.median(ordered)) if ordered else None


def _p95(ordered):
    return float(percentile(ordered, 0.95)) if ordered else None


def _interval(estimates):
    estimates.sort()
    return float(estimates[int(0.025 * len(estimates))]), float(estimates[int(0.975 * len(estimates)) - 1])


def _degraded(rows):
    counts = Counter(row["degraded"] if row["degraded"] in DEGRADED_REASONS else "other"
                     for row in rows if row["status"] == 200 and row["degraded"])
    return {reason: counts[reason] for reason in (*DEGRADED_REASONS, "other") if counts[reason]}


def _arm(rows):
    times = sorted(row["wall_ms"] for row in rows if row["status"] == 200)
    failed_5xx = sum(_is_5xx(row["status"]) for row in rows)
    timeouts = sum(row["status"] is None and row["error"] == "timeout" for row in rows)
    return {"requests": len(rows), "answered": len(times), "median_ms": _median(times), "p95_ms": _p95(times),
            "5xx": failed_5xx, "503": sum(row["status"] == 503 for row in rows), "timeouts": timeouts,
            "other": len(rows) - len(times) - failed_5xx - timeouts, "degraded": _degraded(rows)}


def _differences(rows):
    walls = {(row["search"], row["round"], row["arm"]): row["wall_ms"] for row in rows if row["status"] == 200}
    by_search = {}
    for (search, round_, arm), wall in walls.items():
        if arm == "on" and (search, round_, "off") in walls:
            by_search.setdefault(search, []).append(wall - walls[search, round_, "off"])
    return [sum(values) / len(values) for _, values in sorted(by_search.items())]


def _difference(values, seed, resamples):
    if not values:
        return {"searches": 0, "median_ms": None, "median_interval": None, "p95_ms": None, "p95_interval": None}
    rng, medians, p95s = random.Random(seed), [], []
    for _ in range(resamples):
        sample = sorted(rng.choices(values, k=len(values)))
        medians.append(statistics.median(sample))
        p95s.append(percentile(sample, 0.95))
    ordered = sorted(values)
    return {"searches": len(values), "median_ms": _median(ordered), "median_interval": _interval(medians),
            "p95_ms": _p95(ordered), "p95_interval": _interval(p95s)}


def _fallbacks(rows):
    answered = [row for row in rows if row["status"] == 200]
    reasons = [row["rerank_fallback"] for row in answered if row["rerank_fallback"] is not None]
    return {"answered": len(answered), "fell_back": len(reasons),
            "rate": len(reasons) / len(answered) if answered else None,
            "timed_out": reasons.count("timed_out"), "failed": reasons.count("failed")}


def _group(rows, seed, resamples):
    return {"searches": len({row["search"] for row in rows}),
            "arms": {arm: _arm([row for row in rows if row["arm"] == arm]) for arm in ARMS},
            "difference": _difference(_differences(rows), seed, resamples),
            "fallbacks": _fallbacks([row for row in rows if row["arm"] == "on"])}


def summarize(lines, *, seed=7, resamples=BOOTSTRAP_RESAMPLES):
    """Each arm's median and p95, the per-search difference on minus off with seeded bootstrap intervals over
    searches, the fallbacks among on-requests, the failures and the degraded answers: for all searches, for
    the searches of keys alone apart, and for the others by the length of their text.

    Times count answers with status 200 alone. A search's difference is the mean, over the rounds whose two
    requests both answered 200, of on minus off.
    """
    groups = {name: [] for name in GROUPS}
    for line in lines:
        groups["all"].append(line)
        groups[KEYS_ALONE if line["keys_alone"] else length_bucket(line["chars"])].append(line)
    return {"requests": len(lines), "seed": seed, "resamples": resamples,
            "groups": {name: _group(rows, seed, resamples) for name, rows in groups.items()}}


def _ms(value):
    return phrase("none") if value is None else round(value, 1)


def _span(interval):
    return phrase("none") if interval is None else message("{} to {}", _ms(interval[0]), _ms(interval[1]))


def _percent(rate):
    return phrase("none") if rate is None else message("{}%", round(100 * rate, 1))


def _degraded_text(arm, counts):
    reasons = counts["degraded"]
    text = message("arm {} {} of {}", choice(arm, ARMS), sum(reasons.values()), counts["answered"])
    if not reasons:
        return text
    return message("{} ({})", text, join(message("{} {}", choice(reason, (*DEGRADED_REASONS, "other")), count)
                                         for reason, count in reasons.items()))


def summary_lines(summary):
    """The summary as lines to print."""
    lines = [message("Paired times: requests {}, bootstrap seed {}, {} resamples",
                     summary["requests"], summary["seed"], summary["resamples"])]
    for name, group in summary["groups"].items():
        lines.append(message("Group {}: searches {}", _GROUP_NAMES[name], group["searches"]))
        for arm in ARMS:
            counts = group["arms"][arm]
            lines.append(message("  Arm {}: requests {}, answered {}, median {} ms, p95 {} ms, 5xx {}, 503 {}, "
                                 "client timeouts {}, other failures {}", choice(arm, ARMS), counts["requests"],
                                 counts["answered"], _ms(counts["median_ms"]), _ms(counts["p95_ms"]), counts["5xx"],
                                 counts["503"], counts["timeouts"], counts["other"]))
        lines.append(message("  Degraded answers: {}",
                             join(_degraded_text(arm, group["arms"][arm]) for arm in ARMS)))
        difference = group["difference"]
        lines.append(message("  On minus off, per search: searches {}, median {} ms (95% interval {}), "
                             "p95 {} ms (95% interval {})", difference["searches"], _ms(difference["median_ms"]),
                             _span(difference["median_interval"]), _ms(difference["p95_ms"]),
                             _span(difference["p95_interval"])))
        fallbacks = group["fallbacks"]
        lines.append(message("  Reranker fell back: {} of {} answered on-requests ({}), timed out {}, failed {}",
                             fallbacks["fell_back"], fallbacks["answered"], _percent(fallbacks["rate"]),
                             fallbacks["timed_out"], fallbacks["failed"]))
    return lines


def print_summary(times, *, seed=7):
    """Print the summary of times, after a line for each that holds: the run was cut short, it stopped early, or
    the server's commit was not the run's after the last request."""
    out = PublicOutput(print)
    if times.end is None:
        out.line(message("The file has no end line: the run was cut short"))
    else:
        if times.end.get("stopped") is not None:
            out.line(message("The run stopped at 3 or more failures in the last 20 requests"))
        if _commit_changed(times):
            out.line(message("The server's commit changed or could not be read after the last request"))
    for text in summary_lines(summarize(times.lines, seed=seed)):
        out.line(text)

