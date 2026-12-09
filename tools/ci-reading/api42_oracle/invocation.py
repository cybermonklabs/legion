"""Offline invocation reconciliation (invocation-proof-format.md, IP-01--IP-42).

The three public helpers consume native QueryPlan, ObservedCall and Schedule
objects. They do not acquire or qualify evidence. The registered handlers first
resolve the proof's retained bytes, then derive opportunities and reconcile the
physical ledger. Calendar demand, observed traffic and charged units stay
separate. Neither synthetic sources nor this executor grant captured/service
credit. A source key is never decoded from an invocation key or artifact name.
"""

from collections import Counter, defaultdict
from datetime import datetime, timedelta, timezone
from fractions import Fraction
import io
import re
import tarfile
import zipfile

from . import kernel


_PROOF = kernel.SCHEMA_BASE + "invocation-proof.schema.json"
_WIRE = kernel.SCHEMA_BASE + "wire-forms.schema.json#/$defs/"
_SLOTS = ("discovery", "frontier", "jobs", "supplemental", "recovery")
_ATTEMPT = ("repository_id", "workflow_path", "run_id", "run_attempt")
_ROW = ("invocation_key", "release_at", "control_item_id", "count_basis")
_EPOCH = datetime(1970, 1, 1, tzinfo=timezone.utc)
_TIME = re.compile(r"(.*T\d\d:\d\d:\d\d)(\.\d+)?(Z|[+-]\d\d:\d\d)$")
_CRON_LINE = re.compile(r"^\s*-\s*cron:\s*(['\"])(.*?)\1\s*(?:#.*)?$", re.M)


class _Invalid(ValueError):
    def __init__(self, item=None):
        super().__init__("contradictory invocation input")
        self.item = item


def _instant(value):
    """Exact UTC seconds, including every significant fractional digit."""
    match = _TIME.fullmatch(value)
    if match is None or not kernel.is_rfc3339_date_time(value):
        raise _Invalid()
    base, fraction, zone = match.groups()
    parsed = datetime.fromisoformat(base + ("+00:00" if zone == "Z" else zone))
    delta = parsed - _EPOCH
    return Fraction(delta.days * 86400 + delta.seconds) + Fraction(fraction or "0")


def _timestamp(seconds):
    seconds = Fraction(seconds)
    whole = seconds.numerator // seconds.denominator
    fraction = seconds - whole
    base = (_EPOCH + timedelta(seconds=whole)).strftime("%Y-%m-%dT%H:%M:%S")
    digits = []
    numerator, denominator = fraction.numerator, fraction.denominator
    while numerator:
        digit, numerator = divmod(numerator * 10, denominator)
        digits.append(str(digit))
    suffix = "." + "".join(digits) if digits else ""
    return base + suffix + "Z"


def _same_time(left, right):
    return left is not None and right is not None and _instant(left) == _instant(right)


def _source_key(source, invocation_key=None):
    if source is None:
        return ["unknown", invocation_key]
    kind = source["kind"]
    if kind == "cron":
        return [kind, source["cron"], _timestamp(_instant(source["at"]))]
    if kind == "bound_slot":
        return [kind, source["bound_id"], source["slot_id"]]
    return [kind, source["source_id"], source["source_event_id"]]


def _source_id(source):
    return kernel.canonical_json(_source_key(source))


def _attempt_key(value):
    return tuple(value[name] for name in _ATTEMPT)


def _run_key(value):
    return value["run_id"], value["run_attempt"]


def _request_key(value):
    return value["run_id"], value["run_attempt"], value["request"]


def _request_order(value):
    run, attempt, request = _request_key(value)
    job, sequence = request.rsplit("/", 1)
    return int(run), attempt, job.encode("utf-8"), int(sequence)


def _unique(rows, key):
    result = {}
    for row in rows:
        identity = key(row)
        if identity in result:
            raise _Invalid()
        result[identity] = row
    return result


def _slot_consumptions(bound_groups, associations):
    selected = {}
    claimed_attempts = set()
    for association in associations:
        source = association["source"]
        attempt = association["actual_attempt"]
        if attempt is not None:
            identity = _attempt_key(attempt)
            if identity in claimed_attempts:
                raise _Invalid()
            claimed_attempts.add(identity)
        if source is not None and source["kind"] == "bound_slot":
            key = source["bound_id"], source["slot_id"]
            if key in selected:
                raise _Invalid()
            selected[key] = attempt
    consumed = set()
    seen_attempts = set()
    for group in bound_groups:
        for slot in group["slots"]:
            key = group["bound_id"], slot["slot_id"]
            attempt = slot["consumed_by"]
            if attempt != selected.get(key):
                raise _Invalid()
            if attempt is not None:
                identity = _attempt_key(attempt)
                if identity in seen_attempts:
                    raise _Invalid()
                seen_attempts.add(identity)
                consumed.add(key)
    return consumed


def _ordered(rows, key):
    keys = [key(row) for row in rows]
    if keys != sorted(keys):
        raise _Invalid()


_MONTHS = {name: index for index, name in enumerate(
    ("JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"), 1)}
_DAYS = {name: index for index, name in enumerate(("SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"))}


def _cron_field(text, low, high, names=None):
    names = names or {}

    def number(token):
        value = names[token.upper()] if token.upper() in names else int(token)
        if not low <= value <= high:
            raise _Invalid()
        return value

    values = set()
    try:
        for term in text.split(","):
            pieces = term.split("/")
            if len(pieces) > 2:
                raise _Invalid()
            span = pieces[0]
            step = int(pieces[1]) if len(pieces) == 2 else 1
            if step < 1:
                raise _Invalid()
            if span == "*":
                first, last = low, high
            elif "-" in span:
                ends = span.split("-")
                if len(ends) != 2:
                    raise _Invalid()
                first, last = map(number, ends)
            else:
                first = number(span)
                last = high if len(pieces) == 2 else first
            if first > last:
                raise _Invalid()
            values.update(range(first, last + 1, step))
    except (ValueError, KeyError) as exc:
        raise _Invalid() from exc
    return values


def _cron_times(expression, week):
    fields = expression.split(" ")
    if len(fields) != 5 or any(not field for field in fields):
        raise _Invalid()
    minute, hour, dom, month, dow = fields
    minutes = sorted(_cron_field(minute, 0, 59))
    hours = sorted(_cron_field(hour, 0, 23))
    month_days = _cron_field(dom, 1, 31)
    months = _cron_field(month, 1, 12, _MONTHS)
    week_days = {value % 7 for value in _cron_field(dow, 0, 7, _DAYS)}
    start, end = _instant(week["start"]), _instant(week["end"])
    if start >= end:
        raise _Invalid()
    day = (_EPOCH + timedelta(seconds=int(start))).replace(hour=0, minute=0, second=0, microsecond=0)
    while (day - _EPOCH).days * 86400 < end:
        in_dom = day.day in month_days
        in_dow = (day.weekday() + 1) % 7 in week_days
        day_match = (in_dom and in_dow) if dom.startswith("*") or dow.startswith("*") else (in_dom or in_dow)
        if day.month in months and day_match:
            for h in hours:
                for m in minutes:
                    at = day + timedelta(hours=h, minutes=m)
                    seconds = (at - _EPOCH).days * 86400 + (at - _EPOCH).seconds
                    if start <= seconds < end:
                        yield _timestamp(seconds)
        day += timedelta(days=1)


def source_occurrences(reader_schedule, week):
    """Return canonically ordered (InvocationSource, release_at) pairs.

    Calendar firings use the half-open week. Explicit event rows are retained,
    including declared carry-in. The semantic handler checks their eligibility
    and independently derives their release from the request roster.
    """
    crons = reader_schedule["cron"]
    if len(crons) != len(set(crons)):
        raise _Invalid()
    pairs = set()
    result = []
    for cron in crons:
        for at in _cron_times(cron, week):
            result.append(({"kind": "cron", "cron": cron, "at": at}, at))
    for kind, field in (("manual", "manual_runs"), ("seed", "seeds")):
        rows = reader_schedule[field]
        _ordered(rows, lambda row: (row["source_id"].encode(), row["source_event_id"].encode()))
        for row in rows:
            pair = row["source_id"], row["source_event_id"]
            if pair in pairs:
                raise _Invalid()
            pairs.add(pair)
            if _instant(row["release_at"]) >= _instant(week["end"]):
                raise _Invalid()
            source = {"kind": kind, "source_id": pair[0], "source_event_id": pair[1]}
            result.append((source, row["release_at"]))
    return tuple(sorted(result, key=lambda pair: _source_id(pair[0])))


def owners_for_families(query_plan, control_owner, acquisition):
    """Assign each Family exactly one owner. Recovery inherits its base owner."""
    families = {}
    owners = {}
    for slot in _SLOTS:
        for family in query_plan[slot]:
            identity = family["family_id"]
            if identity in families:
                raise _Invalid()
            families[identity] = family
            if slot != "recovery":
                if family["roots"] == "reader_invocations":
                    owners[identity] = dict(control_owner)
                elif acquisition is None:
                    owners[identity] = {"kind": "unowned"}
                else:
                    owners[identity] = {"kind": "inventory", "acquisition": acquisition}
    for family in query_plan["recovery"]:
        base = family["count_rule"]["caused_by"]
        if base not in owners or families[base]["roots"] is None:
            raise _Invalid()
        owners[family["family_id"]] = dict(owners[base])
    return owners


def _unknown_call(call):
    owner = call["owner"]
    if owner["kind"] == "control":
        if (owner["invocation_key"] is None) != (owner["control_item_id"] is None):
            raise _Invalid()
    budget = call["budget"]
    return (owner["kind"] == "unowned" or call["primary_units"] is None
            or call["at"] is None or call["source"] is None or call["transport"] == "unknown"
            or budget["budget_owner_kind"] == "unknown" or budget["budget_owner_id"] is None
            or budget["rate_resource"] is None)


def _distinct_calls(calls):
    result = {}
    for call in calls:
        identity = _request_key(call["request"])
        if identity in result:
            if not kernel.json_equal(result[identity], call):
                raise _Invalid()
            continue  # An identical retransmitted observation is not another send.
        units = call["primary_units"]
        if units is not None and units != call["primary_units_lower_bound"]:
            raise _Invalid()
        result[identity] = call
    return tuple(result.values())


def _call_totals(calls, unknown):
    core = [call for call in calls if call["budget"]["rate_resource"] == "core"]
    return {
        "observed_core_requests": len(core),
        "primary_core": (sum(call["primary_units"] for call in core)
                         if all(call["primary_units"] is not None for call in core) else None),
        "invocation_paid_core_lower_bound": sum(call["primary_units_lower_bound"] for call in core),
        "unknown_requests": sum(unknown),
        "r5_credit": False,
    }


def account_calls(calls):
    """Account for already-joined ObservedCalls, without claiming source closure."""
    try:
        calls = _distinct_calls(calls)
        unknown = [_unknown_call(call) for call in calls]
    except _Invalid:
        return kernel.Result("reject", [("demand_invalid", None)])
    return kernel.Result("incomplete" if any(unknown) else "accept",
                         [("cost_unknown", None)] if any(unknown) else (),
                         observations=_call_totals(calls, unknown))


class _Evidence:
    """Resolve bytes before selectors. Cache only within this execution."""

    def __init__(self, inputs, proof_document, population_document):
        self.inputs = inputs
        self.proof = proof_document
        self.population = population_document
        self.cache = {}

    def files(self, reference, referrer=None):
        if reference is None:
            return None
        try:
            return self.inputs.resolve_evidence(reference, referrer=referrer)
        except kernel.ResolutionError as exc:
            if exc.code in ("unknown_reference", "member"):
                return None
            raise _Invalid() from exc

    def select(self, source):
        if source is None:
            return None
        key = kernel.canonical_json(source)
        if key in self.cache:
            return self.cache[key]
        files = self.files(source["evidence_ref"], self.proof)
        if files is None:
            return None
        if source["file_index"] >= len(files):
            raise _Invalid()
        raw = files[source["file_index"]].raw
        if raw in (self.proof.raw, self.population.raw):
            raise _Invalid()
        member = source["member"]
        if member is not None:
            kernel.check_member_name(member)
            stream = io.BytesIO(raw)
            try:
                if zipfile.is_zipfile(stream):
                    with zipfile.ZipFile(stream) as archive:
                        entries = [entry for entry in archive.infolist() if entry.filename == member]
                        if len(entries) != 1 or entries[0].is_dir():
                            raise _Invalid()
                        raw = archive.read(entries[0])
                else:
                    stream.seek(0)
                    with tarfile.open(fileobj=stream, mode="r:*") as archive:
                        entries = [entry for entry in archive.getmembers() if entry.name == member]
                        if len(entries) != 1 or not entries[0].isfile():
                            raise _Invalid()
                        raw = archive.extractfile(entries[0]).read()
            except (zipfile.BadZipFile, tarfile.TarError, OSError) as exc:
                raise _Invalid() from exc
        if kernel.sha256_digest(raw) != source["digest"]:
            raise _Invalid()
        origin = source["origin"]
        if origin is not None:
            bound = origin["bound_member"]
            if member is None or bound["payload"]["member"] != member or bound["digest"] != source["digest"]:
                raise _Invalid()
        selector = source["selector"]
        try:
            if selector["kind"] == "lines":
                lines = raw.decode("utf-8").split("\n")
                if lines[-1] == "":
                    lines.pop()
                first, last = selector["first"], selector["last"]
                if not 1 <= first <= last <= len(lines):
                    raise _Invalid()
                value = "\n".join(lines[first - 1:last])
            elif selector["kind"] == "json_pointer":
                value = kernel.resolve_pointer(kernel.strict_loads(raw), selector["pointer"])
            else:
                try:
                    value = kernel.strict_loads(raw)
                except kernel.JSONDefect as exc:
                    if raw.lstrip().startswith((b"{", b"[")):
                        raise _Invalid() from exc
                    value = raw.decode("utf-8")
        except (UnicodeError, kernel.JSONDefect, kernel.PointerError) as exc:
            raise _Invalid() from exc
        self.cache[key] = value
        return value

    def root(self, source):
        if source is None:
            return None
        return self.select({**source, "selector": {"kind": "whole"}})


def _one(inputs, role, schema):
    documents = [document for document in inputs.with_role(role) if document.schema_uri == schema]
    if len(documents) != 1:
        raise _Invalid()
    document = documents[0]
    if document.defect is not None or not inputs.schemas.is_valid(document.json(), schema):
        raise _Invalid()
    return document


def _projection(population):
    return {
        **{name: population[name] for name in ("schema_version", "producer_revision", "repository_id",
                                               "simulation_from", "covered_through")},
        "reader_schedule": {name: population["reader_schedule"][name] for name in
                            ("workflow_path", "source_revision", "cron", "seeds", "manual_runs")},
        "reader_invocations": [{name: row[name] for name in _ROW} for row in population["reader_invocations"]],
    }


def _has_invocation_proof(inputs):
    return any(document.schema_uri == _PROOF for document in inputs.with_role("invocation_proof"))


class _Oracle:
    def __init__(self, inputs):
        self.inputs = inputs
        self.proof_document = _one(inputs, "invocation_proof", _PROOF)
        self.population_document = _one(inputs, "population", _WIRE + "Population")
        self.plan_document = _one(inputs, "query_plan", _WIRE + "QueryPlan")
        self.proof = self.proof_document.json()
        self.population = self.population_document.json()
        self.plan = self.plan_document.json()
        self.subject = self.proof["subject"]
        self.schedule = self.population["reader_schedule"]
        self.rows = self.population["reader_invocations"]
        self.associations = self.proof["associations"]
        self.evidence = _Evidence(inputs, self.proof_document, self.population_document)
        self.reasons = set()
        self.invalid = set()
        self.observations = {"r5_credit": False}
        self.items = {}
        for document in inputs.with_role("reading_demand"):
            if document.schema_uri != _WIRE + "ControlDemandItem":
                continue
            if document.defect is not None or not inputs.schemas.is_valid(document.json(), document.schema_uri):
                raise _Invalid()
            item = document.json()
            if item["item_id"] in self.items:
                raise _Invalid()
            self.items[item["item_id"]] = item
        self.row_by_key = _unique(self.rows, lambda row: row["invocation_key"])
        self.association_by_key = _unique(self.associations, lambda row: row["invocation_key"])
        self.mapping = None
        self.occurrences = {}
        self.source_complete = True
        self.slots = {}

    def unknown(self, item=None, code="cost_unknown", source=False):
        self.reasons.add((code, item))
        if source:
            self.source_complete = False

    def bad(self, item=None):
        self.invalid.add(("demand_invalid", item))

    def bind(self):
        p, proof, subject = self.population, self.proof, self.subject
        if kernel.canonical_digest({key: value for key, value in p.items() if key != "source_digest"}) != p["source_digest"]:
            raise _Invalid()
        if kernel.canonical_digest(_projection(p)) != proof["population_projection_digest"]:
            raise _Invalid()
        for name in ("producer_revision", "repository_id", "simulation_from", "covered_through"):
            expected = proof[name] if name == "producer_revision" else subject[name]
            if p[name] != expected:
                raise _Invalid()
        if self.schedule["workflow_path"] != subject["workflow_path"] or self.schedule["source_revision"] != subject["source_revision"]:
            raise _Invalid()
        for row in [self.schedule, *self.rows]:
            files = self.evidence.files(row["evidence_ref"])
            if files is None:
                self.unknown(row.get("control_item_id"))
            elif not any(file.raw == self.proof_document.raw for file in files):
                raise _Invalid()
        if kernel.canonical_digest({key: value for key, value in self.plan.items() if key != "revision"}) != self.plan["revision"]:
            raise _Invalid()
        population_refs = set()
        for item in self.items.values():
            control = item["control"]
            population_refs.add(kernel.canonical_json(control["population_ref"]))
            if control["query_profile_digest"] != self.plan["revision"]:
                raise _Invalid()
            files = self.evidence.files(control["population_ref"])
            if files is None:
                self.unknown(item["item_id"], "source_coverage")
            elif not any(file.raw == self.population_document.raw for file in files):
                raise _Invalid()
        if len(population_refs) != 1:
            raise _Invalid()
        for source in proof["mapping_sources"]:
            value = self.evidence.select(source)
            if isinstance(value, dict) and "repository" in value and "workflow" in value:
                self.mapping = value
        if self.mapping is None:
            self.unknown(code="source_coverage", source=True)
        else:
            repo, workflow = self.mapping["repository"], self.mapping["workflow"]
            if (repo["id"] != subject["repository_id"] or repo["full_name"] != subject["repository_name"]
                    or repo["default_branch"] != subject["default_branch"]
                    or workflow["path"] != subject["workflow_path"]
                    or workflow["revision"] != subject["source_revision"] or workflow["timezone"] != "UTC"):
                raise _Invalid()

    def ordering(self):
        proof = self.proof
        for name in ("roster_sources", "mapping_sources", "attempt_sources", "call_sources"):
            rows = proof[name]
            key = lambda row: kernel.canonical_json([row["evidence_ref"]["digest"], row["file_index"], row["member"], row["selector"]])
            _ordered(rows, key)
            _unique(rows, key)
        _ordered(proof["bound_groups"], lambda group: group["bound_id"].encode())
        _unique(proof["bound_groups"], lambda group: group["bound_id"])
        _ordered(proof["observed_attempts"], lambda a: (int(a["identity"]["repository_id"]), a["identity"]["workflow_path"].encode(), int(a["identity"]["run_id"]), a["identity"]["run_attempt"]))
        _unique(proof["observed_attempts"], lambda a: _attempt_key(a["identity"]))
        _ordered(proof["observed_calls"], lambda call: _request_order(call["request"]))
        _unique(proof["observed_calls"], lambda call: _request_key(call["request"]))
        gap_key = lambda gap: kernel.canonical_json([gap[name] for name in ("code", "kind", "invocation_key", "item_id", "attempt", "request")])
        _ordered(proof["gaps"], gap_key)
        _unique(proof["gaps"], gap_key)

    def _map_time(self, source_time, value):
        if not isinstance(value, dict):
            return None
        if "replay_mapping" in value:
            value = value["replay_mapping"]
        if "offset_seconds" in value:
            return _timestamp(_instant(source_time) + Fraction(value["offset_seconds"]))
        if "source_time" in value and "replay_time" in value and _same_time(source_time, value["source_time"]):
            return value["replay_time"]
        return None

    def _add_occurrence(self, source, release):
        identity = _source_id(source)
        if identity in self.occurrences:
            raise _Invalid()
        self.occurrences[identity] = (source, release)

    def sources(self):
        # Validate native declarations before any evidence-dependent computation.
        declared = source_occurrences(self.schedule, self.subject["week"])
        workflow = self.evidence.select(self.proof["workflow_source"])
        schedule_known = isinstance(workflow, str)
        if not schedule_known:
            self.unknown(source=True)
        else:
            if _CRON_LINE.findall(workflow):
                crons = [match[1] for match in _CRON_LINE.findall(workflow)]
            else:
                crons = []
            if crons != self.schedule["cron"]:
                raise _Invalid()
            if self.mapping is not None and self.mapping["workflow"]["bytes_digest"] != self.proof["workflow_source"]["digest"]:
                raise _Invalid()
            for source, release in declared:
                if source["kind"] == "cron":
                    self._add_occurrence(source, release)
        self.schedule_known = schedule_known
        roster = {}
        roster_known = bool(self.proof["roster_sources"])
        for selected in self.proof["roster_sources"]:
            value = self.evidence.select(selected)
            rows = value.get("requests") if isinstance(value, dict) else value
            if not isinstance(rows, list):
                roster_known = False
                continue
            for row in rows:
                pair = row["source_id"], row["source_event_id"]
                if pair in roster:
                    raise _Invalid()
                roster[pair] = row
        if not roster_known:
            self.unknown(source=True)
        manifest = self.evidence.select(self.proof["source_manifest"])
        if not isinstance(manifest, dict) or not isinstance(manifest.get("sources"), list):
            self.unknown(code="source_coverage", source=True)
            self.unknown(source=True)
            manifest_sources = []
        else:
            manifest_sources = manifest["sources"]
        declared_pairs = set()
        for source, release in declared:
            if source["kind"] == "cron":
                continue
            pair = source["source_id"], source["source_event_id"]
            declared_pairs.add(pair)
            item = self._source_item(source)
            row = roster.get(pair)
            if roster_known:
                if row is None:
                    self.unknown(item, source=True)
                elif row["kind"] != source["kind"]:
                    self.bad(item)
                else:
                    self._add_occurrence(source, release)
            entries = [entry for entry in manifest_sources if entry["source_id"] == pair[0]
                       and pair[1] in entry["source_event_ids"]]
            if len(entries) != 1:
                self.unknown(item, "source_coverage", source=True)
                self.unknown(item, source=True)
            else:
                entry = entries[0]
                raw_sources = self.evidence.files(entry["evidence_ref"], self.proof_document)
                if (not entry["coverage_complete"] or entry["recorded_count"] != len(entry["source_event_ids"])
                        or self.subject["workflow_path"] not in entry["workflow_paths"] or raw_sources is None
                        or entry["scaling_rule"] not in ("once_at_recorded_time", "explicit_bound", "carry_in")):
                    self.unknown(item, "source_coverage", source=True)
                    self.unknown(item, source=True)
            if _instant(release) < _instant(self.subject["week"]["start"]):
                matching = [association for association in self.associations if association["source"] == source]
                carry = [self.evidence.select(association["carry_in_evidence"]) for association in matching]
                if not any(self._unfinished(value) for value in carry):
                    self.unknown(item, source=True)
        if roster_known and set(roster) != declared_pairs:
            self.unknown(source=True)
        self.roster = roster
        self.roster_known = roster_known
        self._bound_sources(manifest_sources)
        if self.source_complete:
            self.observations["source_population_count"] = len(self.occurrences)

    @staticmethod
    def _unfinished(value):
        if not isinstance(value, dict):
            return False
        state = value.get("baseline_control_state", {})
        return value.get("unfinished_control_at_week_start") is True and bool(state.get("pending_steps"))

    def _source_item(self, source):
        matches = [row["control_item_id"] for row in self.associations if row["source"] == source]
        return matches[0] if len(matches) == 1 else None

    def _bound_sources(self, manifest_sources):
        for group in self.proof["bound_groups"]:
            bound = group["bound_id"]
            slots = group["slots"]
            _ordered(slots, lambda slot: slot["ordinal"])
            _unique(slots, lambda slot: slot["slot_id"])
            _unique(slots, lambda slot: slot["ordinal"])
            authority = self.evidence.select(group["count_evidence"])
            maximum = group["maximum_slots"]
            group_known = maximum is not None and isinstance(authority, dict)
            tickets = authority.get("tickets") if group_known else None
            declaration = authority.get("declaration", {}) if group_known else {}
            if group_known:
                group_known = (isinstance(tickets, list) and declaration.get("bound_id") == bound
                               and declaration.get("extra_class") == group["extra_class"]
                               and bool(declaration.get("disjointness")) and bool(declaration.get("issuance_rule")))
            if group_known and maximum != len(tickets):
                raise _Invalid()
            if maximum is not None and [slot["ordinal"] for slot in slots] != list(range(maximum)):
                raise _Invalid()
            entries = [entry for entry in manifest_sources if entry["rule_parameters"].get("bound_id") == bound]
            if len(entries) != 1 or entries[0]["source_event_ids"] != [slot["slot_id"] for slot in slots]:
                group_known = False
            for slot in slots:
                source = {"kind": "bound_slot", "bound_id": bound, "slot_id": slot["slot_id"]}
                item = self._source_item(source)
                count = self.evidence.select(slot["count_evidence"])
                release = self.evidence.select(slot["release_evidence"])
                expected = {"bound_id": bound, "extra_class": group["extra_class"],
                            "ordinal": slot["ordinal"], "ticket_id": slot["slot_id"]}
                count_known = group_known and isinstance(count, dict) and all(count.get(k) == v for k, v in expected.items())
                release_known = isinstance(release, dict) and all(release.get(k) == v for k, v in expected.items())
                if not count_known:
                    self.unknown(item, source=True)
                at = None
                if release_known and release.get("available_at") is not None:
                    root = self.evidence.root(slot["release_evidence"])
                    at = self._map_time(release["available_at"], root)
                if at is None or slot["release_at"] is None:
                    self.unknown(item, source=True)
                elif not _same_time(at, slot["release_at"]):
                    self.bad(item)
                self.slots[(bound, slot["slot_id"])] = (slot, count_known, at)
                if count_known and at is not None:
                    self._add_occurrence(source, at)

    def reconcile(self):
        # Derive first: duplicate associations must not inflate source count.
        source_claims = {}
        for association in self.associations:
            if association["source"] is not None:
                identity = _source_id(association["source"])
                if identity in source_claims:
                    raise _Invalid()
                source_claims[identity] = association
        relation_order = lambda row: (kernel.canonical_json(_source_key(row["source"], row["invocation_key"])), row["invocation_key"].encode())
        _ordered(self.associations, relation_order)
        known_rows = [self.association_by_key[row["invocation_key"]] for row in self.rows
                      if row["invocation_key"] in self.association_by_key]
        _ordered(known_rows, relation_order)
        item_keys = set()
        for row in self.rows:
            item_id = row["control_item_id"]
            item = self.items.get(item_id)
            if (item is None or item["control"]["invocation_key"] != row["invocation_key"]
                    or item_id in item_keys):
                raise _Invalid()
            item_keys.add(item_id)
            association = self.association_by_key.get(row["invocation_key"])
            if association is None:
                self.unknown(item_id)
            elif any(row[name] != association[name] for name in _ROW):
                self.bad(item_id)
        if item_keys != set(self.items) or set(self.association_by_key) - set(self.row_by_key):
            raise _Invalid()
        for association in self.associations:
            source = association["source"]
            item = association["control_item_id"]
            if source is None:
                self.unknown(item)
                continue
            kind = source["kind"]
            if association["count_basis"] != ("upper_bound" if kind == "bound_slot" else "exact"):
                # An upper-bound event needs a separately evidenced finite count.
                evidence = self.evidence.select(association["source_evidence"])
                if kind == "bound_slot" or not isinstance(evidence, dict) or "maximum_occurrences" not in evidence:
                    self.bad(item)
            if (kind == "cron" and not self.schedule_known) or (kind in ("seed", "manual") and not self.roster_known):
                continue
            identity = _source_id(source)
            occurrence = self.occurrences.get(identity)
            source_value = self.evidence.select(association["source_evidence"])
            release_value = self.evidence.select(association["release_evidence"])
            if source_value is None or release_value is None:
                self.unknown(item)
            derived = occurrence[1] if occurrence else None
            if kind == "cron":
                if source_value is not None and (not isinstance(source_value, str)
                        or source["cron"] not in [match[1] for match in _CRON_LINE.findall(source_value)]):
                    self.unknown(item)
                mapped = self._map_time(source["at"], release_value)
                if mapped is None:
                    self.unknown(item)
                elif derived is not None and not _same_time(mapped, derived):
                    self.bad(item)
            elif kind in ("manual", "seed"):
                pair = source["source_id"], source["source_event_id"]
                row = self.roster.get(pair)
                if not isinstance(source_value, dict) or any(source_value.get(name) != source[name] for name in ("kind", "source_id", "source_event_id")):
                    self.unknown(item)
                if row is not None:
                    mapped = self._map_time(row["requested_at"], release_value)
                    if mapped is None:
                        self.unknown(item)
                    elif derived is not None and not _same_time(mapped, derived):
                        self.bad(item)
            else:
                slot = self.slots.get((source["bound_id"], source["slot_id"]))
                if slot is None:
                    self.unknown(item)
                else:
                    derived = slot[2]
            if derived is None:
                self.unknown(item)
            elif not _same_time(association["release_at"], derived):
                self.bad(item)
            if derived is not None and _instant(self.items[item]["release_at"]) < _instant(derived):
                self.bad(item)
            if _instant(association["release_at"]) >= _instant(self.subject["week"]["end"]):
                self.bad(item)
            if _instant(association["release_at"]) >= _instant(self.subject["week"]["start"]) and association["carry_in_evidence"] is not None:
                self.bad(item)
        # Missing associations are UNKNOWN, even beside equal-instant firings.
        remaining = Counter(_instant(release) for identity, (_, release) in self.occurrences.items()
                            if identity not in source_claims)
        for row in self.rows:
            if row["invocation_key"] not in self.association_by_key:
                instant = _instant(row["release_at"])
                if remaining[instant]:
                    remaining[instant] -= 1
        if any(remaining.values()):
            self.unknown()
        consumed = _slot_consumptions(self.proof["bound_groups"], self.associations)
        used = sum(key in consumed and count_known and at is not None
                   for key, (_, count_known, at) in self.slots.items())
        self.observations["bound_slots_used"] = used
        self._control_cost()

    def _control_cost(self):
        plan = self.plan
        owners = owners_for_families(plan, {"kind": "control", "invocation_key": None, "control_item_id": None}, None)
        families = {family["family_id"]: family for slot in _SLOTS for family in plan[slot]}
        counts = {}
        known = True
        for identity, family in families.items():
            if owners[identity]["kind"] != "control" or family["roots"] is None:
                continue
            rule = family["count_rule"]
            if rule != {"kind": "node_batches", "batch_size": 1} or family["transport"] != "rest":
                raise _Invalid()
            counts[identity] = 1
        for family in plan["recovery"]:
            identity = family["family_id"]
            if owners[identity]["kind"] != "control":
                continue
            rule = family["count_rule"]
            base = rule["caused_by"]
            if rule["kind"] == "extra_reads":
                maximum = rule["max_extra_per_base"]
                counts[identity] = None if maximum is None else maximum * counts[base]
        for family in plan["recovery"]:
            rule = family["count_rule"]
            identity = family["family_id"]
            if owners[identity]["kind"] != "control" or rule["kind"] != "per_attempt_reads":
                continue
            base = rule["caused_by"]
            siblings = [counts[f["family_id"]] for f in plan["recovery"] if f["count_rule"]["kind"] == "extra_reads" and f["count_rule"]["caused_by"] == base]
            maximum = rule["max_per_attempt"]
            counts[identity] = (None if maximum is None or any(value is None for value in siblings)
                                else maximum * (counts[base] + sum(siblings)))
        core, points = 0, 0
        for identity, count in counts.items():
            family = families[identity]
            evidence = self.evidence.files(family["evidence_ref"], self.proof_document)
            if count is None or evidence is None:
                known = False
                continue
            contracts = [kernel.strict_loads(file.raw) for file in evidence]
            contracts = [value for value in contracts if isinstance(value, dict)
                         and "base_requests_per_invocation" in value and "template" in value]
            if len(contracts) != 1:
                known = False
                continue
            contract = contracts[0]
            if kernel.canonical_digest(contract["template"]) != family["request_shape_digest"]:
                raise _Invalid()
            rule = family["count_rule"]
            if rule["kind"] == "node_batches":
                if contract["base_requests_per_invocation"] != count:
                    raise _Invalid()
            elif rule["kind"] == "extra_reads":
                if rule["max_extra_per_base"] != contract["maximum_additional_same_template_attempts"]:
                    raise _Invalid()
            if family["transport"] == "rest":
                core += count
            else:
                prices = [price for price in family["prices"] if price["width"] == 1]
                price = prices[0] if len(prices) == 1 else {}
                charge = price.get("graphql_cost")
                if charge is None:
                    charge = price.get("charge_upper_bound")
                if charge is None:
                    known = False
                else:
                    points += count * charge
        if not counts:
            known = False
        for item_id, item in self.items.items():
            if not known:
                self.unknown(item_id)
            elif item["fixed_cost"] != {"core": core, "graphql": points}:
                self.bad(item_id)
        if known:
            self.observations["invocation_declared_control_core_requests"] = core * len(self.items)
            start = _instant(self.subject["week"]["start"])
            self.observations["invocation_carry_in_core_requests"] = sum(
                core for row in self.rows if _instant(row["release_at"]) < start)

    def actual(self):
        proof = self.proof
        attempts = proof["observed_attempts"]
        by_run = _unique(attempts, lambda attempt: _run_key(attempt["identity"]))
        by_attempt = {_attempt_key(attempt["identity"]): attempt for attempt in attempts}
        claimed = {}
        for association in self.associations:
            actual = association["actual_attempt"]
            if actual is None:
                continue
            identity = _attempt_key(actual)
            if identity in claimed:
                raise _Invalid()
            claimed[identity] = association
            observed = by_attempt.get(identity)
            if observed is None:
                self.unknown(association["control_item_id"])
            elif observed["invocation_key"] != association["invocation_key"]:
                raise _Invalid()
        scope = proof["observation_scope"]
        closure = [self.evidence.select(source) for source in scope["closure_sources"]]
        history = self.evidence.select(scope["historical_boundary"])
        census_closed = bool(closure) and history is not None
        if _instant(scope["captured_at"]) < _instant(scope["interval"]["end"]):
            raise _Invalid()
        if isinstance(history, dict):
            census_closed &= (_instant(history["start"]) <= _instant(scope["interval"]["start"])
                              and _instant(history["end"]) >= _instant(scope["interval"]["end"]))
        discovered = set()
        unidentified = 0
        outside = []
        for value in closure:
            if not isinstance(value, dict):
                census_closed = False
                continue
            if "pages" in value:
                pages = value["pages"]
                if not pages or [page["page"] for page in pages] != list(range(1, len(pages) + 1)):
                    census_closed = False
                else:
                    census_closed &= all(page["next_page"] == (index + 2 if index + 1 < len(pages) else None)
                                         for index, page in enumerate(pages))
                for page in pages:
                    discovered.update(_attempt_key(attempt) for attempt in page["attempts"])
                if value.get("interval") != scope["interval"] or _instant(value["read_at"]) < _instant(scope["interval"]["end"]):
                    census_closed = False
            elif "records" in value and "requests" in value:
                if value.get("interval") != scope["interval"]:
                    census_closed = False
                for record in value["records"]:
                    if record["id"] is None:
                        unidentified += 1
                    else:
                        discovered.add((record["repository"]["id"], record["workflow_path"], record["id"], record["run_attempt"]))
                outside.extend(value.get("outside_scope_predecessors", []))
            else:
                census_closed = False
        if discovered - set(by_attempt) or len(set(by_attempt) - discovered) > unidentified:
            census_closed = False
        if not census_closed:
            self.unknown()
        complete = census_closed
        contexts = {}
        for attempt in attempts:
            identity = attempt["identity"]
            key = _run_key(identity)
            association = self.association_by_key.get(attempt["invocation_key"])
            item = association["control_item_id"] if association else None
            if attempt["invocation_key"] is None:
                self.unknown()
                complete = False
            elif association is None or association["actual_attempt"] is None or _attempt_key(association["actual_attempt"]) != _attempt_key(identity):
                raise _Invalid()
            record = self.evidence.select(attempt["identity_evidence"])
            binding = isinstance(record, dict) and record.get("id") is not None
            if binding:
                fields = {
                    "repository_id": record["repository"]["id"], "repository_name": record["repository"]["full_name"],
                    "workflow_path": record["workflow_path"], "source_revision": record.get("head_sha"),
                    "head_branch": record.get("head_branch"), "event_name": record.get("event"),
                    "run_id": record["id"], "run_attempt": record["run_attempt"],
                }
                for name, value in fields.items():
                    if value is None:
                        binding = False
                    elif identity[name] is not None and identity[name] != value:
                        self.bad(item)
                for name in ("repository_id", "repository_name", "workflow_path", "source_revision"):
                    if identity[name] is not None and identity[name] != self.subject[name]:
                        self.bad(item)
                if record.get("source_binding") is not None and association is not None and record["source_binding"] != association["source"]:
                    self.bad(item)
            if not binding:
                self.unknown(item)
                self.unknown(item, "source_coverage")
                complete = False
            else:
                started = record.get("run_started_at")
                if started is None or identity["run_started_at"] is None:
                    self.unknown(item, "source_coverage")
                    complete = False
                elif not _same_time(started, identity["run_started_at"]):
                    self.bad(item)
                inputs = record.get("inputs", {})
                if any(inputs.get(name) != attempt[name] for name in ("path_kind", "continues", "part_digest")):
                    self.bad(item)
            closing = self.evidence.select(attempt["attempt_close_evidence"])
            tail = self.evidence.select(attempt["control_tail_evidence"])
            if not isinstance(closing, dict) or closing.get("completed_at") is None:
                self.unknown(item)
                complete = False
            if not self._tail_closed(attempt, tail):
                self.unknown(item)
                complete = False
            continuation = attempt["continues"]
            if continuation is not None and _run_key(continuation) not in by_run:
                previous = [row for row in outside if _run_key(row) == _run_key(continuation)]
                if not previous or not all(row.get("all_control_closed_before_scope") is True for row in previous):
                    self.unknown(item)
                    complete = False
            contexts[key] = (attempt, item, binding, record)
        calls = _distinct_calls(proof["observed_calls"])
        census_ids, calls_closed = self._call_census(contexts)
        for key, closed in calls_closed.items():
            if not closed:
                self.unknown(contexts[key][1])
                complete = False
        supplied = {_request_key(call["request"]) for call in calls}
        if census_ids - supplied:
            raise _Invalid()
        unknown_flags = []
        calls_by_run = defaultdict(list)
        for call in calls:
            key = _run_key(call["request"])
            context = contexts.get(key)
            item = context[1] if context else None
            source = self.evidence.select(call["source"])
            unknown = _unknown_call(call)
            if context is None or not context[2]:
                if call["owner"]["kind"] != "control" or call["owner"]["invocation_key"] is not None:
                    unknown = True
            if not isinstance(source, dict):
                self.unknown(item)
                unknown = True
            else:
                request = {"run_id": source["run_id"], "run_attempt": source["run_attempt"],
                           "request": source["job_instance_id"] + "/" + str(source["seq"])}
                if request != call["request"]:
                    self.bad(item)
                if call["at"] is not None and source.get("at") is not None and not _same_time(call["at"], source["at"]):
                    self.bad(item)
                if source.get("at") is None:
                    unknown = True
                route = source.get("route")
                transport = ("graphql" if route == "/graphql" else "rest"
                             if isinstance(route, str) and route.startswith("/") else "unknown")
                if transport == "unknown":
                    unknown = True
                elif call["transport"] != transport:
                    self.bad(item)
                authority = source.get("authority", {})
                if authority.get("kind") == "GITHUB_TOKEN":
                    budget = {"budget_owner_kind": "actions_repository", "budget_owner_id": authority["repository_id"],
                              "rate_resource": source.get("rate_resource")}
                    if call["budget"] != budget:
                        self.bad(item)
                else:
                    self.unknown(item)
                    unknown = True
                units = source.get("primary_units")
                lower = units if units is not None else source.get("primary_units_lower_bound", 0)
                if units != call["primary_units"] or lower != call["primary_units_lower_bound"]:
                    self.bad(item)
                if source.get("purpose") is None:
                    self.unknown(item)
                    unknown = True
                    if call["owner"] != {"kind": "unowned"}:
                        self.bad(item)
                elif source["purpose"] == "run_control" and context is not None and context[2]:
                    expected_owner = {"kind": "control", "invocation_key": context[0]["invocation_key"],
                                      "control_item_id": item}
                    if call["owner"] != expected_owner:
                        self.bad(item)
            if unknown:
                self.unknown(item)
                complete = False
            unknown_flags.append(unknown)
            calls_by_run[key].append((call, unknown))
        for key, (attempt, item, _, _) in contexts.items():
            if self._paid_groups(calls_by_run[key]) != attempt["paid_lower_bounds"]:
                self.bad(item)
        self.observations.update(_call_totals(calls, unknown_flags))
        self.observations["invocation_control_complete"] = bool(complete)
        self._execution_observations(contexts)

    def _tail_closed(self, attempt, tail):
        if not isinstance(tail, dict) or attempt["call_fence"] is None:
            return False
        if "attempt" in tail:
            if _attempt_key(tail["attempt"]) != _attempt_key(attempt["identity"]):
                raise _Invalid()
            return (_same_time(tail.get("through"), attempt["call_fence"])
                    and tail["request_sequences"] == list(range(1, tail["last_control_sequence"] + 1)))
        sequences = tail.get("control_tail_request_sequences")
        return (isinstance(sequences, list) and sequences == list(range(1, len(sequences) + 1))
                and _same_time(tail.get("control_fence"), attempt["call_fence"]))

    def _call_census(self, contexts):
        ids = set()
        closed = {key: False for key in contexts}
        rows = defaultdict(list)
        for source in self.proof["call_sources"]:
            value = self.evidence.select(source)
            if isinstance(value, dict) and "processes" in value:
                key = _run_key(value["attempt"])
                valid = True
                for process in value["processes"]:
                    terminal = process["terminal_record"]
                    sequences = process["observed_request_sequences"]
                    valid &= terminal is not None and sequences == list(range(1, terminal["last_request_sequence"] + 1))
                    ids.update((key[0], key[1], process["job_instance_id"] + "/" + str(seq)) for seq in sequences)
                if key in closed:
                    closed[key] = bool(valid)
            elif isinstance(value, list):
                for row in value:
                    rows[_run_key(row)].append(row)
                    ids.add((row["run_id"], row["run_attempt"], row["job_instance_id"] + "/" + str(row["seq"])))
                # An empty complete finite universe has no processes to close.
                if not value and not contexts:
                    continue
        for key, known in rows.items():
            processes = defaultdict(list)
            for row in known:
                processes[row["job_instance_id"]].append(row)
            valid = True
            for process in processes.values():
                process.sort(key=lambda row: row["seq"])
                valid &= ([row["seq"] for row in process] == list(range(1, len(process) + 1))
                          and all(not row["terminal_recorder_row"] for row in process[:-1])
                          and process[-1]["terminal_recorder_row"] is True)
            if key in closed:
                closed[key] = bool(valid)
        return ids, closed

    @staticmethod
    def _paid_groups(calls):
        groups = {}
        for call, unknown in calls:
            budget = call["budget"]
            key = (budget["budget_owner_kind"], budget["budget_owner_id"], budget["rate_resource"])
            if key not in groups:
                groups[key] = {"budget": budget, "raw_requests": 0, "rest_requests": 0,
                               "primary_units": 0, "unknown_requests": 0}
            group = groups[key]
            group["raw_requests"] += 1
            group["rest_requests"] += call["transport"] == "rest"
            group["primary_units"] += call["primary_units_lower_bound"]
            group["unknown_requests"] += unknown
        order = lambda key: tuple((value is not None, (value or "").encode()) for value in key)
        return [groups[key] for key in sorted(groups, key=order)]

    def _execution_observations(self, contexts):
        if len(contexts) != 1:
            return
        attempt, _, binding, record = next(iter(contexts.values()))
        if binding:
            path = record["inputs"]["path_kind"]
            if path == "seeded":
                self.observations["served_mode"] = "seeded"
            elif path == "operational_inventory_day":
                self.observations["served_mode"] = "operational"
            elif path in ("no_part", "capture"):
                self.observations["report_written"] = False
                if path == "no_part":
                    self.observations["marker_written"] = False
                    self.observations["served_mode"] = "none"
        # A separately retained finite artifact outcome does not require the
        # missing metadata join. It grants neither identity nor service credit.
        for document in self.inputs.documents:
            if document.document_id not in ("capture-artifact-universe", "no-work-mode-inputs"):
                continue
            value = document.json()
            identity = value.get("run", value)
            if identity.get("run_id") != attempt["identity"]["run_id"] or identity.get("run_attempt") != attempt["identity"]["run_attempt"]:
                continue
            if value.get("retained_artifacts") == []:
                self.observations["marker_written"] = False
                self.observations["report_written"] = False
                self.observations["served_mode"] = "none"

    def result(self):
        if self.invalid:
            return kernel.Result("reject", self.invalid, observations=self.observations)
        return kernel.Result("incomplete" if self.reasons else "accept", self.reasons,
                             observations=self.observations)


@kernel.register("population_binding", "invocation-projection", selector=_has_invocation_proof)
def population_binding(inputs, component):
    try:
        oracle = _Oracle(inputs)
        oracle.bind()
        return oracle.result()
    except _Invalid as exc:
        return kernel.Result("reject", [("demand_invalid", exc.item)])


@kernel.register("invocation_multiset", "source-and-physical-ledger", selector=_has_invocation_proof)
def invocation_multiset(inputs, component):
    oracle = None
    try:
        oracle = _Oracle(inputs)
        oracle.bind()
        oracle.ordering()
        oracle.sources()
        oracle.reconcile()
        oracle.actual()
        return oracle.result()
    except _Invalid as exc:
        observations = oracle.observations if oracle is not None else None
        return kernel.Result("reject", [("demand_invalid", exc.item)], observations=observations)


def _check(condition, message):
    if not condition:
        raise AssertionError(message)


def _test_source():
    digest = kernel.sha256_digest(b"derived invocation self-test")
    files = [{"artifact": "urn:derived:invocation-self-test", "version": "1", "digest": digest}]
    return {"evidence_ref": {"digest": kernel.canonical_digest(files), "files": files},
            "file_index": 0, "member": None, "digest": digest,
            "selector": {"kind": "whole"}, "origin": None}


@kernel.self_test("invocation.K05-recovery-inherits-one-owner")
def _test_owners():
    def family(identity, roots, unit, rule, basis="exact"):
        return {"family_id": identity, "roots": roots, "connection_unit": unit, "count_rule": rule,
                "count_basis": basis, "transport": "rest",
                "request_shape_digest": kernel.canonical_digest({"method": "GET", "path": "/fixture"}),
                "prices": [{"width": 1, "rate_resource": "core", "charge_class": "charged_rest",
                            "charged_units": 1, "graphql_cost": None, "charge_upper_bound": 1,
                            "charge_basis": "derived self-test only"}],
                "evidence_ref": _test_source()["evidence_ref"]}

    plan = {slot: [] for slot in _SLOTS}
    plan["jobs"] = [family("family-1", "job_roots", "run",
                           {"kind": "page_waves", "page_size": 100, "batch_size": 1})]
    plan["supplemental"] = [family("family-2", "reader_invocations", "invocation",
                                   {"kind": "node_batches", "batch_size": 1})]
    plan["recovery"] = [family("family-3", None, None,
                               {"kind": "extra_reads", "caused_by": "family-2", "max_extra_per_base": 1},
                               "upper_bound")]
    plan["revision"] = kernel.canonical_digest(plan)
    control = {"kind": "control", "invocation_key": None, "control_item_id": None}
    owners = owners_for_families(plan, control, None)
    _check(owners == {"family-1": {"kind": "unowned"}, "family-2": control, "family-3": control},
           "recovery must inherit the control owner, not an acquisition allowance")


@kernel.self_test("invocation.K13-calendar-multiplicity")
def _test_calendar():
    schedule = {"workflow_path": ".github/workflows/fixture.yml", "source_revision": "1" * 40,
                "evidence_ref": _test_source()["evidence_ref"],
                "cron": ["17 */6 * * *", "17 0,6,12,18 * * *"],
                "manual_runs": [{"source_id": "m", "source_event_id": "1", "release_at": "2026-12-07T00:17:00Z"}],
                "seeds": [{"source_id": "s", "source_event_id": "1", "release_at": "2026-12-07T00:17:00Z"}]}
    week = {"start": "2026-12-07T00:00:00Z", "end": "2026-12-14T00:00:00Z"}
    occurrences = source_occurrences(schedule, week)
    _check(len(occurrences) == 58, "simultaneous distinct cron/manual/seed sources must stay distinct")
    _check(sum(at == "2026-12-07T00:17:00Z" for _, at in occurrences) == 4,
           "equal release instants must retain multiplicity")
    duplicate = {**schedule, "cron": [schedule["cron"][0]] * 2}
    try:
        source_occurrences(duplicate, week)
    except _Invalid:
        pass
    else:
        raise AssertionError("duplicate exact cron declarations were accepted")


@kernel.self_test("invocation.K14-unowned-paid-and-physical-conflict")
def _test_unowned_paid():
    call = {"request": {"run_id": "1", "run_attempt": 1, "request": "job/1"},
            "at": "2026-12-07T00:00:00Z", "transport": "rest", "owner": {"kind": "unowned"},
            "source": _test_source(), "primary_units": 2, "primary_units_lower_bound": 2,
            "budget": {"budget_owner_kind": "actions_repository", "budget_owner_id": "1", "rate_resource": "core"}}
    result = account_calls([call])
    _check(result.outcome == "incomplete" and result.observations["invocation_paid_core_lower_bound"] == 2
           and result.observations["unknown_requests"] == 1, "unowned requests must retain paid cost")
    conflict = {**call, "owner": {"kind": "control", "invocation_key": None, "control_item_id": None}}
    _check(account_calls([call, conflict]).outcome == "reject", "one send cannot have two owners")


@kernel.self_test("invocation.K14-distinct-slots-cannot-share-an-attempt")
def _test_slot_consumption():
    attempts = [{"repository_id": "1", "workflow_path": ".github/workflows/fixture.yml",
                 "run_id": str(run), "run_attempt": 1} for run in (10, 11)]
    slots = [{"slot_id": str(index), "ordinal": index, "release_at": "2026-12-07T00:00:00Z",
              "count_evidence": _test_source(), "release_evidence": _test_source(), "consumed_by": attempt}
             for index, attempt in enumerate(attempts)]
    groups = [{"bound_id": "tickets", "extra_class": "rerun", "maximum_slots": 2,
               "count_evidence": _test_source(), "slots": slots}]
    associations = [{"invocation_key": "opaque-" + str(index), "release_at": slot["release_at"],
                     "control_item_id": "item-" + str(index + 1), "count_basis": "upper_bound",
                     "source": {"kind": "bound_slot", "bound_id": "tickets", "slot_id": slot["slot_id"]},
                     "source_evidence": _test_source(), "release_evidence": _test_source(),
                     "carry_in_evidence": None, "actual_attempt": attempt}
                    for index, (slot, attempt) in enumerate(zip(slots, attempts))]
    _check(_slot_consumptions(groups, associations) == {("tickets", "0"), ("tickets", "1")},
           "distinct slots must retain their distinct owners")
    slots[1]["consumed_by"] = attempts[0]
    try:
        _slot_consumptions(groups, associations)
    except _Invalid:
        pass
    else:
        raise AssertionError("one attempt consumed two slots")
