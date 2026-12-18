"""Measure candidate calls, keep text-free receipts, and replay a saved timeout."""

import copy
import http.client
import math
import time
import urllib.error
from collections import Counter
from dataclasses import dataclass, field

from analyze import percentile
from quality_gate import METRIC, NO_ESTIMATE, confident_class_loss, mode_numbers
from quality_run import RunRefused, standing_request
from quality_set import CLASSES, select_half

USAGE_FIELDS = frozenset(("billed_units", "input_tokens", "output_tokens", "total_tokens", "search_units"))
OUTCOMES = frozenset(("ok", "timeout", "http_error", "transport_error", "candidate_error",
                      "invalid_order", "invalid_response"))


@dataclass
class CandidateAnswer:
    """A qualified adapter's positions and reported evidence, not a provider response."""

    positions: list
    usage: dict = field(default_factory=dict)
    request_count: int | None = None
    http_status: int | None = None


def _number(value, label, *, positive=False, integer=False):
    try:
        finite = type(value) in (int, float) and math.isfinite(value)
    except OverflowError:
        finite = False
    if not finite or value < 0 or (positive and value == 0) or (integer and type(value) is not int):
        raise RunRefused(f"{label}: expected a finite {'positive' if positive else 'nonnegative'} number"
                         + (" with integer type" if integer else ""))
    return value


def _label(value, label):
    if not isinstance(value, str) or not value or not value.isascii() or any(c.isspace() for c in value):
        raise RunRefused(f"{label}: expected an explicit metadata identifier")
    if "://" in value:
        raise RunRefused(f"{label}: expected metadata, not an endpoint URL")
    return value


def _status(value):
    if value is not None and (type(value) is not int or not 100 <= value <= 599):
        raise RunRefused("HTTP status: expected null or an integer from 100 to 599")
    return value


def _http(receipt, status):
    receipt["http_status"] = _status(status)
    receipt["http_class"] = None if status is None else f"{status // 100}xx"


def _invoke(callback, *, model, deployment, timeout_ms, clock):
    receipt = {"model": model, "deployment": deployment, "timeout_ms": timeout_ms,
               "outcome": "ok", "error_class": None, "censored": False,
               "usage": {}, "request_count": None}
    _http(receipt, None)
    started = clock()
    value = None
    try:
        value = callback()
    except urllib.error.HTTPError as error:
        receipt.update(outcome="http_error", error_class="http")
        try:
            _http(receipt, error.code)
        except RunRefused:
            # urllib raises for any status http.client accepts (100 to 999); one outside the
            # status range is recorded as no status, and the search keeps its fused order.
            _http(receipt, None)
        error.close()
    except Exception as error:
        # Fixed classes only: even a custom exception's type name can contain private text.
        if isinstance(error, TimeoutError) or (isinstance(error, urllib.error.URLError)
                                               and isinstance(error.reason, TimeoutError)):
            receipt.update(outcome="timeout", error_class="timeout", censored=True)
        elif isinstance(error, (OSError, http.client.HTTPException)):
            receipt.update(outcome="transport_error", error_class="transport")
        else:
            receipt.update(outcome="candidate_error", error_class="candidate")
    receipt["wall_ms"] = _number((clock() - started) * 1000, "candidate wall time")
    if receipt["wall_ms"] >= timeout_ms:
        receipt.update(outcome="timeout", censored=True)
    return value, receipt


def _document(row, position):
    owner = row.get("owner") or {}
    issue_owned = owner.get("kind") == "issue" or bool(owner.get("key"))
    document_name = ""
    if row["kind"] == "document":
        source = (row.get("artifact") or {}) if issue_owned else owner
        document_name = source.get("name") or ""
    return {
        "position": position,
        "kind": row["kind"],
        "owner_key": (owner.get("key") or "") if issue_owned else "",
        "owner_title": (owner.get("title") or "") if issue_owned else "",
        "document_name": document_name,
        "snippet": row.get("snippet") or "",
    }


def _positions(order, size):
    if not isinstance(order, list):
        return None
    seen = set()
    for position in order:
        if type(position) is not int or not 0 <= position < size or position in seen:
            return None
        seen.add(position)
    return order + [position for position in range(size) if position not in seen]


def measurement_hook(candidate, *, model, deployment, timeout_ms, billing_unit=None, clock=time.monotonic):
    """Adapt candidate(query, project, documents) to (results, text-free receipt).

    A bare position list has unknown usage and request count. CandidateAnswer records reported
    evidence, including for malformed orders and late replies. The callback owns transport timeout
    enforcement; this hook records the capture bound and fails open on a late return or any fault.
    """
    model, deployment = _label(model, "model"), _label(deployment, "deployment")
    timeout_ms = _number(timeout_ms, "capture timeout", positive=True)
    if billing_unit is not None:
        _label(billing_unit, "billing unit")

    def rerank(query, project, results):
        documents = [_document(row, position) for position, row in enumerate(results)]
        answer, receipt = _invoke(lambda: candidate(query, project, documents), model=model,
                                  deployment=deployment, timeout_ms=timeout_ms, clock=clock)
        receipt["billing_unit"] = billing_unit
        order = answer
        if isinstance(answer, CandidateAnswer):
            order = answer.positions
            invalid = False
            try:
                _http(receipt, answer.http_status)
            except RunRefused:
                invalid = True
            try:
                if answer.request_count is not None:
                    receipt["request_count"] = _number(answer.request_count, "request count", integer=True)
            except RunRefused:
                invalid = True
            if not isinstance(answer.usage, dict):
                invalid = True
            else:
                for key in sorted(USAGE_FIELDS & answer.usage.keys()):
                    try:
                        receipt["usage"][key] = _number(answer.usage[key], "usage count")
                    except RunRefused:
                        invalid = True
            if invalid:
                # Keep valid billing/HTTP evidence, but never persist the malformed value.
                receipt["error_class"] = "invalid_response"
                if receipt["outcome"] == "ok":
                    receipt["outcome"] = "invalid_response"
            if receipt["outcome"] == "ok" and receipt["http_status"] is not None and not 200 <= receipt["http_status"] < 300:
                receipt.update(outcome="http_error", error_class="http")
        positions = _positions(order, len(results))
        if receipt["outcome"] == "ok" and positions is None:
            receipt.update(outcome="invalid_order", error_class="invalid_order")
        if receipt["outcome"] != "ok":
            positions = list(range(len(results)))
        receipt["positions"] = positions
        return [results[position] for position in positions], receipt

    return rerank


def search_receipt(record):
    """Select only timing/vector identity fields of searchRecordRead; perform no reads."""
    receipt = {key: record[key] for key in ("id", "embedder", "text_version", "total_us", "embed_us",
                                           "less_embed_us", "pipeline_version", "status", "http_status")}
    for key in ("id", "pipeline_version", "status"):
        _label(receipt[key], f"search {key}")
    if receipt["embedder"] is not None:
        _label(receipt["embedder"], "search embedder")
    if receipt["text_version"] is not None:
        _number(receipt["text_version"], "text version", integer=True)
    for key in ("total_us", "embed_us", "less_embed_us"):
        if receipt[key] is not None or key != "embed_us":
            _number(receipt[key], f"search {key}", integer=True)
    _status(receipt["http_status"])
    receipt["steps"] = []
    for step in record["steps"]:
        receipt["steps"].append({"name": _label(step["name"], "step name"),
                                 "us": _number(step["us"], "step time", integer=True),
                                 "outcome": _label(step["outcome"], "step outcome")})
    return receipt


def _receipts(run):
    receipts = [request["candidate"] for line in run.lines for request in line["requests"]
                if "candidate" in request]
    identities = set()
    for receipt in receipts:
        identities.add((_label(receipt["model"], "model"), _label(receipt["deployment"], "deployment")))
        _number(receipt["wall_ms"], "candidate wall time")
        _number(receipt["timeout_ms"], "capture timeout", positive=True)
        if receipt["outcome"] not in OUTCOMES or type(receipt["censored"]) is not bool:
            raise RunRefused("candidate receipt: invalid outcome or censoring flag")
        _status(receipt["http_status"])
        if receipt["request_count"] is not None:
            _number(receipt["request_count"], "request count", integer=True)
        for key in USAGE_FIELDS & receipt["usage"].keys():
            _number(receipt["usage"][key], "usage count")
    if len(identities) > 1:
        raise RunRefused("candidate receipts: expected one model and deployment")
    return receipts


def timing_summary(run):
    """Report a completed p95 only with successful samples and no censored attempts."""
    receipts = _receipts(run)
    successful = sorted(receipt["wall_ms"] for receipt in receipts
                        if receipt["outcome"] == "ok" and not receipt["censored"])
    censored = sum(receipt["censored"] for receipt in receipts)
    complete = bool(successful) and not censored
    return {"attempts": len(receipts), "successful_uncapped": len(successful), "censored": censored,
            "capture_bounds_ms": sorted({receipt["timeout_ms"] for receipt in receipts}),
            "outcomes": dict(sorted(Counter(receipt["outcome"] for receipt in receipts).items())),
            "complete": complete, "p95_ms": percentile(successful, .95) if complete else None}


def replay_timeout(run, timeout_ms):
    """Apply a selected timeout once to saved outcomes, preserving all measured evidence."""
    timeout_ms = _number(timeout_ms, "replay timeout", positive=True)
    receipts = _receipts(run)
    if any(timeout_ms > receipt["timeout_ms"] or "replay" in receipt for receipt in receipts):
        raise RunRefused("timeout replay: exceeds a capture bound or was already applied")
    replayed = copy.deepcopy(run)
    for line in replayed.lines:
        request = standing_request(line)
        if request is None or "candidate" not in request:
            continue
        receipt = request["candidate"]
        positions = receipt["positions"]
        if (_positions(positions, len(line["results"])) != positions
                or len(positions) != len(line["results"])):
            raise RunRefused("timeout replay: expected a complete saved position permutation")
        outcome = "timeout" if receipt["wall_ms"] >= timeout_ms else receipt["outcome"]
        receipt["replay"] = {"timeout_ms": timeout_ms, "outcome": outcome}
        if outcome != "ok":
            fused = [None] * len(positions)
            for position, row in zip(positions, line["results"]):
                fused[position] = row
            line["results"] = [dict(row, rank=rank) for rank, row in enumerate(fused, 1)]
    return replayed


def cost_summary(run, *, usage_source, price, volume):
    """Scale actual billed units per measured attempt by sourced calls in a volume window.

    Missing billed units or request counts remain unknown; partial costs are lower bounds,
    never a completed estimate. Replayed outcomes do not change measured billing evidence.
    """
    receipts = _receipts(run)
    if not receipts:
        raise RunRefused("candidate cost: no measured attempts")
    if not isinstance(usage_source, str) or not usage_source.strip():
        raise RunRefused("candidate cost: measured usage needs a source")
    for record in (price, volume):
        if not isinstance(record.get("source"), str) or not record["source"].strip():
            raise RunRefused("candidate cost: price and volume need sources")
    unit = _label(price["unit"], "price unit")
    if any((receipt["model"], receipt["deployment"], receipt["billing_unit"])
           != (price["model"], price["deployment"], unit) for receipt in receipts):
        raise RunRefused("candidate cost: price model, deployment or unit differs from the measurement")
    usd = _number(price["usd"], "price")
    units = _number(price["units"], "price units", positive=True)
    calls = _number(volume["calls"], "volume calls", integer=True)
    window_s = _number(volume["window_s"], "volume window", positive=True)
    billed = sum(receipt["usage"].get("billed_units", 0) for receipt in receipts)
    unknown_billing = sum("billed_units" not in receipt["usage"] for receipt in receipts)
    unknown_requests = sum(receipt["request_count"] is None for receipt in receipts)
    measured_usd = _number(billed * usd / units, "measured cost")
    per_call = measured_usd / len(receipts)
    per_window = _number(per_call * calls, "window cost")
    per_day = _number(per_window * 86400 / window_s, "daily cost")
    return {"attempts": len(receipts), "request_count": sum(receipt["request_count"] or 0 for receipt in receipts),
            "unknown_request_counts": unknown_requests, "unknown_billed_units": unknown_billing,
            "billed_units": billed, "complete": not unknown_billing and not unknown_requests,
            "measured_usd": measured_usd, "usd_per_call": per_call,
            "usd_per_window": per_window, "usd_per_day": per_day,
            "price": {key: price[key] for key in ("model", "deployment", "unit", "usd", "units", "source")},
            "volume": {key: volume[key] for key in ("calls", "window_s", "source")}, "usage_source": usage_source}


def _shape(value):
    """Keep JSON types and nesting only, including neither object keys nor scalar values."""
    if isinstance(value, dict):
        shapes = [_shape(item) for item in value.values()]
        kind = "object"
    elif isinstance(value, list):
        shapes = [_shape(item) for item in value]
        kind = "array"
    else:
        if value is None:
            kind = "null"
        elif type(value) is bool:
            kind = "boolean"
        elif type(value) in (int, float):
            kind = "number"
        elif isinstance(value, str):
            kind = "string"
        else:
            kind = "other"
        return {"type": kind}
    return {"type": kind, "items": sorted(shapes, key=repr)}


def capture(transport, *, model, deployment, timeout_ms, clock=time.monotonic):
    """Record one callback's (HTTP status, decoded body) as type-only evidence.

    Authentication, HTTP requests and decoding belong to the callback, not this recorder.
    This does not qualify a provider parser or install a working adapter.
    """
    model, deployment = _label(model, "model"), _label(deployment, "deployment")
    timeout_ms = _number(timeout_ms, "capture timeout", positive=True)
    answer, receipt = _invoke(transport, model=model, deployment=deployment, timeout_ms=timeout_ms, clock=clock)
    receipt["response_shape"] = None
    if isinstance(answer, tuple) and len(answer) == 2:
        try:
            _http(receipt, answer[0])
        except RunRefused:
            if receipt["outcome"] == "ok":
                receipt.update(outcome="invalid_response", error_class="invalid_response")
        else:
            receipt["response_shape"] = _shape(answer[1])
            if receipt["outcome"] == "ok" and (answer[0] is None or not 200 <= answer[0] < 300):
                receipt.update(outcome="http_error", error_class="http")
    elif receipt["outcome"] == "ok":
        receipt.update(outcome="invalid_response", error_class="invalid_response")
    return receipt


def tuning_skipped_classes(query_set, raw_paired):
    """Choose class skips from the raw candidate's timeout-replayed tuning estimates."""
    tuning = select_half(query_set, "tuning")
    sizes = Counter(query.query_class for query in tuning.queries if query.part == "a")
    return [
        name for name in CLASSES
        if confident_class_loss(sizes[name], raw_paired.get(("a", name, "tuning"), {}).get(METRIC, NO_ESTIMATE).hi)
    ]


def tuning_verdict(query_set, effective_paired, aimed=()):
    """Gate rescored tuning estimates after the caller restores skipped classes to fused order."""
    tuning = select_half(query_set, "tuning")
    sizes = Counter(query.query_class for query in tuning.queries if query.part == "a")
    return mode_numbers(effective_paired, aimed, sizes, half="tuning")
