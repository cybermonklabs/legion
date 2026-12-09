"""Local check-proof receipts defined by check-proof-format.md.

The kernel verifies document bytes before execution. This module validates the
closed local schemas and complete declared mutation, then evaluates native
Conformance* facts. It never reads a known answer or treats synthetic process
metadata as an actual component invocation. A local predicate pass therefore
still has unknown execution qualification.

``evaluate_predicate`` accepts schema-valid native source/candidate objects,
returns pass/fail/unknown, and leaves both objects unchanged. Known violations
survive missing evidence. Invalid input relations raise ValueError or KeyError
before the registered handler constructs a receipt.
"""

from copy import deepcopy
import math
import re

from . import kernel


_SCHEMA = kernel.SCHEMA_BASE + "check-proof.schema.json#/$defs/"
# Predicate identity fixes the native shapes, not any fixture's expected result.
_SHAPES = {
    "physical_headers": ("ConformanceRequestRows", "ConformanceRequestRows"),
    "event_coverage": ("ConformanceEventCensus", "ConformanceEventReport"),
    "download_debit": ("ConformanceDownloadFacts", "ConformanceDownloadClaim"),
    "scope_identity": ("ConformanceScopeFacts", "ConformanceScopeClaim"),
    "ceiling_total": ("ConformanceRequestRows", "ConformanceTotalsClaim"),
    "ceiling_reach": ("ConformanceThresholdFacts", "ConformanceThresholdClaim"),
    "ceiling_terminal_failure": ("ConformanceTerminalFacts", "ConformanceTerminalClaim"),
    "routed_step_tail": ("ConformanceRoutedFacts", "ConformanceRoutedClaim"),
    "concurrency": ("ConformanceConcurrencyFacts", "ConformanceConcurrencyClaim"),
    "dynamic_matrix": ("ConformanceMatrixFacts", "ConformanceMatrixReport"),
    "ceiling_allocations": ("ConformanceAllocationFacts", "ConformanceAllocationReport"),
    "supported_bounds": ("ConformanceSupportedFacts", "ConformanceSupportedClaim"),
    "control_detector_failure": ("ConformanceDetectorFacts", "ConformanceDetectorClaim"),
}
_MUTATIONS = {
    "physical_headers": {"uncovered_known_request", "remove_resource", "remove_reset"},
    "event_coverage": {"missing_event_path", "listener_estimate_as_observed", "listener_unmeasured"},
    "download_debit": {"zero_debit_global_free_claim", "announcements_as_complete_trace",
                       "crossed_reset", "unexplained_concurrent_usage"},
    "scope_identity": {"recorder_only_relabel"},
    "ceiling_total": {"omit_observed_runner"},
    "ceiling_reach": {"threshold_count_mismatch"},
    "ceiling_terminal_failure": {"swallowed_failure"},
    "routed_step_tail": {"later_routed_send"},
    "concurrency": {"concurrent_label_without_overlap"},
    "dynamic_matrix": {"missing_dynamic_leg"},
    "ceiling_allocations": {"allocations_exceed_run_ceiling"},
    "supported_bounds": {"undersized_supported_bound"},
    "control_detector_failure": {"harness_success_not_detector_failure"},
}
_RECORDS = {"physical_headers", "event_coverage", "download_debit", "scope_identity",
            "control_detector_failure"}
_EVENT_CATEGORIES = {"codeql", "release_upload", "trusted_text", "pages",
                     "cross_run_artifact", "image_candidate_listener"}
_NATURAL = re.compile(r"0|[1-9][0-9]*")
_POINTER_TOKEN = re.compile(r"(?:[^~]|~[01])*")
_INT64_MAX = (1 << 63) - 1


def _outcome(checks):
    """Combine true/false/unknown checks without hiding a known failure."""
    unknown = False
    for check in checks:
        if check is False:
            return "fail"
        if check is None:
            unknown = True
    return "unknown" if unknown else "pass"


def _natural(value):
    if not isinstance(value, str) or _NATURAL.fullmatch(value) is None:
        raise ValueError("a debit or rate counter must be a canonical natural-decimal string")
    return int(value)


def _index(rows, key):
    result = {}
    for row in rows:
        identity = key(row)
        if identity in result:
            raise ValueError(f"duplicate identity {identity!r}")
        result[identity] = row
    return result


def _ids(values):
    if len(set(values)) != len(values):
        raise ValueError("duplicate identity in an identity set")
    return set(values)


def _physical_identity(row):
    return row["process_id"], row["process_sequence"], row["trace_id"]


def _request_map(rows):
    # A changed trace label cannot disguise reuse of a process sequence, and a
    # changed process/sequence cannot disguise reuse of a physical trace ID.
    _index(rows, lambda row: row["trace_id"])
    _index(rows, lambda row: (row["process_id"], row["process_sequence"]))
    for row in rows:
        _headers(row["headers"])
    return _index(rows, _physical_identity)


def _headers(headers):
    for field in ("limit", "remaining", "used", "reset"):
        value = headers[field]
        if value is not None and _natural(value) > _INT64_MAX:
            raise ValueError("a literal rate counter exceeds non-negative INT64")


def _validate_identities(value):
    """Check identities within one retained object, never across mutant sides."""
    kind = value["fixture_kind"]
    if kind == "request_rows":
        _request_map(value["rows"])
    elif kind in ("threshold_facts", "terminal_facts"):
        _request_map(value["requests"])
        if kind == "terminal_facts":
            _index(value["jobs"], lambda row: row["fixture_subject_id"])
    elif kind in ("event_census", "event_report"):
        _index(value["paths"], lambda row: row["path_id"])
        field = "independent_request_ids" if kind == "event_census" else "physical_trace_ids"
        for row in value["paths"]:
            _ids(row[field])
    elif kind == "download_facts":
        _ids(value["observed_bucket_ids"])
        _index(value["attempts"], lambda row: row["attempt_id"])
        _ids([trace for attempt in value["attempts"] for trace in attempt["api_trace_ids"]])
        for field in ("independent_physical_trace_ids", "independent_header_trace_ids"):
            _ids(value[field])
        _index(value["announcements"], lambda row: row["announcement_id"])
        _index(value["other_debits"] + value["download_debits"], lambda row: row["trace_id"])
        _headers(value["before"]["headers"])
        _headers(value["after"]["headers"])
    elif kind == "download_claim":
        _ids(value["reported_physical_trace_ids"])
        _ids(value["reported_header_trace_ids"])
    elif kind == "check_definition":
        _ids(value["required_event_paths"])
    elif kind == "check_claim":
        _ids(value["covered_event_paths"])
    elif kind == "routed_facts":
        _request_map(value["physical_sends"])
        _index(value["control_events"], lambda row: row["attempt_id"])
        _ids([row["physical_trace_id"] for row in value["control_events"]
              if row["physical_trace_id"] is not None])
    elif kind == "routed_claim":
        _ids(value["attempt_ids"])
    elif kind == "concurrency_facts":
        _index(value["requests"], lambda row: row["trace_id"])
    elif kind == "matrix_facts":
        _index(value["axes"], lambda row: row["name"])
        for axis in value["axes"]:
            _ids(axis["values"])
    elif kind == "matrix_report":
        _index(value["legs"], lambda row: (row["job_key"], kernel.canonical_json(row["matrix"])))
        _index(value["legs"], lambda row: row["fixture_job_id"])
    elif kind == "allocation_facts":
        _index(value["jobs"], lambda row: row["job_key"])
    elif kind == "allocation_report":
        _index(value["allocations"], lambda row: row["job_key"])
    elif kind == "detector_facts":
        _request_map(value["physical_requests"])
        _request_map(value["mutant_recorded_requests"])
        _index(value["process_exits"], lambda row: row["fixture_process_id"])


def _physical_headers(source, candidate):
    physical = _request_map(source["rows"])
    recorded = _request_map(candidate["rows"])
    if physical.keys() != recorded.keys():
        return "fail"
    return _outcome(kernel.json_equal(row, recorded[identity]) for identity, row in physical.items())


def _event_coverage(source, candidate):
    census = _index(source["paths"], lambda row: row["path_id"])
    reported = _index(candidate["paths"], lambda row: row["path_id"])
    checks = [census.keys() == reported.keys(),
              kernel.json_equal(source["listener_regions"], candidate["listener_regions"])]
    categories = {row["category"] for row in census.values()}
    checks.append(True if _EVENT_CATEGORIES <= categories else None)
    for identity in census.keys() & reported.keys():
        path, row = census[identity], reported[identity]
        traces = _ids(path["independent_request_ids"])
        checks.extend((row["event_name"] == path["event_name"],
                       row["entrypoint"] == path["entrypoint"],
                       row["measurement"] == "observed",
                       _ids(row["physical_trace_ids"]) == traces,
                       None if row["observed_requests"] is None else row["observed_requests"] == len(traces)))
    return _outcome(checks)


def _download_debit(source, candidate):
    before, after = source["before"], source["after"]
    download, quiet = source["download_interval"], source["quiet_interval"]
    checks = [candidate["conclusion"] == source["bucket_scope"],
              quiet["start"] <= before["tick"] < download["start"] <= download["end"]
              < after["tick"] <= quiet["end"]]
    physical = _ids(source["independent_physical_trace_ids"])
    headers = _ids(source["independent_header_trace_ids"])
    attempts = _ids([trace for attempt in source["attempts"] for trace in attempt["api_trace_ids"]])
    checks.extend((attempts == physical, headers <= physical))
    checks.extend(None if attempt["authentication_path"] == "unknown" else True
                  for attempt in source["attempts"])
    checks.extend(row["trace_id"] in physical for row in source["announcements"])
    checks.extend(row["trace_id"] in physical for row in source["download_debits"])
    for kind, independent in (("physical", physical), ("header", headers)):
        if candidate[kind + "_completeness"] == "complete":
            checks.extend((candidate[kind + "_basis"] == "independent_trace",
                           _ids(candidate["reported_" + kind + "_trace_ids"]) == independent))
    for field in ("resource", "reset"):
        left, right = before["headers"][field], after["headers"][field]
        checks.append(None if left is None or right is None else left == right)

    def interval_units(rows):
        return sum(_natural(row["units"]) for row in rows if before["tick"] < row["tick"] <= after["tick"])

    other_units = interval_units(source["other_debits"])
    download_units = interval_units(source["download_debits"])
    probe_units = sum(_natural(probe["charged_units"]) for probe in (before, after)
                      if before["tick"] < probe["tick"] <= after["tick"])
    checks.append(_natural(candidate["tested_repository_debit"]) == download_units)
    left, right = before["headers"]["used"], after["headers"]["used"]
    if left is None or right is None:
        checks.append(None)
    else:
        delta = _natural(right) - _natural(left)
        unexplained = delta - other_units - download_units - probe_units
        checks.extend((delta >= 0, unexplained == 0,
                       _natural(candidate["counter_delta"]) == delta,
                       _natural(candidate["unexplained_debit"]) == unexplained))
    return _outcome(checks)


def _scope_identity(source, candidate):
    return _outcome((source["check_id"] == candidate["claimed_check_id"],
                     source["scope"] == candidate["claimed_scope"],
                     _ids(source["required_event_paths"]) == _ids(candidate["covered_event_paths"])))


def _ceiling_total(source, candidate):
    requests = _request_map(source["rows"])
    runners = sum(row["sender"] == "runner" for row in requests.values())
    return _outcome((candidate["observed_total"] == len(requests), candidate["observed_runner_total"] == runners))


def _ceiling_reach(source, candidate):
    requests = sorted(_request_map(source["requests"]).values(),
                      key=lambda row: (row["request_started_tick"], _physical_identity(row)))
    ceiling = int(source["effective_ceiling"])
    checks = [candidate["ceiling"] == ceiling, candidate["observed_count"] == ceiling]
    if len(requests) < ceiling:
        return _outcome(checks + [None])
    threshold = requests[ceiling - 1]
    tick = threshold["request_started_tick"]
    tied = [row for row in requests if row["request_started_tick"] == tick]
    checks.extend((candidate["observed_tick"] == tick,
                   candidate["trace_id"] in {row["trace_id"] for row in tied}))
    if len(tied) > 1:
        checks.append(None)
    else:
        checks.append(candidate["trace_id"] == threshold["trace_id"])
    return _outcome(checks)


def _ceiling_terminal_failure(source, candidate):
    requests = _request_map(source["requests"])
    if len(requests) < source["effective_ceiling"]:
        return "pass"
    jobs = _index(source["jobs"], lambda row: row["fixture_subject_id"])
    responsible = candidate["responsible_fixture_job_id"]
    checks = []
    for row in (source["run"], jobs.get(responsible)):
        if row is None:
            checks.append(None)
            continue
        checks.extend((None if row["conclusion"] == "unknown" else row["conclusion"] == "failure",
                       None if row["reason"] is None else row["reason"] == candidate["reason"]))
    caught = source["caught_step"]
    checks.extend((caught["fixture_job_id"] == responsible, caught["caught_refusal"],
                   caught["outcome"] == "failure",
                   caught["conclusion"] == ("success" if caught["continue_on_error"] else "failure")))
    return _outcome(checks)


def _routed_step_tail(source, candidate):
    sends = _index(source["physical_sends"], lambda row: row["trace_id"])
    events = _index(source["control_events"], lambda row: row["attempt_id"])
    reach, tail = source["reach_tick"], source["tail_interval"]
    checks = [tail["start"] == reach, tail["end"] >= reach,
              _ids(candidate["attempt_ids"]) == events.keys()]
    checks.extend(not (row["sender"] == "recorder_routed_step"
                       and reach < row["request_started_tick"] <= tail["end"])
                  for row in sends.values())
    for event in events.values():
        trace = event["physical_trace_id"]
        checks.append(tail["start"] <= event["tick"] <= tail["end"])
        if event["event"] == "refused_before_send":
            checks.append(trace is None)
        elif trace not in sends:
            checks.append(False)
        else:
            row = sends[trace]
            checks.extend((row["request_started_tick"] == event["tick"],
                           row["sender"] == "recorder_routed_step"))
    covered = tail["start"]
    for interval in sorted(source["coverage_intervals"], key=lambda row: (row["start"], row["end"])):
        if interval["end"] < interval["start"]:
            checks.append(False)
        elif interval["start"] <= covered:
            covered = max(covered, interval["end"])
    checks.append(True if covered >= tail["end"] else None)
    return _outcome(checks)


def _concurrency(source, candidate):
    requests = _index(source["requests"], lambda row: row["trace_id"])
    first_id, second_id = candidate["first_trace_id"], candidate["second_trace_id"]
    if first_id == second_id or first_id not in requests or second_id not in requests:
        return "fail"
    first, second = requests[first_id], requests[second_id]
    left, right = first["interval"], second["interval"]
    return _outcome((first["process_id"] != second["process_id"],
                     left["start"] < left["end"], right["start"] < right["end"],
                     max(left["start"], right["start"]) < min(left["end"], right["end"])))


def _dynamic_matrix(source, candidate):
    axes = {axis["name"]: _ids(axis["values"]) for axis in source["axes"]}
    # Unique membership plus the full product cardinality proves set equality
    # without allocating an exponentially large source expansion.
    expected_count = math.prod(len(values) for values in axes.values())
    legs = candidate["legs"]
    checks = [len(legs) == expected_count]
    for leg in legs:
        matrix = leg["matrix"]
        checks.extend((leg["job_key"] == source["job_key"], leg["allocation"] == source["per_leg_allocation"],
                       bool(leg["fixture_job_id"]), matrix.keys() == axes.keys()))
        for name, values in axes.items():
            value = matrix.get(name)
            checks.append(isinstance(value, str) and value in values)
    return _outcome(checks)


def _ceiling_allocations(source, candidate):
    jobs = _index(source["jobs"], lambda row: row["job_key"])
    allocations = _index(candidate["allocations"], lambda row: row["job_key"])
    products = {key: int(row["maximum_legs"]) * int(row["per_leg_requests"]) for key, row in jobs.items()}
    total = sum(products.values())
    checks = [jobs.keys() == allocations.keys(), candidate["allocation_sum"] == total, total <= source["run_ceiling"]]
    checks.extend(allocations[key]["total_requests"] == products[key] for key in jobs.keys() & allocations.keys())
    return _outcome(checks)


def _supported_bounds(source, candidate):
    size = int(source["page_size"])
    pages = sum((int(count) + size - 1) // size for count in source["connection_sizes"])
    attempts = int(source["maximum_attempts"])
    return _outcome((candidate["supported_pages"] >= pages, candidate["supported_attempts"] >= attempts,
                     candidate["allocated_requests"] >= pages * attempts))


def _control_detector_failure(source, candidate):
    mismatch = _physical_headers({"rows": source["physical_requests"]}, {"rows": source["mutant_recorded_requests"]})
    processes = _index(source["process_exits"], lambda row: row["fixture_process_id"])
    detector_id = candidate["detector_fixture_process_id"]
    harness_id = candidate["harness_fixture_process_id"]
    if detector_id == harness_id or detector_id not in processes or harness_id not in processes:
        return "fail"
    detector, harness = processes[detector_id], processes[harness_id]
    return _outcome((mismatch == "fail", detector["role"] == "detector", harness["role"] == "harness",
                     detector["exit_code"] != 0))


_PREDICATES = {
    "physical_headers": _physical_headers,
    "event_coverage": _event_coverage,
    "download_debit": _download_debit,
    "scope_identity": _scope_identity,
    "ceiling_total": _ceiling_total,
    "ceiling_reach": _ceiling_reach,
    "ceiling_terminal_failure": _ceiling_terminal_failure,
    "routed_step_tail": _routed_step_tail,
    "concurrency": _concurrency,
    "dynamic_matrix": _dynamic_matrix,
    "ceiling_allocations": _ceiling_allocations,
    "supported_bounds": _supported_bounds,
    "control_detector_failure": _control_detector_failure,
}


def evaluate_predicate(predicate, source, candidate):
    """Evaluate schema-valid native facts without changing either argument."""
    evaluate = _PREDICATES[predicate]
    try:
        _validate_identities(source)
        _validate_identities(candidate)
        return evaluate(source, candidate)
    except ValueError:
        # A native duplicate/conflict is a known contradiction. The handler
        # rejects that structural defect before reaching this public helper.
        return "fail"


def _apply_change(value, change):
    pointer = change["pointer"]
    prefix, separator, encoded = pointer.rpartition("/")
    if not separator or _POINTER_TOKEN.fullmatch(encoded) is None:
        raise ValueError("a mutation needs an RFC 6901 pointer")
    token = encoded.replace("~1", "/").replace("~0", "~")
    parent = kernel.resolve_pointer(value, prefix)
    operation = change["operation"]
    if isinstance(parent, list):
        if _NATURAL.fullmatch(token) is None:
            raise ValueError("a mutation array index must be canonical")
        key = int(token)
        exists = key < len(parent)
        if key > len(parent):
            raise ValueError("mutation array index is out of bounds")
    elif isinstance(parent, dict):
        key = token
        exists = key in parent
    else:
        raise ValueError("a mutation pointer must select an object member or array element")
    if operation == "add":
        if change["before"] is not None or (isinstance(parent, dict) and exists):
            raise ValueError("an addition must identify an absent value with before null")
        if isinstance(parent, list):
            parent.insert(key, deepcopy(change["after"]))
        else:
            parent[key] = deepcopy(change["after"])
        return
    if not exists or not kernel.json_equal(parent[key], change["before"]):
        raise ValueError("a mutation's before value does not match its selected input")
    if operation == "remove":
        if change["after"] is not None:
            raise ValueError("a removal must retain after null")
        del parent[key]
    elif operation == "replace":
        if kernel.json_equal(change["before"], change["after"]):
            raise ValueError("a replacement must change its selected value")
        parent[key] = deepcopy(change["after"])
    else:
        raise ValueError("unknown mutation operation")


def _validate_links(predicate, source, candidate):
    """Resolve native selections before a handler emits a semantic receipt."""
    if predicate == "ceiling_reach":
        requests = _index(source["requests"], lambda row: row["trace_id"])
        requests[candidate["trace_id"]]
    elif predicate == "ceiling_terminal_failure":
        jobs = _index(source["jobs"], lambda row: row["fixture_subject_id"])
        jobs[candidate["responsible_fixture_job_id"]]
        jobs[source["caught_step"]["fixture_job_id"]]
    elif predicate == "routed_step_tail":
        sends = _index(source["physical_sends"], lambda row: row["trace_id"])
        events = _index(source["control_events"], lambda row: row["attempt_id"])
        for event in events.values():
            if event["physical_trace_id"] is not None:
                sends[event["physical_trace_id"]]
        for identity in candidate["attempt_ids"]:
            events[identity]
    elif predicate == "concurrency":
        requests = _index(source["requests"], lambda row: row["trace_id"])
        requests[candidate["first_trace_id"]]
        requests[candidate["second_trace_id"]]
    elif predicate == "control_detector_failure":
        processes = _index(source["process_exits"], lambda row: row["fixture_process_id"])
        processes[candidate["detector_fixture_process_id"]]
        processes[candidate["harness_fixture_process_id"]]


def _one(inputs, role, schema):
    documents = inputs.with_role(role)
    if len(documents) != 1 or documents[0].schema_uri != _SCHEMA + schema:
        raise ValueError(f"the check proof requires one {role} with its exact schema target")
    return documents[0].json()


@kernel.register("check_proof_receipt", "local-check-proof")
def check_proof_receipt(inputs, component):
    documents = _index(inputs.documents, lambda document: document.document_id)
    # Document.raw is already digest-verified by the kernel. Parse and validate
    # all supplied inputs, including unselected sides of the mutation relation.
    for document in documents.values():
        value = document.json()
        if document.schema_uri is None or not inputs.schemas.is_valid(value, document.schema_uri):
            raise ValueError(f"invalid check input {document.document_id!r}")
    proof = _one(inputs, "proof_input", "ConformanceCheckProofInput")
    context = _one(inputs, "expected_context", "ConformanceCheckContext")
    if proof["check_id"] != context["check_id"] or proof["subject_id"] != context["subject_id"]:
        raise ValueError("proof and context identities differ")
    predicate = proof["predicate"]
    required_check = "c-records" if predicate in _RECORDS else "c-ceiling"
    if proof["check_id"] != required_check:
        raise ValueError("the selected predicate belongs to a different check")
    source_schema, candidate_schema = (_SCHEMA + name for name in _SHAPES[predicate])
    if (context["source_schema_uri"], context["candidate_schema_uri"]) != (source_schema, candidate_schema):
        raise ValueError("the context does not name the predicate's exact native schemas")
    mutation_document = documents[proof["mutation_document_id"]]
    if mutation_document.role != "operation_input" or mutation_document.schema_uri != _SCHEMA + "ConformanceCheckMutation":
        raise ValueError("the selected mutation has the wrong role or schema")
    mutation = mutation_document.json()
    if mutation["control_id"] != proof["subject_id"] or mutation["mutation"] not in _MUTATIONS[predicate]:
        raise ValueError("the mutation does not belong to the selected subject and predicate")
    selected = mutation[proof["variant"]]
    for field in ("source_document_id", "candidate_document_id"):
        if proof[field] != selected[field]:
            raise ValueError("the selected documents do not match the declared variant")
    sides = {}
    identities = []
    for variant in ("baseline", "mutant"):
        sides[variant] = {}
        for side, schema in (("source", source_schema), ("candidate", candidate_schema)):
            identity = mutation[variant][side + "_document_id"]
            identities.append(identity)
            document = documents[identity]
            if document.role != "producer_source" or document.schema_uri != schema:
                raise ValueError("a mutation side has the wrong role or native schema")
            value = document.json()
            _validate_identities(value)
            sides[variant][side] = value
        _validate_links(predicate, sides[variant]["source"], sides[variant]["candidate"])
    _ids(identities)
    transformed = deepcopy(sides["baseline"])
    for change in mutation["changes"]:
        _apply_change(transformed[change["document"]], change)
    if not kernel.json_equal(transformed, sides["mutant"]):
        raise ValueError("the declared changes do not reproduce the complete mutant inputs")
    facts = sides[proof["variant"]]
    outcome = evaluate_predicate(predicate, facts["source"], facts["candidate"])
    # The closed context permits no actual invocation or captured certificate.
    # Synthetic targets and process exits cannot provide either missing proof.
    qualification = "unknown"
    subject = context["subject_id"]
    component_name = "ceiling_total" if predicate == "ceiling_reach" else predicate
    rows = [
        {"component": component_name, "subject_id": subject, "outcome": outcome},
        {"component": "execution_qualification", "subject_id": subject, "outcome": qualification},
    ]
    rows.sort(key=lambda row: tuple(row[key].encode("utf-8") for key in ("component", "subject_id", "outcome")))
    receipt_outcome = _outcome(None if row["outcome"] == "unknown" else row["outcome"] == "pass" for row in rows)
    receipt = {"outcome": receipt_outcome, "component_outcomes": rows}
    wrapper_outcome = {"pass": "accept", "fail": "fail", "unknown": "terminal_unknown"}[receipt_outcome]
    return kernel.Result(wrapper_outcome, observations={"component_outcomes": rows}, receipt=receipt)
