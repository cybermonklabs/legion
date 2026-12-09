"""Offline sole-health receipts from retained source, never supplied answers.

The finite source models and the validation order are defined in
``sole-health-proof-format.md``. Source predicates precede capture qualification
and the owner-scoped assessment. Reading code here never executes that code.
"""

import copy
import io
import re
import shlex
import tarfile
import zipfile
from urllib.parse import urlsplit

from . import kernel


SCHEMA = kernel.SCHEMA_BASE + "sole-health-proof.schema.json"
_SOURCE_FIELDS = {"evidence_ref", "file_index", "member", "digest", "selector", "origin"}
_METADATA = {"checker_revision": "0" * 40, "checked_at": "1970-01-01T00:00:00Z"}
_INTEGRITY = frozenset((
    "digest_mismatch", "binding_mismatch", "duplicate_identity", "trace_conflict",
    "background_erased", "egress_assumption", "raw_accounting_changed",
    "source_binding_rewritten", "source_selection_invalid", "frozen_scaling_invalid",
))
_CHANGED = {
    "workflow_source_revision": "workflow_source_changed",
    "effective_inputs": "effective_inputs_changed",
    "matrix": "matrix_changed",
    "action_dependency_closure": "dependency_closure_changed",
    "runner_build": "runner_build_changed",
    "authentication_paths": "authentication_paths_changed",
}


def _ordered(values):
    return sorted(set(values), key=lambda value: value.encode("utf-8"))


def _reason_rows(reasons, model=False):
    def key(row):
        return tuple((value is not None, (value or "").encode("utf-8")) for value in row)
    fields = ("code", "item_id") if model else ("code", "caller_id", "obligation_id")
    return [dict(zip(fields, row)) for row in sorted(set(reasons), key=key)]


class _SourceError(ValueError):
    def __init__(self, code):
        self.code = code
        super().__init__(code)


class _Sources:
    """Resolve exact bytes and selectors through the documented CaseInputs API."""

    def __init__(self, inputs):
        self.inputs = inputs
        self.selected = {}
        self.members = {}
        self.files = {}
        self.values = {}
        self.errors = set()
        for document in inputs.documents:
            self.remember(document.raw)
        # Inspect the entire descriptor/reference graph, including plain proof_ref.
        seen = set()
        while True:
            pending = [(digest, value) for digest, value in self.values.items() if digest not in seen]
            if not pending:
                break
            for digest, value in pending:
                seen.add(digest)
                self.walk(value)

    def remember(self, raw):
        digest = kernel.sha256_digest(raw)
        self.files[digest] = raw
        if digest not in self.values:
            try:
                self.values[digest] = kernel.strict_loads(raw)
            except kernel.JSONDefect as exc:
                # Code and marker bytes are not JSON documents. A JSON-looking
                # input must still obey strict JSON, even without a schema URI.
                if raw.lstrip().startswith((b"{", b"[")):
                    self.errors.add("format_invalid")
                if exc.kind != "syntax" and not raw.lstrip().startswith(b"#!/"):
                    self.errors.add("format_invalid")
        return digest

    def walk(self, value):
        if isinstance(value, list):
            for child in value:
                self.walk(child)
        elif isinstance(value, dict):
            try:
                if set(value) == _SOURCE_FIELDS:
                    self.get(value)
                    return
                if set(value) == {"digest", "files"}:
                    for resolved in self.inputs.resolve_evidence(value):
                        self.remember(resolved.raw)
                    return
            except (kernel.ResolutionError, _SourceError) as exc:
                self.errors.add(self.error_code(exc))
                return
            for child in value.values():
                self.walk(child)

    @staticmethod
    def error_code(exc):
        if isinstance(exc, _SourceError):
            return exc.code
        return "digest_mismatch" if exc.code in (
            "evidence_ref_digest", "file_digest", "conflicting_identity", "self_reference"
        ) else "evidence_unavailable"

    def raw(self, source):
        if source is None:
            raise _SourceError("source_missing")
        key = kernel.canonical_json(source)
        if key in self.members:
            return self.members[key]
        try:
            resolved = self.inputs.resolve_evidence(source["evidence_ref"])
            index = source["file_index"]
            if isinstance(index, bool) or not 0 <= index < len(resolved):
                raise _SourceError("evidence_unavailable")
            for file in resolved:
                self.remember(file.raw)
            raw = resolved[index].raw
            member = source["member"]
            if member is not None:
                kernel.check_member_name(member)
                buffer = io.BytesIO(raw)
                if zipfile.is_zipfile(buffer):
                    with zipfile.ZipFile(buffer) as archive:
                        names = archive.namelist()
                        if len(names) != len(set(names)):
                            raise _SourceError("digest_mismatch")
                        for name in names:
                            kernel.check_member_name(name.rstrip("/"))
                        matches = [entry for entry in archive.infolist() if entry.filename == member]
                        if len(matches) != 1 or matches[0].is_dir():
                            raise _SourceError("evidence_unavailable")
                        raw = archive.read(matches[0])
                else:
                    with tarfile.open(fileobj=buffer, mode="r:*") as archive:
                        entries = archive.getmembers()
                        names = [entry.name for entry in entries]
                        if len(names) != len(set(names)):
                            raise _SourceError("digest_mismatch")
                        for name in names:
                            kernel.check_member_name(name.rstrip("/"))
                        matches = [entry for entry in entries if entry.name == member]
                        if len(matches) != 1 or not matches[0].isfile():
                            raise _SourceError("evidence_unavailable")
                        raw = archive.extractfile(matches[0]).read()
            if kernel.sha256_digest(raw) != source["digest"]:
                raise _SourceError("digest_mismatch")
            origin = source["origin"]
            if origin is not None:
                bound = origin["bound_member"]
                if bound["payload"]["member"] != member or bound["digest"] != source["digest"]:
                    raise _SourceError("binding_mismatch")
            self.remember(raw)
            self.members[key] = raw
            return raw
        except kernel.ResolutionError as exc:
            raise _SourceError(self.error_code(exc)) from exc
        except (IndexError, KeyError, TypeError, kernel.MemberError, tarfile.TarError,
                zipfile.BadZipFile, OSError) as exc:
            raise _SourceError("evidence_unavailable") from exc

    def get(self, source):
        if source is None:
            raise _SourceError("source_missing")
        key = kernel.canonical_json(source)
        if key in self.selected:
            return self.selected[key]
        raw = self.raw(source)
        selector = source["selector"]
        try:
            if selector["kind"] == "json_pointer":
                value = kernel.resolve_pointer(kernel.strict_loads(raw), selector["pointer"])
            elif selector["kind"] == "lines":
                lines = raw.split(b"\n")
                if raw.endswith(b"\n"):
                    lines.pop()
                first, last = selector["first"], selector["last"]
                if not 1 <= first <= last <= len(lines):
                    raise _SourceError("evidence_unavailable")
                value = b"\n".join(lines[first - 1:last])
            else:
                value = self.values.get(kernel.sha256_digest(raw), raw)
        except (kernel.JSONDefect, kernel.PointerError) as exc:
            raise _SourceError("digest_mismatch") from exc
        self.selected[key] = value
        return value

    def optional(self, source, reasons, model=False):
        try:
            return self.get(source)
        except _SourceError as exc:
            code = "predicate_unproven" if model and exc.code == "source_missing" else exc.code
            reasons.add((code, None) if model else (code, None, None))
            return None


def _projection(manifest):
    projection = copy.deepcopy(manifest)
    for caller in projection["callers"]:
        caller.pop("evidence_ref", None)
        for interval in caller["observation_coverage"]:
            interval.pop("evidence_ref", None)
        if caller["arrival_mapping"] is not None:
            caller["arrival_mapping"].pop("evidence_ref", None)
    return projection


def _anonymous(row):
    return row["budget_owner_kind"] == "anonymous_egress" or (
        row["budget_owner_kind"] == "unknown" and row["budget_owner_id"].startswith("anonymous-source/"))


def _background(manifest, raw):
    unbounded = {row["caller_id"] for row in raw["missing_contributions"] if row["reason"] == "unbounded"}
    return _ordered(row["caller_id"] for row in manifest["callers"]
                    if _anonymous(row) and row["caller_id"] in unbounded and row["bound"] is None)


def _scope(context, sources, manifest, raw, classification, health, health_id, product_ids, background):
    rows = {row["caller_id"]: row for row in manifest["callers"]}
    outside = context["other_in_scope_product_manifest_caller_ids"]
    unknown = _ordered(caller_id for caller_id in outside
                       if rows[caller_id]["load_relation"] == "unknown"
                       or any(interval["status"] != "complete"
                              for interval in rows[caller_id]["observation_coverage"]))
    included, excluded = [], []
    decision = "undetermined"
    if classification != "unknown":
        eligible = classification in ("excluded", "excluded_model_derived")
        excluded = [health_id] if eligible else []
        products = set(outside) | set(product_ids)
        owners = {rows[caller_id]["budget_owner_id"] for caller_id in products
                  if caller_id in rows and _anonymous(rows[caller_id])}
        included = _ordered(row["caller_id"] for row in manifest["callers"]
                            if _anonymous(row) and row["budget_owner_id"] in owners
                            and row["caller_id"] not in excluded)
        decision = "incomplete" if owners else "no_anonymous_product_caller"
    return {
        "basis": "pre_credit_source_predicate", "decision": decision,
        "health_state": health["state"], "health_request_count": health["request_count"],
        "included_manifest_caller_ids": included,
        "excluded_health_manifest_caller_ids": excluded,
        "preserved_unbounded_background_ids": background,
        "other_in_scope_unknown_ids": unknown,
        "background_manifest_digest": kernel.sha256_digest(sources.raw(context["background_manifest_source"])),
        "raw_api42_digest": kernel.sha256_digest(sources.raw(context["raw_api42_source"])),
        "contract_verdict": raw["verdict"],
    }


def _normalized(sources, value, reasons):
    source, document = value["source_document"], value["document"]
    if document is None:
        if source is not None:
            reasons.add(("digest_mismatch", None, None))
        return None
    selected = sources.optional(source, reasons)
    if selected is not None and not kernel.json_equal(document, selected):
        reasons.add(("digest_mismatch", None, None))
    return selected if isinstance(selected, dict) else None


def _curl_sites(raw):
    """Read the finite shell model's explicit curl sites, without a shell."""
    sites = []
    text = raw.decode("utf-8")
    for line_number, line in enumerate(text.splitlines(), 1):
        lexer = shlex.shlex(line, posix=True, punctuation_chars=";&|()")
        lexer.whitespace_split = True
        tokens = list(lexer)
        if "curl" not in tokens:
            continue
        tokens = tokens[tokens.index("curl"):]
        urls = [token for token in tokens if token.startswith("https://")]
        if len(urls) != 1:
            continue
        url = urlsplit(urls[0])
        if url.hostname != "api.github.com":
            continue
        method = "GET"
        for flag in ("-X", "--request"):
            if flag in tokens:
                method = tokens[tokens.index(flag) + 1]
        auth = "authenticated_only" if any("Authorization:" in token for token in tokens) else "anonymous_possible"
        sites.append({"line": line_number, "route": url.path or "/", "host_route": url.netloc + (url.path or "/"),
                      "method": method, "authentication": auth})
    return sites


def _runner_sites(raw):
    text = raw.decode("utf-8")
    sites = []
    for match in re.finditer(r'\bGetAsync\("(https://api\.github\.com/[^"\n]*)"\)', text):
        url = urlsplit(match.group(1))
        sites.append({"line": text.count("\n", 0, match.start()) + 1,
                      "route": url.path or "/", "host_route": url.netloc + (url.path or "/"), "method": "GET"})
    return sites


def _ids(rows, name, reasons):
    indexed = {}
    for row in rows:
        if row[name] in indexed:
            reasons.add(("duplicate_identity", None, None))
        indexed[row[name]] = row
    return indexed


def _actual_sources(proof, context, sources, manifest, raw_api42):
    reasons = {(code, None, None) for code in sources.errors}
    subject = context["expected_subject"]
    if not kernel.json_equal(proof["subject"], subject) or proof["producer_revision"] != context["expected_producer_revision"]:
        reasons.add(("binding_mismatch", None, None))
    machine = _normalized(sources, proof["machine_input"], reasons)
    census = _normalized(sources, proof["census_input"], reasons)
    classes = _normalized(sources, proof["classification_input"], reasons)
    if census is None or classes is None:
        reasons.add(("source_missing", None, None))
    for document in (census, classes):
        if document is not None and not kernel.json_equal(document["subject"], subject):
            reasons.add(("binding_mismatch", None, None))
    identity = [sources.optional(source, reasons) for source in proof["identity_sources"]]
    machine_records = [value for value in identity if isinstance(value, dict) and "machine_id" in value]
    if machine is not None:
        machine_records.extend(value for value in (
            sources.optional(source, reasons) for source in machine["identity_sources"]
        ) if isinstance(value, dict) and "machine_id" in value)
    machine_known = bool(machine and machine["machine_id"] and machine_records)
    if machine_known:
        for record in machine_records:
            for name in ("repository_id", "run_id", "run_attempt", "job_id", "machine_id", "runner_revision", "image_identity"):
                if not kernel.json_equal(record.get(name), machine[name]):
                    reasons.add(("binding_mismatch", None, None))
            for name, value in subject.items():
                if name in record and not kernel.json_equal(record[name], value):
                    reasons.add(("binding_mismatch", None, None))
        machine_known = not any(row[0] == "binding_mismatch" for row in reasons)
    if not machine_known:
        reasons.add(("machine_unknown", None, None))
    nodes, units, edges = {}, {}, {}
    unit_raw = {}
    if census is not None:
        units = _ids(census["source_units"], "unit_id", reasons)
        nodes = _ids(census["nodes"], "node_id", reasons)
        edges = _ids(census["edges"], "edge_id", reasons)
        _ids(census["obligations"], "obligation_id", reasons)
        _ids(census["roots"], "root_id", reasons)
        for unit in units.values():
            if unit["bytes"] is None or not unit["provenance_sources"]:
                reasons.add(("source_missing", None, None))
                continue
            raw = sources.raw(unit["bytes"])
            unit_raw[unit["unit_id"]] = raw
            if kernel.sha256_digest(raw) != unit["content_digest"]:
                reasons.add(("digest_mismatch", None, None))
            provenance = [sources.optional(source, reasons) for source in unit["provenance_sources"]]
            records = [value for value in provenance if isinstance(value, dict) and "files" in value]
            if not records:
                reasons.add(("source_missing", None, None))
            for record in records:
                if unit["role"] == "runner":
                    supplied = record.get("runner", {})
                    if supplied.get("digest") != unit["content_digest"] or supplied.get("path") != unit["path"]:
                        reasons.add(("binding_mismatch", None, None))
                else:
                    matches = [row for row in record["files"] if row["path"] == unit["path"]]
                    if (len(matches) != 1 or matches[0]["digest"] != unit["content_digest"]
                            or matches[0]["revision"] != unit["revision"]
                            or record["repository_id"] != unit["repository_id"]):
                        reasons.add(("binding_mismatch", None, None))
            if unit["role"] in ("workflow", "helper"):
                revision = subject["workflow_revision"] if unit["role"] == "workflow" else subject["head_revision"]
                if unit["revision"] != revision or unit["repository_id"] != subject["repository_id"]:
                    reasons.add(("binding_mismatch", None, None))
        for node in nodes.values():
            unit = units.get(node["unit_id"])
            if unit is None or node["site"] is None:
                reasons.add(("source_missing", None, None))
            elif node["site"]["digest"] != unit["content_digest"]:
                reasons.add(("binding_mismatch", None, None))
        for edge in edges.values():
            if edge["from_node_id"] not in nodes or edge["to_node_id"] not in nodes:
                reasons.add(("census_unclosed", None, None))
    callers = [] if classes is None else classes["callers"]
    _ids(callers, "caller_id", reasons)
    witnesses = {} if classes is None else _ids(classes["witnesses"], "witness_id", reasons)
    verified = []
    for caller in callers:
        node = nodes.get(caller["node_id"])
        witness_rows = [witnesses[name] for name in caller["witness_ids"] if name in witnesses]
        # Raw witness sources remain useful when the census itself is missing.
        code_sources = [source for witness in witness_rows for source in witness["sources"]]
        raw = unit_raw.get(node["unit_id"]) if node else None
        if raw is None:
            for source in code_sources:
                candidate = sources.raw(source)
                if (caller["origin"] == "runner_health" and _runner_sites(candidate)) or (
                        caller["origin"] == "job_step" and candidate.startswith(b"#!/")):
                    raw = candidate
                    break
        if raw is None:
            if census is not None:
                reasons.add(("source_missing", caller["caller_id"], None))
            continue
        sites = _runner_sites(raw) if caller["origin"] == "runner_health" else _curl_sites(raw)
        if node and node["site"] and node["site"]["selector"]["kind"] == "lines":
            selector = node["site"]["selector"]
            sites = [site for site in sites if selector["first"] <= site["line"] <= selector["last"]]
        sites = [site for site in sites if site["route"] in caller["routes"]]
        if len(sites) != 1:
            reasons.add(("classification_unknown", caller["caller_id"], None))
            continue
        site = sites[0]
        auth = "anonymous_possible" if caller["origin"] == "runner_health" else site["authentication"]
        if (caller["execution"] != "reachable" or caller["authentication"] != auth
                or caller["method"] != site["method"]):
            reasons.add(("classification_unknown", caller["caller_id"], None))
            continue
        predicates = {witness["predicate"] for witness in witness_rows
                      if caller["node_id"] in witness["node_ids"] and witness["sources"]}
        required = {"entry_reachable", "anonymous_possible" if auth == "anonymous_possible" else "auth_always_present"}
        if caller["origin"] == "runner_health":
            required.add("runner_health_get")
        if not required <= predicates:
            reasons.add(("classification_unknown", caller["caller_id"], None))
            continue
        if machine_known and caller["machine_relation"] == "same_machine":
            verified.append(caller)
    if census is not None:
        _check_census(census, nodes, units, unit_raw, edges, callers, sources, reasons, machine_records)
    trace_ids = set()
    for trace_input in proof["trace_inputs"]:
        trace = _normalized(sources, trace_input, reasons)
        if trace is None:
            continue
        if not kernel.json_equal(trace["subject"], subject):
            reasons.add(("binding_mismatch", None, None))
        for row in trace["rows"]:
            if row["trace_id"] in trace_ids:
                reasons.add(("duplicate_identity", None, None))
            trace_ids.add(row["trace_id"])
            matches = [caller for caller in verified if caller["caller_id"] == row["caller_id"]]
            record = sources.optional(row["source"], reasons)
            if len(matches) != 1:
                reasons.add(("trace_conflict", None, None))
                continue
            caller = matches[0]
            if (row["route"] not in caller["routes"] or row["method"] != caller["method"]
                    or row["machine_id"] != machine["machine_id"]
                    or (row["authentication"] == "anonymous" and caller["authentication"] == "authenticated_only")):
                reasons.add(("trace_conflict", None, None))
            if isinstance(record, dict):
                for name in ("at", "method", "route", "authentication"):
                    if not kernel.json_equal(record.get(name), row[name]):
                        reasons.add(("trace_conflict", None, None))
    binding = proof["manifest_binding"]
    projection = sources.optional(binding["projection_source"], reasons)
    actual_projection = _projection(manifest)
    if (projection is None or not kernel.json_equal(projection, actual_projection)
            or kernel.canonical_digest(actual_projection) != binding["projection_digest"]):
        reasons.add(("manifest_mismatch", None, None))
    health_id = binding["health_manifest_caller_id"]
    represented = {caller["manifest_caller_id"] for caller in callers if caller["manifest_caller_id"] is not None}
    preserved = _ordered(row["caller_id"] for row in manifest["callers"] if _anonymous(row) and row["caller_id"] != health_id)
    background = _background(manifest, raw_api42)
    if (binding["subject_manifest_caller_ids"] != _ordered(represented)
            or binding["preserved_anonymous_caller_ids"] != preserved
            or binding["unbounded_shared_ip_caller_ids"] != background):
        reasons.add(("background_erased", None, None))
    anonymous = [caller for caller in verified if caller["authentication"] == "anonymous_possible"]
    health_callers = [caller for caller in anonymous if caller["origin"] == "runner_health"]
    products = [caller for caller in anonymous if caller["origin"] != "runner_health"]
    if any(row[0] in _INTEGRITY for row in reasons):
        classification = "unknown"
    elif products:
        classification = "combined"
    elif reasons or len(health_callers) != 1:
        classification = "unknown"
    else:
        classification = "excluded"
    return classification, reasons, anonymous, products, health_id, preserved, background


def _check_census(census, nodes, units, unit_raw, edges, callers, sources, reasons, machine_records):
    """Close concrete source loci, including paths absent from the payload."""
    obligations = census["obligations"]
    caller_by_node = {caller["node_id"]: caller for caller in callers}
    derived = set()
    controlled = any(record.get("fixture_provenance") == "derived_synthetic" for record in machine_records)
    for unit_id, raw in unit_raw.items():
        unit = units[unit_id]
        unit_nodes = [node for node in nodes.values() if node["unit_id"] == unit_id]
        sites = _runner_sites(raw) if unit["role"] == "runner" else (
            _curl_sites(raw) if unit["format"] == "shell" else [])
        for site in sites:
            matches = [node for node in unit_nodes if node["kind"] == "api_site"
                       and node["site"] is not None
                       and node["site"]["selector"]["kind"] == "lines"
                       and node["site"]["selector"]["first"] <= site["line"] <= node["site"]["selector"]["last"]]
            if len(matches) != 1 or matches[0]["node_id"] not in caller_by_node:
                reasons.add(("census_unclosed", None, None))
        if unit["role"] == "workflow" and not any(node["kind"] == "job_entry" for node in unit_nodes):
            reasons.add(("census_unclosed", None, None))
        if unit["role"] == "runner" and not any(node["kind"] == "runner_entry" for node in unit_nodes):
            reasons.add(("census_unclosed", None, None))
    for node in nodes.values():
        raw = unit_raw.get(node["unit_id"])
        if raw is None or node["site"] is None:
            continue
        digest = kernel.sha256_digest(raw)
        selector = node["site"]["selector"]
        if node["kind"] in ("job_entry", "runner_entry") and controlled:
            derived.add((node["node_id"], "entry", digest, kernel.canonical_json(selector)))
        if node["kind"] == "non_api_exit":
            if sources.get(node["site"]).strip() == b":":
                derived.add((node["node_id"], "non_api_exit", digest, kernel.canonical_json(selector)))
        unit = units[node["unit_id"]]
        if unit["role"] == "workflow" and node["kind"] == "job_entry":
            for number, line in enumerate(raw.decode("utf-8").splitlines(), 1):
                if re.search(r"\brun:\s*\./", line):
                    derived.add((node["node_id"], "exec", digest,
                                 kernel.canonical_json({"kind": "lines", "first": number, "last": number})))
        if node["kind"] == "runner_entry":
            for site in _runner_sites(raw):
                derived.add((node["node_id"], "lifecycle", digest,
                             kernel.canonical_json({"kind": "lines", "first": site["line"], "last": site["line"]})))
        if node["kind"] == "api_site":
            sites = _runner_sites(raw) if unit["role"] == "runner" else _curl_sites(raw)
            for site in sites:
                if selector["kind"] != "lines" or not selector["first"] <= site["line"] <= selector["last"]:
                    continue
                kind = "api_client" if unit["role"] == "runner" or site.get("authentication") == "authenticated_only" else "direct_url"
                derived.add((node["node_id"], kind, digest, kernel.canonical_json(selector)))
                lines = raw.decode("utf-8").splitlines()
                if lines[site["line"] - 1].lstrip().startswith("if ! curl"):
                    fallback = {"kind": "lines", "first": site["line"], "last": site["line"] + 1}
                    derived.add((node["node_id"], "auth_fallback", digest, kernel.canonical_json(fallback)))
    supplied = set()
    for obligation in obligations:
        if obligation["site"] is None:
            reasons.add(("source_missing", None, obligation["obligation_id"]))
            continue
        supplied.add((obligation["node_id"], obligation["kind"], obligation["site"]["digest"],
                      kernel.canonical_json(obligation["site"]["selector"])))
        for resolution in obligation["resolutions"]:
            kind, target = resolution["kind"], resolution["target_id"]
            valid = kind == "no_api" or (
                kind == "edge" and target in edges and edges[target]["from_node_id"] == obligation["node_id"]
            ) or (kind == "caller" and any(caller["caller_id"] == target and caller["node_id"] == obligation["node_id"] for caller in callers))
            if not valid:
                reasons.add(("census_unclosed", None, obligation["obligation_id"]))
    for locus in derived - supplied:
        node_id, kind, _, _ = locus
        caller = caller_by_node.get(node_id)
        if kind == "auth_fallback":
            targets = [edge["to_node_id"] for edge in edges.values()
                       if edge["from_node_id"] == node_id and edge["kind"] == "auth_fallback"]
            caller = next((caller_by_node[target] for target in targets if target in caller_by_node), None)
        reasons.add(("census_unclosed", caller["caller_id"] if caller else None, None))
    for locus in supplied - derived:
        obligation = next(row for row in obligations if row["site"] is not None and (
            row["node_id"], row["kind"], row["site"]["digest"], kernel.canonical_json(row["site"]["selector"])
        ) == locus)
        reasons.add(("census_unclosed", None, obligation["obligation_id"]))
    expected_roots = {("job", node["node_id"]) for node in nodes.values() if node["kind"] == "job_entry"}
    expected_roots.update(("runner_lifecycle", node["node_id"]) for node in nodes.values() if node["kind"] == "runner_entry")
    if {(row["kind"], row["node_id"]) for row in census["roots"]} != expected_roots:
        reasons.add(("census_unclosed", None, None))


def _caller(caller_id, node_id, origin, route, witness_ids, manifest_id,
            authentication="anonymous_possible", execution="reachable", method="GET"):
    return {"caller_id": caller_id, "node_id": node_id, "origin": origin,
            "execution": execution, "authentication": authentication, "machine_relation": "same_machine",
            "method": method, "routes": [route], "witness_ids": witness_ids, "manifest_caller_id": manifest_id}


def _model_values(context, sources):
    """Reconstruct all six projections from independent finite model context."""
    subject = context["subject"]
    workflow, helper, runner = [sources.raw(source) for source in context["source_units"]]
    configuration = sources.get(context["machine_configuration"])
    if (not re.search(rb"\brun:\s*\./fixture-step\.sh\s*(?:\n|$)", workflow)
            or any(configuration[name] for name in ("setup_entries", "post_entries", "machine_background_entries", "shell_startup_files"))):
        raise _SourceError("predicate_unproven")
    workflow_value = {"repository_id": subject["repository_id"], "workflow_path": subject["workflow_path"],
                      "workflow_revision": subject["workflow_revision"], "source_revision": subject["head_revision"]}
    effective = [
        {"kind": kind, "name": name, "value_type": "string", "canonical_value": kernel.canonical_json(value).decode("utf-8")}
        for kind, name, value in (
            ("client_configuration", "authorization_header_transport", context["step_auth_transport"]),
            ("environment_auth_presence", "GITHUB_TOKEN", context["auth_presence"]),
            ("event", "event_name", subject["event_name"]),
        )
    ]
    dependencies = [{"identity": row["identity"], "repository_id": row["repository_id"],
                     "revision": row["revision"], "entrypoint": row["entrypoint"],
                     "content_digest": kernel.sha256_digest(sources.raw(row["source"]))}
                    for row in context["dependencies"]]
    dependencies.sort(key=lambda row: (row["identity"].encode("utf-8"), row["entrypoint"].encode("utf-8")))
    installation = context["runner_installation"]
    build = {"runner_revision": installation["revision"], "image_identity": installation["image_identity"],
             "runner_binary_digest": kernel.sha256_digest(sources.raw(installation["binary"])),
             "runner_configuration_digest": kernel.sha256_digest(sources.raw(installation["configuration"])),
             "image_digest": kernel.sha256_digest(sources.raw(installation["image"]))}
    runner_configs = [value for value in sources.values.values() if isinstance(value, dict)
                      and set(value) >= {"anonymous_client", "entry", "lifecycle_entries"}]
    if len(runner_configs) != 1:
        raise _SourceError("predicate_unproven")
    client = runner_configs[0]["anonymous_client"]
    if client["credentials"] is not None or client["default_headers"] or client["proxy"] is not None or client["redirects"] or client["retries"]:
        raise _SourceError("predicate_unproven")
    health_sites = _runner_sites(runner)
    if len(health_sites) != 1:
        raise _SourceError("predicate_unproven")
    paths = [_caller("caller-health", "node-health", "runner_health", health_sites[0]["host_route"],
                     ["witness-health", "witness-health-machine"], "manifest-health")]
    steps = _curl_sites(helper) if "curl" in configuration["installed_commands"] else []
    for step in steps:
        guarded = b'${GITHUB_TOKEN:?required}' in helper
        execution = "unreachable" if guarded and context["auth_presence"] == "absent" else "reachable"
        authentication = step["authentication"]
        if authentication == "authenticated_only" and context["step_auth_transport"] != "forwarded":
            authentication = "UNKNOWN"
        witnesses = ["witness-step-unreachable"] if execution == "unreachable" else ["witness-step-auth", "witness-step-machine"]
        paths.append(_caller("caller-authenticated-step", "node-step", "job_step", step["host_route"], witnesses,
                             "manifest-authenticated-step", authentication, execution, step["method"]))
    additional = []
    for step in context["additional_step_sources"]:
        sites = _curl_sites(sources.raw(step["source"]))
        if len(sites) != 1 or sites[0]["authentication"] != "anonymous_possible":
            raise _SourceError("predicate_unproven")
        site = sites[0]
        additional.append(_caller(step["caller_id"], step["node_id"], "job_step", site["host_route"],
                                  ["witness-other-anonymous-step"], step["manifest_caller_id"], method=site["method"]))
    paths.extend(additional)
    return {"workflow_source_revision": workflow_value, "effective_inputs": effective,
            "matrix": copy.deepcopy(subject["matrix"]), "action_dependency_closure": dependencies,
            "runner_build": build, "authentication_paths": paths}, additional


def _model_binding(proof, context, sources, reasons):
    eligibility = proof["source_eligibility"]
    certificate = sources.optional(eligibility["result_source"], reasons, True)
    if certificate is None:
        reasons.add(("source_result_unavailable", None))
        raise _SourceError("source_result_unavailable")
    result_digest = kernel.sha256_digest(sources.raw(eligibility["result_source"]))
    if result_digest != eligibility["result_digest"]:
        reasons.add(("digest_mismatch", None))
    originals = []
    for file in sources.inputs.resolve_evidence(certificate["proof_ref"]):
        sources.remember(file.raw)
        originals.append(kernel.strict_loads(file.raw))
    original = next(value for value in originals if "subject" in value and "machine" in value)
    subject, machine = original["subject"], original["machine"]
    # This fixture premise is deliberately not a captured actual-source proof.
    if (original.get("fixture_provenance") is not None or certificate["classification"] != "excluded"
            or certificate["reasons"] or original.get("evidence_kind") != "captured"):
        reasons.add(("source_result_invalid", None))
    if (not kernel.json_equal(eligibility["original_actual_subject"], subject)
            or not kernel.json_equal(eligibility["original_actual_machine"], machine)
            or not kernel.json_equal(subject, context["expected_subject"])):
        reasons.add(("source_binding_rewritten", None))
    binding = sources.get(original["recorder_inventory_binding"])
    expected = context["expected_selection"]
    selection = proof["selection"]
    selected = sources.get(selection["source_trace_source"])
    raw_traces = kernel.strict_loads(sources.raw(expected["source_trace_source"]))["jobs"]
    compatible = [row for row in raw_traces if row["repository"] == subject["repository_name"]
                  and row["workflow_path"] == subject["workflow_path"] and row["event_name"] == subject["event_name"]
                  and row["job_key"] == subject["job_key"] and kernel.json_equal(row["matrix"], subject["matrix"])]
    conservative = max(compatible, key=lambda row: sum(request["request_count"] for request in row["requests"]))
    rule = sources.get(selection["selection_rule_source"])
    if isinstance(rule, bytes):
        rule = rule.decode("utf-8").strip()
    selection_valid = (kernel.json_equal(selected, conservative)
                       and selection["source_trace_id"] == conservative["trace_id"]
                       and selection["source_trace_digest"] == kernel.canonical_digest(conservative)
                       and selection["selection_rule"] == rule == expected["selection_rule"]
                       and kernel.json_equal(selection, expected))
    if not selection_valid:
        reasons.add(("source_selection_invalid", None))
    scaling = selection["frozen_event_source"]
    manifest = sources.get(scaling["source_bytes"][0])
    source_rows = [row for row in manifest["sources"] if row["source_id"] == scaling["source_id"]]
    if (len(source_rows) != 1 or scaling["manifest_digest"] != kernel.canonical_digest(manifest)
            or not kernel.json_equal(scaling, expected["frozen_event_source"])):
        reasons.add(("frozen_scaling_invalid", None))
    else:
        row = source_rows[0]
        if (row["source_kind"] != scaling["source_kind"] or row["scaling_rule"] != scaling["scaling_rule"]
                or scaling["source_event_id"] not in row["source_event_ids"] or not row["coverage_complete"]
                or subject["workflow_path"] not in row["workflow_paths"]):
            reasons.add(("frozen_scaling_invalid", None))
    if proof["source_to_copy_relation"] is None:
        reasons.add(("source_copy_relation_missing", None))
    elif selection_valid:
        relation = sources.get(proof["source_to_copy_relation"])
        expected_relation = sources.get(context["expected_source_copy_relation"])
        if (not kernel.json_equal(relation, expected_relation) or not relation["relation_sources"]
                or not kernel.json_equal(relation["copy_identity"], context["expected_copy_identity"])
                or relation["source_trace_id"] != selected["trace_id"]
                or relation["source_trace_digest"] != kernel.canonical_digest(selected)
                or relation["selection_rule"] != selection["selection_rule"]
                or relation["frozen_event_source_digest"] != scaling["manifest_digest"]
                or relation["source_run_id"] != subject["run_id"]
                or relation["source_run_attempt"] != subject["run_attempt"]
                or relation["source_job_instance_id"] is None
                or relation["source_job_instance_id"] != selected["source_job_instance_id"]
                or binding["job_instance_id"] != relation["source_job_instance_id"]
                or binding["inventory_job_id"] != subject["job_id"]
                or binding["source_run_id"] != subject["run_id"]
                or binding["source_run_attempt"] != subject["run_attempt"]
                or binding["trace_id"] != selected["trace_id"]):
            reasons.add(("source_copy_relation_invalid", None))
    return subject, machine, result_digest


def _model(proof, context, sources, manifest, raw, candidate):
    reasons = {(code if code != "format_invalid" else "model_format_invalid", None) for code in sources.errors}
    if not kernel.json_equal(proof["copy_identity"], context["expected_copy_identity"]):
        reasons.add(("source_copy_relation_invalid", None))
    if proof["producer_revision"] != context["expected_producer_revision"]:
        reasons.add(("source_binding_rewritten", None))
    subject, machine, result_digest = _model_binding(proof, context, sources, reasons)
    contexts = [sources.get(context[name]) for name in ("source_model_context", "copy_model_context")]
    reconstructed, additional = [], []
    for value in contexts:
        values, callers = _model_values(value, sources)
        reconstructed.append(values)
        additional.append(callers)
    valid_predicates = True
    for predicate, changed_code in _CHANGED.items():
        comparison = proof["compared_predicates"][predicate]
        proven = True
        for index, side in enumerate(("source", "copy")):
            references = comparison[side + "_bytes"]
            if len(references) < 2 or (comparison[side + "_value"] is None and predicate != "matrix"):
                reasons.add(("predicate_unproven", None))
                proven = False
                continue
            projection = sources.get(references[0])
            declared = comparison[side + "_value"]
            if not kernel.json_equal(projection, declared) or not kernel.json_equal(declared, reconstructed[index][predicate]):
                reasons.add(("digest_mismatch", None))
                proven = False
        if proven and not kernel.json_equal(reconstructed[0][predicate], reconstructed[1][predicate]):
            reasons.add((changed_code, None))
        valid_predicates = valid_predicates and proven
    extra = additional[1]
    extra_sources = proof["other_anonymous_step_callers_sources"]
    if len(extra_sources) < 2:
        reasons.add(("predicate_unproven", None))
    elif (not kernel.json_equal(sources.get(extra_sources[0]), extra)
          or not kernel.json_equal(proof["other_anonymous_step_callers"], extra)):
        reasons.add(("digest_mismatch", None))
    if extra:
        reasons.add(("other_anonymous_step_caller", None))
    health = copy.deepcopy(proof["health_count"])
    observation = sources.optional(health["source_observation"], reasons, True) if health["source_observation"] is not None else None
    state, count = (observation["state"], observation["request_count"]) if observation is not None else ("UNKNOWN", None)
    if (health["state"] != state or health["request_count"] != count
            or (observation is not None and health["source_caller_id"] != observation["caller_id"])):
        reasons.add(("health_count_mismatch", None))
    # Keep the submitted model input in the result. Scope uses the independently
    # retained observation, including UNKNOWN when an input claims zero.
    scope_health = {"state": state, "request_count": count}
    codes = {reason[0] for reason in reasons} - {"source_result_invalid"}
    blocking = _INTEGRITY | {"source_copy_relation_invalid", "source_copy_relation_missing", "source_result_unavailable", "health_count_mismatch", "model_format_invalid"}
    if codes & blocking:
        classification = "unknown"
    elif extra:
        classification = "combined"
    elif codes or not valid_predicates:
        classification = "unknown"
    else:
        classification = "excluded_model_derived"
    health_rows = [caller for caller in reconstructed[0]["authentication_paths"] if caller["origin"] == "runner_health"]
    health_id = health_rows[0]["manifest_caller_id"]
    background = _background(manifest, raw)
    products = [caller["manifest_caller_id"] for caller in extra]
    result = {
        "schema_id": SCHEMA + "#/$defs/ModelCopyClassificationResult", "schema_revision": 1,
        "provenance": "model_derived", **_METADATA,
        "input_digest": kernel.sha256_digest(candidate.raw), "copy_identity": copy.deepcopy(context["expected_copy_identity"]),
        "source_eligibility_result_digest": result_digest,
        "original_actual_subject": copy.deepcopy(subject), "original_actual_machine": copy.deepcopy(machine),
        "classification": "unknown", "health_count": health, "excluded_health_caller_ids": [],
        "other_anonymous_step_caller_ids": _ordered(caller["caller_id"] for caller in extra),
        "reasons": _reason_rows(reasons, True),
    }
    outcome = "reject" if codes & {"source_selection_invalid", "source_binding_rewritten"} else "incomplete"
    scope = _scope(context, sources, manifest, raw, classification, scope_health, health_id, products, background)
    return classification, outcome, result, scope


def _actual(proof, context, sources, manifest, raw, candidate):
    classification, reasons, anonymous, products, health_id, preserved, background = _actual_sources(
        proof, context, sources, manifest, raw)
    # A producer label cannot change the provenance of finite synthetic bytes.
    reasons.add(("not_captured", None, None))
    result = {
        "schema_id": SCHEMA + "#/$defs/CheckResult", **_METADATA,
        "subject": copy.deepcopy(context["expected_subject"]),
        "proof_ref": copy.deepcopy(context["proof_source"]["evidence_ref"]),
        "proof_digest": kernel.sha256_digest(candidate.raw), "input_digests": _ordered(sources.files),
        "classification": "unknown", "excluded_health_caller_ids": [],
        "same_machine_anonymous_caller_ids": _ordered(caller["caller_id"] for caller in anonymous),
        "preserved_anonymous_caller_ids": preserved, "unbounded_shared_ip_caller_ids": background,
        "reasons": _reason_rows(reasons),
    }
    outcome = "reject" if any(reason[0] == "trace_conflict" for reason in reasons) else "incomplete"
    scope = _scope(context, sources, manifest, raw, classification, proof["health_observation"], health_id,
                   [caller["manifest_caller_id"] for caller in products if caller["manifest_caller_id"] is not None], background)
    return classification, outcome, result, scope


@kernel.register("sole_health_receipt", "retained-source-health")
def sole_health_receipt(inputs, component):
    candidate, = inputs.with_role("proof_input")
    context_document, = inputs.with_role("expected_context")
    context = context_document.json()
    if not inputs.schemas.is_valid(context, SCHEMA + "#/$defs/SoleHealthSemanticContext"):
        raise ValueError("invalid independent sole-health invocation context")
    if not inputs.schemas.is_valid(context["expected_subject"], SCHEMA + "#/$defs/Subject"):
        raise ValueError("invalid independent sole-health subject")
    proof = candidate.json()
    target = SCHEMA if context["operation_kind"] == "actual_source" else SCHEMA + "#/$defs/ModelCopyClassificationInput"
    if candidate.schema_uri != target or not inputs.schemas.is_valid(proof, target):
        raise ValueError("invalid sole-health proof structure")
    sources = _Sources(inputs)
    if sources.raw(context["proof_source"]) != candidate.raw:
        sources.errors.add("digest_mismatch")
    manifest = sources.get(context["background_manifest_source"])
    raw = sources.get(context["raw_api42_source"])
    compute = _actual if context["operation_kind"] == "actual_source" else _model
    classification, outcome, result, scope = compute(proof, context, sources, manifest, raw, candidate)
    receipt = {"schema_id": SCHEMA + "#/$defs/SoleHealthSemanticReceipt", "schema_revision": 1,
               "operation_kind": context["operation_kind"], "outcome": outcome,
               "source_classification": classification, "result": result, "scope1": scope}
    return kernel.Result(outcome, observations={"source_classification": classification}, receipt=receipt)


def compare_receipts(computed, expected):
    """Compare every member and position except the two process metadata fields."""
    def normalized(value):
        value = copy.deepcopy(value)
        if isinstance(value, dict) and isinstance(value.get("result"), dict):
            for name in _METADATA:
                value["result"].pop(name, None)
        return value
    return [] if kernel.json_equal(normalized(computed), normalized(expected)) else ["receipt: whole sole-health receipt differs"]


kernel.register_receipt_comparison("sole_health_receipt", compare_receipts)
