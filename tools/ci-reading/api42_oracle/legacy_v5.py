"""Offline validation of the native legacy v5 conformance documents.

The legacy contract validates demand, its execution projection, assignments,
then whole-part report histories, in that order. It is not an API42 operation
and registers no handler. A valid assignment without a report has no current
item state. A refused part contributes no validated state, including states of
otherwise valid entries in that part.

Accounting values derived from a workload are supplied synthetic premises.
This module checks their wire forms and internal consistency, not a nonexistent
workload, actual source coverage or measured service. Evidence references bind
metadata only here. No receipt or production-proof credit is produced.
"""

import datetime
from fractions import Fraction
import re

from . import kernel


_RESOURCES = ("core", "graphql")
_CAPS = {"core": 1000, "graphql": 1000}
_DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
_REVISION = re.compile(r"[0-9a-f]{40}")
_POSITIVE = re.compile(r"[1-9][0-9]*")
_ITEM = re.compile(r"item-[0-9]{1,6}")
_TIME = re.compile(r"([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2}):([0-9]{2})(?:\.([0-9]{1,9}))?(?:Z|\+00:00)")
_PEAK_TIME = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{9}Z")
_RATIONAL = re.compile(r"(0|[1-9][0-9]*)(?:/([1-9][0-9]*))?")
_SECOND = 1000000000
_HOUR = 3600 * _SECOND
_EPOCH_DAY = datetime.date(1970, 1, 1).toordinal()
_PROJECTION_FIELDS = ("item_id", "read_mode", "release_at", "window", "selection", "page_sizes")
_PART_FIELDS = ("item_id", "read_mode", "selection", "page_sizes", "read_window")
_READING_CODES = frozenset((
    "demand_missing", "demand_invalid", "week_mismatch", "reader_binding", "pace_threshold",
    "service_unproven", "headroom_unknown", "cost_unknown", "source_coverage", "roster_unmapped",
    "unread_at_week_end", "unreadable_job",
))


def _require(condition, message):
    if not condition:
        raise ValueError(message)


def _object(value, fields):
    _require(isinstance(value, dict) and set(value) == set(fields),
             "An object must have exactly these members: " + ", ".join(fields))
    return value


def _array(value, *, nonempty=False):
    _require(isinstance(value, list) and (value or not nonempty), "An array has an invalid shape.")
    return value


def _text(value):
    _require(isinstance(value, str) and bool(value), "A nonempty string is required.")
    return value


def _matches(pattern, value):
    _require(isinstance(value, str) and pattern.fullmatch(value) is not None,
             "A string has an invalid wire form.")
    return value


def _integer(value, *, minimum=0):
    _require(type(value) is int and value >= minimum, "An integer is outside its permitted range.")
    return value


def _version(value):
    _require(type(value) is int and value == 1, "The schema version must be integer 1.")


def _instant(value, *, peak=False):
    _text(value)
    match = _TIME.fullmatch(value)
    _require(match is not None and kernel.is_rfc3339_date_time(value), "A UTC timestamp is invalid.")
    if peak:
        _require(_PEAK_TIME.fullmatch(value) is not None, "A peak timestamp must retain nine fractional digits.")
    year, month, day, hour, minute, second = (int(part) for part in match.groups()[:6])
    days = datetime.date(year, month, day).toordinal() - _EPOCH_DAY
    return ((days * 24 + hour) * 3600 + minute * 60 + second) * _SECOND + int(
        (match.group(7) or "").ljust(9, "0"))


def _interval(value):
    _object(value, ("start", "end"))
    start, end = _instant(value["start"]), _instant(value["end"])
    _require(start < end, "An interval must have positive duration.")
    return start, end


def _resource_map(value, *, nullable=False, minimum=0):
    _object(value, _RESOURCES)
    for resource in _RESOURCES:
        if value[resource] is not None or not nullable:
            _integer(value[resource], minimum=minimum)
    return value


def _evidence(value):
    _object(value, ("digest", "files"))
    _matches(_DIGEST, value["digest"])
    for file in _array(value["files"], nonempty=True):
        _object(file, ("artifact", "version", "digest"))
        _text(file["artifact"])
        _matches(_POSITIVE, file["version"])
        _matches(_DIGEST, file["digest"])
    _require(value["digest"] == kernel.canonical_digest(value["files"]), "The evidence reference digest is stale.")


def _source_digest(document):
    _matches(_DIGEST, document["source_digest"])
    _require(document["source_digest"] == kernel.canonical_digest(
        {key: value for key, value in document.items() if key != "source_digest"}),
        "The document source digest is stale.")


def _selection(value):
    _object(value, ("list_partition_seconds", "classes"))
    _integer(value["list_partition_seconds"], minimum=1)
    identities = set()
    for entry in _array(value["classes"], nonempty=True):
        _object(entry, ("class_id", "events", "workflow_paths", "attempts", "take"))
        identity = _text(entry["class_id"])
        _require(identity not in identities, "Selection class IDs must be unique.")
        identities.add(identity)
        for event in _array(entry["events"], nonempty=True):
            _text(event)
        if entry["workflow_paths"] is not None:
            for path in _array(entry["workflow_paths"]):
                _text(path)
        _require(entry["attempts"] in ("first", "all"), "A selection has an invalid attempt mode.")
        if entry["take"] != "all":
            _integer(entry["take"], minimum=1)


def _window(value):
    _object(value, ("selector", "start", "end", "merge_count", "duration_seconds"))
    selector = value["selector"]
    if selector == "explicit_interval":
        _interval({"start": value["start"], "end": value["end"]})
        _require(value["merge_count"] is None and value["duration_seconds"] is None,
                 "An explicit interval has no merge count or duration selector.")
    elif selector in ("after_change", "worst_100_merges"):
        _integer(value["merge_count"])
        _require(value["merge_count"] == 100 and value["end"] is None and value["duration_seconds"] is None,
                 "A merge window must select one hundred later merges.")
        if selector == "after_change":
            _instant(value["start"])
        else:
            _require(value["start"] is None, "A worst-merge selector has no fixed start.")
    elif selector == "worst_interval":
        _integer(value["duration_seconds"], minimum=1)
        _require(value["start"] is None and value["end"] is None and value["merge_count"] is None,
                 "A worst interval has only a duration selector.")
    else:
        raise ValueError("A window has an unknown selector.")


def _service(value, items):
    _object(value, ("core", "graphql", "measurement", "evidence_ref"))
    for resource in _RESOURCES:
        _integer(value[resource])
    measurement = _object(value["measurement"], (
        "run_ids", "start", "end", "core_units", "graphql_units", "items_digest", "slice_transitions"))
    for run_id in _array(measurement["run_ids"], nonempty=True):
        _matches(_POSITIVE, run_id)
    start, end = _interval({"start": measurement["start"], "end": measurement["end"]})
    _require(end - start >= _HOUR, "A service interval must span at least one hour.")
    _integer(measurement["slice_transitions"], minimum=1)
    _require(measurement["items_digest"] == kernel.canonical_digest(items), "The service items digest is stale.")
    for resource in _RESOURCES:
        units = _integer(measurement[resource + "_units"])
        _require(value[resource] == units * _HOUR // (end - start), "A service rate disagrees with its measurement.")
    _evidence(value["evidence_ref"])


def _demand(value):
    """Validate step 1 and return its complete source/roster reasons."""
    _object(value, (
        "schema_version", "source_digest", "producer_revision", "requests", "week", "repository", "reader",
        "caps", "pace_pause_used", "proven_service", "items"))
    _version(value["schema_version"])
    _source_digest(value)
    _matches(_REVISION, value["producer_revision"])
    start, end = _interval(value["week"])
    _require(end - start == 168 * _HOUR, "The demand week must span exactly 168 hours.")
    _object(value["repository"], ("name", "default_branch"))
    _text(value["repository"]["name"])
    _text(value["repository"]["default_branch"])
    _object(value["reader"], ("workflow_path", "callers"))
    workflow = _text(value["reader"]["workflow_path"])
    _require(workflow.startswith(".github/workflows/") and "/" not in workflow[len(".github/workflows/"):],
             "The reader workflow path must name one workflow file.")
    _object(value["reader"]["callers"], _RESOURCES)
    _resource_map(value["caps"])
    _resource_map(value["pace_pause_used"], minimum=1)
    reasons = []
    if value["caps"] != _CAPS or any(value["reader"]["callers"][resource] !=
            "actions-run/" + workflow.rsplit("/", 1)[1] + "/" + resource for resource in _RESOURCES):
        reasons.append(("reader_binding", None))
    items, requests = _array(value["items"]), _array(value["requests"])
    if not items or not requests:
        return [("demand_missing", None)]
    ids = set()
    coefficients = ("fixed", "per_attempt", "per_archive", "per_fallback_job", "per_jobs_page",
                    "per_runs_page", "per_merge", "per_cohort_page")
    for item in items:
        _object(item, ("item_id", "kind", "source", "read_mode", "release_at", "window", "cost_rule",
                       "fixed_cost", "page_sizes", "selection", "evidence_ref"))
        identity = _matches(_ITEM, item["item_id"])
        _require(identity not in ids, "Demand item IDs must be unique.")
        ids.add(identity)
        _require(_text(item["source"]).startswith("dispatch://"), "An item must identify its requesting source.")
        _require(item["kind"] in ("r1_window", "dispatch"), "An item has an unknown kind.")
        _require(item["read_mode"] in ("full", "skip_archives"), "An item has an unknown read mode.")
        if item["release_at"] is not None:
            _require(_instant(item["release_at"]) < end, "An item cannot be released at or after the week end.")
        if item["window"] is None:
            _require(item["kind"] == "dispatch" and item["release_at"] is not None and
                     item["cost_rule"] is None and item["page_sizes"] is None and item["selection"] is None,
                     "A fixed dispatch has an invalid item shape.")
            _resource_map(item["fixed_cost"])
        else:
            _window(item["window"])
            _require(item["fixed_cost"] is None, "A window cannot substitute a fixed cost.")
            _object(item["page_sizes"], ("jobs", "runs", "cohort"))
            for size in item["page_sizes"].values():
                _integer(size, minimum=1)
            _selection(item["selection"])
            _object(item["cost_rule"], _RESOURCES)
            for resource in _RESOURCES:
                _object(item["cost_rule"][resource], coefficients)
                for coefficient in item["cost_rule"][resource].values():
                    _integer(coefficient)
        if item["evidence_ref"] is None:
            reasons.append(("cost_unknown", identity))
        else:
            _evidence(item["evidence_ref"])
    mapped, request_ids = set(), set()
    for request in requests:
        _object(request, ("request_id", "source", "source_version", "source_digest", "item_ids"))
        identity = _text(request["request_id"])
        _require(identity not in request_ids, "Request IDs must be unique.")
        request_ids.add(identity)
        _require(_text(request["source"]).startswith("dispatch://"), "A request must identify its source.")
        if request["source_version"] is not None:
            _integer(request["source_version"], minimum=1)
        _matches(_DIGEST, request["source_digest"])
        item_ids = _array(request["item_ids"])
        for item_id in item_ids:
            _require(isinstance(item_id, str) and item_id in ids, "A roster entry names an absent demand item.")
        _require(len(set(item_ids)) == len(item_ids), "A roster entry repeats an item.")
        if not item_ids:
            reasons.append(("roster_unmapped", None))
        mapped.update(item_ids)
    reasons.extend(("roster_unmapped", item_id) for item_id in ids - mapped)
    try:
        _service(value["proven_service"], items)
    except ValueError:
        reasons.append(("service_unproven", None))
    return reasons


def _projection(demand):
    return {
        "schema_version": 1,
        "demand_digest": demand["source_digest"],
        "week": demand["week"],
        "caps": demand["caps"],
        "pace_pause_used": demand["pace_pause_used"],
        "items": [{field: item[field] for field in _PROJECTION_FIELDS} for item in demand["items"]],
    }


def _part_ids(value):
    """Retain original assigned IDs for whole-part refusals, even unknown IDs."""
    if not isinstance(value, dict) or not isinstance(value.get("items"), list):
        return (None,)
    ids = [item["item_id"] for item in value["items"]
           if isinstance(item, dict) and isinstance(item.get("item_id"), str)]
    return tuple(dict.fromkeys(ids)) or (None,)


def _assignment(record, projection, demand, execution_digest):
    _object(record, ("part_digest", "execution_digest", "part", "requests"))
    part = _object(record["part"], ("execution_digest", "caps", "items"))
    _require(record["part_digest"] == kernel.canonical_digest(part), "The part digest is stale.")
    _require(record["execution_digest"] == part["execution_digest"] == execution_digest,
             "An assignment names another execution.")
    _require(kernel.json_equal(part["caps"], _CAPS), "The part caps differ from the reader constants.")
    items = _array(part["items"], nonempty=True)
    projection_items = {item["item_id"]: item for item in projection["items"]}
    demand_items = {item["item_id"]: item for item in demand["items"]}
    owners = {request["request_id"]: request for request in demand["requests"]}
    ids = []
    for item in items:
        _object(item, _PART_FIELDS)
        identity = _text(item["item_id"])
        _require(identity not in ids and identity in projection_items, "A part item is repeated or absent from the projection.")
        ids.append(identity)
    mapping = record["requests"]
    _require(isinstance(mapping, dict) and set(mapping) == set(ids), "The assignment request keys differ from its item IDs.")
    for item in items:
        identity = item["item_id"]
        projected = projection_items[identity]
        for field in ("read_mode", "selection", "page_sizes"):
            _require(kernel.json_equal(item[field], projected[field]), "An assigned field differs from the projection.")
        request_id = mapping[identity]
        _require(isinstance(request_id, str) and request_id in owners, "An assignment names an absent request.")
        owner = owners[request_id]
        _require(identity in owner["item_ids"] and owner["source"] == demand_items[identity]["source"],
                 "The assignment does not name the item's owning request.")
        if projected["window"] is None:
            _require(item["read_window"] is None, "A fixed dispatch has no read window.")
        else:
            start, end = _interval(item["read_window"])
            if projected["window"]["selector"] == "worst_interval":
                _require(end - start == projected["window"]["duration_seconds"] * _SECOND,
                         "The production interval differs from the requested duration.")
    return part


def _identity(value):
    _matches(_POSITIVE, value["run_id"])
    _integer(value["run_attempt"], minimum=1)
    return int(value["run_id"]), value["run_attempt"]


def _entry(entry, item):
    _object(entry, ("item_id", "read_window", "state", "slices", "unreadable_jobs", "unread_reason"))
    _require(entry["item_id"] == item["item_id"] and kernel.json_equal(entry["read_window"], item["read_window"]),
             "A report entry differs from its assigned item.")
    slices = _array(entry["slices"], nonempty=True)
    if item["read_window"] is None:
        _require(len(slices) == 1, "A fixed dispatch must have exactly one slice.")
        boundaries = [(None, None)]
    else:
        start, end = _interval(item["read_window"])
        width = item["selection"]["list_partition_seconds"] * _SECOND
        count = (end - start + width - 1) // width
        _require(len(slices) == count, "The slices do not cover the whole assigned window.")
        boundaries = [(start + index * width, min(end, start + (index + 1) * width))
                      for index in range(count)]
    unreadable = 0
    states = []
    for slice_, (start, end) in zip(slices, boundaries):
        _object(slice_, ("start", "end", "state", "unreadable_jobs"))
        if start is None:
            _require(slice_["start"] is None and slice_["end"] is None, "A fixed slice has null boundaries.")
        else:
            _require(_instant(slice_["start"]) == start and _instant(slice_["end"]) == end,
                     "The slice boundaries differ from the ordered list partition.")
        state = slice_["state"]
        _require(state in ("complete", "unreadable", "pending"), "A slice has an unknown state.")
        count = _integer(slice_["unreadable_jobs"])
        _require(count == 0 or state == "unreadable", "Only an unreadable slice can have unreadable jobs.")
        unreadable += count
        states.append(state)
    _integer(entry["unreadable_jobs"])
    _require(entry["unreadable_jobs"] == unreadable, "The unreadable-job summary differs from its slices.")
    state = "complete" if all(state == "complete" for state in states) else (
        "not_started" if all(state == "pending" for state in states) else "partial")
    _require(entry["state"] == state, "The entry state differs from its slice states.")
    if state == "complete":
        _require(entry["unread_reason"] is None, "A complete entry must have no unread reason.")
    else:
        _require(entry["unread_reason"] in ("budget_paused", "timeout", "cancelled", "failed", "unreadable_job"),
                 "An unfinished entry must have a valid unread reason.")


def _history(reports, part, part_digest):
    """Validate identities, the numeric single chain, then all report entries."""
    identities = {}
    for report in reports:
        _require(isinstance(report, dict) and "run_id" in report and "run_attempt" in report,
                 "A report must identify its run and attempt.")
        identity = _identity(report)
        _require(identity not in identities, "Two reports share a run and attempt identity.")
        identities[identity] = report
    roots, successors = [], {}
    for identity, report in identities.items():
        _require("continues" in report, "A report must specify its predecessor or null.")
        predecessor = report["continues"]
        if predecessor is None:
            roots.append(identity)
        else:
            _object(predecessor, ("run_id", "run_attempt"))
            previous = _identity(predecessor)
            _require(previous in identities and previous < identity, "A continuation must name a lower identity of the same part.")
            _require(previous not in successors, "A report history cannot fork.")
            successors[previous] = identity
    _require(len(roots) == 1, "A report history must have exactly one root.")
    chain = []
    current = roots[0]
    while True:
        chain.append(identities[current])
        if current not in successors:
            break
        current = successors[current]
    _require(len(chain) == len(reports), "Every report must belong to the one continuation chain.")
    previous = None
    for report in chain:
        _object(report, ("schema_version", "run_id", "run_attempt", "part_digest", "part", "continues", "items"))
        _version(report["schema_version"])
        _require(report["part_digest"] == part_digest and kernel.json_equal(report["part"], part) and
                 kernel.canonical_digest(report["part"]) == part_digest, "A report does not bind the assigned part.")
        entries = _array(report["items"])
        _require(len(entries) == len(part["items"]), "The report does not hold exactly its part's entries.")
        for index, (entry, item) in enumerate(zip(entries, part["items"])):
            _entry(entry, item)
            if previous is not None:
                for old, new in zip(previous["items"][index]["slices"], entry["slices"]):
                    if old["state"] == "complete":
                        _require(kernel.json_equal(old, new), "A completed slice cannot regress or change.")
        previous = report
    return [{"item_id": entry["item_id"], "state": entry["state"]} for entry in chain[-1]["items"]]


def _rational(value):
    _require(isinstance(value, str), "A peak must use an exact canonical rational string.")
    match = _RATIONAL.fullmatch(value)
    _require(match is not None, "A peak has an invalid rational wire form.")
    numerator = int(match.group(1))
    denominator = int(match.group(2)) if match.group(2) is not None else 1
    fraction = Fraction(numerator, denominator)
    _require(value == str(fraction), "A rational must be reduced and omit a denominator of one.")
    return fraction


def _peak(value):
    _object(value, ("interval_start", "interval_end", "units_or_bound"))
    start, end = _instant(value["interval_start"], peak=True), _instant(value["interval_end"], peak=True)
    _require(start < end, "A peak interval must have positive duration.")
    return _rational(value["units_or_bound"])


def _peaks(value):
    previous = None
    for peak in _array(value, nonempty=True):
        _peak(peak)
        start = _instant(peak["interval_start"], peak=True)
        _require(previous is None or previous < start, "Reset peaks must have unique ordered starts.")
        previous = start


def _ordered_strings(value):
    strings = _array(value)
    for string in strings:
        _text(string)
    _require(strings == sorted(set(strings), key=lambda string: string.encode("utf-8")),
             "Strings must be unique and ordered by UTF-8 bytes.")
    return strings


def _budget(value):
    counters = ("raw_requests", "free_requests", "charged_rest_units", "graphql_points", "unknown_requests", "bounded_units")
    _object(value, (
        "budget_owner_kind", "budget_owner_id", "rate_resource", *counters, "rolling_peak", "reset_window_peaks",
        "content_minute_peak", "content_hour_peak", "applicable_limits", "missing_contributions", "modeled_callers",
        "rolling_peak_without_modeled", "reset_window_peaks_without_modeled", "verdict"))
    _require(value["budget_owner_kind"] in ("actions_repository", "app_installation", "anonymous_egress", "unknown"),
             "A budget has an unknown owner kind.")
    _text(value["budget_owner_id"])
    if value["rate_resource"] is not None:
        _text(value["rate_resource"])
    for counter in counters:
        _integer(value[counter])
    _require(value["free_requests"] <= value["raw_requests"] and value["unknown_requests"] <= value["raw_requests"],
             "A request subset exceeds the raw request count.")
    _peak(value["rolling_peak"])
    _peaks(value["reset_window_peaks"])
    limits = _object(value["applicable_limits"], (
        "primary_hourly_limit", "content_minute_limit", "content_hour_limit", "evidence_ref"))
    unknown_limit = False
    failing = False
    for limit_name, peak_name in (("primary_hourly_limit", "rolling_peak"),
                                  ("content_minute_limit", "content_minute_peak"),
                                  ("content_hour_limit", "content_hour_peak")):
        limit = _object(limits[limit_name], ("status", "value"))
        status = limit["status"]
        _require(status in ("known", "unknown", "not_applicable"), "A limit has an unknown status.")
        _require(limit_name != "primary_hourly_limit" or status != "not_applicable", "A primary limit cannot be inapplicable.")
        if status == "known":
            _integer(limit["value"], minimum=1)
        else:
            _require(limit["value"] is None, "An unknown or inapplicable limit has a null value.")
        if status == "not_applicable":
            _require(value[peak_name] is None, "An inapplicable content limit has a null peak.")
        else:
            units = _peak(value[peak_name])
            unknown_limit |= status == "unknown"
            if status == "known":
                failing |= units * 5 > limit["value"] * 4
                if limit_name == "primary_hourly_limit":
                    failing |= any(_rational(peak["units_or_bound"]) * 5 > limit["value"] * 4
                                   for peak in value["reset_window_peaks"])
    if limits["evidence_ref"] is None:
        _require(all(limits[name]["status"] == "unknown" for name in
                     ("primary_hourly_limit", "content_minute_limit", "content_hour_limit")),
                 "Missing limit evidence requires unknown limits.")
    else:
        _evidence(limits["evidence_ref"])
    previous = None
    missing = _array(value["missing_contributions"])
    for contribution in missing:
        _object(contribution, ("caller_id", "reason", "intervals"))
        caller = _text(contribution["caller_id"])
        reason = contribution["reason"]
        _require(reason in ("unknown_load", "unbounded", "missing_bound", "missing_content_units",
                            "missing_arrival_mapping", "coverage_gap", "unplaced_event"),
                 "A missing contribution has an unknown reason.")
        key = caller.encode("utf-8"), reason.encode("utf-8")
        _require(previous is None or previous <= key, "Missing contributions must be ordered by caller and reason.")
        previous = key
        last_start = None
        for interval in _array(contribution["intervals"]):
            start, _ = _interval(interval)
            _require(last_start is None or last_start <= start, "Missing intervals must be ordered by start.")
            last_start = start
    modeled = _ordered_strings(value["modeled_callers"])
    if modeled:
        without = _peak(value["rolling_peak_without_modeled"])
        _peaks(value["reset_window_peaks_without_modeled"])
        _require(without <= _rational(value["rolling_peak"]["units_or_bound"]),
                 "Removing modeled callers cannot increase the rolling peak.")
    else:
        _require(value["rolling_peak_without_modeled"] is None and value["reset_window_peaks_without_modeled"] is None,
                 "Without-modeled peaks must be null when there are no modeled callers.")
    verdict = "fail" if failing else ("incomplete" if missing or unknown_limit else "pass")
    _require(value["verdict"] == verdict, "A budget verdict disagrees with its known limits or missing contributions.")
    resource = value["rate_resource"]
    return (value["budget_owner_kind"].encode("utf-8"), value["budget_owner_id"].encode("utf-8"),
            resource is not None, b"" if resource is None else resource.encode("utf-8"))


def _work(value):
    for name in ("required", "completed", "unread"):
        _resource_map(value[name], nullable=True)
    for resource in _RESOURCES:
        required, completed, unread = (value[name][resource] for name in ("required", "completed", "unread"))
        if all(count is not None for count in (required, completed, unread)):
            _require(required == completed + unread, "Required work must equal completed plus unread work.")
    if value["unreadable_jobs"] is not None:
        _integer(value["unreadable_jobs"])


def _reading(value):
    _object(value, (
        "claim_scope", "service_model", "source_digest", "producer_revision", "required", "completed", "unread",
        "unreadable_jobs", "items", "hours", "reasons", "verdict"))
    _require(value["claim_scope"] == "weekly_throughput" and value["service_model"] == "measured_unit_time",
             "A reading result must retain its throughput scope and service model.")
    valid_demand = value["source_digest"] is not None
    if valid_demand:
        _matches(_DIGEST, value["source_digest"])
        _matches(_REVISION, value["producer_revision"])
    else:
        _require(value["producer_revision"] is None, "A result without valid demand has no producer revision.")
    _work(value)
    items = _array(value["items"])
    hours = _array(value["hours"])
    _require((len(hours) == 168 and bool(items)) if valid_demand else (not hours and not items),
             "A valid demand result must hold its items and all 168 hours.")
    ids, previous = set(), None
    for item in items:
        _object(item, ("item_id", "release_window", "cost_windows", "released_at", "finished_at", "required",
                       "completed", "unread", "unreadable_jobs"))
        identity = _matches(_ITEM, item["item_id"])
        _require(identity not in ids, "Reading item IDs must be unique.")
        ids.add(identity)
        if item["release_window"] is None:
            _require(item["cost_windows"] is None, "A fixed dispatch has no cost windows.")
        else:
            _interval(item["release_window"])
            _object(item["cost_windows"], _RESOURCES)
            for interval in item["cost_windows"].values():
                _interval(interval)
        released = _instant(item["released_at"])
        _require(released % _HOUR == 0, "An item is served from an hour boundary.")
        key = released, identity.encode("utf-8")
        _require(previous is None or previous < key, "Reading items must be in release and item-ID order.")
        previous = key
        _work(item)
        unfinished = item["unreadable_jobs"] is None or item["unreadable_jobs"] > 0 or any(
            item[name][resource] is None or (name == "unread" and item[name][resource] > 0)
            for name in ("required", "completed", "unread") for resource in _RESOURCES)
        if unfinished:
            _require(item["finished_at"] is None, "An unfinished or unknown item cannot have a finish time.")
        else:
            _require(_instant(item["finished_at"]) > released and _instant(item["finished_at"]) % _HOUR == 0,
                     "A finish time must end a service hour after release.")
    previous = None
    for hour in hours:
        _object(hour, ("start", "headroom", "served", "queued"))
        start = _instant(hour["start"])
        _require(start % _HOUR == 0 and (previous is None or start == previous + _HOUR),
                 "The reading hours must form one contiguous hourly grid.")
        previous = start
        for name in ("headroom", "served", "queued"):
            _resource_map(hour[name], nullable=True)
        for resource in _RESOURCES:
            served = hour["served"][resource]
            for name in ("headroom", "queued"):
                bound = hour[name][resource]
                if served is not None and bound is not None:
                    _require(served <= bound, "Hourly service exceeds queued work or headroom.")
    if valid_demand:
        for name in ("required", "completed", "unread"):
            for resource in _RESOURCES:
                counts = [item[name][resource] for item in items]
                total = None if any(count is None for count in counts) else sum(counts)
                _require(value[name][resource] == total, "Reading totals disagree with their items.")
        counts = [item["unreadable_jobs"] for item in items]
        _require(value["unreadable_jobs"] == (None if None in counts else sum(counts)),
                 "The reading unreadable-job total disagrees with its items.")
        for resource in _RESOURCES:
            served = [hour["served"][resource] for hour in hours]
            total = None if None in served else sum(served)
            _require(value["completed"][resource] == total, "Completed work disagrees with hourly service.")
    reasons = _array(value["reasons"])
    for reason in reasons:
        _object(reason, ("code", "item_id"))
        _require(reason["code"] in _READING_CODES and (reason["item_id"] is None or
                 isinstance(reason["item_id"], str)), "A reading reason is invalid.")
    normalized = [{"code": reason.code, "item_id": reason.item_id} for reason in kernel.normalize_reasons(reasons)]
    _require(kernel.json_equal(reasons, normalized), "Reading reasons must be unique and canonically ordered.")
    known_failure = any(reason["code"] == "unread_at_week_end" for reason in reasons) or any(
        row["unreadable_jobs"] is not None and row["unreadable_jobs"] > 0 or
        any(count is not None and count > 0 for count in row["unread"].values()) for row in [value, *items])
    unknown = any(row["unreadable_jobs"] is None or any(count is None for name in ("required", "completed", "unread")
                  for count in row[name].values()) for row in [value, *items])
    _require(not unknown or bool(reasons), "Unknown work requires an explicit reason.")
    verdict = "fail" if known_failure else ("incomplete" if reasons else "pass")
    _require(value["verdict"] == verdict, "The reading verdict must retain known-failure precedence.")


def _accounting(accounting, expected_run_identities=None):
    _object(accounting, ("schema_version", "source_digest", "producer_revision", "streams"))
    _version(accounting["schema_version"])
    _source_digest(accounting)
    _matches(_REVISION, accounting["producer_revision"])
    streams = _array(accounting["streams"])
    identities = []
    for stream in streams:
        _object(stream, ("run_identity", "budgets", "reading_demand_result"))
        identity = _matches(_DIGEST, stream["run_identity"])
        identities.append(identity)
        previous = None
        for budget in _array(stream["budgets"]):
            key = _budget(budget)
            _require(previous is None or previous < key, "Budget identities must be unique and ordered.")
            previous = key
        _reading(stream["reading_demand_result"])
    _require(identities == sorted(set(identities), key=lambda identity: identity.encode("utf-8")),
             "Accounting stream identities must be unique and ordered.")
    if expected_run_identities is not None:
        expected = tuple(expected_run_identities)
        for identity in expected:
            _matches(_DIGEST, identity)
        _require(len(expected) == len(set(expected)) and set(identities) == set(expected),
                 "The accounting inventory differs from the expected full stream inventory.")
    return streams


def select_accounting_stream(accounting, run_identity, *, expected_run_identities) -> dict:
    """Validate every stream and its inventory before full-identity selection.

    Return the original native stream, without rounding, projecting or changing
    any supplied value. The caller supplies the independent stream inventory.
    """
    try:
        expected = tuple(expected_run_identities)
    except TypeError as error:
        raise ValueError("The expected stream inventory must be iterable.") from error
    streams = _accounting(accounting, expected)
    _matches(_DIGEST, run_identity)
    matches = [stream for stream in streams if stream["run_identity"] == run_identity]
    _require(len(matches) == 1, "The requested full stream identity has no unique accounting entry.")
    return matches[0]


def evaluate(inputs: kernel.CaseInputs) -> kernel.Result:
    """Validate legacy inputs without converting them or registering API42 work."""
    documents = {}
    allowed = {"reading_demand", "reading_execution", "dispatch_records", "run_reports", "accounting"}
    try:
        for document in inputs.documents:
            _require(document.role in allowed and document.role not in documents,
                     "Legacy inputs must have unique native document roles.")
            documents[document.role] = document.json()
    except ValueError:
        return kernel.Result("reject", [("demand_invalid", None)])
    demand = documents.get("reading_demand")
    if demand is None:
        return kernel.Result("reject", [("demand_missing", None)])
    try:
        reasons = _demand(demand)
    except ValueError:
        return kernel.Result("reject", [("demand_invalid", None)])
    if reasons:
        return kernel.Result("reject", reasons)
    projection = _projection(demand)
    execution_digest = kernel.canonical_digest(projection)
    if "reading_execution" in documents and not kernel.json_equal(documents["reading_execution"], projection):
        return kernel.Result("reject", [("demand_invalid", None)])

    try:
        records = _array(documents.get("dispatch_records", []))
        reports = _array(documents.get("run_reports", []))
    except ValueError:
        return kernel.Result("reject", [("demand_invalid", None)])
    parts, refused, assigned = {}, set(), {}
    reasons = []
    for record in records:
        part = record.get("part") if isinstance(record, dict) else None
        digest = record.get("part_digest") if isinstance(record, dict) else None
        if not isinstance(digest, str):
            digest = None
        try:
            _assignment(record, projection, demand, execution_digest)
        except ValueError:
            refused.add(digest)
            reasons.extend(("demand_invalid", identity) for identity in _part_ids(part))
            continue
        if digest not in parts:
            parts[digest] = part
        for identity in _part_ids(part):
            assigned.setdefault(identity, set()).add(digest)
    for digest in refused:
        if digest in parts:
            reasons.extend(("demand_invalid", identity) for identity in _part_ids(parts[digest]))
    # Compute every overlap against the parts admitted by step 3. One overlap
    # must not suppress a different overlap involving another item of a part.
    overlapping = set()
    for digests in assigned.values():
        valid = digests - refused
        if len(valid) > 1:
            overlapping.update(valid)
    for digest in overlapping:
        reasons.extend(("demand_invalid", identity) for identity in _part_ids(parts[digest]))
    refused.update(overlapping)

    histories = {digest: [] for digest in parts if digest not in refused}
    identity_parts = {}
    for report in reports:
        if not isinstance(report, dict):
            reasons.append(("demand_invalid", None))
            continue
        digest = report.get("part_digest")
        if not isinstance(digest, str):
            digest = None
        if digest in refused:
            continue
        if digest not in histories:
            reasons.extend(("demand_invalid", identity) for identity in _part_ids(report.get("part")))
            continue
        histories[digest].append(report)
        try:
            identity = _identity(report)
        except (ValueError, KeyError):
            continue  # The whole history is refused by its identity check below.
        identity_parts.setdefault(identity, []).append(digest)
    duplicate_parts = {digest for digests in identity_parts.values() if len(digests) > 1 for digest in digests}
    states = []
    for digest, history in histories.items():
        if not history:
            continue  # No report is not a second root and does not establish service.
        try:
            _require(digest not in duplicate_parts, "Report identities must be globally unique.")
            current = _history(history, parts[digest], digest)
        except ValueError:
            reasons.extend(("demand_invalid", identity) for identity in _part_ids(parts[digest]))
        else:
            states.extend(current)
    if reasons:
        return kernel.Result("reject", reasons)
    observations = {"execution_digest": execution_digest}
    if len(parts) == 1:
        observations["part_digest"] = next(iter(parts))
    if "accounting" in documents:
        try:
            streams = _accounting(documents["accounting"])
        except ValueError:
            return kernel.Result("reject", [("demand_invalid", None)])
        observations["stream_count"] = len(streams)
        observations["reading_verdicts"] = [stream["reading_demand_result"]["verdict"] for stream in streams]
    return kernel.Result("accept", item_states=states, observations=observations)
