"""Offline opening predicates and native inventory arithmetic.

The opening appendix fixes the order: validate structure and retained bytes,
check supplied associations, establish source predicates, then compute the
selected observations. Missing evidence is not an empty source. These checks
use only the kernel's verified inputs and never grant captured R5 credit.

The three public helpers consume contract objects. Query-plan pricing keeps
physical requests, primary core units and GraphQL points separate. Discovery
prices every wire occurrence before candidate deduplication. Job connections
retain every raw layout slot, including copied and unstarted resources.
"""

from collections import Counter, defaultdict
from datetime import datetime, timedelta, timezone
from fractions import Fraction
import io
import itertools
import re
import tarfile
import zipfile

from . import kernel


_BASE = kernel.SCHEMA_BASE
_SCOPE = _BASE + "opening-proof.schema.json#/$defs/PredicateScope"
_WIRE = _BASE + "wire-forms.schema.json#/$defs/"
_SLOTS = ("discovery", "frontier", "jobs", "supplemental", "recovery")
_EPOCH = datetime(1970, 1, 1, tzinfo=timezone.utc)
_TIME = re.compile(r"(\d{4}-\d\d-\d\d)[Tt](\d\d:\d\d):(\d\d)(?:\.(\d+))?([Zz]|[+-]\d\d:\d\d)")
_MISSING = object()


def _instant(text):
    """Return exact seconds. Fractional precision does not change membership."""
    match = _TIME.fullmatch(text)
    if match is None:
        raise ValueError("a timestamp must be RFC 3339")
    day, minute, second, fraction, zone = match.groups()
    stamp = datetime.fromisoformat(day + "T" + minute + ":00" + ("+00:00" if zone.lower() == "z" else zone))
    delta = stamp - _EPOCH
    whole = delta.days * 86400 + delta.seconds + int(second)
    return Fraction(whole) + (Fraction(int(fraction), 10 ** len(fraction)) if fraction else 0)


def _utc(value):
    whole = value.numerator // value.denominator if isinstance(value, Fraction) else value
    fraction = value - whole
    result = (_EPOCH + timedelta(seconds=whole)).strftime("%Y-%m-%dT%H:%M:%S")
    if fraction:
        digits = ""
        while fraction:
            fraction *= 10
            digit = fraction.numerator // fraction.denominator
            digits += str(digit)
            fraction -= digit
        result += "." + digits
    return result + "Z"


def _ceil(n, size):
    return (n + size - 1) // size


def _pack(count, batch):
    full, tail = divmod(count, batch)
    result = Counter()
    if full:
        result[batch] = full
    if tail:
        result[tail] += 1
    return result


def _waves(rows, page_size, batch_size):
    # Work by changes in active connections, not by one iteration per page.
    pages = Counter(max(1, _ceil(n, page_size)) for n in rows)
    active = len(rows)
    previous = 0
    result = Counter()
    for end in sorted(pages):
        for width, count in _pack(active, batch_size).items():
            result[width] += (end - previous) * count
        active -= pages[end]
        previous = end
    return result


def _point_price(price):
    exact = price["graphql_cost"]
    charged = price["charged_units"] if (price["rate_resource"] == "graphql" and
                                          price["charge_class"] == "charged_graphql" and
                                          price["charge_basis"] is not None) else None
    if exact is not None and charged is not None and exact != charged:
        return None
    if exact is not None:
        return exact
    if charged is not None:
        return charged
    return price["charge_upper_bound"] if price["charge_basis"] is not None else None


def _core_price(price):
    if price["charge_class"] == "free":
        return 0
    if price["rate_resource"] is None:
        return None
    if price["rate_resource"] != "core":
        return 0
    if price["charged_units"] is not None:
        return price["charged_units"]
    return price["charge_upper_bound"] if price["charge_basis"] is not None else None


def _priced(families, counts, unknown, owner_item_id, observations=None, reasons=()):
    values = {"demand_core_requests": 0, "graphql_requests": 0,
              "graphql_points": 0, "primary_core": 0, "r5_credit": False}
    reasons = list(reasons)
    for family in families:
        fid = family["family_id"]
        graphql = family["transport"] == "graphql"
        request_name = "graphql_requests" if graphql else "demand_core_requests"
        charge_name = "graphql_points" if graphql else "primary_core"
        prices = {price["width"]: price for price in family["prices"]}
        if fid in unknown:
            values[charge_name] = None
            reasons.append(("cost_unknown", owner_item_id))
        for width, count in counts.get(fid, {}).items():
            if not count:
                continue
            values[request_name] += count
            price = prices.get(width)
            charge = None if price is None else (_point_price(price) if graphql else _core_price(price))
            if charge is None:
                values[charge_name] = None
                reasons.append(("cost_unknown", owner_item_id))
            elif values[charge_name] is not None:
                values[charge_name] += count * charge
    if observations:
        values.update(observations)
    return kernel.Result("incomplete" if reasons else "accept", reasons, observations=values)


def price_query_plan(query_plan, raw_rows_by_family, *, owner_item_id):
    """Price native families using complete per-connection raw row counts.

    An unknown connection still requires its first page. Missing root-set
    evidence has a zero request lower bound, not a proved empty root set.
    Recovery adds no roots. It preserves base widths, except scalar probes.
    """
    families = [family for slot in _SLOTS for family in query_plan[slot]]
    by_id = {family["family_id"]: family for family in families}
    if len(by_id) != len(families):
        return kernel.Result("reject", [("demand_invalid", None)], observations={"r5_credit": False})
    counts = {}
    unknown = set()
    for slot in _SLOTS[:-1]:
        for family in query_plan[slot]:
            fid = family["family_id"]
            rows = raw_rows_by_family.get(fid)
            if rows is None:
                counts[fid] = Counter()
                unknown.add(fid)
                continue
            rule = family["count_rule"]
            kind = rule["kind"]
            if any(n is None for n in rows):
                unknown.add(fid)
            if kind == "node_batches":
                counts[fid] = _pack(len(rows), rule["batch_size"])
            elif kind == "page_waves":
                counts[fid] = _waves([0 if n is None else n for n in rows],
                                      rule["page_size"], rule["batch_size"])
            elif kind == "creation_ranges":
                known = 0
                for n in rows:
                    if n is None or n > rule["result_limit"]:
                        unknown.add(fid)
                        known += 1
                    else:
                        known += max(1, _ceil(n, rule["page_size"]))
                counts[fid] = Counter({1: known})
            else:
                return kernel.Result("reject", [("demand_invalid", None)], observations={"r5_credit": False})
    retries = defaultdict(Counter)
    for family in query_plan["recovery"]:
        rule = family["count_rule"]
        base_id = rule["caused_by"]
        if base_id not in counts or by_id[base_id]["roots"] is None:
            return kernel.Result("reject", [("demand_invalid", None)], observations={"r5_credit": False})
        if rule["kind"] != "extra_reads":
            continue
        fid = family["family_id"]
        maximum = rule["max_extra_per_base"]
        if maximum is None:
            unknown.add(fid)
            counts[fid] = Counter()
        else:
            counts[fid] = Counter({width: n * maximum for width, n in counts[base_id].items()})
            if maximum and base_id in unknown:
                unknown.add(fid)
        retries[base_id].update(counts[fid])
    for family in query_plan["recovery"]:
        rule = family["count_rule"]
        if rule["kind"] != "per_attempt_reads":
            continue
        base_id, fid = rule["caused_by"], family["family_id"]
        maximum = rule["max_per_attempt"]
        attempts = sum(counts[base_id].values()) + sum(retries[base_id].values())
        if maximum is None:
            unknown.add(fid)
            counts[fid] = Counter()
        else:
            counts[fid] = Counter({1: maximum * attempts})
            if maximum and (base_id in unknown or any(
                    f["family_id"] in unknown for f in query_plan["recovery"]
                    if f["count_rule"]["kind"] == "extra_reads" and f["count_rule"]["caused_by"] == base_id)):
                unknown.add(fid)
    return _priced(families, counts, unknown, owner_item_id)


def price_creation_ranges(population, inventory_item, target_runs, family):
    """Clip each native wire range, then price slices and recursive probes."""
    owner = inventory_item["item_id"]
    rule = family["count_rule"]
    if (rule["kind"] != "creation_ranges" or family["transport"] != "rest" or
            inventory_item["inventory"]["repository_id"] != population["repository_id"]):
        return kernel.Result("reject", [("demand_invalid", None)], observations={"r5_credit": False})
    capture = _instant(inventory_item["inventory"]["day"]["end"]) + 86400
    b0 = min(_instant(row["start"]) for row in population["creation_ranges"])
    runs = {}
    for run in target_runs:
        instant = _instant(run["created_at"])
        if run["run_id"] in runs and runs[run["run_id"]] != instant:
            return kernel.Result("reject", [("demand_invalid", None)], observations={"r5_credit": False})
        runs[run["run_id"]] = instant
    roots = {}
    step = rule["slice_seconds"]
    for row in population["creation_ranges"]:
        start, end = max(b0, _instant(row["start"])), min(capture, _instant(row["end"]))
        if start > end or (start == end and row["bounds"] == "half_open"):
            continue
        if start == end:
            roots[(start, end, row["bounds"])] = None
        while start < end:
            stop = min(start + step, end)
            roots[(start, stop, row["bounds"])] = None
            start = stop
    root_counts, distinct, split_midpoints = [], set(), []
    requests = parent_probes = leaf_requests = child_occurrences = 0
    unclosed = _instant(population["covered_through"]) < capture
    for start, end, bounds in sorted(roots):
        def members(lo, hi):
            return {rid for rid, time in runs.items()
                    if lo <= time and (time <= hi if bounds == "closed" else time < hi)}
        root_members = members(start, end)
        root_counts.append(len(root_members))
        distinct.update(root_members)
        stack = [(start, end, False)]
        while stack:
            lo, hi, child = stack.pop()
            count = len(members(lo, hi))
            if count > rule["result_limit"]:
                requests += 1
                midpoint = Fraction((lo + hi) // 2)
                if not lo < midpoint < hi:
                    unclosed = True
                    continue
                parent_probes += 1
                split_midpoints.append(midpoint)
                stack.extend(((midpoint, hi, True), (lo, midpoint, True)))
            else:
                pages = max(1, _ceil(count, rule["page_size"]))
                requests += pages
                if child:
                    leaf_requests += pages
                    child_occurrences += count
    observations = {"opening_root_row_counts": root_counts,
                    "opening_wire_occurrences": sum(root_counts),
                    "opening_deduplicated_candidates": len(distinct)}
    if split_midpoints:
        observations.update(opening_parent_probe_requests=parent_probes,
                            opening_child_requests=leaf_requests,
                            opening_child_wire_occurrences=child_occurrences)
        if len(split_midpoints) == 1:
            observations["opening_split_midpoint"] = _utc(split_midpoints[0])
    reasons = [("source_coverage", owner)] if unclosed else ()
    return _priced([family], {family["family_id"]: {1: requests}}, set(), owner, observations, reasons)


def job_connection_rows(population, target_runs, family):
    """Return canonical native job roots and all raw layout row counts.

    Return None if a required layout or suite mapping is unavailable.
    No logical root supplies a production API identity or source qualification.
    """
    layouts = {row["layout_id"]: row for row in population["layouts"]}
    if len(layouts) != len(population["layouts"]):
        raise ValueError("layout IDs must be unique")
    unit, repository = family["connection_unit"], population["repository_id"]
    roots = {}
    for run in target_runs:
        rid = run["run_id"]
        attempts = set()
        if unit == "run":
            roots.setdefault(kernel.canonical_json(["run", repository, rid]), (["run", repository, rid], 0))
        for attempt in run["attempts"]:
            if attempt["attempt"] in attempts:
                raise ValueError("an actual run attempt must be unique")
            attempts.add(attempt["attempt"])
            layout = layouts.get(attempt["layout_id"])
            if layout is None:
                return None
            if unit == "check_suite":
                groups = Counter()
                for job in layout["jobs"]:
                    if job["suite_slot"] is None:
                        return None
                    groups[job["suite_slot"]] += 1
                rows = [(["check_suite", repository, rid, suite], count) for suite, count in groups.items()]
            elif unit == "attempt":
                rows = [(["attempt", repository, rid, str(attempt["attempt"])], len(layout["jobs"]))]
            elif unit == "run":
                rows = [(["run", repository, rid], len(layout["jobs"]))]
            else:
                raise ValueError("job connection unit must be run, attempt or check_suite")
            for root, count in rows:
                key = kernel.canonical_json(root)
                old = roots.get(key)
                roots[key] = (root, count + (0 if old is None else old[1]))
    return [roots[key] for key in sorted(roots)]


class _Invalid(ValueError):
    pass


class _Unavailable(ValueError):
    pass


def _job_key(job):
    return (job["job_key"].encode("utf-8"), kernel.canonical_json(job["matrix"]), job["ordinal"])


def _unique(rows, key):
    result = {}
    for row in rows:
        identity = key(row)
        if identity in result:
            raise _Invalid("duplicate supplied identity")
        result[identity] = row
    return result


def _population_projection(population):
    projection = {key: population[key] for key in (
        "schema_version", "producer_revision", "repository_id", "simulation_from", "covered_through",
        "creation_ranges", "opening_runs")}
    projection["layouts"] = [dict(
        {key: value for key, value in layout.items() if key not in ("evidence_ref", "jobs")},
        jobs=[{key: value for key, value in job.items() if key != "source_job_ref"}
              for job in layout["jobs"]]) for layout in population["layouts"]]
    return projection


def _decimal_order(value):
    # Canonical decimal strings have numeric order by length, then digits.
    # This also avoids Python's conversion limit for arbitrarily long IDs.
    return len(value), value


def _ordered(rows, key):
    keys = [key(row) for row in rows]
    if keys != sorted(keys) or len(keys) != len(set(keys)):
        raise _Invalid("supplied rows are not in unique canonical order")


def _item_projection(item):
    result = {key: value for key, value in item.items() if key != "evidence_ref"}
    for branch in ("inventory", "control"):
        if branch in item:
            result[branch] = {key: value for key, value in item[branch].items()
                              if key not in ("frontier_ref", "population_ref")}
    return result


class _Proof:
    def __init__(self, inputs, scope):
        self.inputs, self.scope = inputs, scope
        self.documents = _unique(inputs.documents, lambda d: d.document_id)
        self.proof_document = self.documents[scope["proof_document_id"]]
        self.proof = self.proof_document.json()
        populations = [d.json() for d in inputs.with_role("population") if d.schema_uri == _WIRE + "Population"]
        if len(populations) != 1:
            raise _Invalid("one native population is required")
        self.population = populations[0]
        self.items = {iid: self.documents[iid].json() for iid in scope["item_ids"]}
        self.descriptors = _unique(self.proof["documents"], lambda d: d["document_id"])
        self.bindings = _unique(self.proof["bindings"], lambda b: b["binding_id"])
        self.layouts = _unique(self.proof["layouts"], lambda l: l["layout_id"])
        self.traversals = _unique(self.proof["traversals"], lambda t: t["traversal_id"])
        self.maps = _unique(self.proof["time_maps"], lambda m: m["time_map_id"])
        self.ranges = _unique(self.proof["range_mappings"], lambda r: r["range_id"])
        self.raw = {}
        self.sources = {}
        self.missing = set()
        self.binding_ok = {}
        self.observations = {"r5_credit": False}
        self.reasons = []

    def unavailable(self, item_ids=None):
        for iid in self.items if item_ids is None else item_ids:
            self.reasons.append(("source_coverage", iid))

    def retained(self):
        for did in self.scope["source_document_ids"]:
            descriptor = self.descriptors.get(did)
            if descriptor is None:
                raise _Invalid("selected source has no descriptor")
            if descriptor["evidence_ref"] is None or descriptor["bytes_digest"] is None:
                self.missing.add(did)
                continue
            try:
                resolved = self.inputs.resolve_evidence(descriptor["evidence_ref"], referrer=self.proof_document)
            except kernel.ResolutionError as error:
                raise _Invalid(str(error)) from error
            member = descriptor["member"]
            if member is None:
                if len(resolved) != 1:
                    raise _Invalid("a source without a member must select one file")
                raw = resolved[0].raw
            else:
                kernel.check_member_name(member)
                matches = []
                for file in resolved:
                    stream = io.BytesIO(file.raw)
                    if zipfile.is_zipfile(stream):
                        with zipfile.ZipFile(stream) as archive:
                            entries = [entry for entry in archive.infolist() if entry.filename == member and not entry.is_dir()]
                            matches.extend(archive.read(entry) for entry in entries)
                    else:
                        stream.seek(0)
                        try:
                            with tarfile.open(fileobj=stream) as archive:
                                entries = [entry for entry in archive.getmembers() if entry.name == member and entry.isfile()]
                                matches.extend(archive.extractfile(entry).read() for entry in entries)
                        except tarfile.ReadError as error:
                            raise _Invalid("source container is not a supported archive") from error
                if len(matches) != 1:
                    raise _Invalid("a source member must resolve exactly once")
                raw = matches[0]
            if kernel.sha256_digest(raw) != descriptor["bytes_digest"]:
                raise _Invalid("retained source bytes disagree with bytes_digest")
            document = self.documents.get(did)
            if document is not None and document.raw != raw:
                raise _Invalid("source identity has conflicting retained bytes")
            self.raw[did] = raw
            if descriptor["media_type"] == "application/json":
                self.sources[did] = kernel.strict_loads(raw)
        for name, field in (("documents", "document_id"), ("bindings", "binding_id"),
                            ("time_maps", "time_map_id"), ("traversals", "traversal_id"),
                            ("layouts", "layout_id"), ("unfinished_items", "item_id")):
            _ordered(self.proof[name], lambda row: row[field].encode("utf-8"))
        _ordered(self.proof["candidates"], lambda row: kernel.canonical_json(
            [row["source_id"], row["source_event_id"], row["source_run_id"]]))
        for candidate in self.proof["candidates"]:
            _ordered(candidate["attempts"], lambda row: row["attempt"])
        _ordered(self.proof["attempt_mappings"], lambda row: (
            _decimal_order(row["source_run_id"]), row["attempt"],
            (row["copy_identity"] is not None, (row["copy_identity"] or "").encode("utf-8")),
            (row["time_map_id"] is not None, (row["time_map_id"] or "").encode("utf-8"))))
        _ordered(self.proof["source_jobs"], lambda row: (
            _decimal_order(row["source_run_id"]), row["attempt"], _job_key(row["job"])))
        if self.missing:
            self.unavailable()

    def location(self, location):
        did = location["document_id"]
        if did not in self.descriptors:
            raise _Invalid("dangling source document")
        if did not in self.raw:
            raise _Unavailable("source bytes are unavailable in the selected scope")
        kind = location["kind"]
        try:
            if kind == "json_pointer":
                return kernel.resolve_pointer(self.sources[did], location["pointer"])
            if kind == "jsonl_pointer":
                lines = self.raw[did].splitlines()
                value = kernel.strict_loads(lines[location["line"] - 1])
                return kernel.resolve_pointer(value, location["pointer"])
            start, end = location["start_byte"], location["end_byte"]
            if not 0 <= start < end <= len(self.raw[did]):
                raise _Invalid("source byte range is outside retained bytes")
            return self.raw[did][start:end]
        except (KeyError, IndexError, kernel.PointerError) as error:
            raise _Invalid("dangling source location") from error

    def subject(self, subject):
        name = subject["document"]
        if name == "proof":
            value = self.proof
        elif name == "population":
            value = self.population
        elif name == "demand":
            if len(self.items) != 1:
                raise _Invalid("demand subject is ambiguous")
            value = next(iter(self.items.values()))
        else:
            key = {"event_manifest": "event_manifest_document_id", "ready_arrivals": "ready_arrivals_document_id",
                   "opening_snapshot": "opening_snapshot_document_id", "workload": "workload_document_id",
                   "query_profile": "query_profile_document_id"}[name]
            did = self.proof["inputs"][key]
            if did not in self.sources:
                raise _Unavailable("subject source is unavailable")
            value = self.sources[did]
        try:
            return kernel.resolve_pointer(value, subject["pointer"])
        except kernel.PointerError as error:
            raise _Invalid("dangling binding subject") from error

    def check_bindings(self):
        for bid, binding in self.bindings.items():
            locations = binding["source_locations"]
            if locations and any(location["document_id"] not in self.scope["source_document_ids"]
                                 for location in locations):
                self.binding_ok[bid] = None
                continue
            try:
                subject = self.subject(binding["subject"])
                pointer = binding["subject"]["pointer"]
                if binding["subject"]["document"] == "proof" and (
                        not pointer or pointer == "/bindings" or pointer.startswith("/bindings/")):
                    raise _Invalid("a binding cannot select itself or its containing array")
                if binding["value_digest"] is not None and kernel.canonical_digest(subject) != binding["value_digest"]:
                    raise _Invalid("binding checksum disagrees with its subject")
                if binding["value_digest"] is None or not binding["source_locations"]:
                    self.binding_ok[bid] = False
                    continue
                values = [self.location(location) for location in binding["source_locations"]]
                derivation = binding["derivation"]
                equal = any(kernel.json_equal(subject, value) for value in values)
                if derivation == "decimal_id":
                    equal = any((isinstance(value, int) and not isinstance(value, bool) and value > 0 and str(value) == subject)
                                or (isinstance(value, str) and re.fullmatch(r"[1-9][0-9]*", value) and value == subject)
                                or value is None and subject is None for value in values)
                elif derivation == "utc_timestamp":
                    equal = any(value is None and subject is None or isinstance(value, str) and
                                isinstance(subject, str) and _instant(value) == _instant(subject) for value in values)
                elif derivation == "workflow_expansion" and pointer.endswith("/row_count"):
                    equal = len(values) == 1 and isinstance(values[0], list) and subject == len(values[0])
                elif derivation == "time_translation" and not equal:
                    policies = [value for value in values if isinstance(value, dict) and value.get("offset_ns") is not None]
                    times = [value for value in values if isinstance(value, str) and _TIME.fullmatch(value)]
                    if pointer.endswith("/offset_ns") and len(times) == 2:
                        equal = int(subject) == (_instant(times[1]) - _instant(times[0])) * 10**9
                    elif isinstance(subject, str) and _TIME.fullmatch(subject):
                        equal = any(_instant(subject) == _instant(time) + Fraction(int(policy["offset_ns"]), 10**9)
                                    for policy in policies for time in times)
                elif derivation == "finite_bound":
                    # S8 checks the complete expanded layout, not individual field equality.
                    equal = True
                if not equal:
                    raise _Invalid("source field contradicts the supplied binding")
                self.binding_ok[bid] = True
            except _Unavailable:
                self.binding_ok[bid] = False
        if any(value is False for value in self.binding_ok.values()):
            self.unavailable()

    def bound(self, row):
        ids = row.get("binding_ids", ())
        if not ids:
            return False
        for bid in ids:
            if bid not in self.bindings:
                raise _Invalid("dangling binding ID")
        return all(self.binding_ok[bid] is True for bid in ids)

    def offset(self, map_id):
        time_map = self.maps.get(map_id)
        if time_map is None or any(time_map[key] is None for key in ("source_anchor", "replay_anchor", "offset_ns")):
            raise _Unavailable("source-to-replay time map is unavailable")
        offset = int(time_map["offset_ns"])
        if not -(2**63) <= offset < 2**63:
            raise _Invalid("time offset exceeds INT64")
        if (_instant(time_map["replay_anchor"]) - _instant(time_map["source_anchor"])) * 10**9 != offset:
            raise _Invalid("time offset contradicts its anchors")
        return Fraction(offset, 10**9)

    def projection(self):
        digest = self.proof["population_projection_digest"]
        if digest is None:
            self.unavailable()
        elif digest != kernel.canonical_digest(_population_projection(self.population)):
            raise _Invalid("population projection digest disagrees")
        if self.population["repository_id"] != self.proof["repository_id"]:
            raise _Invalid("population repository identity disagrees")

    def selected_traversals(self):
        for tid in self.scope["traversal_ids"]:
            if tid not in self.traversals:
                raise _Invalid("selected traversal ID is absent")
        return [self.traversals[tid] for tid in self.scope["traversal_ids"]]

    def page_rows(self, page):
        if page["response_location"] is None:
            raise _Unavailable("page response bytes are unavailable")
        response = self.location(page["response_location"])
        if not isinstance(response, dict):
            raise _Invalid("page response must be an object")
        rows = response.get("rows", response.get("response_rows", _MISSING))
        if rows is _MISSING:
            raise _Unavailable("raw response row array is unavailable")
        located = [self.location(location) for location in page["row_locations"]]
        if not kernel.json_equal(rows, located) or page["row_count"] != len(rows):
            raise _Invalid("raw row locations or count disagree with the response")
        return rows

    def traversal_closed(self, traversal, visiting=None):
        visiting = set() if visiting is None else visiting
        tid = traversal["traversal_id"]
        if tid in visiting:
            raise _Invalid("traversal split cycle")
        visiting = visiting | {tid}
        scope = traversal["scope"]
        if traversal["purpose"] == "creation":
            if scope["range_id"] not in self.ranges or any(scope[key] is not None for key in
                    ("source_run_id", "attempt", "source_job_id", "suite_slot")):
                raise _Invalid("creation traversal has an incompatible scope")
        elif traversal["purpose"] == "attempts":
            if scope["source_run_id"] is None or any(scope[key] is not None for key in
                    ("range_id", "attempt", "source_job_id", "suite_slot")):
                raise _Invalid("attempt traversal has an incompatible scope")
        pages = traversal["pages"]
        if not pages or [page["index"] for page in pages] != list(range(len(pages))):
            return False
        rows = []
        for index, page in enumerate(pages):
            if page["response_status"] is None or not 200 <= page["response_status"] < 300:
                return False
            if not self.bound(page):
                return False
            if page["requested_at"] is None or page["received_at"] is None:
                return False
            if _instant(page["requested_at"]) > _instant(page["received_at"]):
                raise _Invalid("a page arrives before its request")
            if index and (pages[index - 1]["has_next"] is not True or
                          page["cursor_in"] != pages[index - 1]["cursor_out"]):
                raise _Invalid("page cursor linkage disagrees")
            rows.extend(self.page_rows(page))
        limit = traversal["result_limit"]
        capped = limit is not None and pages[0]["total_count"] is not None and pages[0]["total_count"] > limit
        if capped:
            children = traversal["split_children"]
            if len(children) != 2:
                return False
            parent_range = self.ranges[scope["range_id"]]["source"]
            start, end = _instant(parent_range["start"]), _instant(parent_range["end"])
            midpoint = Fraction((start + end) // 2)
            if not start < midpoint < end:
                return False
            child_ranges = []
            closed = True
            for child_id in children:
                if child_id not in self.traversals:
                    raise _Invalid("dangling split child")
                child = self.traversals[child_id]
                if child["parent_traversal_id"] != tid:
                    raise _Invalid("split parent linkage disagrees")
                child_range = self.ranges[child["scope"]["range_id"]]["source"]
                child_ranges.append((_instant(child_range["start"]), _instant(child_range["end"]), child_range["bounds"]))
                closed = self.traversal_closed(child, visiting) and closed
            if sorted(child_ranges) != [(start, midpoint, parent_range["bounds"]), (midpoint, end, parent_range["bounds"])]:
                raise _Invalid("split children do not cover the parent wire range")
            return closed
        if traversal["split_children"]:
            raise _Invalid("an uncapped traversal supplies split children")
        last = pages[-1]
        if last["has_next"] is not False or last["cursor_out"] is not None:
            return False
        totals = {page["total_count"] for page in pages}
        return None not in totals and len(totals) == 1 and len(rows) == next(iter(totals))

    def source(self, input_key):
        did = self.proof["inputs"][input_key]
        if did is None or did not in self.sources:
            raise _Unavailable("required frozen input is unavailable")
        return self.sources[did]

    def result(self):
        return kernel.Result("incomplete" if self.reasons else "accept", self.reasons,
                             observations=self.observations)


def _raw_job(row):
    return {
        "job_key": row["job_key"], "matrix": row["matrix"], "ordinal": row["ordinal"],
        "suite_slot": row["suite_slot"], "kind": row["execution_kind"],
        "origin": row["retained_origin"], "source_job_id": row["id"],
        "source_check_run_id": row["check_run_id"], "source_started_at": row["started_at"],
        "source_completed_at": row["completed_at"], "conclusion": row["conclusion"],
    }


def _origin(rows, key, visiting=()):
    if key in visiting:
        raise _Invalid("copied resource origin cycle")
    row = rows.get(key)
    if row is None:
        raise _Unavailable("copied resource origin is unavailable")
    job = row["job"]
    origin = job["origin"]
    if job["kind"] != "copied":
        if origin is not None:
            raise _Invalid("a non-copied resource supplies an origin")
        return key if job["kind"] == "executed" else None
    if origin is None:
        raise _Unavailable("a copied resource has no origin")
    if origin["attempt"] >= row["attempt"]:
        raise _Invalid("a copy origin must precede the copied resource")
    older_key = (row["source_run_id"], origin["attempt"], _job_key(origin))
    result = _origin(rows, older_key, visiting + (key,))
    if result is None:
        raise _Invalid("a copied resource does not originate at an execution")
    older = rows[older_key]["job"]
    for name in ("source_job_id", "source_check_run_id", "source_started_at", "source_completed_at"):
        if job[name] != older[name]:
            raise _Invalid("copy retention contradicts the originating resource")
    return result


def _raw_membership(context, *, completions=False, counts=True):
    traversals = [t for t in context.selected_traversals() if t["purpose"] == "jobs"]
    raw = []
    for traversal in traversals:
        if not context.traversal_closed(traversal):
            raise _Unavailable("a required nested job traversal is unclosed")
        for page in traversal["pages"]:
            raw.extend(context.page_rows(page))
    context.observations["opening_raw_resource_rows"] = len(raw)
    supplied = context.proof["source_jobs"]
    context.observations["opening_supplied_source_job_rows"] = len(supplied)
    if len(raw) != len(supplied):
        raise _Unavailable("raw source resources are missing from source_jobs")
    actual = _unique(raw, lambda row: (row["run_id"], row["run_attempt"], _job_key(row)))
    rows = _unique(supplied, lambda row: (row["source_run_id"], row["attempt"], _job_key(row["job"])))
    if set(actual) != set(rows):
        raise _Invalid("source jobs contradict actual attempt or logical job identity")
    for key, row in rows.items():
        for name, value in _raw_job(actual[key]).items():
            if not kernel.json_equal(row["job"][name], value):
                raise _Invalid("source job or check identity contradicts the raw resource")
        candidates = [c for c in context.proof["candidates"] if c["source_run_id"] == row["source_run_id"]]
        if len(candidates) != 1:
            raise _Invalid("a source job does not join exactly one candidate")
        attempts = [a for a in candidates[0]["attempts"] if a["attempt"] == row["attempt"]]
        if len(attempts) != 1 or attempts[0]["layout_id"] != row["layout_id"]:
            raise _Invalid("a source job does not join its actual attempt layout")
    origins = {origin for key in rows if (origin := _origin(rows, key)) is not None}
    if counts:
        kinds = Counter(row["job"]["kind"] for row in supplied)
        for kind in ("copied", "executed", "skipped", "unstarted"):
            context.observations["opening_" + kind + "_rows"] = kinds[kind]
        context.observations["opening_originating_executions"] = len(origins)
    if completions:
        did = context.scope["completion_day_document_id"]
        if did is None:
            raise _Unavailable("completion membership has no selected interval")
        day = context.documents[did].json()
        start, end = _instant(day["start"]), _instant(day["end"])
        mappings = defaultdict(list)
        for mapping in context.proof["attempt_mappings"]:
            mappings[(mapping["source_run_id"], mapping["attempt"])].append(mapping)

        def in_day(time, key):
            if time is None:
                return False
            selected = mappings[key]
            if not selected:
                raise _Unavailable("completion time translation is unavailable")
            offsets = {context.offset(row["time_map_id"]) for row in selected}
            if len(offsets) != 1:
                raise _Unavailable("source completion has ambiguous replay placement")
            return start <= _instant(time) + next(iter(offsets)) < end

        completed_jobs = sum(in_day(rows[key]["job"]["source_completed_at"], key[:2]) for key in origins)
        completed_attempts = {
            (candidate["source_run_id"], attempt["attempt"])
            for candidate in context.proof["candidates"] for attempt in candidate["attempts"]
            if in_day(attempt["completed_at"], (candidate["source_run_id"], attempt["attempt"]))
        }
        context.observations.update(opening_day_originating_jobs=completed_jobs,
                                    opening_day_completed_attempts=len(completed_attempts))
    return rows, origins


def _history_boundary(context):
    boundary = context.proof["history_boundary"]
    if (boundary["basis"] == "unknown" or not context.bound(boundary) or
            any(boundary[key] is None for key in ("source_start", "replay_start", "retained_through"))):
        raise _Unavailable("independent whole-history boundary is unavailable")
    if boundary["source_start"] != context.proof["source_domain"]["history_from"]:
        raise _Invalid("history boundary contradicts the declared source domain")
    b0 = min(_instant(row["start"]) for row in context.population["creation_ranges"])
    if _instant(boundary["replay_start"]) != b0:
        raise _Invalid("history boundary contradicts B0")
    if _instant(boundary["retained_through"]) < _instant(context.proof["source_domain"]["capture_at"]):
        raise _Unavailable("retained history does not reach source capture")
    histories = [context.sources[did] for did in context.scope["source_document_ids"]
                 if context.descriptors[did]["role"] in ("repository_history", "bootstrap") and did in context.sources]
    if not histories:
        raise _Unavailable("repository history has no independent retained source")
    history = histories[0]
    repository = history.get("repository", {})
    if repository.get("id") != context.proof["repository_id"] or repository.get("name") != context.proof["repository_name"]:
        raise _Invalid("repository history identity contradicts the population")
    universe = history.get("controlled_universe")
    if (not universe or universe.get("basis") == "receipt_roster_only" or
            not universe.get("event_tape") or universe.get("from") is None or universe.get("through") is None):
        raise _Unavailable("retained source does not establish history continuity")
    if (_instant(universe["from"]) > _instant(boundary["source_start"]) or
            _instant(universe["through"]) < _instant(boundary["retained_through"])):
        raise _Unavailable("source history has an uncovered interval")
    if boundary["basis"] == "repository_creation" and repository.get("created_at") != boundary["source_start"]:
        raise _Unavailable("source does not prove repository creation")


def _layout_predicate(context):
    if not context.scope["layout_ids"]:
        raise _Unavailable("selected raw layouts are unavailable")
    selected = []
    for lid in context.scope["layout_ids"]:
        if lid not in context.layouts:
            raise _Unavailable("a required raw layout is unavailable")
        selected.append(context.layouts[lid])
    workflow_sources = [value for value in context.sources.values()
                        if isinstance(value, dict) and "job_dimensions" in value and "jobs" in value]
    if len(workflow_sources) != 1:
        raise _Unavailable("complete pinned workflow dimensions are unavailable")
    workflow = workflow_sources[0]
    dimensions = workflow["job_dimensions"]
    if workflow.get("finite_materialization") is None or not all(
            isinstance(values, list) for values in dimensions.values()):
        raise _Unavailable("workflow materialization has no finite source bound")
    basis = {layout["count_basis"] for layout in selected}
    if len(basis) != 1:
        raise _Invalid("selected layout count bases conflict")
    basis = basis.pop()
    expected_slots = {
        (job["job_key"].encode("utf-8"), kernel.canonical_json(dict(zip(dimensions, assignment))), job["ordinal"])
        for job in workflow["jobs"]
        for assignment in itertools.product(*dimensions.values())
    }
    for layout in selected:
        if (layout["workload_revision"] != workflow["revision"] or
                layout["workflow_path"] != workflow["workflow_path"] or layout["event_name"] != workflow["event_name"]):
            raise _Invalid("layout workflow, event or revision contradicts its source")
        slots = {_job_key(job) for job in layout["jobs"]}
        if len(slots) != len(layout["jobs"]):
            raise _Invalid("duplicate logical job slot")
        if slots != expected_slots:
            raise _Unavailable("raw layout does not contain the complete sourced slot set")
        if not all(context.bound(job) for job in layout["jobs"]):
            raise _Unavailable("raw materialization has unproved fields")
    context.observations["opening_layout_count_basis"] = basis
    if basis == "exact":
        if any(job["materialization"] != "created" for layout in selected for job in layout["jobs"]):
            raise _Invalid("an exact layout contains potential slots")
        context.observations["opening_layout_raw_slots"] = len(expected_slots)
    else:
        bounds = [value for value in context.sources.values()
                  if isinstance(value, dict) and "literal_job_keys" in value]
        if len(bounds) != 1:
            raise _Unavailable("upper-bound layout has no independently retained finite dimensions")
        bound = bounds[0]
        if (bound["literal_job_keys"] != [job["job_key"] for job in workflow["jobs"]] or
                bound["allowed_os"] != dimensions.get("os") or
                bound["allowed_variant"] != dimensions.get("variant")):
            raise _Invalid("finite input bound contradicts pinned workflow dimensions")
        maximum = len(bound["literal_job_keys"]) * len(bound["allowed_os"]) * len(bound["allowed_variant"])
        if bound["maximum_raw_slots"] != maximum:
            raise _Invalid("declared finite maximum contradicts expanded input dimensions")
        context.observations.update(opening_layout_finite_maximum=maximum,
                                    opening_observed_execution_credit=False)


def _dependency_closure(context):
    reruns = [row for row in context.proof["attempt_mappings"] if row["attempt"] == 2]
    if not reruns:
        raise _Unavailable("actual rerun mapping is unavailable")
    mapping = reruns[0]
    if not context.bound(mapping):
        raise _Unavailable("actual rerun action or failed set is unproved")
    layout = context.layouts.get(mapping["layout_id"])
    if layout is None:
        raise _Unavailable("rerun layout is unavailable")
    keys = {_job_key(job) for job in layout["jobs"]}
    edges, names = defaultdict(set), {}
    for job in layout["jobs"]:
        names[_job_key(job)] = job["job_key"]
    for edge in layout["dependencies"]:
        if not context.bound(edge):
            raise _Unavailable("dependency edge has no retained source proof")
        before, after = _job_key(edge["prerequisite"]), _job_key(edge["dependent"])
        if before not in keys or after not in keys:
            raise _Invalid("dependency edge names a nonexistent job")
        edges[before].add(after)
    visited, active = set(), set()

    def visit(key):
        if key in active:
            raise _Invalid("workflow dependency graph has a cycle")
        if key in visited:
            return
        active.add(key)
        for child in edges[key]:
            visit(child)
        active.remove(key)
        visited.add(key)

    for key in keys:
        visit(key)
    failed = {_job_key(job) for job in mapping["failed_jobs"]}
    if not failed <= keys:
        raise _Invalid("failed set names a nonexistent job")
    closure, pending = set(failed), list(failed)
    while pending:
        for child in edges[pending.pop()]:
            if child not in closure:
                closure.add(child)
                pending.append(child)
    context.observations.update(
        opening_failed_job_keys=sorted({names[key] for key in failed}, key=lambda x: x.encode("utf-8")),
        opening_execution_closure=sorted({names[key] for key in closure}, key=lambda x: x.encode("utf-8")),
        opening_dependency_edges=[list(pair) for pair in sorted(
            {(names[before], names[after]) for before in keys for after in edges[before]},
            key=lambda pair: (pair[0].encode("utf-8"), pair[1].encode("utf-8")))],
        opening_second_attempt_raw_rows=len(layout["jobs"]),
    )


def _copy_population(context):
    ready = context.source("ready_arrivals_document_id")
    workload = context.source("workload_document_id")
    ready_rows = _unique(ready["copies"], lambda row: row["copy_identity"])
    work_rows = _unique(workload["copies"], lambda row: row["copy_identity"])
    copies, offsets = [], []
    for identity in sorted(ready_rows, key=lambda value: value.encode("utf-8")):
        source = ready_rows[identity]
        target = work_rows.get(identity)
        if target is None:
            raise _Unavailable("ready arrival has no independent workload copy")
        for name in ("source_pr_identity", "final_head", "source_ready_at", "replay_ready_at",
                     "seed_revision", "seed_index", "source_id", "source_event_id"):
            if source.get(name) is None or target.get(name) is None:
                raise _Unavailable("copy source, seed or ready-time evidence is unavailable")
            if source[name] != target[name]:
                raise _Invalid("ready arrival and workload copy associations conflict")
        if source["seed_revision"] != ready["seed_revision"]:
            raise _Invalid("copy seed revision contradicts the frozen ready population")
        copies.append(identity)
        offset = (_instant(target["replay_ready_at"]) - _instant(source["source_ready_at"])) * 10**9
        if offset.denominator != 1 or not -(2**63) <= offset < 2**63:
            raise _Invalid("copy offset exceeds integer INT64 nanoseconds")
        offsets.append(str(offset.numerator))
    if set(work_rows) != set(ready_rows):
        raise _Invalid("workload copies contradict the frozen ready population")
    context.observations.update(source_population_count=len(copies), opening_sourced_copies=len(copies))
    substitution = context.sources.get("substitution")
    if substitution is not None:
        context.observations["opening_unsupported_baseline_product"] = (
            substitution["baseline_runs"] * substitution["multiplier"])
    witnesses = [row for mapping in context.proof["event_mappings"] for row in mapping["copies"]]
    witness_rows = _unique(witnesses, lambda row: row["copy_identity"])
    if set(witness_rows) - set(copies):
        raise _Invalid("copy witness names an independently nonexistent copy")
    if set(witness_rows) != set(copies):
        raise _Unavailable("independent ready/workload copies lack comparison witnesses")
    for identity, expected in zip(copies, offsets):
        witness = witness_rows[identity]
        if not context.bound(witness):
            raise _Unavailable("copy witness lacks retained field bindings")
        if context.offset(witness["time_map_id"]) * 10**9 != int(expected):
            raise _Invalid("copy witness time map contradicts ready/workload placement")
        for name in ("source_pr_identity", "final_head", "source_ready_at", "replay_ready_at"):
            if witness[name] != ready_rows[identity][name]:
                raise _Invalid("copy witness contradicts independent source")
    context.observations.update(opening_copy_identities=copies, opening_copy_offsets_ns=offsets)


def _cron_values(field, low, high):
    result = set()
    for component in field.split(","):
        span, separator, step = component.partition("/")
        step = int(step) if separator else 1
        if step < 1:
            raise _Invalid("cron step must be positive")
        if span == "*":
            start, end = low, high
        elif "-" in span:
            start, end = map(int, span.split("-"))
        else:
            start = end = int(span)
        if not low <= start <= end <= high:
            raise _Invalid("cron field exceeds its calendar domain")
        result.update(range(start, end + 1, step))
    return result


def _calendar_firings(calendar):
    crons = calendar["utc_cron"]
    if len(crons) != len(set(crons)):
        raise _Invalid("duplicate pinned cron expression")
    interval = calendar["source_calendar_day"]
    start, end = _instant(interval["start"]), _instant(interval["end"])
    firings = []
    for cron in crons:
        fields = cron.split()
        if len(fields) != 5:
            raise _Invalid("cron must have five fields")
        minute, hour, dom, month, dow = fields
        sets = [_cron_values(field, lo, hi) for field, lo, hi in zip(
            fields, (0, 0, 1, 1, 0), (59, 23, 31, 12, 7))]
        for whole in range(_ceil(start.numerator, start.denominator * 60) * 60,
                           _ceil(end.numerator, end.denominator), 60):
            time = _EPOCH + timedelta(seconds=whole)
            weekday = (time.weekday() + 1) % 7
            day_match, week_match = time.day in sets[2], weekday in sets[4] or weekday == 0 and 7 in sets[4]
            day_ok = ((day_match or week_match) if dom != "*" and dow != "*" else
                      day_match and week_match)
            if time.minute in sets[0] and time.hour in sets[1] and time.month in sets[3] and day_ok:
                firings.append((cron, whole))
    return firings


def _unfinished(context):
    state = context.sources.get("state")
    if state is None or not state.get("original_work_unfinished"):
        raise _Unavailable("original unfinished state is unavailable")
    rows = _unique(context.proof["unfinished_items"], lambda row: row["item_id"])
    if set(rows) != set(context.items):
        raise _Unavailable("an original unfinished item is unbound")
    for iid, item in context.items.items():
        row = rows[iid]
        projection = _item_projection(item)
        digest = kernel.canonical_digest(projection)
        if row["item_projection_digest"] is None:
            raise _Unavailable("original unfinished item checksum is unavailable")
        if (row["item_projection_digest"] != digest or state["item_projection_digest"] != digest or
                not kernel.json_equal(state["original_item_projection"], projection)):
            raise _Invalid("unfinished item projection contradicts the original request")
        if row["unfinished_at"] != state["unfinished_at"] or row["opening_required_from"] != state["opening_required_from"]:
            raise _Invalid("unfinished boundary contradicts retained state")
        if not context.bound(row):
            raise _Unavailable("unfinished work has no independent retained state")
        context.observations.update(opening_full_original_item_preserved=True,
                                    opening_historical_page_credit=0,
                                    opening_prior_baseline_pages=state["prior_baseline_pages_read"])
        if item.get("inventory") is not None:
            context.observations["opening_selector_day"] = item["inventory"]["day"]
        elif item.get("window") is not None:
            window = item["window"]
            context.observations.update(opening_original_selector=window["selector"],
                                        opening_merge_count=window["merge_count"])
            if window["start"] is not None and _instant(window["start"]) < _instant(context.population["simulation_from"]):
                context.unavailable([iid])


def _arithmetic(context, raw_counts):
    documents = [doc for doc in context.inputs.with_role("operation_input")
                 if doc.schema_uri == _BASE + "operation-input.schema.json#/$defs/FamilyArithmetic"]
    if len(documents) != 1:
        raise _Invalid("one closed arithmetic adapter is required")
    value = documents[0].json()
    if value["raw_rows_per_connection"] != raw_counts or value["owner_item_id"] not in context.items:
        raise _Invalid("arithmetic adapter contradicts independently retained connection rows")
    template = context.sources.get("template")
    if template is None or template.get("model_prices") is None:
        raise _Unavailable("controlled arithmetic price source is unavailable")
    prices = template["model_prices"]
    if (value["page_size"] != template["page_size"] or
            value["primary_units_per_request"] != prices["primary_core_per_rest_request"] or
            value["graphql_points_per_request"] != prices["graphql_points"]):
        raise _Invalid("arithmetic adapter contradicts the retained template price or page size")
    count = sum(_waves(value["raw_rows_per_connection"], value["page_size"], value["batch_size"]).values())
    graphql = value["transport"] == "graphql"
    points = value["graphql_points_per_request"]
    reasons = list(context.reasons)
    if graphql and points is None:
        reasons.append(("cost_unknown", value["owner_item_id"]))
    observations = dict(context.observations)
    observations.update(demand_core_requests=0 if graphql else count,
                        primary_core=0 if graphql else count * value["primary_units_per_request"],
                        graphql_requests=count if graphql else 0,
                        graphql_points=(None if points is None else count * points) if graphql else 0)
    return kernel.Result("incomplete" if reasons else "accept", reasons, observations=observations)


def _physical_requests(traversals):
    identities = set()
    for traversal in traversals:
        for page in traversal["pages"]:
            for request in page["request_ids"]:
                identities.add((request["run_id"], request["run_attempt"], request["request"]))
    return len(identities)


def _opening_predicate(context):
    predicate = context.scope["predicate"]
    proof, observations = context.proof, context.observations
    candidates = _unique(proof["candidates"], lambda c: c["source_run_id"])
    if predicate in ("OP02", "OP03"):
        observations["source_population_count"] = len(candidates)
        _history_boundary(context)
    elif predicate == "OP04":
        selected = context.selected_traversals()
        if not all(context.traversal_closed(traversal) for traversal in selected):
            raise _Unavailable("complete older-run attempt and raw job pages are required")
        attempt_pages = sum(len(t["pages"]) for t in selected if t["purpose"] == "attempts")
        _raw_membership(context, completions=True, counts=False)
        observations.update(opening_attempt_pages=attempt_pages, source_population_count=len(candidates))
        if len(candidates) == 1:
            observations["opening_source_run_id"] = next(iter(candidates))
    elif predicate == "OP05":
        selected = context.selected_traversals()
        if not all(context.traversal_closed(traversal) for traversal in selected):
            raise _Unavailable("discovery bisection leaves an unclosed range")
        parents = [t for t in selected if t["split_children"]]
        children = [t for t in selected if t["parent_traversal_id"] is not None and not t["split_children"]]
        rows = [row for t in children for page in t["pages"] for row in context.page_rows(page)]
        observations.update(opening_parent_probe_requests=_physical_requests(parents),
                            opening_child_requests=_physical_requests(children),
                            opening_child_wire_occurrences=len(rows),
                            opening_deduplicated_candidates=len({row["id"] for row in rows}))
        if len(parents) == 1:
            mapping = context.ranges[parents[0]["scope"]["range_id"]]
            source = mapping["source"]
            midpoint = Fraction((_instant(source["start"]) + _instant(source["end"])) // 2)
            observations["opening_split_midpoint"] = _utc(midpoint + context.offset(mapping["time_map_id"]))
        return _arithmetic(context, [page["row_count"] for t in selected for page in t["pages"]])
    elif predicate in ("OP06", "OP11", "traversal_scope"):
        if not all(context.traversal_closed(t) for t in context.selected_traversals()):
            raise _Unavailable("a required source traversal is capped, missing or inaccessible")
    elif predicate == "OP07":
        selected = context.selected_traversals()
        if not all(context.traversal_closed(t) for t in selected):
            raise _Unavailable("required terminal-page evidence is unavailable")
        arithmetic_id = context.scope["arithmetic_scope_document_id"]
        if arithmetic_id is None:
            if context.inputs.operation == "family_arithmetic":
                empty = context.sources.get("empty")
                if empty is None or not empty["pages"] or not empty["query"]["empty_first_page_required"]:
                    raise _Unavailable("empty connection lacks its required retained first page")
                if any(page["status"] != 200 for page in empty["pages"]) or empty["pages"][-1]["next"] is not None:
                    raise _Unavailable("empty connection has no successful terminal page")
                return _arithmetic(context, [len(page["rows"]) for page in empty["pages"]])
        else:
            scope = context.documents[arithmetic_id].json()
            traversals = [context.traversals[tid] for tid in scope["traversal_ids"]]
            if not set(scope["traversal_ids"]) <= set(context.scope["traversal_ids"]):
                raise _Invalid("arithmetic traversal lies outside the selected source scope")
            terminal = sum(len(context.page_rows(t["pages"][-1])) for t in traversals)
            count = _physical_requests(traversals)
            query = context.source("query_profile_document_id")
            families = [f for slot in _SLOTS for f in query[slot] if f["family_id"] == scope["family_id"]]
            if len(families) != 1 or any(t["family_id"] != scope["family_id"] for t in traversals):
                raise _Invalid("retained-page arithmetic family contradicts its source")
            observations.update(opening_retained_physical_pages=count, opening_terminal_rows=terminal)
            return _priced(families, {scope["family_id"]: {1: count}}, set(),
                           next(iter(context.items)), observations, context.reasons)
    elif predicate == "OP08":
        selected = context.selected_traversals()
        if not all(context.traversal_closed(t) for t in selected):
            raise _Unavailable("raw wire membership has an unclosed root")
        selected.sort(key=lambda t: (_instant(context.ranges[t["scope"]["range_id"]]["replay"]["start"]),
                                     _instant(context.ranges[t["scope"]["range_id"]]["replay"]["end"]),
                                     context.ranges[t["scope"]["range_id"]]["replay"]["bounds"].encode("utf-8")))
        rows = [[row for page in traversal["pages"] for row in context.page_rows(page)] for traversal in selected]
        observations.update(opening_root_row_counts=[len(group) for group in rows],
                            opening_wire_occurrences=sum(map(len, rows)),
                            opening_deduplicated_candidates=len({row["id"] for group in rows for row in group}))
        return _arithmetic(context, [len(group) for group in rows])
    elif predicate == "OP09":
        coverage = []
        for iid, item in context.items.items():
            capture = _instant(item["inventory"]["day"]["end"]) + 86400
            covered = (min(_instant(context.population["covered_through"]),
                           _instant(proof["replay_domain"]["covered_through"])) >= capture)
            mapped = sorted((_instant(row["replay"]["start"]), _instant(row["replay"]["end"]))
                            for row in proof["range_mappings"] if row["time_map_id"] in context.maps)
            through = min(_instant(row["start"]) for row in context.population["creation_ranges"])
            for start, end in mapped:
                if start <= through:
                    through = max(through, end)
            covered = covered and through >= capture
            coverage.append({"item_id": iid, "capture_at": _utc(capture), "source_covered": covered})
            if not covered:
                context.unavailable([iid])
        observations["opening_item_capture_coverage"] = coverage
    elif predicate == "OP10":
        observations["source_population_count"] = len(candidates)
        if len(candidates) == 1:
            rid = next(iter(candidates))
            observations["opening_source_run_id"] = rid
            opening = [row for row in context.population["opening_runs"] if row["source_run_id"] == rid]
            observations["opening_tombstone"] = any(row["tombstone"] for row in opening)
        if any(row["availability"] != "available" and row["irrelevance"] is None for row in candidates.values()):
            raise _Unavailable("deleted or inaccessible candidate lacks independent irrelevance")
    elif predicate in ("OP12", "OP13"):
        _raw_membership(context, completions=context.scope["completion_day_document_id"] is not None)
    elif predicate == "OP14":
        _layout_predicate(context)
    elif predicate == "OP15":
        _layout_predicate(context)
    elif predicate == "OP16":
        if not all(context.bound(row) for row in proof["attempt_mappings"] if row["attempt"] > 1):
            raise _Unavailable("actual rerun policy or failed set has no source binding")
        rows, origins = _raw_membership(context)
        second = [row for row in rows.values() if row["attempt"] == 2]
        observations.update(opening_second_attempt_raw_rows=len(second),
                            opening_second_attempt_executions=sum(row["job"]["kind"] == "executed" for row in second),
                            opening_originating_executions=len(origins))
    elif predicate == "OP17":
        _dependency_closure(context)
    elif predicate == "OP18":
        chain = context.sources.get("chain")
        if chain is None:
            if context.reasons:
                return context.result()
            _raw_membership(context)
        else:
            raw = chain["resource_observations"]
            rows = _unique(raw, lambda row: (row["actual_attempt"], _job_key(row["job"])))
            latest = max(rows, key=lambda key: (key[0], key[1]))
            path, key = [], latest
            while True:
                row = rows.get(key)
                if row is None:
                    raise _Unavailable("copied resource origin is unavailable")
                path.append(key[0])
                if row["kind"] != "copied":
                    if row["kind"] != "executed" or row["origin"] is not None:
                        raise _Invalid("copy chain does not terminate at one execution")
                    break
                origin = row["origin"]
                if origin is None:
                    raise _Unavailable("copied resource origin is unproved")
                if origin["attempt"] >= key[0]:
                    raise _Invalid("copied resource does not point to an earlier attempt")
                older_key = (origin["attempt"], _job_key(origin))
                older = rows.get(older_key)
                if older is None:
                    raise _Unavailable("copied resource origin is missing")
                if any(row[name] != older[name] for name in ("job_id", "check_run_id", "started_at", "completed_at")):
                    raise _Invalid("copied resource identity or execution timestamps conflict")
                key = older_key
            observations.update(opening_origin_attempt_chain=path, opening_originating_executions=1,
                                opening_raw_resource_rows=len(raw))
            return _arithmetic(context, [1 for _ in raw])
    elif predicate == "OP19":
        _copy_population(context)
    elif predicate == "OP20":
        calendar = context.sources.get("calendar")
        if calendar is None:
            raise _Unavailable("pinned calendar source is unavailable")
        firings = _calendar_firings(calendar)
        retained = {(row["cron"], _instant(row["instant"])) for row in calendar["firings"]}
        if set(firings) != retained:
            raise _Invalid("retained calendar firings contradict independent cron expansion")
        multiplicities = Counter(instant for _, instant in firings)
        manual = _unique(calendar["independent_manual_events"],
                         lambda row: (row["source_id"], row["source_event_id"]))
        observations.update(opening_arrival_copy_multiplier_applied=False,
                            opening_calendar_firings=len(firings),
                            opening_independent_recorded_events=len(manual),
                            opening_simultaneous_firings=sum(n for n in multiplicities.values() if n > 1),
                            source_population_count=len(firings) + len(manual))
    elif predicate == "OP21":
        if "chain_event" in context.sources:
            chain = context.sources["chain_event"]
            parents = _unique(chain["parent_copy_completions"], lambda row: row["copy_identity"])
            if any(row["completed_at"] is None for row in parents.values()):
                raise _Unavailable("workflow-chain parent completion is unavailable")
            rule = chain["workflow_chain_rule"]
            if rule["on"] != "workflow_run.completed" or rule["children_per_parent_completion"] != 1:
                raise _Invalid("workflow-chain rule contradicts once-per-parent derivation")
            observations.update(opening_parent_completions=len(parents), opening_derived_children=len(parents),
                                source_population_count=len(parents))
        elif "queue" in context.sources:
            queue = context.sources["queue"]
            rule = queue["queue_event_rule"]
            events = sum(rule["events_per_transition"] for row in queue["state_transitions"]
                         if row["from"] + "->" + row["to"] == rule["emit_on_transition"])
            observations.update(opening_baseline_queue_count_used=False,
                                opening_simulator_queue_events=events, source_population_count=events)
        else:
            raise _Unavailable("parent or simulator event source is unavailable")
    elif predicate == "OP22":
        carry = context.sources.get("carry")
        if carry is None or carry["finite_bound"] is None:
            raise _Unavailable("carry population has no finite sourced slot bound")
        bound = carry["finite_bound"]
        slots = sorted(set(bound["allowed_slots"]), key=lambda value: value.encode("utf-8"))
        if len(slots) != len(bound["allowed_slots"]) or bound["maximum_slots"] != len(slots):
            raise _Invalid("finite carry bound contradicts literal allowed slots")
        placements = _unique(carry["placements"], lambda row: row["slot"])
        if set(placements) - set(slots):
            raise _Invalid("carry placement names an independently nonexistent slot")
        if set(placements) != set(slots) or any(row["created_at"] is None for row in placements.values()):
            raise _Unavailable("finite carry slot placement is unavailable")
        if any(_instant(row["created_at"]) >= _instant(carry["simulation_from"]) for row in placements.values()):
            raise _Invalid("opening carry placement is not pre-simulation")
        observations.update(opening_carry_slots=slots, opening_carry_finite_count=len(slots),
                            opening_carry_placements=[{"slot": slot, "created_at": placements[slot]["created_at"]}
                                                      for slot in slots], source_population_count=len(slots))
    elif predicate == "OP23":
        for map_id in context.maps:
            context.offset(map_id)
        for row in proof["range_mappings"]:
            offset = context.offset(row["time_map_id"])
            for endpoint in ("start", "end"):
                if row["source"][endpoint] is None:
                    raise _Unavailable("source range endpoint is unknown")
                if _instant(row["source"][endpoint]) + offset != _instant(row["replay"][endpoint]):
                    raise _Invalid("mapped range contradicts the source time translation")
    elif predicate == "OP24":
        _unfinished(context)
    elif predicate not in ("OP01", "retained_bytes", "population_projection"):
        raise _Invalid("unsupported opening predicate")
    return context.result()


def _is_opening(inputs):
    return any(document.role == "operation_input" and document.schema_uri == _SCOPE
               for document in inputs.documents)


@kernel.register("population_binding", "opening-predicate", selector=_is_opening)
@kernel.register("family_arithmetic", "opening-predicate", selector=_is_opening)
def opening_predicate(inputs, component):
    """Execute the explicitly selected opening predicate for each reader."""
    observations = {"r5_credit": False}
    context = None
    try:
        if any(not check.valid for check in inputs.schema_checks()):
            raise _Invalid("a schema-bound opening input has invalid structure")
        scopes = [doc for doc in inputs.with_role("operation_input") if doc.schema_uri == _SCOPE]
        if len(scopes) != 1:
            raise _Invalid("one opening predicate scope is required")
        scope = scopes[0].json()
        if scope["predicate"] == "own_token_artifact_provenance":
            documents = _unique(inputs.documents, lambda document: document.document_id)
            for field in ("source_document_ids", "traversal_ids", "layout_ids", "item_ids"):
                _ordered(scope[field], lambda identity: identity.encode("utf-8"))
            for did in scope["source_document_ids"]:
                documents[did]
            items = [documents[iid].json() for iid in scope["item_ids"]]
            qualification_id = scope["qualification_context_document_id"]
            if qualification_id is not None:
                document = documents[qualification_id]
                if (document.role != "operation_input" or
                        document.schema_uri != _BASE + "opening-proof.schema.json#/$defs/ProvenanceQualification"):
                    raise _Invalid("the qualification context has an incompatible schema or role")
                qualification = document.json()
                run, member = qualification["producer_run"], qualification["inventory_member"]
                if run is not None and member is not None and any(
                        run[field] != member["payload"][field] for field in ("run_id", "run_attempt")):
                    raise _Invalid("the inventory member contradicts the supplied producer run")
                for item in items:
                    if (item.get("inventory") is not None and
                            item["inventory"]["repository_id"] != qualification["repository_id"]):
                        raise _Invalid("the inventory item contradicts the qualification repository")
            # Matching derived identities and fixture bytes cannot establish
            # actual own-token authority. Null or absent authority stays unknown.
            return kernel.Result("incomplete", [("source_coverage", iid) for iid in scope["item_ids"]],
                                 observations=observations)
        context = _Proof(inputs, scope)
        context.retained()
        context.projection()
        context.check_bindings()
        return _opening_predicate(context)
    except _Unavailable:
        if context is None:
            raise
        context.unavailable()
        return context.result()
    except (_Invalid, kernel.JSONDefect, kernel.PointerError, kernel.MemberError, KeyError):
        return kernel.Result("reject", [("demand_invalid", None)], observations=observations)


@kernel.self_test("opening.k08-wire-overlap-and-paid-cap")
def _test_discovery():
    family = {"family_id": "family-1", "transport": "rest",
              "count_rule": {"kind": "creation_ranges", "slice_seconds": 86400,
                             "page_size": 1, "result_limit": 1000},
              "prices": [{"width": 1, "charge_class": "charged_rest", "rate_resource": "core",
                          "charged_units": 2, "graphql_cost": None, "charge_upper_bound": None,
                          "charge_basis": "controlled arithmetic"}]}
    population = {"repository_id": "1", "covered_through": "2026-02-05T00:00:00Z",
                  "creation_ranges": [{"start": "2026-02-01T00:00:00Z", "end": "2026-02-03T00:00:00Z",
                                       "bounds": "closed"}]}
    item = {"item_id": "item-1", "inventory": {"repository_id": "1",
            "day": {"start": "2026-02-01T00:00:00Z", "end": "2026-02-02T00:00:00Z"}}}
    result = price_creation_ranges(population, item, [{"run_id": "9007199254740993",
                                    "created_at": "2026-02-02T00:00:00Z"}], family)
    if result.outcome != "accept" or result.observations["opening_root_row_counts"] != [1, 1] or result.observations["primary_core"] != 4:
        raise AssertionError(result)
    population["creation_ranges"] = [{"start": "2026-02-02T00:00:00Z", "end": "2026-02-02T00:00:01Z",
                                      "bounds": "closed"}]
    family["count_rule"]["result_limit"] = 1
    result = price_creation_ranges(population, item, [{"run_id": str(n), "created_at": "2026-02-02T00:00:00.5Z"}
                                                    for n in (1, 2)], family)
    if result.outcome != "incomplete" or result.observations["demand_core_requests"] != 1:
        raise AssertionError(result)


@kernel.self_test("opening.k11-widths-and-scalar-retry-probes")
def _test_prices():
    price = {"width": 1, "rate_resource": "graphql", "charge_class": "charged_graphql",
             "graphql_cost": 2, "charged_units": 2, "charge_upper_bound": None, "charge_basis": "same query"}
    base = {"family_id": "family-1", "transport": "graphql", "roots": "job_roots",
            "count_rule": {"kind": "page_waves", "page_size": 100, "batch_size": 100},
            "prices": [price, dict(price, width=100, graphql_cost=10, charged_units=10)]}
    retry = dict(base, family_id="family-2", roots=None,
                 count_rule={"kind": "extra_reads", "caused_by": "family-1", "max_extra_per_base": 3})
    probe = {"family_id": "family-3", "transport": "rest", "roots": None,
             "count_rule": {"kind": "per_attempt_reads", "caused_by": "family-1", "max_per_attempt": 2},
             "prices": [dict(price, rate_resource="core", charge_class="charged_rest", charged_units=3)]}
    plan = {"discovery": [], "frontier": [], "jobs": [base], "supplemental": [], "recovery": [retry, probe]}
    result = price_query_plan(plan, {"family-1": [1] * 100 + [201]}, owner_item_id="item-1")
    if (result.outcome != "accept" or result.observations["graphql_requests"] != 16 or
            result.observations["graphql_points"] != 64 or result.observations["demand_core_requests"] != 32 or
            result.observations["primary_core"] != 96):
        raise AssertionError(result)


@kernel.self_test("opening.k12-raw-layouts-and-copied-origins")
def _test_raw_layouts():
    jobs = [{"suite_slot": "suite", "kind": kind} for kind in ("executed", "copied", "skipped", "unstarted")]
    population = {"repository_id": "9", "layouts": [{"layout_id": "first", "jobs": jobs}]}
    runs = [{"run_id": "9007199254740993", "attempts": [{"attempt": 1, "layout_id": "first"}]}]
    result = job_connection_rows(population, runs, {"connection_unit": "run"})
    if result != [(["run", "9", "9007199254740993"], 4)]:
        raise AssertionError(result)
    key = {"job_key": "a", "matrix": {"x": None}, "ordinal": 0}
    original = dict(key, kind="executed", origin=None, source_job_id="10", source_check_run_id="20",
                    source_started_at=None, source_completed_at="2026-01-01T00:00:00Z")
    copied = dict(original, kind="copied", origin=dict(key, attempt=1))
    rows = {("1", attempt, _job_key(key)): {"source_run_id": "1", "attempt": attempt, "job": job}
            for attempt, job in ((1, original), (2, copied))}
    if _origin(rows, ("1", 2, _job_key(key))) != ("1", 1, _job_key(key)):
        raise AssertionError("copied row became a new originating execution")
