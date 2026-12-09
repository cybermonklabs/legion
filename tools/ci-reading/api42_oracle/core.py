"""Independent core predicates for the API42 integration catalogue.

The handlers select closed document roles and schema targets. Query-plan-only
checks establish legality, not population coverage or prices. ReaderBindingContext
checks only its declared stream/mapping scope. ``reader_binding`` also checks the
native background manifest and the two exclusion sets.

History validation follows Execution file checks (1) through (5). It validates
supplied ledgers, not independent call completeness. All derived results retain
``r5_credit=False``. No predicate reads a comparison answer or acquires data.
"""

from copy import deepcopy
from datetime import date, datetime, timedelta, timezone
from fractions import Fraction
import re

from . import kernel


SLOTS = ("discovery", "frontier", "jobs", "supplemental", "recovery")
RESOURCES = ("core", "graphql")
CAPS = {"core": 1000, "graphql": 1000}
WIRE = kernel.SCHEMA_BASE + "wire-forms.schema.json#/$defs/"
ADAPTER = kernel.SCHEMA_BASE + "operation-input.schema.json#/$defs/"
_POSITIVE_ID = re.compile(r"[1-9][0-9]*\Z")
_ORDINAL = re.compile(r"(?:0|[1-9][0-9]*)\Z")
_DIGEST = re.compile(r"sha256:[0-9a-f]{64}\Z")
_FAMILY_ID = re.compile(r"family-[0-9]+\Z")
_ITEM_ID = re.compile(r"item-[0-9]{1,6}\Z")
_FAMILY_KEYS = {"family_id", "transport", "request_shape_digest", "roots", "count_rule",
                "connection_unit", "count_basis", "prices", "evidence_ref"}
_PRICE_KEYS = {"width", "rate_resource", "charge_class", "charged_units", "graphql_cost",
               "charge_upper_bound", "charge_basis"}
_RULE_KEYS = {
    "creation_ranges": {"kind", "slice_seconds", "page_size", "result_limit"},
    "node_batches": {"kind", "batch_size"},
    "page_waves": {"kind", "page_size", "batch_size"},
    "extra_reads": {"kind", "caused_by", "max_extra_per_base"},
    "per_attempt_reads": {"kind", "caused_by", "max_per_attempt"},
}
_ROOT_UNITS = {"creation_ranges": (None,), "frontier_roots": ("run",),
               "job_roots": ("run", "attempt", "check_suite"),
               "run_metadata": ("run",), "attempt_metadata": ("attempt",),
               "job_metadata": ("job",), "reader_invocations": ("invocation",), None: (None,)}


class Invalid(ValueError):
    """A supplied contract object contradicts a core invariant."""


def _require(condition):
    if not condition:
        raise Invalid("invalid contract object")


def _keys(value, names):
    _require(isinstance(value, dict) and value.keys() == set(names))


def _natural(value, minimum=0):
    return isinstance(value, int) and not isinstance(value, bool) and value >= minimum


def _text(value):
    return isinstance(value, str) and bool(value)


def _matches(pattern, value):
    return isinstance(value, str) and pattern.fullmatch(value) is not None


def _digest(value, field):
    return isinstance(value, dict) and value.get(field) == kernel.canonical_digest(
        {key: item for key, item in value.items() if key != field})


def _reference(reference):
    _keys(reference, ("digest", "files"))
    _require(isinstance(reference["files"], list) and bool(reference["files"]))
    identities = {}
    for row in reference["files"]:
        _keys(row, ("artifact", "version", "digest"))
        _require(_text(row["artifact"]) and _matches(_POSITIVE_ID, row["version"])
                 and _matches(_DIGEST, row["digest"]))
        identity = row["artifact"], row["version"]
        _require(identities.setdefault(identity, row["digest"]) == row["digest"])
    _require(reference["digest"] == kernel.canonical_digest(reference["files"]))


def _instant(text):
    """Exact UTC seconds, retaining arbitrary supplied fractional precision."""
    _require(isinstance(text, str) and text.endswith("Z") and kernel.is_rfc3339_date_time(text))
    main = text[:-1]
    whole, dot, fraction = main.partition(".")
    stamp = datetime.strptime(whole, "%Y-%m-%dT%H:%M:%S").replace(tzinfo=timezone.utc)
    epoch = datetime(1970, 1, 1, tzinfo=timezone.utc)
    delta = stamp - epoch
    result = Fraction(delta.days * 86400 + delta.seconds)
    if dot:
        result += Fraction(int(fraction), 10 ** len(fraction))
    return result


def _day(day):
    _keys(day, ("start", "end"))
    start, end = _instant(day["start"]), _instant(day["end"])
    _require(end - start == 86400 and start % 86400 == 0)
    return start, end


def _canonical_time(text):
    instant = _instant(text)
    micros = instant * 1000000
    _require(micros.denominator == 1)
    stamp = datetime(1970, 1, 1, tzinfo=timezone.utc) + timedelta(microseconds=int(micros))
    return stamp.strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def _one(inputs, role, target=None):
    documents = [document for document in inputs.with_role(role)
                 if target is None or document.schema_uri == target]
    _require(len(documents) == 1)
    return documents[0].json()


def _has(inputs, target):
    return any(document.role == "operation_input" and document.schema_uri == ADAPTER + target
               for document in inputs.documents)


def _sole_adapter(inputs, target):
    documents = inputs.with_role("operation_input")
    return len(documents) == 1 and documents[0].schema_uri == ADAPTER + target


def _schema_valid(inputs):
    return all(check.valid for check in inputs.schema_checks())


def _invalid_result(item_id=None):
    return kernel.Result("reject", (("demand_invalid", item_id),))


def _family_width(family, families):
    rule = family["count_rule"]
    if rule["kind"] == "extra_reads":
        return _family_width(families[rule["caused_by"]], families)
    return rule.get("batch_size", 1)


def validate_query_plan(plan):
    """Validate the closed Family matrix and return its global family index.

    Missing evidence/prices/bounds do not invalidate a legal shape. They prevent
    the separate source or price claim. Recovery never creates a root family.
    """
    _keys(plan, ("revision",) + SLOTS)
    families = {}
    locations = {}
    for slot in SLOTS:
        _require(isinstance(plan[slot], list))
        prior = None
        for family in plan[slot]:
            _keys(family, _FAMILY_KEYS)
            identifier = family["family_id"]
            _require(_matches(_FAMILY_ID, identifier) and identifier not in families)
            key = identifier.encode("utf-8")
            _require(prior is None or prior < key)
            prior = key
            transport, roots = family["transport"], family["roots"]
            _require(transport in ("rest", "graphql") and roots in _ROOT_UNITS)
            _require(family["connection_unit"] in _ROOT_UNITS[roots])
            rule = family["count_rule"]
            _require(isinstance(rule, dict) and rule.get("kind") in _RULE_KEYS)
            kind = rule["kind"]
            _keys(rule, _RULE_KEYS[kind])
            legal = (
                (slot == "discovery" and roots == "creation_ranges" and kind == "creation_ranges" and transport == "rest")
                or (slot == "frontier" and roots == "frontier_roots" and kind == "node_batches")
                or (slot == "jobs" and roots == "job_roots" and kind == "page_waves")
                or (slot == "supplemental" and roots in ("run_metadata", "attempt_metadata", "job_metadata")
                    and kind in ("node_batches", "page_waves"))
                or (slot == "supplemental" and roots == "reader_invocations" and kind == "node_batches" and transport == "rest")
                or (slot == "recovery" and roots is None and kind == "extra_reads")
                or (slot == "recovery" and roots is None and kind == "per_attempt_reads" and transport == "rest"))
            _require(legal)
            if kind in ("creation_ranges", "node_batches", "page_waves"):
                _require(all(_natural(value, 1) for name, value in rule.items() if name != "kind"))
                if transport == "rest" and "batch_size" in rule:
                    _require(rule["batch_size"] == 1)
            else:
                bound = rule["max_extra_per_base" if kind == "extra_reads" else "max_per_attempt"]
                _require(_text(rule["caused_by"]) and (bound is None or _natural(bound)))
                _require(family["count_basis"] == "upper_bound")
            _require(family["count_basis"] in ("exact", "upper_bound")
                     and _matches(_DIGEST, family["request_shape_digest"]))
            if family["evidence_ref"] is not None:
                _reference(family["evidence_ref"])
            families[identifier] = family
            locations[identifier] = slot
    for identifier, family in families.items():
        rule = family["count_rule"]
        if locations[identifier] == "recovery":
            base = rule["caused_by"]
            _require(base in families and locations[base] != "recovery")
            if rule["kind"] == "extra_reads":
                _require(family["transport"] == families[base]["transport"]
                         and family["request_shape_digest"] == families[base]["request_shape_digest"])
        maximum = _family_width(family, families)
        _require(isinstance(family["prices"], list))
        prior = 0
        for price in family["prices"]:
            _keys(price, _PRICE_KEYS)
            width = price["width"]
            _require(_natural(width, 1) and prior < width <= maximum)
            prior = width
            _require(price["charge_class"] in ("free", "charged_rest", "charged_graphql", "unknown"))
            _require(price["rate_resource"] is None or _text(price["rate_resource"]))
            _require(price["charge_basis"] is None or _text(price["charge_basis"]))
            _require(all(price[name] is None or _natural(price[name])
                         for name in ("charged_units", "graphql_cost", "charge_upper_bound")))
    _require(_digest(plan, "revision"))
    return families


def _demand_consistent(demand, population=None):
    _require(_digest(demand, "source_digest"))
    validate_query_plan(demand["query_plan"])
    week = demand["week"]
    start, end = _instant(week["start"]), _instant(week["end"])
    _require(end - start == 168 * 3600)
    items = demand["items"]
    _require(bool(items) and bool(demand["requests"]))
    identifiers = [item["item_id"] for item in items]
    identifier_set = set(identifiers)
    _require(len(identifier_set) == len(identifiers)
             and all(_matches(_ITEM_ID, value) for value in identifiers))
    roster = demand["requests"]
    _require(len({row["request_id"] for row in roster}) == len(roster))
    mapped = set()
    for row in roster:
        _require(_text(row["source"]) and set(row["item_ids"]) <= identifier_set)
        mapped.update(row["item_ids"])
    _require(mapped == identifier_set)
    references = []
    controls = {}
    in_week_days = set()
    for item in items:
        _require(_text(item["source"]) and any(item["item_id"] in row["item_ids"]
                 and row["source"] == item["source"] for row in roster))
        _require(("inventory" in item) != ("control" in item))
        branch = item.get("inventory", item.get("control"))
        _require(branch["query_profile_digest"] == demand["query_plan"]["revision"])
        references.append(branch["population_ref"])
        _reference(branch["population_ref"])
        release = _instant(item["release_at"])
        _require(release < end)
        if "inventory" in item:
            _, day_end = _day(branch["day"])
            _require(release == day_end + 86400
                     and item["cost_rule"]["query_profile_digest"] == branch["query_profile_digest"])
            if start <= release:
                _require(release not in in_week_days)
                in_week_days.add(release)
            if population is not None:
                _require(branch["repository_id"] == population["repository_id"])
        else:
            key = branch["invocation_key"]
            _require(key not in controls)
            controls[key] = item
    _require(all(kernel.json_equal(reference, references[0]) for reference in references))
    if in_week_days:
        expected = {start + offset * 86400 for offset in range(7)}
        _require(in_week_days == expected)
    if population is not None:
        _require(_digest(population, "source_digest"))
        invocations = population["reader_invocations"]
        keys = [row["invocation_key"] for row in invocations]
        owners = [row["control_item_id"] for row in invocations]
        _require(len(set(keys)) == len(keys) and len(set(owners)) == len(owners))
        _require(set(keys) == set(controls))
        for row in invocations:
            item = controls[row["invocation_key"]]
            _require(item["item_id"] == row["control_item_id"]
                     and _instant(item["release_at"]) >= _instant(row["release_at"]))


@kernel.register("demand_shape", "core-demand-shape")
def demand_shape(inputs, component):
    try:
        plans = inputs.with_role("query_plan")
        if inputs.with_role("reading_demand"):
            demand = _one(inputs, "reading_demand", WIRE + "NewDemand")
            populations = inputs.with_role("population")
            _require(len(populations) == 1)
            population = populations[0].json()
            _demand_consistent(demand, population)
            reference = demand["items"][0].get("inventory", demand["items"][0].get("control"))["population_ref"]
            resolved = inputs.resolve_evidence(reference)
            _require(len(resolved) == 1 and kernel.json_equal(kernel.strict_loads(resolved[0].raw), population))
        else:
            _require(len(plans) == 1)
            validate_query_plan(plans[0].json())
        _require(_schema_valid(inputs))
        return kernel.Result("accept")
    except (Invalid, KeyError, TypeError, ValueError, kernel.ResolutionError):
        return _invalid_result()


def _reader_context(demand, population, stream_repository, source_mapping):
    repository = demand["repository"]
    workflow = demand["reader"]["workflow_path"]
    matches = [row for row in source_mapping if row["repository"] == repository["name"]]
    expected_callers = {resource: "actions-run/" + workflow.removeprefix(".github/workflows/") + "/" + resource
                        for resource in RESOURCES}
    return (stream_repository == "cybermonklabs/legion" == repository["name"]
            and len(matches) == 1
            and matches[0]["repository_id"] == population["repository_id"]
            and matches[0]["default_branch"] == repository["default_branch"]
            and workflow.startswith(".github/workflows/")
            and "/" not in workflow.removeprefix(".github/workflows/")
            and bool(workflow.removeprefix(".github/workflows/"))
            and workflow == population["reader_schedule"]["workflow_path"]
            and demand["reader"]["callers"] == expected_callers
            and demand["caps"] == CAPS)


def reader_binding(demand, population, background_manifest, *, stream_repository,
                   source_mapping, excluded_workflow_paths, excluded_caller_ids):
    """Check native reader authority, one workflow, one caller pair and exclusions.

    The caller supplies the already pinned demand/population objects. Exclusion
    lists retain duplicates so this predicate can refuse double exclusions.
    """
    valid = False
    try:
        valid = _reader_context(demand, population, stream_repository, source_mapping)
        _keys(background_manifest, ("schema_version", "producer_revision", "source_digest", "callers"))
        valid = valid and background_manifest["schema_version"] == 1 and _digest(background_manifest, "source_digest")
        workflow = demand["reader"]["workflow_path"]
        wanted = list(demand["reader"]["callers"].values())
        valid = valid and excluded_workflow_paths == [workflow]
        valid = valid and len(excluded_caller_ids) == 2 and set(excluded_caller_ids) == set(wanted)
        callers = background_manifest["callers"]
        valid = valid and len({row["caller_id"] for row in callers}) == len(callers)
        for resource in RESOURCES:
            selected = [row for row in callers if row["caller_id"] == demand["reader"]["callers"][resource]]
            if len(selected) != 1:
                valid = False
                continue
            caller = selected[0]
            bound = caller["bound"]
            valid = valid and caller["budget_owner_kind"] == "actions_repository"
            valid = valid and caller["budget_owner_id"] == population["repository_id"]
            valid = valid and caller["rate_resource"] == resource and caller["load_relation"] == "bounded"
            if not isinstance(bound, dict):
                valid = False
                continue
            _keys(bound, ("value", "interval", "justification", "recurrence"))
            valid = valid and bound["recurrence"] == "rolling_hour" and _text(bound["justification"])
            valid = valid and bound["value"] == demand["caps"][resource]
            valid = valid and _instant(bound["interval"]["start"]) <= _instant(demand["week"]["start"])
            valid = valid and _instant(bound["interval"]["end"]) >= _instant(demand["week"]["end"])
    except (Invalid, KeyError, TypeError, ValueError):
        valid = False
    return kernel.Result("accept" if valid else "incomplete",
                         () if valid else (("reader_binding", None),), observations={"r5_credit": False})


@kernel.register("population_binding", "core-reader-binding",
                 selector=lambda inputs: _sole_adapter(inputs, "ReaderBindingContext"))
def reader_context_binding(inputs, component):
    try:
        _require(_schema_valid(inputs))
        demand = _one(inputs, "reading_demand", WIRE + "NewDemand")
        population = _one(inputs, "population", WIRE + "Population")
        context = _one(inputs, "operation_input", ADAPTER + "ReaderBindingContext")
        _demand_consistent(demand, population)
        valid = _reader_context(demand, population, context["stream_repository"], context["source_mapping"])
    except (Invalid, KeyError, TypeError, ValueError):
        return _invalid_result()
    return kernel.Result("accept" if valid else "incomplete",
                         () if valid else (("reader_binding", None),), observations={"r5_credit": False})


def service_binding(demand, population, measurement_ref, measured):
    """Compare the frozen own-repository measurement and recompute its rates."""
    service = demand["proven_service"]
    measurement = service["measurement"]
    seconds = _instant(measurement["end"]) - _instant(measurement["start"])
    rates = ({resource: int(measurement[resource + "_units"] * 3600 // seconds)
              for resource in RESOURCES} if seconds > 0 else None)
    items_digest = kernel.canonical_digest(demand["items"])
    valid = (kernel.json_equal(measurement_ref, service["evidence_ref"])
             and measurement_ref["digest"] == kernel.canonical_digest(measurement_ref["files"])
             and len(measurement_ref["files"]) == 1
             and measurement_ref["files"][0]["digest"] == kernel.canonical_digest(measured)
             and measured["repository_id"] == population["repository_id"]
             and measured["workflow_path"] == demand["reader"]["workflow_path"] == population["reader_schedule"]["workflow_path"]
             and measured["source_revision"] == population["reader_schedule"]["source_revision"]
             and measured["query_profile_digest"] == demand["query_plan"]["revision"]
             and measured["items_digest"] == measurement["items_digest"] == items_digest
             and all(kernel.json_equal(measured[name], measurement[name]) for name in measurement)
             and seconds >= 3600 and measurement["slice_transitions"] >= 1
             and all(service[resource] == rates[resource] for resource in RESOURCES))
    return kernel.Result("accept" if valid else "incomplete",
                         () if valid else (("service_unproven", None),), observations={
                             "core_expanded_items_digest": items_digest,
                             "core_service_interval_seconds": int(seconds // 1),
                             "core_service_recomputed_rate": rates, "r5_credit": False})


@kernel.register("population_binding", "core-service-binding",
                 selector=lambda inputs: _sole_adapter(inputs, "ServiceBindingContext"))
def service_context_binding(inputs, component):
    try:
        _require(_schema_valid(inputs))
        demand = _one(inputs, "reading_demand", WIRE + "NewDemand")
        population = _one(inputs, "population", WIRE + "Population")
        context = _one(inputs, "operation_input", ADAPTER + "ServiceBindingContext")
        _demand_consistent(demand, population)
        return service_binding(demand, population, context["measurement_ref"], context["measured"])
    except (Invalid, KeyError, TypeError, ValueError):
        return _invalid_result()


def canonical_root(root):
    """Return a canonical source/target root without numeric ID coercion."""
    _require(isinstance(root, list) and bool(root))
    kind = root[0]
    sizes = {"range": 5, "run": 3, "attempt": 4, "check_suite": 4, "job": 7, "invocation": 3}
    _require(isinstance(kind, str) and kind in sizes and len(root) == sizes[kind])
    _require(_matches(_POSITIVE_ID, root[1]))
    out = list(root)
    if kind == "range":
        out[2], out[3] = _canonical_time(root[2]), _canonical_time(root[3])
        _require(_instant(out[2]) <= _instant(out[3]) and root[4] in ("closed", "half_open"))
    elif kind == "invocation":
        _require(_text(root[2]))
    else:
        _require(_matches(_POSITIVE_ID, root[2]))
        if kind in ("attempt", "job"):
            _require(_matches(_POSITIVE_ID, root[3]))
        if kind == "check_suite":
            _require(_text(root[3]))
        if kind == "job":
            _require(isinstance(root[4], str) and isinstance(root[5], dict) and _matches(_ORDINAL, root[6]))
    kernel.canonical_json(out)
    return out


def _root_kind(family):
    roots = family["roots"]
    if roots == "creation_ranges":
        return "range"
    return {"run": "run", "attempt": "attempt", "check_suite": "check_suite",
            "job": "job", "invocation": "invocation"}.get(family["connection_unit"])


def connection_set(value, families=None):
    """Normalize, deduplicate and byte-sort the complete family-isolated set."""
    entries = {}
    for entry in value["entries"]:
        _require(entry["source_domain"] == value["domain"])
        family = entry["family"]
        root = canonical_root(entry["connection"])
        if families is not None:
            _require(family in families and families[family]["roots"] is not None
                     and root[0] == _root_kind(families[family]))
        identity = [family, root]
        entries[kernel.canonical_json(identity)] = identity
    return [entries[key] for key in sorted(entries)]


def _page_key(page):
    return page["family"].encode("utf-8"), kernel.canonical_json(canonical_root(page["connection"])), page["index"]


def _result_digest(selector, inventory):
    pages = inventory["pages"]
    keys = [_page_key(page) for page in pages]
    _require(keys == sorted(set(keys)))
    identities = [{name: page[name] for name in ("family", "connection", "index", "digest")} for page in pages]
    return kernel.canonical_digest(dict(selector, connections_digest=inventory["frontier"]["connections_digest"], pages=identities))


@kernel.register("canonical_connections", "core-canonical-connections")
def canonical_connections(inputs, component):
    owner = None
    try:
        value = _one(inputs, "operation_input", ADAPTER + "CanonicalConnections")
        owner = value["owner_item_id"]
        _require(_schema_valid(inputs))
        plans = inputs.with_role("query_plan")
        _require(len(plans) <= 1)
        families = validate_query_plan(plans[0].json()) if plans else None
        entries = connection_set(value, families)
        observations = {"connections_digest": kernel.canonical_digest(entries) if value["known"] else None}
        if value["known"]:
            observations["core_connection_count"] = len(entries)
        reports = inputs.with_role("run_report")
        if reports:
            _require(len(reports) == 1 and value["domain"] == "runtime")
            report = reports[0].json()
            record = _one(inputs, "dispatch_record")
            _require(report["part_digest"] == kernel.canonical_digest(report["part"]))
            _require(record["part_digest"] == kernel.canonical_digest(record["part"])
                     and record["part_digest"] == report["part_digest"]
                     and kernel.json_equal(record["part"], report["part"]))
            selected = [item for item in report["part"]["items"] if item["item_id"] == owner]
            selected_entries = [item for item in report["items"] if item["item_id"] == owner]
            _require(len(selected) == len(selected_entries) == 1)
            selector = selected[0]["inventory"]
            inventory = selected_entries[0]["inventory"]
            _require(inventory["query_profile_digest"] == selector["query_profile_digest"]
                     and inventory["frontier"]["connections_digest"] == observations["connections_digest"])
            connection_bytes = {kernel.canonical_json(entry) for entry in entries}
            for page in inventory["pages"]:
                _require(page["connection"][1] == selector["repository_id"])
                _require(kernel.canonical_json([page["family"], canonical_root(page["connection"])])
                         in connection_bytes)
            closed = inventory["frontier"]["state"] == "closed" and all(page["state"] == "complete" for page in inventory["pages"])
            digest = _result_digest(selector, inventory) if closed else None
            _require(inventory["result_digest"] == digest)
            observations["result_digest"] = digest
        return kernel.Result("accept", observations=observations)
    except (Invalid, KeyError, TypeError, ValueError):
        return _invalid_result(owner)


def page_wave_widths(raw_rows_per_connection, page_size, batch_size):
    """Physical packed widths, with one first page even for an empty connection."""
    _require(_natural(page_size, 1) and _natural(batch_size, 1))
    _require(all(_natural(rows) for rows in raw_rows_per_connection))
    pages = [max(1, (rows + page_size - 1) // page_size) for rows in raw_rows_per_connection]
    widths = []
    for wave in range(max(pages, default=0)):
        remaining = sum(count > wave for count in pages)
        full, tail = divmod(remaining, batch_size)
        widths.extend([batch_size] * full)
        if tail:
            widths.append(tail)
    return widths


def family_arithmetic_value(value, resolve_evidence=None):
    """Compute the narrow raw-row/constant-price adapter, not a source traversal."""
    _require(value["transport"] in ("rest", "graphql"))
    _require(value["transport"] != "rest" or value["batch_size"] == 1)
    requests = len(page_wave_widths(value["raw_rows_per_connection"], value["page_size"], value["batch_size"]))
    price = value["graphql_points_per_request"]
    if isinstance(price, list):
        proved = []
        for row in price:
            _reference(row["evidence_ref"])
            if resolve_evidence is not None:
                sources = [kernel.strict_loads(file.raw) for file in resolve_evidence(row["evidence_ref"])]
                if not sources or any(source.get("points_per_request") != row["points"] for source in sources):
                    proved.append(None)
                    continue
            proved.append(row["points"])
        price = proved[0] if proved and proved[0] is not None and all(item == proved[0] for item in proved) else None
    core = requests if value["transport"] == "rest" else 0
    graphql_requests = requests if value["transport"] == "graphql" else 0
    points = 0 if graphql_requests == 0 else (None if price is None else graphql_requests * price)
    return kernel.Result("incomplete" if points is None else "accept",
                         (("cost_unknown", value["owner_item_id"]),) if points is None else (), observations={
                             "demand_core_requests": core, "primary_core": core * value["primary_units_per_request"],
                             "graphql_requests": graphql_requests, "graphql_points": points, "r5_credit": False})


@kernel.register("family_arithmetic", "core-family-arithmetic",
                 selector=lambda inputs: _has(inputs, "FamilyArithmetic") and not inputs.with_role("opening_proof"))
def family_arithmetic(inputs, component):
    try:
        value = _one(inputs, "operation_input", ADAPTER + "FamilyArithmetic")
        _require(_schema_valid(inputs))
        return family_arithmetic_value(value, inputs.resolve_evidence)
    except (Invalid, KeyError, TypeError, ValueError, kernel.ResolutionError):
        return _invalid_result()


def weekly_queue(value):
    """Run the 168-hour FIFO bounding queue with physical REST service units."""
    week_start, week_end = (_instant(value["week"][name]) for name in ("start", "end"))
    _require(week_end - week_start == 168 * 3600 and len(value["other_use"]) == 168)
    _require(len({item["item_id"] for item in value["items"]}) == len(value["items"]))
    reasons = []
    if value["caps"] != CAPS:
        reasons.append(("reader_binding", None))
    for resource in RESOURCES:
        limit = value["primary_hourly_limits"][resource]
        if limit is None or value["pace_pause_used"][resource] != limit * 4 // 5:
            reasons.append(("pace_threshold", None))
    demand = {resource: sum(item["required"][resource] for item in value["items"]) for resource in RESOURCES}
    primary = 0
    for item in value["items"]:
        if item["required"]["core"]:
            charge = item["primary_core_units_per_request"]
            if charge is None:
                primary = None
                break
            primary += item["required"]["core"] * charge
    items = []
    for item in value["items"]:
        release = _instant(item["release_at"])
        if release >= week_end:
            reasons.append(("demand_invalid", None))
        offset = (release - week_start) / 3600
        hour = max(0, -(-offset.numerator // offset.denominator))
        items.append((hour, item["item_id"].encode("utf-8"), item))
    items.sort(key=lambda row: (row[0], row[1]))
    remaining = {item["item_id"]: dict(item["required"]) for _, _, item in items}
    for hour in range(168):
        for resource in RESOURCES:
            other = value["other_use"][hour][resource]
            if other is None:
                reasons.append(("headroom_unknown", None))
                headroom = value["pace_pause_used"][resource] // 2
            else:
                headroom = max(0, (value["pace_pause_used"][resource] - other) // 2)
            capacity = min(value["caps"][resource], value["proven_service"][resource], headroom)
            for release, _, item in items:
                if release > hour:
                    break
                unread = remaining[item["item_id"]]
                served = min(capacity, unread[resource])
                unread[resource] -= served
                capacity -= served
                if not capacity:
                    break
    for identifier, unread in remaining.items():
        if any(unread.values()):
            reasons.append(("unread_at_week_end", identifier))
    failure = any(code == "unread_at_week_end" for code, _ in reasons)
    observations = {"demand_core_requests": demand["core"], "primary_core": primary,
                    "graphql_points": demand["graphql"], "journal_queue_hours": 168, "r5_credit": False}
    if all(other[resource] is not None for other in value["other_use"] for resource in RESOURCES):
        unread = {resource: sum(item[resource] for item in remaining.values()) for resource in RESOURCES}
        observations["journal_queue_unread"] = unread
        observations["journal_queue_completed"] = {resource: demand[resource] - unread[resource]
                                                    for resource in RESOURCES}
    return kernel.Result("fail" if failure else "incomplete" if reasons else "accept", reasons,
                         observations=observations)


@kernel.register("weekly_completion", "core-weekly-queue",
                 selector=lambda inputs: _has(inputs, "WeeklyQueue"))
def weekly_completion(inputs, component):
    try:
        value = _one(inputs, "operation_input", ADAPTER + "WeeklyQueue")
        _require(inputs.schemas.is_valid(value, ADAPTER + "WeeklyQueue"))
        return weekly_queue(value)
    except (Invalid, KeyError, TypeError, ValueError):
        return _invalid_result()


def _projection(demand):
    items = []
    for item in demand["items"]:
        projected = {name: item[name] for name in
                     ("item_id", "read_mode", "release_at", "window", "selection", "page_sizes")}
        if "inventory" in item:
            branch = item["inventory"]
            projected["inventory"] = {name: branch[name] for name in
                                      ("day", "repository_id", "query_profile_digest")}
            projected["inventory"]["capture_at"] = item["release_at"]
        else:
            projected["control"] = {name: item["control"][name] for name in
                                    ("invocation_key", "query_profile_digest")}
        items.append(projected)
    return {"schema_version": 1, "demand_digest": demand["source_digest"],
            "week": demand["week"], "caps": demand["caps"],
            "pace_pause_used": demand["pace_pause_used"], "items": items}


def _request_key(request):
    job, sequence = request["request"].rsplit("/", 1)
    _require(_matches(_POSITIVE_ID, sequence) and bool(job))
    return int(request["run_id"]), request["run_attempt"], job.encode("utf-8"), int(sequence)


def _request_identity(request):
    return request["run_id"], request["run_attempt"], request["request"]


def _page_owner(request, families):
    family = request["family"]
    if families is None:
        return family
    _require(family in families)
    selected = families[family]
    if selected["roots"] is None:
        return selected["count_rule"]["caused_by"]
    return family


def _inventory_ledger(entry, selector, execution_digest, root, families):
    inventory = entry["inventory"]
    _keys(inventory, ("acquisition", "query_profile_digest", "frontier", "result_digest",
                      "request_journal_complete", "requests", "pages"))
    _require(inventory["acquisition"] == {"execution_digest": execution_digest,
                                         "item_id": entry["item_id"], "root": root})
    _require(inventory["query_profile_digest"] == selector["query_profile_digest"])
    requests = inventory["requests"]
    request_keys = [_request_key(request) for request in requests]
    _require(request_keys == sorted(set(request_keys)))
    attempted = set()
    for request in requests:
        _keys(request, ("run_id", "run_attempt", "request", "family", "k", "units"))
        _require(_matches(_POSITIVE_ID, request["run_id"]) and _natural(request["run_attempt"], 1)
                 and _natural(request["k"], 1))
        unit_keys = []
        owner = _page_owner(request, families)
        for unit in request["units"]:
            _require(isinstance(unit, list) and len(unit) == 2 and _natural(unit[1]))
            connection = canonical_root(unit[0])
            _require(kernel.json_equal(connection, unit[0]) and connection[1] == selector["repository_id"])
            key = kernel.canonical_json(connection), unit[1]
            unit_keys.append(key)
            attempted.add((owner.encode("utf-8"), key[0], key[1]))
            if families is not None:
                _require(connection[0] == _root_kind(families[owner]))
        _require(unit_keys == sorted(set(unit_keys)))
        if unit_keys:
            _require(request["k"] == len(unit_keys))
        if families is not None:
            family = families[request["family"]]
            _require(request["k"] <= _family_width(family, families))
            if family["transport"] == "rest":
                _require(request["k"] == 1)
            if family["count_rule"]["kind"] == "per_attempt_reads":
                _require(not unit_keys)
    pages = inventory["pages"]
    keys = [_page_key(page) for page in pages]
    _require(keys == sorted(set(keys)))
    groups = {}
    for page, key in zip(pages, keys):
        _keys(page, ("family", "connection", "index", "state", "digest", "completed_by", "next", "payload"))
        _require(_natural(page["index"]) and page["connection"][1] == selector["repository_id"]
                 and kernel.json_equal(canonical_root(page["connection"]), page["connection"]))
        if families is not None:
            _require(page["family"] in families and families[page["family"]]["roots"] is not None)
            _require(page["connection"][0] == _root_kind(families[page["family"]]))
        groups.setdefault(key[:2], []).append(page)
        if page["state"] == "complete":
            _require(_matches(_DIGEST, page["digest"]) and isinstance(page["payload"], dict)
                     and _text(page["completed_by"]))
            _keys(page["payload"], ("run_id", "run_attempt", "member"))
            kernel.check_member_name(page["payload"]["member"])
            completing = [request for request in requests
                          if request["request"] == page["completed_by"]
                          and request["run_id"] == page["payload"]["run_id"]
                          and request["run_attempt"] == page["payload"]["run_attempt"]]
            _require(len(completing) == 1)
            request = completing[0]
            _require(_page_owner(request, families) == page["family"]
                     and any(kernel.json_equal(unit, [page["connection"], page["index"]])
                             for unit in request["units"]))
        else:
            _require(page["state"] in ("pending", "unresolved"))
            _require(all(page[name] is None for name in ("digest", "completed_by", "next", "payload")))
            if page["state"] == "pending":
                _require(key not in attempted)
    for connection_pages in groups.values():
        _require([page["index"] for page in connection_pages] == list(range(len(connection_pages))))
        for predecessor in connection_pages[:-1]:
            _require(predecessor["state"] == "complete" and predecessor["next"] is not None)
    frontier = inventory["frontier"]
    _keys(frontier, ("state", "read_started_at", "read_completed_at", "connections_digest"))
    closed = frontier["state"] == "closed"
    _require(frontier["state"] in ("open", "closed"))
    if closed:
        _require(frontier["read_started_at"] is not None and frontier["read_completed_at"] is not None
                 and _matches(_DIGEST, frontier["connections_digest"]))
        _require(_instant(frontier["read_started_at"]) <= _instant(frontier["read_completed_at"])
                 and _instant(frontier["read_completed_at"]) >= _instant(selector["capture_at"]))
        _require(all(page["state"] == "complete" for page in pages)
                 and all(connection_pages[-1]["next"] is None for connection_pages in groups.values()))
        _require(inventory["result_digest"] == _result_digest(selector, inventory))
    else:
        _require(inventory["result_digest"] is None)
    complete = closed and inventory["request_journal_complete"]
    _require((entry["state"] == "complete") == complete)
    if entry["state"] == "not_started":
        _require(not requests and not pages)
    if entry["unread_reason"] == "not_released":
        _require(entry["state"] == "not_started" and not requests and not pages)


def _append_only(previous, current):
    """Preserve paid identities and require a new paid row for a refetch."""
    old_requests = {_request_identity(row): row for row in previous["requests"]}
    new_requests = {_request_identity(row): row for row in current["requests"]}
    _require(all(identity in new_requests and kernel.json_equal(row, new_requests[identity])
                 for identity, row in old_requests.items()))
    old_pages = {_page_key(page): page for page in previous["pages"]}
    for page in current["pages"]:
        old = old_pages.get(_page_key(page))
        if old is None:
            continue
        if old["state"] != "pending":
            _require(page["state"] != "pending")
        if page["state"] == "complete" and (
                old["completed_by"] != page["completed_by"] or old["digest"] != page["digest"]
                or (old["payload"] and any(old["payload"][name] != page["payload"][name]
                                         for name in ("run_id", "run_attempt")))):
            identity = (page["payload"]["run_id"], page["payload"]["run_attempt"], page["completed_by"])
            _require(identity not in old_requests and identity in new_requests)


def _part_binding(record, execution, demand):
    _keys(record, ("part_digest", "execution_digest", "part", "requests"))
    part = record["part"]
    _keys(part, ("execution_digest", "caps", "items"))
    _require(record["part_digest"] == kernel.canonical_digest(part)
             and record["execution_digest"] == part["execution_digest"] == kernel.canonical_digest(execution))
    _require(part["caps"] == execution["caps"] == CAPS)
    projected = {item["item_id"]: item for item in execution["items"]}
    identifiers = [item["item_id"] for item in part["items"]]
    _require(bool(identifiers) and len(set(identifiers)) == len(identifiers)
             and set(identifiers) <= projected.keys() and set(record["requests"]) == set(identifiers))
    for item in part["items"]:
        projected_item = projected[item["item_id"]]
        branch = "inventory" if "inventory" in item else "control"
        _keys(item, ("item_id", "read_mode", "selection", "page_sizes", "read_window", branch))
        _require(all(kernel.json_equal(item[name], projected_item[name])
                     for name in ("read_mode", "selection", "page_sizes")))
        _require(item["read_window"] is None and branch in projected_item)
        selected = item[branch]
        if branch == "inventory":
            _keys(selected, ("read_day", "repository_id", "capture_at", "query_profile_digest"))
            _, end = _day(selected["read_day"])
            _require(_instant(selected["capture_at"]) >= end + 86400)
            shared = ("repository_id", "query_profile_digest")
        else:
            _keys(selected, ("invocation_key", "not_before", "query_profile_digest"))
            _instant(selected["not_before"])
            shared = ("invocation_key", "query_profile_digest")
        _require(all(selected[name] == projected_item[branch][name] for name in shared))
        if demand is not None:
            original = next(row for row in demand["items"] if row["item_id"] == item["item_id"])
            owners = [row for row in demand["requests"] if row["request_id"] == record["requests"][item["item_id"]]
                      and item["item_id"] in row["item_ids"] and row["source"] == original["source"]]
            _require(len(owners) == 1)


def _chain(reports):
    identities = [(report["run_id"], report["run_attempt"]) for report in reports]
    _require(len(set(identities)) == len(identities))
    by_identity = dict(zip(identities, reports))
    roots = [report for report in reports if report["continues"] is None]
    _require(len(roots) == 1)
    successors = {}
    for report in reports:
        if report["continues"] is None:
            continue
        previous = report["continues"]
        identity = previous["run_id"], previous["run_attempt"]
        _require(identity in by_identity and identity not in successors)
        _require((int(identity[0]), identity[1]) < (int(report["run_id"]), report["run_attempt"]))
        successors[identity] = report
    ordered = [roots[0]]
    while (ordered[-1]["run_id"], ordered[-1]["run_attempt"]) in successors:
        ordered.append(successors[(ordered[-1]["run_id"], ordered[-1]["run_attempt"])])
    _require(len(ordered) == len(reports))
    return ordered


def report_history_value(execution, dispatch_records, reports, *, demand=None, query_plan=None,
                         validate_report=None):
    """Validate native seeded parts and whole histories in contract check order.

    Without independent payload/source documents this predicate checks retained
    ledger consistency only. It cannot certify payload availability or a journal.
    """
    observations = {"r5_credit": False}
    try:
        # (1) Demand. Source/population proof is outside this ledger's scope.
        if demand is not None:
            _demand_consistent(demand)
        # (2) Projection.
        _keys(execution, ("schema_version", "demand_digest", "week", "caps", "pace_pause_used", "items"))
        _require(execution["schema_version"] == 1)
        ids = [item["item_id"] for item in execution["items"]]
        _require(len(set(ids)) == len(ids))
        if demand is not None:
            _require(kernel.json_equal(execution, _projection(demand)))
        families = validate_query_plan(query_plan) if query_plan is not None else None
        if demand is not None and query_plan is not None:
            _require(kernel.json_equal(demand["query_plan"], query_plan))
    except (Invalid, KeyError, TypeError, ValueError):
        return kernel.Result("unserved", (("demand_invalid", None),), observations=observations)
    records = {}
    refused = set()
    reasons = []
    for record in dispatch_records:
        digest = record.get("part_digest")
        if digest in records and kernel.json_equal(records[digest], record):
            continue
        try:
            # (3) Part, then shared fields and owner mapping.
            _part_binding(record, execution, demand)
            _require(digest not in records)
        except (Invalid, KeyError, TypeError, ValueError):
            refused.add(digest)
        records[digest] = record
    # (4) Every assignment counts, including parts with no report.
    assignments = {}
    for digest, record in records.items():
        if digest in refused:
            continue
        for item in record["part"]["items"]:
            assignments.setdefault(item["item_id"], []).append(digest)
    for assigned in assignments.values():
        if len(assigned) > 1:
            refused.update(assigned)
    report_identities = {}
    invalid_identities = set()
    for report in reports:
        digest = report["part_digest"]
        if digest not in records or digest in refused:
            continue
        identity = report["run_id"], report["run_attempt"]
        if identity in report_identities:
            invalid_identities.update((digest, report_identities[identity]))
        else:
            report_identities[identity] = digest
    states = []
    inventories = []
    unserved = False
    for digest, record in records.items():
        part = record["part"]
        part_ids = [item["item_id"] for item in part["items"]]
        selected = [report for report in reports if report["part_digest"] == digest]
        if digest not in refused and not selected:
            unserved = True
            continue
        try:
            _require(digest not in refused and digest not in invalid_identities)
            # (5) Identity uniqueness, root/chain, then report items/slices.
            ordered = _chain(selected)
            root = {name: ordered[0][name] for name in ("run_id", "run_attempt")}
            previous = None
            for report in ordered:
                _keys(report, ("schema_version", "run_id", "run_attempt", "part_digest", "part", "continues", "items"))
                _require(report["schema_version"] == 1 and _matches(_POSITIVE_ID, report["run_id"])
                         and _natural(report["run_attempt"], 1))
                _require(report["part_digest"] == kernel.canonical_digest(report["part"])
                         and kernel.json_equal(report["part"], part))
                _require([entry["item_id"] for entry in report["items"]] == part_ids)
                if validate_report is not None:
                    _require(validate_report(report))
                for item, entry in zip(part["items"], report["items"]):
                    branch = "inventory" if "inventory" in item else "control"
                    _keys(entry, ("item_id", "read_window", "state", "slices", "unreadable_jobs", "unread_reason", branch))
                    complete = entry["state"] == "complete"
                    _require(entry["state"] in ("complete", "partial", "not_started"))
                    _require(entry["read_window"] is None and entry["unreadable_jobs"] == 0
                             and entry["slices"] == [{"start": None, "end": None,
                                                      "state": "complete" if complete else "pending", "unreadable_jobs": 0}])
                    _require((entry["unread_reason"] is None) == complete)
                    if not complete:
                        _require(entry["unread_reason"] in ("budget_paused", "timeout", "cancelled", "failed", "not_released"))
                    if branch == "control":
                        _require(entry["control"] == item["control"])
                        if entry["unread_reason"] == "not_released":
                            _require(entry["state"] == "not_started")
                    else:
                        _inventory_ledger(entry, item["inventory"], part["execution_digest"], root, families)
                        if previous is not None:
                            old_entry = previous["items"][part_ids.index(entry["item_id"])]
                            _append_only(old_entry["inventory"], entry["inventory"])
                previous = report
            newest = ordered[-1]
        except (Invalid, KeyError, TypeError, ValueError, kernel.MemberError):
            unserved = True
            reasons.extend(("demand_invalid", identifier) for identifier in part_ids)
            continue
        states.extend({"item_id": entry["item_id"], "state": entry["state"]} for entry in newest["items"])
        inventories.extend(entry["inventory"] for entry in newest["items"] if "inventory" in entry)
    if any(report["part_digest"] not in records for report in reports):
        unserved = True
        reasons.append(("demand_invalid", None))
    if inventories:
        observations["history_retained_requests"] = sum(len(inventory["requests"]) for inventory in inventories)
        observations["history_completed_pages"] = sum(sum(page["state"] == "complete" for page in inventory["pages"])
                                                       for inventory in inventories)
        if len(inventories) == 1:
            inventory = inventories[0]
            observations.update(connections_digest=inventory["frontier"]["connections_digest"],
                                result_digest=inventory["result_digest"],
                                journal_complete=inventory["request_journal_complete"])
    return kernel.Result("unserved" if unserved else "accept", reasons, states, observations)


@kernel.register("report_history", "core-report-history")
def report_history(inputs, component):
    try:
        demands = inputs.with_role("reading_demand")
        _require(len(demands) <= 1)
        if demands:
            _require(demands[0].defect is None and inputs.schemas.is_valid(demands[0].json(), WIRE + "NewDemand"))
        execution = _one(inputs, "reading_execution")
        records = [document.json() for document in inputs.with_role("dispatch_record")]
        reports = [document.json() for document in inputs.with_role("run_report")]
        plans = inputs.with_role("query_plan")
        _require(len(plans) <= 1)
        return report_history_value(execution, records, reports,
                                    demand=demands[0].json() if demands else None,
                                    query_plan=plans[0].json() if plans else None,
                                    validate_report=lambda report: inputs.schemas.is_valid(report, WIRE + "RunReport"))
    except (Invalid, KeyError, TypeError, ValueError):
        return kernel.Result("unserved", (("demand_invalid", None),), observations={"r5_credit": False})


# Offline vectors exercise the predicates above. They need no catalogue or API.
def _test_family(slot="discovery", roots="creation_ranges", kind="creation_ranges",
                 transport="rest", unit=None, width=1, identifier="family-1"):
    rules = {
        "creation_ranges": {"kind": kind, "slice_seconds": 3600, "page_size": 100, "result_limit": 1000},
        "node_batches": {"kind": kind, "batch_size": width},
        "page_waves": {"kind": kind, "page_size": 100, "batch_size": width},
        "extra_reads": {"kind": kind, "caused_by": "family-1", "max_extra_per_base": 3},
        "per_attempt_reads": {"kind": kind, "caused_by": "family-1", "max_per_attempt": 2},
    }
    return {"family_id": identifier, "transport": transport,
            "request_shape_digest": kernel.canonical_digest("self-test template"),
            "roots": roots, "connection_unit": unit, "count_rule": rules[kind],
            "count_basis": "upper_bound" if slot == "recovery" else "exact",
            "prices": [{"width": size, "rate_resource": "core" if transport == "rest" else "graphql",
                        "charge_class": "charged_rest" if transport == "rest" else "charged_graphql",
                        "charged_units": 1 if transport == "rest" else None,
                        "graphql_cost": 3 if transport == "graphql" else None,
                        "charge_upper_bound": None, "charge_basis": "synthetic exact price"}
                       for size in range(1, width + 1)], "evidence_ref": None}


def _test_plan(family=None, slot="discovery"):
    plan = {name: [] for name in SLOTS}
    if family is not None:
        plan[slot] = [family]
    _test_hash(plan, "revision")
    return plan


def _test_hash(value, field):
    value[field] = kernel.canonical_digest({name: item for name, item in value.items() if name != field})


def _test_ref(value):
    files = [{"artifact": "urn:api42:self-test:source", "version": "1",
              "digest": kernel.canonical_digest(value)}]
    return {"files": files, "digest": kernel.canonical_digest(files)}


def _assert_invalid(function, *args):
    try:
        function(*args)
    except Invalid:
        return
    raise AssertionError("negative control accepted")


@kernel.self_test("core.K01-family-matrix")
def _test_family_matrix():
    for slot, roots, kinds, units, transports in (
            ("discovery", "creation_ranges", ("creation_ranges",), (None,), ("rest",)),
            ("frontier", "frontier_roots", ("node_batches",), ("run",), ("rest", "graphql")),
            ("jobs", "job_roots", ("page_waves",), ("run", "attempt", "check_suite"), ("rest", "graphql")),
            ("supplemental", "run_metadata", ("node_batches", "page_waves"), ("run",), ("rest", "graphql")),
            ("supplemental", "attempt_metadata", ("node_batches", "page_waves"), ("attempt",), ("rest", "graphql")),
            ("supplemental", "job_metadata", ("node_batches", "page_waves"), ("job",), ("rest", "graphql")),
            ("supplemental", "reader_invocations", ("node_batches",), ("invocation",), ("rest",))):
        for kind in kinds:
            for unit in units:
                for transport in transports:
                    family = _test_family(slot, roots, kind, transport, unit)
                    plan = _test_plan(family, slot)
                    validate_query_plan(plan)
                    bad = deepcopy(plan)
                    bad[slot][0]["connection_unit"] = "job" if unit != "job" else "run"
                    _test_hash(bad, "revision")
                    _assert_invalid(validate_query_plan, bad)
    family = _test_family("frontier", "frontier_roots", "node_batches", "rest", "run", width=2)
    _assert_invalid(validate_query_plan, _test_plan(family, "frontier"))


@kernel.self_test("core.K02-root-mappings")
def _test_root_mappings():
    repository, run = "9007199254744997", "18446744073709551619"
    roots = [
        ["range", repository, "2027-04-01T00:00:00Z", "2027-04-02T00:00:00Z", "closed"],
        ["run", repository, run], ["attempt", repository, run, "13"],
        ["check_suite", repository, run, "suite-1"],
        ["job", repository, run, "13", "build", {"os": "linux"}, "0"],
        ["invocation", repository, "opaque-1"]]
    for root in roots:
        canonical = canonical_root(root)
        assert canonical[0] == root[0] and canonical[1] == repository
        bad = deepcopy(root)
        bad[1] = int(repository)
        _assert_invalid(canonical_root, bad)
    base = _test_family()
    recovery = _test_family("recovery", None, "extra_reads", identifier="family-9")
    plan = _test_plan(base)
    plan["recovery"] = [recovery]
    _test_hash(plan, "revision")
    families = validate_query_plan(plan)
    value = {"domain": "runtime", "entries": [{"family": "family-1", "connection": roots[0], "source_domain": "runtime"}]}
    assert len(connection_set(value, families)) == 1
    value["entries"].append(dict(value["entries"][0], family="family-9"))
    _assert_invalid(connection_set, value, families)


def _test_reader_objects():
    reference = _test_ref("source")
    workflow = ".github/workflows/reader.yaml"
    population = {
        "schema_version": 1, "producer_revision": "1" * 40, "repository_id": "11",
        "simulation_from": "2026-01-01T00:00:00Z", "covered_through": "2026-01-12T00:00:00Z",
        "creation_ranges": [{"start": "2025-12-01T00:00:00Z", "end": "2026-01-12T00:00:00Z", "bounds": "half_open"}],
        "opening_runs": [], "layouts": [], "coverage_ref": reference,
        "reader_schedule": {"workflow_path": workflow, "source_revision": "1" * 40,
                            "cron": [], "seeds": [], "manual_runs": [], "evidence_ref": reference},
        "reader_invocations": []}
    _test_hash(population, "source_digest")
    plan = _test_plan(_test_family())
    items = []
    for offset in range(7):
        day = date(2026, 1, 3) + timedelta(days=offset)
        endpoint = lambda value: value.isoformat() + "T00:00:00Z"
        items.append({
            "item_id": "item-" + str(offset + 1), "kind": "inventory_day",
            "source": "dispatch://EXAMPLE-1/spec#b-daily", "read_mode": "skip_archives",
            "release_at": endpoint(day + timedelta(days=2)), "window": None, "fixed_cost": None,
            "selection": None, "page_sizes": None, "evidence_ref": reference,
            "cost_rule": {"model": "inventory_queries", "query_profile_digest": plan["revision"]},
            "inventory": {"day": {"start": endpoint(day), "end": endpoint(day + timedelta(days=1))},
                          "repository_id": "11", "population_ref": _test_ref(population),
                          "frontier_ref": reference, "query_profile_digest": plan["revision"]}})
    demand = {
        "schema_version": 1, "producer_revision": "1" * 40,
        "repository": {"name": "cybermonklabs/legion", "default_branch": "main"},
        "week": {"start": "2026-01-05T00:00:00Z", "end": "2026-01-12T00:00:00Z"},
        "reader": {"workflow_path": workflow, "callers": {resource: "actions-run/reader.yaml/" + resource
                                                         for resource in RESOURCES}},
        "caps": dict(CAPS), "pace_pause_used": {"core": 12000, "graphql": 4000},
        "items": items, "query_plan": plan,
        "requests": [{"request_id": "opaque-request", "source": items[0]["source"],
                      "source_version": 1, "source_digest": kernel.canonical_digest("request source"),
                      "item_ids": [item["item_id"] for item in items]}],
        "proven_service": {"core": 500, "graphql": 300, "evidence_ref": reference,
                           "measurement": {"run_ids": ["21", "22"], "start": "2026-02-03T00:00:00Z",
                                           "end": "2026-02-03T01:00:00Z", "core_units": 500,
                                           "graphql_units": 300, "items_digest": kernel.canonical_digest(items),
                                           "slice_transitions": 1}}}
    _test_hash(demand, "source_digest")
    callers = [
        {"caller_id": demand["reader"]["callers"][resource], "budget_owner_kind": "actions_repository",
         "budget_owner_id": "11", "rate_resource": resource, "load_relation": "bounded",
         "evidence_ref": reference, "observed_events": [], "observation_coverage": [],
         "bound": {"value": 1000, "interval": dict(demand["week"]), "recurrence": "rolling_hour",
                   "justification": "synthetic enforced reader cap"},
         "content_creating_units": 0, "arrival_mapping": None} for resource in RESOURCES]
    manifest = {"schema_version": 1, "producer_revision": "1" * 40, "callers": callers}
    _test_hash(manifest, "source_digest")
    return {"demand": demand, "population": population, "background_manifest": manifest,
            "stream_repository": "cybermonklabs/legion",
            "source_mapping": [{"repository": "cybermonklabs/legion", "repository_id": "11", "default_branch": "main"}],
            "excluded_workflow_paths": [workflow], "excluded_caller_ids": list(demand["reader"]["callers"].values())}


@kernel.self_test("core.K04-reader-binding")
def _test_reader_binding():
    objects = _test_reader_objects()
    assert reader_binding(**objects).outcome == "accept"
    # Each independent condition has a negative control.
    for defect in range(9):
        bad = deepcopy(objects)
        caller = bad["background_manifest"]["callers"][0]
        if defect == 0:
            bad["demand"]["repository"]["name"] = "example/other"
        elif defect == 1:
            bad["background_manifest"]["callers"].pop()
        elif defect == 2:
            caller["bound"]["recurrence"] = None
        elif defect == 3:
            caller["bound"]["value"] = 1001
        elif defect == 4:
            caller["bound"]["interval"]["end"] = "2026-01-11T23:59:59Z"
        elif defect == 5:
            caller["budget_owner_id"] = "12"
        elif defect == 6:
            bad["source_mapping"][0]["default_branch"] = "other"
        elif defect == 7:
            bad["population"]["reader_schedule"]["workflow_path"] = ".github/workflows/other.yaml"
        else:
            bad["excluded_caller_ids"].append(bad["excluded_caller_ids"][0])
        _test_hash(bad["background_manifest"], "source_digest")
        result = reader_binding(**bad)
        assert result.outcome == "incomplete" and result.reasons == (kernel.Reason("reader_binding", None),)


@kernel.self_test("core.K06-decimal-rfc8785-utf8")
def _test_decimal_and_root_order():
    matrix = {"\ufb33": 3, "\U0001f600": 2, "nested": {"z": -0.0, "a": 1e-7}}
    assert kernel.canonical_json(matrix) == '{"nested":{"a":1e-7,"z":0},"\U0001f600":2,"\ufb33":3}'.encode("utf-8")
    first = ["job", "9007199254744997", "18446744073709551619", "13", "\ufb33", matrix, "10"]
    second = ["job", first[1], first[2], "13", "\U0001f600", matrix, "2"]
    value = {"domain": "runtime", "entries": [
        {"family": "family-9", "connection": deepcopy(root), "source_domain": "runtime"}
        for root in (second, first, second)]}
    assert connection_set(value) == [["family-9", first], ["family-9", second]]
    for index, replacement in ((1, 11), (2, "01"), (3, 13), (6, "-1")):
        bad = deepcopy(first)
        bad[index] = replacement
        _assert_invalid(canonical_root, bad)


@kernel.self_test("core.K07-family-page-domain-isolation")
def _test_family_and_result_isolation():
    root = ["run", "11", "9007199254741001"]
    value = {"domain": "runtime", "entries": [
        {"family": family, "connection": root, "source_domain": "runtime"}
        for family in ("family-2", "family-10", "family-2")]}
    assert connection_set(value) == [["family-10", root], ["family-2", root]]
    bad = deepcopy(value)
    bad["entries"][0]["source_domain"] = "pricing"
    _assert_invalid(connection_set, bad)
    _, record, reports = _test_history_objects()
    inventory = reports[0]["items"][0]["inventory"]
    selector = record["part"]["items"][0]["inventory"]
    digest = _result_digest(selector, inventory)
    moved = deepcopy(inventory)
    moved["pages"][0]["payload"]["member"] = "payload/relocated.json"
    moved["requests"][0]["request"] = "another-job/99"
    assert _result_digest(selector, moved) == digest
    changed = dict(selector, repository_id="12")
    assert _result_digest(changed, inventory) != digest
    more_pages = deepcopy(inventory)
    more_pages["pages"].append(dict(more_pages["pages"][0], index=1))
    assert _result_digest(selector, more_pages) != digest


@kernel.self_test("core.K09-page-waves")
def _test_page_waves():
    for rows, page_size, width, expected in (
            ([1] * 100 + [201], 100, 100, [100, 1, 1, 1]),
            ([0] * 101, 100, 100, [100, 1]), ([], 100, 100, []),
            ([0, 1, 3, 4, 7], 3, 2, [2, 2, 1, 2, 1])):
        actual = page_wave_widths(rows, page_size, width)
        assert actual == expected
        assert len(actual) == len(page_wave_widths(list(reversed(rows)), page_size, width))
    _assert_invalid(page_wave_widths, [1, -1], 100, 100)
    _assert_invalid(page_wave_widths, [1], 0, 100)


def _test_queue_value(requests, charge=0):
    return {"week": {"start": "2026-01-05T00:00:00Z", "end": "2026-01-12T00:00:00Z"},
            "caps": dict(CAPS), "proven_service": dict(CAPS),
            "pace_pause_used": {"core": 12000, "graphql": 4000},
            "primary_hourly_limits": {"core": 15000, "graphql": 5000},
            "other_use": [{"core": 0, "graphql": 0} for _ in range(168)],
            "items": [{"item_id": "item-1", "release_at": "2026-01-11T23:00:00Z",
                       "required": {"core": requests, "graphql": 0}, "primary_core_units_per_request": charge}]}


@kernel.self_test("core.K10-physical-caps-price-precedence")
def _test_physical_caps():
    result = weekly_queue(_test_queue_value(1000))
    assert result.outcome == "accept" and result.observations["primary_core"] == 0
    value = _test_queue_value(1001)
    value["other_use"][167]["core"] = None
    result = weekly_queue(value)
    assert result.outcome == "fail" and result.reasons == (
        kernel.Reason("headroom_unknown", None), kernel.Reason("unread_at_week_end", "item-1"))
    arithmetic = {"owner_item_id": "item-1", "raw_rows_per_connection": [1] * 5,
                  "page_size": 100, "batch_size": 2, "transport": "graphql",
                  "graphql_points_per_request": 7, "primary_units_per_request": 0}
    result = family_arithmetic_value(arithmetic)
    assert result.outcome == "accept" and result.observations["graphql_points"] == 21
    arithmetic["graphql_points_per_request"] = [
        {"points": value, "evidence_ref": _test_ref({"points_per_request": value})} for value in (3, 5)]
    result = family_arithmetic_value(arithmetic)
    assert result.outcome == "incomplete" and result.observations["graphql_points"] is None
    # Template/width pricing has one owner. These vectors use that native
    # predicate rather than implementing a second price precedence rule.
    from .opening import price_query_plan

    family = _test_family("frontier", "frontier_roots", "node_batches", "graphql", "run", width=2)
    family["evidence_ref"] = _test_ref("price source")
    for cost, charged, bound, expected in (
            (3, None, 90, 9), (None, 5, None, 15), (None, None, 11, 33),
            (3, 3, 90, 9), (3, 5, 90, None), (None, None, None, None)):
        selected = deepcopy(family)
        for price in selected["prices"]:
            price.update(graphql_cost=cost, charged_units=charged, charge_upper_bound=bound,
                         charge_basis="synthetic proof of this query's GraphQL point charge")
        result = price_query_plan(_test_plan(selected, "frontier"), {"family-1": [1] * 5},
                                  owner_item_id="item-1")
        assert result.observations["graphql_requests"] == 3
        assert result.observations["graphql_points"] == expected
        assert result.outcome == ("incomplete" if expected is None else "accept")
    for price, points in zip(family["prices"], (2, 7)):
        price["graphql_cost"] = points
    result = price_query_plan(_test_plan(family, "frontier"), {"family-1": [1] * 5},
                              owner_item_id="item-1")
    assert result.observations["graphql_points"] == 16


def _test_history_objects():
    profile = kernel.canonical_digest("profile")
    selector = {"repository_id": "11",
                "read_day": {"start": "2026-02-01T00:00:00Z", "end": "2026-02-02T00:00:00Z"},
                "capture_at": "2026-02-03T00:00:00Z", "query_profile_digest": profile}
    execution = {"schema_version": 1, "demand_digest": kernel.canonical_digest("demand"),
                 "week": {"start": "2026-01-05T00:00:00Z", "end": "2026-01-12T00:00:00Z"},
                 "caps": dict(CAPS), "pace_pause_used": {"core": 12000, "graphql": 4000},
                 "items": [{"item_id": "item-1", "read_mode": "skip_archives", "selection": None,
                            "page_sizes": None, "window": None, "release_at": "2026-01-05T00:00:00Z",
                            "inventory": {"day": {"start": "2026-01-03T00:00:00Z", "end": "2026-01-04T00:00:00Z"},
                                          "capture_at": "2026-01-05T00:00:00Z", "repository_id": "11",
                                          "query_profile_digest": profile}}]}
    execution_digest = kernel.canonical_digest(execution)
    part = {"execution_digest": execution_digest, "caps": dict(CAPS), "items": [
        {"item_id": "item-1", "read_mode": "skip_archives", "selection": None, "page_sizes": None,
         "read_window": None, "inventory": selector}]}
    record = {"execution_digest": execution_digest, "part": part,
              "part_digest": kernel.canonical_digest(part), "requests": {"item-1": "opaque-request"}}
    connection = ["run", "11", "9007199254741001"]
    request = {"run_id": "31", "run_attempt": 1, "request": "self-test-job/1",
               "family": "family-1", "k": 1, "units": [[connection, 0]]}
    page = {"family": "family-1", "connection": connection, "index": 0, "state": "complete",
            "digest": kernel.canonical_digest("payload"), "next": None, "completed_by": request["request"],
            "payload": {"run_id": "31", "run_attempt": 1, "member": "payload/page.json"}}
    inventory = {"acquisition": {"execution_digest": execution_digest, "item_id": "item-1",
                                  "root": {"run_id": "31", "run_attempt": 1}},
                 "query_profile_digest": profile,
                 "frontier": {"state": "closed", "read_started_at": "2026-02-03T00:01:00Z",
                              "read_completed_at": "2026-02-03T00:02:00Z",
                              "connections_digest": kernel.canonical_digest([["family-1", connection]])},
                 "result_digest": None, "request_journal_complete": False,
                 "requests": [request], "pages": [page]}
    inventory["result_digest"] = _result_digest(selector, inventory)
    report = {"schema_version": 1, "run_id": "31", "run_attempt": 1,
              "part_digest": record["part_digest"], "part": part, "continues": None,
              "items": [{"item_id": "item-1", "read_window": None, "state": "partial",
                         "slices": [{"start": None, "end": None, "state": "pending", "unreadable_jobs": 0}],
                         "unreadable_jobs": 0, "unread_reason": "failed", "inventory": inventory}]}
    successor = deepcopy(report)
    successor.update(run_id="32", continues={"run_id": "31", "run_attempt": 1})
    successor["items"][0].update(state="complete", unread_reason=None)
    successor["items"][0]["slices"][0]["state"] = "complete"
    successor["items"][0]["inventory"]["request_journal_complete"] = True
    return execution, record, [report, successor]


@kernel.self_test("core.K21-append-only-refetch")
def _test_append_only_refetch():
    execution, record, reports = _test_history_objects()
    result = report_history_value(execution, [record], reports)
    assert result.outcome == "accept" and result.observations["history_retained_requests"] == 1
    inventory = reports[-1]["items"][0]["inventory"]
    refetch = deepcopy(inventory["requests"][0])
    refetch.update(run_id="32", request="self-test-refetch/2")
    inventory["requests"].append(refetch)
    inventory["pages"][0]["completed_by"] = refetch["request"]
    inventory["pages"][0]["payload"]["run_id"] = "32"
    result = report_history_value(execution, [record], reports)
    assert result.outcome == "accept" and result.observations["history_retained_requests"] == 2
    for defect in ("delete", "rewrite", "unpaid", "pending"):
        bad = deepcopy(reports)
        inventory = bad[-1]["items"][0]["inventory"]
        if defect == "delete":
            del inventory["requests"][0]
        elif defect == "rewrite":
            inventory["requests"][0]["request"] = "self-test-changed/1"
        elif defect == "unpaid":
            inventory["requests"].pop()
        else:
            inventory["pages"][0].update(state="pending", digest=None, completed_by=None, next=None, payload=None)
        result = report_history_value(execution, [record], bad)
        assert result.outcome == "unserved" and result.item_states == ()
    no_reports = report_history_value(execution, [record], [])
    assert no_reports.outcome == "unserved" and no_reports.reasons == ()
    fork = deepcopy(reports[1])
    fork["run_id"] = "33"
    assert report_history_value(execution, [record], reports + [fork]).outcome == "unserved"


@kernel.self_test("core.K31-repository-service-isolation")
def _test_service_isolation():
    objects = _test_reader_objects()
    demand, population = objects["demand"], objects["population"]
    measured = dict(demand["proven_service"]["measurement"], provenance="derived", repository_id="11",
                    workflow_path=demand["reader"]["workflow_path"], source_revision="1" * 40,
                    query_profile_digest=demand["query_plan"]["revision"])
    reference = _test_ref(measured)
    demand["proven_service"]["evidence_ref"] = reference
    result = service_binding(demand, population, reference, measured)
    assert result.outcome == "accept" and result.observations["r5_credit"] is False
    for field, replacement in (("repository_id", "12"), ("items_digest", kernel.canonical_digest([])),
                               ("source_revision", "2" * 40), ("run_ids", ["99"])):
        bad = dict(measured, **{field: replacement})
        bad_ref = _test_ref(bad)
        demand["proven_service"]["evidence_ref"] = bad_ref
        assert service_binding(demand, population, bad_ref, bad).outcome == "incomplete"
