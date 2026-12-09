"""Offline operational selection, private assignment and not-released predicates.

The operational-format appendix defines separate trust boundaries. Runtime
selection reads markers and cursor artifacts, not private records. Report
admission checks a supplied derivation, not a simulated reader. Replay uses the
immutable assignment and entry shape, never producer/pod source observations.
All inputs and results here are synthetic and grant no production or R5 credit.
"""

import datetime
import fractions
import re

from . import kernel


_DAY = 86400
_CAPS = {"core": 1000, "graphql": 1000}
_SCHEMA = kernel.SCHEMA_BASE + "operational-input.schema.json#/$defs/"
_TIMESTAMP = re.compile(r"([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2}):([0-9]{2})(\.[0-9]+)?Z")
_PHASES = {"before_part_discovery", "part_work", "after_report_serialization"}


def _instant(value):
    """Return exact UTC seconds, retaining fractional precision, or UNKNOWN."""
    if not isinstance(value, str):
        return None
    match = _TIMESTAMP.fullmatch(value)
    if match is None or not kernel.is_rfc3339_date_time(value):
        return None
    year, month, day, hour, minute, second = map(int, match.groups()[:6])
    whole = datetime.date(year, month, day).toordinal() * _DAY + hour * 3600 + minute * 60 + second
    return whole + fractions.Fraction(match[7] or 0)


def _utc_day(day):
    if not isinstance(day, dict) or set(day) != {"start", "end"}:
        return False
    start, end = _instant(day["start"]), _instant(day["end"])
    return (start is not None and end is not None and end - start == _DAY
            and start % _DAY == 0 and end % _DAY == 0)


def _stamp(day):
    return day.isoformat() + "T00:00:00.000000Z"


def _day(day):
    return {"start": _stamp(day), "end": _stamp(day + datetime.timedelta(days=1))}


def _pair(value):
    return {"run_id": value["run_id"], "run_attempt": value["run_attempt"]}


def _scope(pinned, day):
    end = datetime.date.fromisoformat(day["end"][:10])
    return {"repository_id": pinned["repository_id"], "read_day": day,
            "capture_at": _stamp(end + datetime.timedelta(days=1)),
            "query_profile_digest": pinned["query_profile_digest"]}


def _identity(scope):
    return {"schema_version": 1, "kind": "operational_inventory_day", **scope}


def _part(scope):
    return {"execution_digest": kernel.canonical_digest(_identity(scope)), "caps": dict(_CAPS),
            "items": [{"item_id": "item-1", "read_mode": "skip_archives", "selection": None,
                       "page_sizes": None, "read_window": None, "inventory": scope}]}


def mode_marker(served_mode, run, part):
    """Build the selected mode's own-run marker, including retained seed parts."""
    if served_mode not in ("seeded", "operational") or part is None:
        return None
    if served_mode == "operational" and run["run_attempt"] != 1:
        return None
    return {"mode": served_mode, **_pair(run)}


def attempt_start(run_context, report, field):
    """Read only independently joined actual-attempt run_started_at."""
    if field != "run_started_at":
        return None
    metadata = run_context.get("attempt_metadata")
    if not isinstance(metadata, dict):
        return None
    pair = _pair(report)
    if (not kernel.json_equal(run_context.get("run"), pair)
            or metadata.get("run_id") != pair["run_id"]
            or metadata.get("run_attempt") != pair["run_attempt"]):
        return None
    value = metadata.get("run_started_at")
    return value if _instant(value) is not None else None


def not_released_before_fence(run_context, report, part_item, field):
    """Compare the actual attempt start strictly before its production fence."""
    start = _instant(attempt_start(run_context, report, field))
    if "inventory" in part_item:
        fence = _instant(part_item["inventory"].get("capture_at"))
    elif "control" in part_item:
        fence = _instant(part_item["control"].get("not_before"))
    else:
        return False
    return start is not None and fence is not None and start < fence


def no_call_evidence_complete(witness, report, scope):
    """Check a closed independent witness, including both control tails."""
    if not isinstance(witness, dict) or scope not in ("inventory_item", "control_invocation"):
        return False
    if (not kernel.json_equal(witness.get("run"), _pair(report)) or witness.get("scope") != scope
            or set(witness.get("phases", ())) != _PHASES
            or witness.get("missing_intervals") != [] or witness.get("unacknowledged_ids") != []):
        return False
    coverage, required = witness.get("coverage", {}), witness.get("required_interval", {})
    start, end = _instant(coverage.get("start")), _instant(coverage.get("end"))
    needed_start, needed_end = _instant(required.get("start")), _instant(required.get("end"))
    if (any(value is None for value in (start, end, needed_start, needed_end))
            or not start <= needed_start <= needed_end <= end):
        return False
    calls = witness.get("calls")
    if (not isinstance(calls, list) or witness.get("expected_call_count") != len(calls)
            or witness.get("close_digest") != kernel.canonical_digest(calls)):
        return False
    if scope == "control_invocation":
        return not calls
    return all(call.get("owner") in ("run_control", "other_item") for call in calls)


def paid_core_lower_bound(calls):
    """Sum known charges once per physical request, not once per retained row."""
    charges = {}
    for call in calls:
        request = call["request_id"]
        charges[request] = max(charges.get(request, 0), call["charged_core"])
    return sum(charges.values())


def not_released_shape(part_item, entry):
    """Check the new-branch not-started shape without asserting no-call proof."""
    branch = "inventory" if "inventory" in part_item else "control" if "control" in part_item else None
    if (branch is None or branch not in entry or entry.get("item_id") != part_item.get("item_id")
            or entry.get("read_window") is not None or part_item.get("read_window") is not None
            or entry.get("state") != "not_started" or entry.get("unread_reason") != "not_released"
            or entry.get("unreadable_jobs") != 0
            or not kernel.json_equal(entry.get("slices"), [
                {"start": None, "end": None, "state": "pending", "unreadable_jobs": 0}])):
        return False
    if branch == "control":
        return "inventory" not in entry and kernel.json_equal(entry[branch], part_item[branch])
    inventory = entry[branch]
    return ("control" not in entry and inventory.get("requests") == [] and inventory.get("pages") == []
            and inventory.get("result_digest") is None
            and inventory.get("query_profile_digest") == part_item[branch]["query_profile_digest"])


def can_reuse_acquisition(previous_ref, current_ref, previous_scope, current_scope):
    """Reuse only the same execution/item/root and complete production scope."""
    keys = ("execution_digest", "item_id", "root")
    scope_keys = ("repository_id", "read_day", "capture_at", "query_profile_digest")
    return (all(key in previous_ref and key in current_ref
                and kernel.json_equal(previous_ref[key], current_ref[key]) for key in keys)
            and all(key in previous_scope and key in current_scope
                    and kernel.json_equal(previous_scope[key], current_scope[key]) for key in scope_keys))


def _inventory_binding(part, item, report, entry):
    inventory = entry.get("inventory")
    if not isinstance(inventory, dict) or "control" in entry:
        return False
    scope = item["inventory"]
    acquisition = inventory["acquisition"]
    if (acquisition["execution_digest"] != part["execution_digest"]
            or acquisition["item_id"] != item["item_id"]
            or inventory["query_profile_digest"] != scope["query_profile_digest"]
            or (report["continues"] is None and not kernel.json_equal(acquisition["root"], _pair(report)))):
        return False
    result = inventory["result_digest"]
    if result is None:
        return entry["state"] != "complete"
    pages = inventory["pages"]
    result_scope = {**scope, "connections_digest": inventory["frontier"]["connections_digest"],
                    "pages": [{key: page[key] for key in ("family", "connection", "index", "digest")}
                              for page in pages]}
    return (inventory["frontier"]["state"] == "closed"
            and result_scope["connections_digest"] is not None
            and all(page["state"] == "complete" for page in pages)
            and result == kernel.canonical_digest(result_scope))


def _assignment_matches(assignment, designated_record):
    record = designated_record
    if not kernel.json_equal(record, assignment["dispatch_record"]):
        return False
    projection, owner, report = (assignment[key] for key in ("projection", "owner", "report"))
    part = record["part"]
    if (record["execution_digest"] != kernel.canonical_digest(projection)
            or part["execution_digest"] != record["execution_digest"]
            or record["part_digest"] != kernel.canonical_digest(part)
            or not kernel.json_equal(part["caps"], projection["caps"])
            or len(part["items"]) != 1 or len(projection["items"]) != 1):
        return False
    item, projected = part["items"][0], projection["items"][0]
    item_id = item["item_id"]
    if (any(not kernel.json_equal(item[key], projected[key])
            for key in ("item_id", "read_mode", "selection", "page_sizes"))
            or item["read_mode"] != "skip_archives" or item["selection"] is not None
            or item["page_sizes"] is not None or item["read_window"] is not None
            or projected["window"] is not None or owner["item_id"] != item_id
            or not kernel.json_equal(record["requests"], {item_id: owner["request_id"]})):
        return False
    if "inventory" in item and "inventory" in projected:
        scope, replay_scope = item["inventory"], projected["inventory"]
        end, capture = _instant(scope["read_day"]["end"]), _instant(scope["capture_at"])
        if (not _utc_day(scope["read_day"]) or capture is None or capture < end + _DAY
                or scope["repository_id"] != replay_scope["repository_id"]
                or scope["repository_id"] != owner["repository_id"]
                or scope["query_profile_digest"] != replay_scope["query_profile_digest"]
                or scope["query_profile_digest"] != owner["query_profile_digest"]):
            return False
    elif "control" in item and "control" in projected:
        scope, replay_scope = item["control"], projected["control"]
        if (scope["invocation_key"] != replay_scope["invocation_key"]
                or scope["query_profile_digest"] != replay_scope["query_profile_digest"]
                or scope["query_profile_digest"] != owner["query_profile_digest"]
                or _instant(scope["not_before"]) is None):
            return False
    else:
        return False
    if (not kernel.json_equal(report["part"], part) or report["part_digest"] != record["part_digest"]
            or len(report["items"]) != 1 or report["items"][0]["item_id"] != item_id
            or report["items"][0]["read_window"] is not None):
        return False
    entry = report["items"][0]
    if "inventory" in item:
        return _inventory_binding(part, item, report, entry)
    return "inventory" not in entry and kernel.json_equal(entry.get("control"), item["control"])


def selector_assignment(assignment, designated_record):
    """Validate the immutable assignment without interpreting requesting text."""
    matches = _assignment_matches(assignment, designated_record)
    item = designated_record["part"]["items"][0]
    selector = item["inventory"] if "inventory" in item else item["control"]
    return kernel.Result("accept" if matches else "unserved",
                         () if matches else (("demand_invalid", item["item_id"]),),
                         observations={"operational_assigned_selector": selector,
                                       "operational_assignment_matches": matches, "r5_credit": False})


def _operation_document(inputs):
    documents = inputs.with_role("operation_input")
    if len(documents) != 1:
        raise ValueError("one operational operation_input is required")
    return documents[0]


def _select(inputs):
    documents = inputs.with_role("operation_input")
    return len(documents) == 1 and documents[0].schema_uri in {
        _SCHEMA + name for name in ("RuntimeSelection", "ReportAdmission", "SelectorBinding", "SelectorSource",
                                   "NotReleasedEvidence", "NotReleasedAssignment")}


def _same_document(inputs, role, value):
    documents = inputs.with_role(role)
    return len(documents) == 1 and kernel.json_equal(documents[0].json(), value)


def _resolved_json(inputs, reference, referrer):
    files = inputs.resolve_evidence(reference, referrer=referrer)
    if len(files) != 1:
        raise ValueError("one designated evidence file is required")
    return kernel.strict_loads(files[0].raw)


def _designated_record(inputs, value, document):
    if "dispatch_record_ref" in value:
        return _resolved_json(inputs, value["dispatch_record_ref"], document)
    records = inputs.with_role("dispatch_record")
    if len(records) != 1:
        raise ValueError("one independently retained dispatcher record is required")
    return records[0].json()


def _assignment_documents_match(inputs, assignment, record):
    return (_same_document(inputs, "dispatch_record", record)
            and _same_document(inputs, "reading_execution", assignment["projection"])
            and _same_document(inputs, "run_report", assignment["report"]))


@kernel.register("private_selector_assignment", "operational-private-assignment", selector=_select)
def private_selector_assignment(inputs, component):
    document = _operation_document(inputs)
    value = document.json()
    assignment = value["assignment"]
    record = _designated_record(inputs, value, document)
    documents_match = _assignment_documents_match(inputs, assignment, record)
    if value["predicate"] == "requesting_source_authorization":
        source = value["requesting_source"]
        item = source["required_item"]
        owner = assignment["owner"]
        matches = (documents_match and kernel.json_equal(record, assignment["dispatch_record"])
                   and kernel.json_equal(record["part"]["items"], [item])
                   and owner["item_id"] == item["item_id"]
                   and source["request_id"] == owner["request_id"]
                   and kernel.json_equal(record["requests"], {item["item_id"]: source["request_id"]}))
        return kernel.Result("accept" if matches else "reject", observations={
            "operational_source_selector_matches": matches, "r5_credit": False})
    result = selector_assignment(assignment, record)
    if not documents_match:
        return kernel.Result("unserved", (("demand_invalid", record["part"]["items"][0]["item_id"]),),
                             observations={**result.observations, "operational_assignment_matches": False})
    return result


@kernel.register("not_released_evidence", "operational-not-released", selector=_select)
def not_released_evidence(inputs, component):
    document = _operation_document(inputs)
    value = document.json()
    assignment = value["assignment"]
    record = _designated_record(inputs, value, document)
    item, entry = record["part"]["items"][0], assignment["report"]["items"][0]
    valid = (_assignment_documents_match(inputs, assignment, record)
             and _assignment_matches(assignment, record) and not_released_shape(item, entry))
    observations = {"operational_not_released_shape_valid": valid, "r5_credit": False}
    if not valid:
        return kernel.Result("unserved", (("demand_invalid", item["item_id"]),), observations=observations)
    states = ({"item_id": item["item_id"], "state": entry["state"]},)
    if value["predicate"] == "not_released_shape_assignment":
        return kernel.Result("unserved", item_states=states, observations=observations)
    report, context, field = assignment["report"], value["run_context"], value["attempt_start_field"]
    start = attempt_start(context, report, field) if _same_document(inputs, "source_mapping", context) else None
    before = start is not None and not_released_before_fence(context, report, item, field)
    witness = value["call_witness"]
    reference = value["call_witness_ref"]
    joined_witness = False
    if witness is not None and reference is not None:
        resolved = _resolved_json(inputs, reference, document)
        joined_witness = kernel.json_equal(resolved, witness)
        # The own-token context must bind these retained independent bytes.
        digest = kernel.canonical_digest(witness)
        joined_witness = joined_witness and any(
            kernel.sha256_digest(inputs.read_bound(member, digest)) == digest
            for member in context["independent_call_evidence"])
    scope = "inventory_item" if "inventory" in item else "control_invocation"
    calls_complete = joined_witness and no_call_evidence_complete(witness, report, scope)
    reasons = []
    if not before:
        reasons.append(("source_coverage", item["item_id"]))
    if not calls_complete:
        reasons.append(("cost_unknown", item["item_id"]))
    observations.update({"operational_attempt_start": start,
                         "operational_no_call_evidence_complete": calls_complete,
                         "operational_not_released_authorized": before and calls_complete,
                         "operational_paid_core_lower_bound": paid_core_lower_bound(value["retained_calls"])})
    return kernel.Result("unserved", reasons, states, observations)


def _context_matches(pinned, context):
    metadata = context["attempt_metadata"]
    return (all(context[key] == pinned[key] for key in
                ("repository", "repository_id", "workflow_path", "default_branch", "source_revision"))
            and isinstance(metadata, dict)
            and metadata["head_branch"] == pinned["default_branch"]
            and metadata["workflow_path"] == pinned["workflow_path"]
            and metadata["head_sha"] == pinned["source_revision"]
            and kernel.json_equal(_pair(metadata), context["run"]))


def _artifact_matches(inputs, artifact, context, name, payload):
    if (artifact["expired"] or artifact["name"] != name
            or not kernel.json_equal(artifact["run"], context["run"])
            or artifact["repository"] != context["repository"]
            or artifact["workflow_path"] != context["workflow_path"]
            or artifact["head_branch"] != context["default_branch"]
            or artifact["source_revision"] != context["source_revision"]
            or artifact["event"] != context["event"]):
        return False
    try:
        raw = inputs.read_bound(artifact["member"], artifact["digest"])
        return kernel.json_equal(kernel.strict_loads(raw), payload)
    except (kernel.MemberError, kernel.DigestMismatch, kernel.JSONDefect):
        return False


def _report_admitted(inputs, pinned, context, artifact, report, *, current_profile=True):
    if (not _context_matches(pinned, context) or context["event"] != "schedule"
            or context["run"]["run_attempt"] != 1 or not kernel.json_equal(context["run"], _pair(report))):
        return False
    part = report["part"]
    if len(part["items"]) != 1 or "inventory" not in part["items"][0]:
        return False
    scope = part["items"][0]["inventory"]
    if (not _utc_day(scope["read_day"]) or scope["repository_id"] != pinned["repository_id"]
            or (current_profile and scope["query_profile_digest"] != pinned["query_profile_digest"])):
        return False
    derived_scope = _scope({**pinned, "query_profile_digest": scope["query_profile_digest"]}, scope["read_day"])
    if (not kernel.json_equal(scope, derived_scope) or not kernel.json_equal(part, _part(derived_scope))
            or report["part_digest"] != kernel.canonical_digest(part)):
        return False
    return _artifact_matches(inputs, artifact, context, "ci-operational-inventory-report", report)


def _admission(inputs, value):
    report, pinned, context = value["report"], value["pinned"], value["run_context"]
    admitted = _report_admitted(inputs, pinned, context, value["artifact"], report)
    if admitted and (value["day_artifact"] is not None or value["day_inventory_ref"] is not None):
        day_artifact, reference = value["day_artifact"], value["day_inventory_ref"]
        if day_artifact is None or reference is None or len(report["items"]) != 1:
            admitted = False
        else:
            inventory = report["items"][0]["inventory"]
            report_ref = {**inventory["acquisition"], "result_digest": inventory["result_digest"]}
            day = report["part"]["items"][0]["inventory"]["read_day"]
            admitted = (kernel.json_equal(reference, report_ref)
                        and _artifact_matches(inputs, day_artifact, context,
                                              "ci-inventory-day-" + day["start"][:10], reference))
    scope = report["part"]["items"][0]["inventory"] if admitted else None
    return kernel.Result("accept" if admitted else "reject", observations={
        "operational_report_admitted": admitted,
        "operational_execution_digest": report["part"]["execution_digest"] if admitted else None,
        "operational_selected_day": scope["read_day"] if admitted else None,
        "operational_continues": report["continues"] if admitted else None,
        "operational_cursor_rule": "none", "r5_credit": False})


def _last_served(inputs, value):
    inspected = 0
    for candidate in value["marker_candidates"]:
        context = candidate["run_context"]
        if context["run"]["run_id"] == value["run_context"]["run"]["run_id"]:
            continue
        if inspected == 20:
            break
        inspected += 1
        marker, artifact = candidate["marker"], candidate["artifact"]
        if marker is None or artifact is None or not _context_matches(value["pinned"], context):
            continue
        if (not kernel.json_equal(_pair(marker), context["run"])
                or context["event"] not in ("schedule", "workflow_dispatch")
                or (context["event"] == "schedule" and marker["run_attempt"] != 1)
                or (marker["mode"] == "operational"
                    and (marker["run_attempt"] != 1 or context["event"] != "schedule"))
                or not _artifact_matches(inputs, artifact, context, "ci-reader-mode", marker)):
            continue
        return marker["mode"], inspected
    return "none", inspected


def _terminal(candidate):
    if candidate["report"]["items"][0]["state"] == "complete":
        return True
    units = candidate["incomplete_units"]
    return (any(unit["addressing_family"] is None for unit in units)
            or bool(units) and all(len({(run["run_id"], run["run_attempt"])
                                        for run in unit["failed_runs"]}) >= 2 for unit in units))


def _select_day(value, cursor):
    start = _instant(value["run_start"])
    if cursor is None:
        newest = datetime.date.fromordinal(int(start // _DAY) - 2)
        return _day(newest), None, "a"
    report = cursor["report"]
    scope = report["part"]["items"][0]["inventory"]
    if not _terminal(cursor):
        same_profile = scope["query_profile_digest"] == value["pinned"]["query_profile_digest"]
        return scope["read_day"], _pair(report) if same_profile else None, "b"
    next_day = _day(datetime.date.fromisoformat(scope["read_day"]["end"][:10]))
    return (next_day if _instant(next_day["end"]) + _DAY <= start else None), None, "c"


def _seeded_has_work(value):
    report = value["seeded_report"]
    if report is None or report["part_digest"] != kernel.canonical_digest(report["part"]):
        return False
    entries = {entry["item_id"]: entry for entry in report["items"]}
    assigned = {item["item_id"] for item in report["part"]["items"]}
    for availability in value["seeded_availability"]:
        item_id = availability["item_id"]
        if (item_id not in assigned or item_id not in entries or entries[item_id]["state"] == "complete"
                or _instant(availability["production_fence"]) > _instant(value["run_start"])):
            continue
        paused = all(5 * availability["used_at_run_start"][resource]
                     >= 4 * availability["primary_limits"][resource]
                     for resource in availability["resources_still_needed"])
        if not paused:
            return True
    return False


def _reused_pages(inputs, cursor, current_scope, current_part):
    inventory = cursor["report"]["items"][0]["inventory"]
    previous_scope = cursor["report"]["part"]["items"][0]["inventory"]
    current_ref = {"execution_digest": current_part["execution_digest"], "item_id": "item-1",
                   "root": inventory["acquisition"]["root"], "result_digest": None}
    if not can_reuse_acquisition(inventory["acquisition"], current_ref, previous_scope, current_scope):
        return 0
    count = 0
    for page in inventory["pages"]:
        if page["state"] != "complete" or page["digest"] is None or page["payload"] is None:
            continue
        try:
            inputs.read_bound(page["payload"]["member"], page["digest"])
        except (kernel.MemberError, kernel.DigestMismatch):
            continue
        count += 1
    return count


def _runtime(inputs, value):
    context, pinned = value["run_context"], value["pinned"]
    observations = {"served_mode": "none", "marker_written": False, "report_written": False,
                    "operational_selected_day": None, "operational_execution_digest": None,
                    "operational_continues": None, "operational_cursor_rule": "none",
                    "operational_marker_candidates_inspected": 0, "operational_last_served_mode": "none",
                    "operational_reused_pages": 0, "operational_work_units": 0, "r5_credit": False}
    if not _context_matches(pinned, context) or context["event"] != "schedule":
        return kernel.Result("reject", observations=observations)
    if context["run"]["run_attempt"] != 1:
        observations.update({"cursor_advance": False, "operational_failure_count": 0})
        return kernel.Result("accept", observations=observations)
    cursor = None
    if value["work_test_errors"]["operational"] is None:
        for candidate in value["cursor_candidates"]:
            if _report_admitted(inputs, pinned, candidate["run_context"], candidate["artifact"],
                                candidate["report"], current_profile=False):
                if cursor is None or int(candidate["report"]["run_id"]) > int(cursor["report"]["run_id"]):
                    cursor = candidate
        if cursor is not None and int(context["run"]["run_id"]) <= int(cursor["report"]["run_id"]):
            observations.update({"cursor_advance": False, "operational_failure_count": 0})
            return kernel.Result("accept", observations=observations)
    last, inspected = _last_served(inputs, value)
    observations.update({"operational_last_served_mode": last,
                         "operational_marker_candidates_inspected": inspected})
    day, continues, rule = None, None, "none"
    if value["work_test_errors"]["operational"] is None:
        day, continues, rule = _select_day(value, cursor)
    observations["operational_cursor_rule"] = rule
    work = {"operational": day is not None,
            "seeded": value["work_test_errors"]["seeded"] is None and _seeded_has_work(value)}
    first = "seeded" if last == "operational" else "operational"
    second = "operational" if first == "seeded" else "seeded"
    mode = first if work[first] else second if work[second] else "none"
    if mode == "none":
        observations.update({"cursor_advance": False, "operational_failure_count": 0})
        return kernel.Result("accept", observations=observations)
    if mode == "operational":
        scope = _scope(pinned, day)
        part = _part(scope)
        observations.update({"operational_selected_day": day,
                             "operational_execution_digest": part["execution_digest"],
                             "operational_continues": continues})
        if continues is not None:
            observations["operational_reused_pages"] = _reused_pages(inputs, cursor, scope, part)
    else:
        part = value["seeded_report"]["part"]
    marker = mode_marker(mode, context["run"], part)
    wrote_report = value["stop_at"] == "after_report"
    observations.update({"served_mode": mode, "marker_written": marker is not None,
                         "report_written": wrote_report, "operational_work_units": int(wrote_report)})
    if not wrote_report:
        observations.update({"cursor_advance": False, "operational_failure_count": 0})
    return kernel.Result("accept", observations=observations)


@kernel.register("operational_derivation", "operational-selection-or-admission", selector=_select)
def operational_derivation(inputs, component):
    value = _operation_document(inputs).json()
    if value["predicate"] == "runtime_selection":
        return _runtime(inputs, value)
    return _admission(inputs, value)


def _self_assignment():
    """Build native, internally bound wire values for the pure self-tests."""
    profile = kernel.canonical_digest("self-test-profile")
    scope = {"repository_id": "9007199254741001", "read_day": _day(datetime.date(2026, 2, 4)),
             "capture_at": "2026-02-06T00:00:00.000000Z", "query_profile_digest": profile}
    item = {"item_id": "item-1", "read_mode": "skip_archives", "selection": None,
            "page_sizes": None, "read_window": None, "inventory": scope}
    projection = {
        "schema_version": 1, "demand_digest": kernel.canonical_digest("self-test-demand"),
        "week": {"start": "2026-02-01T00:00:00.000000Z", "end": "2026-02-08T00:00:00.000000Z"},
        "caps": dict(_CAPS), "pace_pause_used": {"core": 12000, "graphql": 12000},
        "items": [{"item_id": "item-1", "read_mode": "skip_archives", "selection": None,
                   "page_sizes": None, "window": None, "release_at": "2026-02-01T00:00:00.000000Z",
                   "inventory": {"repository_id": scope["repository_id"],
                                 "day": _day(datetime.date(2026, 1, 30)),
                                 "capture_at": "2026-02-01T00:00:00.000000Z",
                                 "query_profile_digest": profile}}]}
    execution = kernel.canonical_digest(projection)
    part = {"execution_digest": execution, "caps": dict(_CAPS), "items": [item]}
    record = {"execution_digest": execution, "part_digest": kernel.canonical_digest(part),
              "part": part, "requests": {"item-1": "request-1"}}
    entry = {
        "item_id": "item-1", "read_window": None, "state": "not_started", "unreadable_jobs": 0,
        "unread_reason": "not_released",
        "slices": [{"start": None, "end": None, "state": "pending", "unreadable_jobs": 0}],
        "inventory": {
            "acquisition": {"execution_digest": execution, "item_id": "item-1",
                            "root": {"run_id": "700", "run_attempt": 1}},
            "query_profile_digest": profile,
            "frontier": {"state": "open", "read_started_at": None,
                         "read_completed_at": None, "connections_digest": None},
            "result_digest": None, "request_journal_complete": False, "requests": [], "pages": []}}
    report = {"schema_version": 1, "run_id": "700", "run_attempt": 1, "continues": None,
              "part_digest": record["part_digest"], "part": part, "items": [entry]}
    return {"projection": projection, "dispatch_record": record, "report": report,
            "owner": {"request_id": "request-1", "item_id": "item-1",
                      "repository_id": scope["repository_id"], "query_profile_digest": profile}}


@kernel.self_test("operational.K15-marker-scope")
def _marker_vectors():
    part = _self_assignment()["dispatch_record"]["part"]
    run = {"run_id": "9007199254741003", "run_attempt": 3}
    assert mode_marker("none", run, None) is None
    assert mode_marker("seeded", run, None) is None
    assert mode_marker("seeded", run, part) == {"mode": "seeded", **run}
    assert mode_marker("operational", run, part) is None
    first = {**run, "run_attempt": 1}
    assert mode_marker("operational", first, part) == {"mode": "operational", **first}


@kernel.self_test("operational.K17-private-selector-authority")
def _selector_vectors():
    assignment = _self_assignment()
    record, report = assignment["dispatch_record"], assignment["report"]
    assert selector_assignment(assignment, record).outcome == "accept"
    item = record["part"]["items"][0]
    wrong_scope = {**item["inventory"], "read_day": _day(datetime.date(2026, 2, 3))}
    report["part"] = {**record["part"], "items": [{**item, "inventory": wrong_scope}]}
    report["part_digest"] = kernel.canonical_digest(report["part"])
    refused = selector_assignment(assignment, record)
    assert refused.outcome == "unserved"
    assert refused.reasons == (kernel.Reason("demand_invalid", "item-1"),)
    assert kernel.json_equal(refused.observations["operational_assigned_selector"], item["inventory"])


@kernel.self_test("operational.K18-independent-attempt-start")
def _fence_vectors():
    assignment = _self_assignment()
    report = assignment["report"]
    item = assignment["dispatch_record"]["part"]["items"][0]
    start = "2026-02-05T23:59:59.999999Z"
    context = {
        "repository": "acme/catalogue", "repository_id": item["inventory"]["repository_id"],
        "workflow_path": ".github/workflows/ci-reading.yaml", "default_branch": "main",
        "source_revision": "1" * 40, "event": "schedule", "run": _pair(report),
        "independent_call_evidence": [],
        "attempt_metadata": {**_pair(report), "run_started_at": start,
                             "created_at": "2026-02-05T00:00:00.000000Z", "head_branch": "main",
                             "head_sha": "1" * 40, "workflow_path": ".github/workflows/ci-reading.yaml"}}
    assert attempt_start(context, report, "run_started_at") == start
    assert not_released_before_fence(context, report, item, "run_started_at")
    assert attempt_start(context, report, "created_at") is None
    context["attempt_metadata"]["run_started_at"] = item["inventory"]["capture_at"]
    assert not not_released_before_fence(context, report, item, "run_started_at")
    context["attempt_metadata"]["run_attempt"] = 2
    assert attempt_start(context, report, "run_started_at") is None


@kernel.self_test("operational.K19-complete-no-call-evidence")
def _call_vectors():
    report = _self_assignment()["report"]
    interval = {"start": "2026-02-05T23:00:00Z", "end": "2026-02-05T23:30:00Z"}
    witness = {"run": _pair(report), "scope": "control_invocation", "coverage": interval,
               "required_interval": interval, "phases": sorted(_PHASES), "expected_call_count": 0,
               "calls": [], "close_digest": kernel.canonical_digest([]),
               "unacknowledged_ids": [], "missing_intervals": []}
    assert no_call_evidence_complete(witness, report, "control_invocation")
    for phase in _PHASES:
        incomplete = {**witness, "phases": sorted(_PHASES - {phase})}
        assert not no_call_evidence_complete(incomplete, report, "control_invocation")
    calls = [{"request_id": "paid", "owner": "run_control", "charged_core": 3}]
    paid = {**witness, "calls": calls, "expected_call_count": 1,
            "close_digest": kernel.canonical_digest(calls)}
    assert not no_call_evidence_complete(paid, report, "control_invocation")
    assert no_call_evidence_complete({**paid, "scope": "inventory_item"}, report, "inventory_item")
    assert paid_core_lower_bound(calls + calls) == 3


@kernel.self_test("operational.K20-offline-not-released-shape")
def _shape_vectors():
    assignment = _self_assignment()
    item = assignment["dispatch_record"]["part"]["items"][0]
    entry = assignment["report"]["items"][0]
    assert not_released_shape(item, entry)
    assert not not_released_shape(item, {**entry, "state": "partial"})
    assert not not_released_shape(item, {**entry, "slices": []})
    assert not not_released_shape(item, {**entry, "unread_reason": "budget_paused"})
    legacy = {key: value for key, value in item.items() if key != "inventory"}
    assert not not_released_shape(legacy, {key: value for key, value in entry.items() if key != "inventory"})


@kernel.self_test("operational.K30-execution-and-mode-disjoint")
def _reuse_vectors():
    assignment = _self_assignment()
    inventory = assignment["report"]["items"][0]["inventory"]
    scope = assignment["dispatch_record"]["part"]["items"][0]["inventory"]
    ref = {**inventory["acquisition"], "result_digest": inventory["result_digest"]}
    assert can_reuse_acquisition(ref, ref, scope, scope)
    operational = {**ref, "execution_digest": _part(scope)["execution_digest"]}
    assert not can_reuse_acquisition(ref, operational, scope, scope)
    assert not can_reuse_acquisition(ref, ref, scope, {**scope, "capture_at": "2026-02-07T00:00:00Z"})
    assert not can_reuse_acquisition(ref, {**ref, "root": {"run_id": "701", "run_attempt": 1}}, scope, scope)
    assert not can_reuse_acquisition(ref, ref, scope, {**scope, "query_profile_digest": kernel.canonical_digest("other-profile")})
