"""Offline index route, byte-manifest and two-view bindings.

The index appendix selects these predicates, not journal finalization. Public
metadata and derived witness projections can establish local byte bindings.
They cannot establish recorder source truth, actual provenance, request
coverage, a day verdict, price or service. No component reads producer logs or
acquires evidence. All artifact reads use the kernel's verified resolvers.
"""

from datetime import datetime, timedelta
import json
import re

from . import kernel


RUN_REPORT = kernel.SCHEMA_BASE + "wire-forms.schema.json#/$defs/RunReport"
VIEW_PAIR = kernel.SCHEMA_BASE + "operation-input.schema.json#/$defs/ViewPair"
VERIFICATION = kernel.SCHEMA_BASE + "verification-part.schema.json"
CENSUS = kernel.SCHEMA_BASE + "census-proof.schema.json"
MODE_MARKER = kernel.SCHEMA_BASE + "wire-forms.schema.json#/$defs/ModeMarker"
CONNECTION = CENSUS + "#/$defs/Connection"
MEMBER_NAME = kernel.SCHEMA_BASE + "common.schema.json#/$defs/MemberName"
INVENTORY_REF = kernel.SCHEMA_BASE + "common.schema.json#/$defs/InventoryRef"
EVIDENCE_REF = kernel.SCHEMA_BASE + "common.schema.json#/$defs/EvidenceRef"
INDEX_FIELDS = frozenset((
    "repository", "repository_id", "day", "capture_at", "producer_revision",
    "source_digest", "traversal_complete", "unknown_reasons",
    "completed_identity_sets", "ambiguous_attempts", "deleted_runs", "parts",
    "cost", "request_inventory_view",
))
REPORT_FIELDS = frozenset((
    "schema_version", "run_id", "run_attempt", "part_digest", "part", "continues", "items",
))
RECORDER_KINDS = frozenset(("job_open", "request_start", "response", "job_close", "collection_error"))
DECIMAL = re.compile(r"[1-9][0-9]*")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
ITEM_ID = re.compile(r"item-[0-9]{1,6}")
FAMILY = re.compile(r"family-[0-9]+")
REPOSITORY = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+")
REVISION = re.compile(r"[0-9a-f]{40}")
HELD_SENTINEL = re.compile(r"sentinel-[a-z0-9-]{8,64}")
PUBLIC_MEMBER = re.compile(
    r"(?:inventory/item-[0-9]{1,6}/)?"
    r"(?:index\.json|identities\.json|proof/source/[0-9a-f]{64}\.bin|"
    r"proof/(?:census|verification)/[0-9a-f]{64}/[1-9][0-9]*-[1-9][0-9]*\.json)"
)
GITHUB_JOIN_FIELDS = frozenset((
    "workflow_path", "rendered_job_name", "job_key", "runner_name", "matrix",
))
PRIVATE_FIELDS = frozenset(("evidence_ref", "inventory_artifact_ref", "coverage_ref"))
READ_ERRORS = (kernel.MemberError, kernel.DigestMismatch)


def _select_index(inputs):
    # ViewPair is also used by other operations. Its schema alone is not an
    # index selector, nor is a fixture path or a requested observation.
    descriptors = {document.document_id: (document.role, document.schema_uri)
                   for document in inputs.documents}
    return all(descriptors.get(name) == descriptor for name, descriptor in (
        ("inventory-index", ("inventory_index", None)),
        ("selected-report", ("run_report", RUN_REPORT)),
        ("verification-part", ("verification_part", VERIFICATION)),
        ("view-pair", ("operation_input", VIEW_PAIR)),
        ("source-mapping", ("source_mapping", None)),
    ))


def _json(raw):
    try:
        return kernel.strict_loads(raw)
    except kernel.JSONDefect:
        return None


def _forbidden_member(name):
    lower = name.lower()
    return ("trace" in lower.split("/") or "job-log" in lower or "job_log" in lower
            or lower.endswith((".jsonl", ".log", ".zip", ".tgz"))
            or re.search(r"\.tar[^/]*$", lower) is not None)


def _public_content(value, schemas):
    """Count recorder rows and detect private fields and typed EvidenceRefs."""
    if isinstance(value, dict):
        rows = int(value.get("kind") in RECORDER_KINDS) if isinstance(value.get("kind"), str) else 0
        private = (bool(PRIVATE_FIELDS.intersection(value))
                   or ("files" in value and "digest" in value
                       and schemas.is_valid(value, EVIDENCE_REF)))
        children = value.values()
    elif isinstance(value, list):
        rows, private = 0, False
        children = value
    else:
        return 0, False
    for child in children:
        count, forbidden = _public_content(child, schemas)
        rows += count
        private = private or forbidden
    return rows, private


def check_held_credentials(public_members_bytes, held_credentials) -> list[str]:
    """Return offending member names, never credential values or diagnostics.

    Sentinels are exact held values, not patterns for guessing credentials.
    Check both raw bytes and JSON string escaping, including ASCII-only JSON.
    """
    needles = set()
    for credential in held_credentials:
        raw = credential.encode("utf-8") if isinstance(credential, str) else credential
        if not raw:
            continue
        needles.add(raw)
        try:
            text = raw.decode("utf-8")
        except UnicodeDecodeError:
            continue
        for ascii_only in (False, True):
            needles.add(json.dumps(text, ensure_ascii=ascii_only)[1:-1].encode("utf-8"))
    return [name for name, raw in public_members_bytes.items()
            if any(needle in raw for needle in needles)]


def _matches(pattern, value):
    return isinstance(value, str) and pattern.fullmatch(value) is not None


def _held_credentials(inputs):
    """Read the optional synthetic proof input. None marks an invalid declaration.

    Only the held-credentials document declares values. Its absence declares
    none. Bundle.load_case refuses that ID under a role other than
    proof_input. Other documents, proof_input documents included, and the
    process environment are not credential sources.
    """
    try:
        document = inputs.document("held-credentials")
    except KeyError:
        return ()
    try:
        declaration = document.json()
    except kernel.JSONDefect:
        return None
    if (not isinstance(declaration, dict) or set(declaration) != {"values"}
            or not isinstance(declaration["values"], list)
            or any(not _matches(HELD_SENTINEL, value) for value in declaration["values"])):
        return None
    return declaration["values"]


def _request_id(value):
    if not isinstance(value, str):
        return False
    job, separator, sequence = value.partition("/")
    return bool(separator and kernel.is_uuid(job) and _matches(DECIMAL, sequence))


def _contains_dispatch(value):
    if isinstance(value, str):
        return "dispatch://" in value
    if isinstance(value, dict):
        return any(_contains_dispatch(key) or _contains_dispatch(child)
                   for key, child in value.items())
    return isinstance(value, list) and any(_contains_dispatch(child) for child in value)


def _computed_fields(value, schemas, *, inventory_join=False):
    """Apply contract grammars without filtering GitHub-origin values.

    The caller first validates the enclosing closed schema. Connection slots,
    cursor values and InventoryJoin text/JSON are copied from GitHub; their
    schema and byte bindings, not a text-pattern ban, constrain them.
    """
    if isinstance(value, dict):
        for key, child in value.items():
            if inventory_join and key in GITHUB_JOIN_FIELDS:
                continue
            if key == "value" and value.get("kind") == "cursor":
                continue
            if "dispatch://" in key:
                return False
            if key == "item_id" and not _matches(ITEM_ID, child):
                return False
            if key == "family" and not _matches(FAMILY, child):
                return False
            if key in ("completed_by", "request") and child is not None and not _request_id(child):
                return False
            if key == "job_instance_id" and child is not None:
                if not isinstance(child, str) or not kernel.is_uuid(child):
                    return False
            if not _computed_fields(child, schemas, inventory_join=key == "inventory_join"):
                return False
        return True
    if isinstance(value, list):
        github_slots = ()
        if value and isinstance(value[0], str) and value[0] in (
                "range", "run", "attempt", "check_suite", "job", "invocation"):
            if not schemas.is_valid(value, CONNECTION):
                return False
            if value[0] == "check_suite":
                github_slots = (3,)
            elif value[0] == "job":
                github_slots = (4, 5)
        return all(_computed_fields(child, schemas) for position, child in enumerate(value)
                   if position not in github_slots)
    return not isinstance(value, str) or "dispatch://" not in value


def _identities(value):
    if not isinstance(value, dict) or set(value) != {"jobs", "run_attempts"}:
        return False
    return all(isinstance(value[key], list) and all(
        isinstance(row, list) and len(row) == width
        and all(_matches(DECIMAL, item) for item in row) for row in value[key])
        for key, width in (("jobs", 4), ("run_attempts", 3)))


def _view_fields(view):
    """Reject malformed supplied values; absent view evidence stays incomplete."""
    if not isinstance(view, dict) or set(view) - {"inventory_ref"}:
        return False
    if "inventory_ref" not in view:
        return True
    reference = view["inventory_ref"]
    if not isinstance(reference, dict) or set(reference) - {
            "execution_digest", "item_id", "root", "result_digest"}:
        return False
    for key, value in reference.items():
        if key == "item_id" and not _matches(ITEM_ID, value):
            return False
        if key == "execution_digest" and not _matches(DIGEST, value):
            return False
        if key == "result_digest" and value is not None and not _matches(DIGEST, value):
            return False
        if key == "root":
            if not isinstance(value, dict) or set(value) - {"run_id", "run_attempt"}:
                return False
            if "run_id" in value and not _matches(DECIMAL, value["run_id"]):
                return False
            if "run_attempt" in value and (type(value["run_attempt"]) is not int
                                          or value["run_attempt"] < 1):
                return False
    return True


def _index_fields(index, schemas):
    if (not isinstance(index, dict) or set(index) - INDEX_FIELDS
            or INDEX_FIELDS - {"request_inventory_view"} - set(index)
            or _contains_dispatch(index)):
        return False
    if not (_matches(REPOSITORY, index["repository"])
            and _matches(DECIMAL, index["repository_id"])
            and isinstance(index["day"], str) and kernel.is_rfc3339_date(index["day"])
            and isinstance(index["capture_at"], str)
            and kernel.is_rfc3339_date_time(index["capture_at"])
            and _matches(REVISION, index["producer_revision"])
            and _matches(DIGEST, index["source_digest"])
            and type(index["traversal_complete"]) is bool):
        return False
    # The appendix does not fix element grammars for these diagnostic lists
    # or a nested cost encoding. Keep those encodings opaque, not guessed.
    if (any(not isinstance(index[key], list) for key in
            ("unknown_reasons", "ambiguous_attempts", "deleted_runs"))
            or not isinstance(index["cost"], dict)):
        return False
    sets = index["completed_identity_sets"]
    if not isinstance(sets, dict) or set(sets) != {"jobs", "run_attempts"}:
        return False
    for summary in sets.values():
        if (not isinstance(summary, dict) or set(summary) != {"count", "digest"}
                or type(summary["count"]) is not int or summary["count"] < 0
                or not _matches(DIGEST, summary["digest"])):
            return False
    if not isinstance(index["parts"], list) or any(
            not isinstance(part, dict) or set(part) != {"name", "digest"}
            or not schemas.is_valid(part["name"], MEMBER_NAME)
            or not _matches(DIGEST, part["digest"]) for part in index["parts"]):
        return False
    return ("request_inventory_view" not in index
            or _view_fields(index["request_inventory_view"]))


def _member_fields(name, value, schemas):
    if name == "reading-run-report.json":
        return (isinstance(value, dict) and set(value) == REPORT_FIELDS
                and schemas.is_valid(value, RUN_REPORT) and _computed_fields(value, schemas))
    if name == "mode.json":
        return schemas.is_valid(value, MODE_MARKER) and _computed_fields(value, schemas)
    if PUBLIC_MEMBER.fullmatch(name) is None:
        return False
    if "/proof/source/" in "/" + name:
        return True
    if name.endswith("identities.json"):
        return _identities(value)
    if name.endswith("index.json"):
        return _index_fields(value, schemas)
    schema = CENSUS if "/proof/census/" in "/" + name else VERIFICATION
    return schemas.is_valid(value, schema) and _computed_fields(value, schemas)


def _load_members(inputs, mapping):
    members = []
    for row in mapping["members"]:
        # The mapping's public_member/provenance/no-export labels confer no
        # authority. Its members describe public bytes, unlike controlled inputs.
        name = row["payload"]["member"]
        raw = None
        if not _forbidden_member(name):
            try:
                raw = inputs.read_bound(row["member"], row["digest"])
            except READ_ERRORS:
                pass
        members.append((row, raw))
    return members


def _location(document, members):
    found = [row for row, raw in members if raw == document.raw]
    return found[0] if len(found) == 1 else None


def _same_artifact(left, right):
    return (left is not None and right is not None
            and left["artifact_name"] == right["artifact_name"]
            and all(kernel.json_equal(left["payload"][key], right["payload"][key])
                    for key in ("run_id", "run_attempt")))


def _member_bytes(members, location, name):
    found = [raw for row, raw in members
             if _same_artifact(row, location) and row["payload"]["member"] == name]
    return found[0] if len(found) == 1 else None


def _manifest(index, location, members):
    parts = index.get("parts")
    if not isinstance(parts, list) or any(
            not isinstance(row, dict) or set(row) != {"name", "digest"}
            or not isinstance(row["name"], str) or not isinstance(row["digest"], str)
            for row in parts):
        return None
    names = [row["name"].encode("utf-8") for row in parts]
    missing, mismatched = 0, 0
    for row in parts:
        raw = _member_bytes(members, location, row["name"])
        if raw is None:
            missing += 1
        elif kernel.sha256_digest(raw) != row["digest"]:
            mismatched += 1
    digest = kernel.canonical_digest(parts)
    return {
        "part_count": len(parts), "missing_parts": missing, "mismatched_parts": mismatched,
        "duplicate_parts": len(names) - len(set(names)), "ordered": names == sorted(names),
        "source_digest_matches": index.get("source_digest") == digest,
        "recomputed_source_digest": digest,
    }


def _all_current_parts(index, location, members):
    if location is None:
        return False
    name = location["payload"]["member"]
    prefix = name.rsplit("/", 1)[0] + "/" if "/" in name else ""
    actual = {row["payload"]["member"] for row, raw in members
              if _same_artifact(row, location) and row["payload"]["member"].startswith(prefix)
              and row["payload"]["member"] not in (name, "reading-run-report.json")}
    return actual == {part["name"] for part in index["parts"]}


def _public_boundary(inputs, index, report, members, held_credentials=()):
    rows, private, unavailable = 0, False, False
    public_bytes = {}
    for member, raw in members:
        name = member["payload"]["member"]
        private = private or _forbidden_member(name)
        if raw is None:
            unavailable = True
            continue
        # Fixture member paths remain unique across historical artifacts whose
        # public member names (for example reading-run-report.json) repeat.
        public_bytes[member["member"]] = raw
        value = _json(raw)
        count, forbidden = _public_content(value, inputs.schemas)
        if value is None:
            # A recorder export must not evade the boundary as JSONL in a
            # metadata member. These are public bytes, never a producer log.
            for line in raw.splitlines():
                extra, found = _public_content(_json(line), inputs.schemas)
                count += extra
                forbidden = forbidden or found
        rows += count
        private = private or forbidden or not _member_fields(name, value, inputs.schemas)
    if held_credentials:
        private = bool(check_held_credentials(public_bytes, held_credentials)) or private
    view = index.get("request_inventory_view")
    view_shape = (isinstance(view, dict) and set(view) == {"inventory_ref"}
                  and inputs.schemas.is_valid(view["inventory_ref"], INVENTORY_REF)
                  and _view_fields(view))
    shape = (set(index) == INDEX_FIELDS and set(report) == REPORT_FIELDS
             and view_shape and not private and not rows and not unavailable)
    return shape, rows, bool(private or rows)


def _assigned(rows, item_id):
    found = [row for row in rows if row.get("item_id") == item_id]
    return found[0] if len(found) == 1 else None


def _route(report, marker, item_id, location, report_location):
    try:
        mode = marker["mode"]
        item = _assigned(report["part"]["items"], item_id)
        day = item["inventory"]["read_day"]["start"][:10]
        if mode == "seeded":
            artifact, name, report_artifact = "reading-run-report", f"inventory/{item_id}/index.json", "reading-run-report"
            kernel.check_member_name(name)
        elif mode == "operational":
            artifact, name, report_artifact = f"ci-inventory-day-{day}", "index.json", "ci-operational-inventory-report"
        else:
            return False
        run = {key: report[key] for key in ("run_id", "run_attempt")}
        return (location is not None and report_location is not None
                and kernel.json_equal({key: marker[key] for key in run}, run)
                and location["artifact_name"] == artifact
                and kernel.json_equal(location["payload"], dict(run, member=name))
                and report_location["artifact_name"] == report_artifact
                and kernel.json_equal(report_location["payload"], dict(run, member="reading-run-report.json")))
    except (KeyError, TypeError, kernel.MemberError):
        return False


def _report_history(inputs, selected, acquisition, item_id):
    reports = [document.json() for document in inputs.with_role("run_report")
               if document.schema_uri == RUN_REPORT]
    by_run = {}
    for report in reports:
        run = (report["run_id"], report["run_attempt"])
        if run in by_run or report["part_digest"] != kernel.canonical_digest(report["part"]):
            return False
        by_run[run] = report
    root = acquisition["root"]
    current, seen, successors = selected, set(), set()
    while current is not None:
        run = (current["run_id"], current["run_attempt"])
        if run in seen or not kernel.json_equal(current["part"], selected["part"]):
            return False
        seen.add(run)
        entry = _assigned(current["items"], item_id)
        if entry is None or not kernel.json_equal(entry["inventory"]["acquisition"], acquisition):
            return False
        previous = current["continues"]
        if previous is None:
            if not kernel.json_equal(dict(run_id=run[0], run_attempt=run[1]), root):
                return False
            break
        parent = by_run.get((previous["run_id"], previous["run_attempt"]))
        if parent is None:
            return False
        earlier = _assigned(parent["items"], item_id)
        old_requests = earlier["inventory"]["requests"]
        if not kernel.json_equal(entry["inventory"]["requests"][:len(old_requests)], old_requests):
            return False
        current = parent
    for report in reports:
        if not kernel.json_equal(report["part"], selected["part"]):
            continue
        previous = report["continues"]
        if previous is not None:
            key = (previous["run_id"], previous["run_attempt"])
            if key in successors:
                return False
            successors.add(key)
        elif not kernel.json_equal({key: report[key] for key in ("run_id", "run_attempt")}, root):
            return False
    return True


def _view_matches_report(inputs, index, report, mode, detail, members):
    try:
        item_id = detail["assignment_item_id"]
        item = _assigned(report["part"]["items"], item_id)
        entry = _assigned(report["items"], item_id)
        scope, inventory = item["inventory"], entry["inventory"]
        acquisition = inventory["acquisition"]
        reference = dict(acquisition, result_digest=inventory["result_digest"])
        view = index["request_inventory_view"]
        if (not inputs.schemas.is_valid(reference, INVENTORY_REF)
                or inventory["result_digest"] is None
                or not kernel.json_equal(view, {"inventory_ref": reference})
                or acquisition["item_id"] != item_id
                or acquisition["execution_digest"] != report["part"]["execution_digest"]
                or scope["repository_id"] != index["repository_id"]
                or scope["read_day"]["start"][:10] != index["day"]
                or scope["capture_at"] != index["capture_at"]
                or scope["query_profile_digest"] != inventory["query_profile_digest"]
                or scope["query_profile_digest"] != detail["pinned_profile_digest"]):
            return False
        if mode == "operational":
            execution = dict(schema_version=1, kind="operational_inventory_day", **scope)
            end = datetime.fromisoformat(scope["read_day"]["end"].replace("Z", "+00:00"))
            capture = datetime.fromisoformat(scope["capture_at"].replace("Z", "+00:00"))
            if (capture != end + timedelta(days=1) or item_id != "item-1"
                    or not kernel.json_equal(report["part"]["caps"], {"core": 1000, "graphql": 1000})
                    or len(report["part"]["items"]) != 1):
                return False
        elif mode == "seeded":
            execution = inputs.document("execution-premise").json()
            if set(execution) != {"schema_version", "demand_digest", "week", "caps", "pace_pause_used", "items"}:
                return False
        else:
            return False
        if (kernel.canonical_digest(execution) != acquisition["execution_digest"]
                or not _report_history(inputs, report, acquisition, item_id)):
            return False
        for document_id in ("census-part", "verification-part"):
            proof = inputs.document(document_id).json()
            binding = proof["binding"]
            if (proof["mode"] != mode
                    or not kernel.json_equal(binding["acquisition"], acquisition)
                    or binding["result_digest"] != inventory["result_digest"]
                    or binding["producer_revision"] != index["producer_revision"]
                    or any(not kernel.json_equal(binding[key], value) for key, value in scope.items())):
                return False
        pages = inventory["pages"]
        identities = [{key: page[key] for key in ("family", "connection", "index", "digest")}
                      for page in pages]
        ordered = sorted(identities, key=lambda page: (
            page["family"].encode("utf-8"), kernel.canonical_json(page["connection"]), page["index"]))
        if not kernel.json_equal(ordered, identities):
            return False
        connections, indices = {}, {}
        for page in pages:
            connection = [page["family"], page["connection"]]
            key = kernel.canonical_json(connection)
            connections[key] = connection
            expected_index = indices.get(key, 0)
            if page["index"] != expected_index or page["state"] != "complete":
                return False
            indices[key] = expected_index + 1
            payload = page["payload"]
            artifact = ("reading-run-report" if mode == "seeded"
                        else "ci-inventory-day-" + scope["read_day"]["start"][:10])
            found = [(row, raw) for row, raw in members
                     if kernel.json_equal(row["payload"], payload) and row["artifact_name"] == artifact]
            if len(found) != 1 or found[0][1] is None or kernel.sha256_digest(found[0][1]) != page["digest"]:
                return False
        connection_digest = kernel.canonical_digest([connections[key] for key in sorted(connections)])
        frontier = inventory["frontier"]
        result = dict(scope, connections_digest=connection_digest, pages=identities)
        return (frontier["state"] == "closed" and frontier["connections_digest"] == connection_digest
                and inventory["result_digest"] == kernel.canonical_digest(result))
    except (KeyError, TypeError, ValueError, kernel.JSONDefect):
        return False


def _views_equal(inputs, index, pair_document, artifact_document, location, members):
    pair = pair_document.json()
    if not inputs.schemas.is_valid(pair, VIEW_PAIR):
        return False
    stored = index.get("request_inventory_view")
    if (not isinstance(stored, dict) or set(stored) != {"inventory_ref"}
            or not inputs.schemas.is_valid(stored["inventory_ref"], INVENTORY_REF)
            or not kernel.json_equal(pair["request_inventory_view"], stored)
            or not kernel.json_equal(pair["day_verdict_inventory_ref"], stored["inventory_ref"])):
        return False
    try:
        resolved = inputs.resolve_evidence(pair["inventory_artifact_ref"], referrer=pair_document)
        if len(resolved) != 1 or resolved[0].raw != artifact_document.raw:
            return False
        artifact = kernel.strict_loads(resolved[0].raw)
        if set(artifact) != {"members"}:
            return False
        names = []
        for member in artifact["members"]:
            if set(member) != {"name", "digest"}:
                return False
            raw = _member_bytes(members, location, member["name"])
            if raw is None or kernel.sha256_digest(raw) != member["digest"]:
                return False
            names.append(member["name"].encode("utf-8"))
        actual = [row["payload"]["member"].encode("utf-8") for row, raw in members
                  if _same_artifact(row, location)]
        return (names == sorted(set(names)) and sorted(actual) == names
                and location is not None and location["payload"]["member"].encode("utf-8") in names)
    except (kernel.ResolutionError, kernel.JSONDefect, KeyError, TypeError):
        return False


def _witness(verification):
    jobs = verification["jobs"]
    requests = sum(job["observed_request_count"] for job in jobs)
    responses = sum(job["observed_response_count"] for job in jobs)
    digests, matches = {}, True
    for job in jobs:
        projection = {key: value for key, value in job.items() if key not in ("evidence", "reused_from")}
        projection["inventory_join"] = {key: value for key, value in job["inventory_join"].items()
                                        if key != "sources"}
        key = kernel.canonical_json(job["job"])
        matches = matches and key not in digests and job["evidence"]["witness_digests"] == []
        digests[key] = kernel.canonical_digest(projection)

    def for_jobs(identities):
        nonlocal matches
        keys = [kernel.canonical_json(identity) for identity in identities]
        if any(key not in digests for key in keys):
            matches = False
        return sorted({digests[key] for key in keys if key in digests})

    attempts = {}
    for attempt in verification["target_attempts"]:
        involved = list(attempt["new_verified_jobs"])
        for kind in ("archive", "fallback"):
            read = attempt[kind]
            if read is None:
                continue
            expected = for_jobs(read["held_jobs"])
            involved.extend(read["held_jobs"])
            matches = (matches and kernel.json_equal(read["witness_digests"], expected)
                       and kernel.json_equal(read["evidence"]["witness_digests"], expected))
        expected = for_jobs(involved)
        matches = matches and kernel.json_equal(attempt["evidence"]["witness_digests"], expected)
        key = kernel.canonical_json(attempt["target"])
        matches = matches and key not in attempts
        attempts[key] = (attempt, expected)
    summaries = set()
    for target in verification["targets"]:
        key = kernel.canonical_json(target["target"])
        for summary in target["attempts"]:
            if summary["part"] is not None:
                continue
            current = attempts.get(key)
            if current is None:
                matches = False
                continue
            attempt, expected = current
            matches = (matches and key not in summaries
                       and kernel.json_equal(summary["verifier"], verification["verifier"]["run"])
                       and summary["mode"] == verification["mode"]
                       and summary["outcome"] == attempt["outcome"]
                       and kernel.json_equal(summary["evidence"]["witness_digests"], expected))
            summaries.add(key)
    matches = matches and summaries == set(attempts)
    return {"requests": requests, "responses": responses, "projection_matches": bool(matches)}


@kernel.register("population_binding", "index-route-and-views", selector=_select_index)
def population_binding(inputs, component):
    held_credentials = _held_credentials(inputs)
    if held_credentials is None:
        return kernel.Result("reject", observations={"r5_credit": False})
    report_document = inputs.document("selected-report")
    index_document = inputs.document("inventory-index")
    report, index = report_document.json(), index_document.json()
    mapping = inputs.document("source-mapping").json()
    marker = inputs.document("selected-marker").json()
    detail = mapping["selected_predicate_detail"]
    members = _load_members(inputs, mapping)
    location = _location(index_document, members)
    manifest = _manifest(index, location, members)
    shape, recorder_rows, forbidden = _public_boundary(inputs, index, report, members, held_credentials)
    route = _route(report, marker, detail["assignment_item_id"], location, _location(report_document, members))
    view_matches = _view_matches_report(inputs, index, report, marker["mode"], detail, members)
    equal = _views_equal(inputs, index, inputs.document("view-pair"),
                         inputs.document("inventory-artifact"), location, members)
    witness = _witness(inputs.document("verification-part").json())
    observations = {
        "index_exported_recorder_rows": recorder_rows,
        "index_public_shape_valid": shape,
        "index_route_valid": route,
        "index_view_matches_report": view_matches,
        "index_views_equal": equal,
        "index_witness": witness,
        "r5_credit": False,
    }
    if manifest is not None:
        observations["index_manifest"] = manifest
    if forbidden or not route:
        return kernel.Result("reject", observations=observations)
    complete = (shape and view_matches and equal and witness["projection_matches"]
                and manifest is not None and manifest["missing_parts"] == 0
                and manifest["mismatched_parts"] == 0 and manifest["duplicate_parts"] == 0
                and manifest["ordered"] and manifest["source_digest_matches"]
                and _all_current_parts(index, location, members))
    if complete:
        return kernel.Result("accept", observations=observations)
    return kernel.Result("incomplete", reasons=[("source_coverage", detail["assignment_item_id"])],
                         observations=observations)
