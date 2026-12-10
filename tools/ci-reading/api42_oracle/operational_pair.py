"""Offline operational-pair admission (OPAIR01–05) and repository inventory (K03).

A pair retains provenance.json, mode.json, reading-run-report.json and the day
artifact's index.json and members. Expected context independently fixes the
repository, branch, workflow, accepted revisions, profile, run and attempt.
The index must manifest every retained day-artifact member with its exact bytes.
Each complete page names one physical request of its payload's run and attempt.
Closed data requires recomputed page keys, ordering, connection/result digests,
retained page bytes and completed identity summaries. Missing earlier-run
artifacts cannot acquire credit from same-name current-run bytes.

An optional closed ``retained-artifacts.json`` registry binds earlier-run
artifacts in the private pair directory through the four allowed pod GET routes
and exact local SHA-256 digests, under the same repository, workflow, branch
and source-revision checks. Current files never stand in for earlier runs.

Journal parts use the existing journal appendix routes and schemas. Public
JobWitness projections bind counts, request identities, metadata joins and
LogRead results. They are not producer logs. Final claims require the retained
public source, call, released-path and history evidence, not just state labels.
The census reduction reuses the journal validator. No private producer-log or
controlled-attempt input is synthesized. An open request census does not
invalidate independently closed acquisition data.

Private expected-context ``release_pins`` are independently built from reviewed
source (revision, fixed reader path, raw reader digest, source-defined profile
digest and approval reference). A phase's reader_release binds the full raw
reader bytes under proof/source/<sha256>.bin, retained once and reused by exact
historical reference. No contents API, envelope, AST allowlist or producer-only
source companion qualifies a release. Any unqualified phase (missing pin,
missing member, bytes mismatch, profile mismatch or non-matching revision pin)
denies phase credit without adding a new public state or reason, so an asserted
complete or terminal journal that relies on it is refused under OPAIR03; each
historical revision uses its own pin. Derived fixture pins qualify only the
labelled fixture, never a genuine reviewed release.

Artifact/member-name qualification requires the writer's delivered table at a
named commit. This module does not invent a traversal filename or an allowlist.
No fixture, local binding or provenance label proves actual service or R5.

Mapped-repository validation requires an observed T0 mapping. Later additions
have separate statuses and cannot remove required members or erase their
results. Repository exclusions are not inputs: exclude-once applies only to
workflow runs and caller IDs. Immutable IDs are distinct across repositories.
Only cybermonklabs/legion, with its pinned ID and default branch, carries the
capacity-replay stream and legacy windows; every other repository is
inventory/control-only, and the shared reader stays parameterized. Synthetic
measurement binding is reported separately from unproved actual service.
"""

from collections import defaultdict
import copy
import datetime
import os
from pathlib import Path
import re
import stat

from . import core, journal, kernel, operational
from .index import _identities as _identity_rows_shape


_REVISION = re.compile(r"[0-9a-fA-F]{40}")
_DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
_ID = re.compile(r"[1-9][0-9]*")
_REPOSITORY = re.compile(r"[^/\s]+/[^/\s]+")
_WORKFLOW = ".github/workflows/ci-reading.yaml"
# Only this public repository carries capacity replay and legacy windows.
# The class validator fixes that role; the shared reader stays parameterized.
_CAPACITY_REPOSITORY = "cybermonklabs/legion"
_CAPACITY_IDENTITY = {"repository_id": "1146927990", "default_branch": "main"}
_REPORT, _MARKER = "reading-run-report.json", "mode.json"
_REGISTRY = "retained-artifacts.json"
_REGISTRY_SCHEMA = Path(__file__).resolve().parent.parent / "retained-artifacts.schema.json"
_ARTIFACT_NAMES = {"mode_marker": "ci-reader-mode", "run_report": "ci-operational-inventory-report"}
_PAIR_FILES = ("provenance.json", _MARKER, _REPORT, "index.json")
_INDEX_FIELDS = {
    "repository", "repository_id", "day", "capture_at", "producer_revision", "source_digest",
    "traversal_complete", "unknown_reasons", "completed_identity_sets", "ambiguous_attempts",
    "deleted_runs", "parts", "cost", "request_inventory_view",
}
_COST_FIELDS = {"raw_requests", "charged_rest_units", "graphql_points", "unknown_requests"}
# The contract owner's closed set of InventoryIndex.unknown_reasons codes.
_UNKNOWN_REASONS = frozenset((
    "ambiguous_identity", "capped_listing", "deleted_or_inaccessible_run", "missing_history_boundary",
    "missing_required_timestamp", "non_page_frontier_cause", "raw_job_pagination_open",
    "traversal_incomplete", "unclosed_cursor",
))
# Operational routes of the journal appendix, where the item prefix is empty.
_PROOF = re.compile(r"proof/(census|verification)/([0-9a-f]{64})/([1-9][0-9]*)-([1-9][0-9]*)\.json")
_PROOF_SCHEMAS = {"census": "census-proof.schema.json", "verification": "verification-part.schema.json"}
# Release pins are independently supplied from reviewed source. A missing pin
# or member is unverified; disagreement with a found pin invalidates the phase.
_RELEASE_FIELDS = ("producer_revision", "reader_path", "reader_source_digest", "query_profile_digest", "approval_ref")
_RELEASE_ISSUES = {
    "release_pin_missing": "unverified",
    "release_member_missing": "unverified",
    "release_source_differs": "invalid",
    "release_profile_differs": "invalid",
    "release_bytes_differ": "invalid",
}
# J18's pinned verification-plan bound, not a value read from a source envelope.
_TARGETS_PER_VERIFIER = 1


class Refusal(ValueError):
    def __init__(self, check, detail):
        super().__init__(detail)
        self.check = check


def _require(condition, check, detail):
    if not condition:
        raise Refusal(check, detail)


def _matches(pattern, value):
    return isinstance(value, str) and pattern.fullmatch(value) is not None


def _closed(value, required, optional=(), *, check):
    _require(isinstance(value, dict) and set(required) <= set(value)
             and not (set(value) - set(required) - set(optional)), check, "The object has an invalid member set.")


def _proof_kind(name):
    """Return the journal part kind that a member route names, or None."""
    for kind in _PROOF_SCHEMAS:
        if name.startswith(f"proof/{kind}/"):
            return kind
    return None


def _run(value):
    return {key: value[key] for key in ("run_id", "run_attempt")}


def _context(value):
    _closed(value, ("repository", "repository_id", "default_branch", "workflow_path",
                    "accepted_source_revisions", "query_profile_digest",
                    "expected_run_id", "expected_run_attempt"), ("release_pins",), check="OPAIR01")
    _require(_matches(_REPOSITORY, value["repository"]) and _matches(_ID, value["repository_id"])
             and isinstance(value["default_branch"], str) and bool(value["default_branch"])
             and isinstance(value["workflow_path"], str) and bool(value["workflow_path"]),
             "OPAIR01", "The expected repository, branch or workflow is invalid.")
    revisions = value["accepted_source_revisions"]
    _require(isinstance(revisions, list) and bool(revisions)
             and all(_matches(_REVISION, revision) for revision in revisions)
             and len(set(revisions)) == len(revisions)
             and _matches(_DIGEST, value["query_profile_digest"]),
             "OPAIR04", "The accepted revisions or query profile are invalid.")
    _require(_matches(_ID, value["expected_run_id"])
             and type(value["expected_run_attempt"]) is int and value["expected_run_attempt"] == 1,
             "OPAIR01", "The expected run ID and attempt 1 are required.")
    pins = value.get("release_pins", [])
    _require(isinstance(pins, list), "OPAIR04", "release_pins must be an array.")
    revisions = []
    for pin in pins:
        _closed(pin, _RELEASE_FIELDS, check="OPAIR04")
        _require(_matches(_REVISION, pin["producer_revision"])
                 and pin["reader_path"] == "tools/ci-reading/ci-reading.py"
                 and all(_matches(_DIGEST, pin[name]) for name in ("reader_source_digest", "query_profile_digest"))
                 and isinstance(pin["approval_ref"], str) and bool(pin["approval_ref"].strip()),
                 "OPAIR04", "A release pin has an invalid revision, reader path, digest or approval reference.")
        revisions.append(pin["producer_revision"])
    _require(revisions == sorted(set(revisions)), "OPAIR04", "release_pins must be sorted by unique producer_revision.")


def _regular_bytes(path):
    path = Path(os.path.abspath(path))
    for component in (*reversed(path.parents), path):
        _require(not component.is_symlink(), "OPAIR02", "Retained paths must not contain symlinks.")
    _require(stat.S_ISREG(path.stat().st_mode), "OPAIR02", "A retained member is not a regular file.")
    return path.read_bytes()


def _tree(directory):
    """Return the retained root and the relative path of every retained file."""
    root = Path(os.path.abspath(directory))
    _require(root.is_dir() and not root.is_symlink(), "OPAIR02", "The retained directory is unavailable.")
    retained = set()
    for current, dirs, files in os.walk(root, followlinks=False):
        for name in dirs + files:
            _require(not (Path(current) / name).is_symlink(), "OPAIR02", "Retained files must not be symlinks.")
        retained.update((Path(current) / name).relative_to(root).as_posix() for name in files)
    return root, retained


def _report(valid=False, *, state=None, closed=False, unverified=(), errors=()):
    return {"valid": valid, "state": state, "closed_data_credit": closed, "r7_data_closed": closed,
            "r5_credit": False, "serves_seeded": False, "c_production_two_day_pass": False,
            "unverified": list(unverified), "errors": list(errors)}


def _gap(detail):
    return {"check": "OPAIR03", "detail": detail}


def _chain(report, root, identity):
    """Return the first and last earlier runs whose artifacts can hold this acquisition's bytes."""
    previous = report["continues"]
    if previous is None:
        return None
    _require(previous["run_attempt"] == 1 and root["run_attempt"] == 1
             and int(root["run_id"]) <= int(previous["run_id"]) < int(identity["run_id"]),
             "OPAIR01", "A continuation names an earlier attempt-1 run of the same root.")
    return int(root["run_id"]), int(previous["run_id"])


def _index_values(index):
    cost = index["cost"]
    _require(isinstance(cost, dict) and set(cost) == _COST_FIELDS
             and all(value is None or type(value) is int and value >= 0 for value in cost.values()),
             "OPAIR02", "The index cost holds exactly four counts, each a non-negative integer or null.")
    sets = index["completed_identity_sets"]
    _require(isinstance(sets, dict) and set(sets) == {"jobs", "run_attempts"}
             and all(isinstance(summary, dict) and set(summary) == {"count", "digest"}
                     and type(summary["count"]) is int and summary["count"] >= 0
                     and _matches(_DIGEST, summary["digest"]) for summary in sets.values())
             and isinstance(index["ambiguous_attempts"], list) and isinstance(index["deleted_runs"], list),
             "OPAIR02", "The completed identity sets or diagnostic lists are malformed.")
    reasons = index["unknown_reasons"]
    _require(isinstance(reasons, list) and all(isinstance(code, str) and code in _UNKNOWN_REASONS for code in reasons)
             and reasons == sorted(set(reasons), key=lambda code: code.encode("utf-8"))
             and type(index["traversal_complete"]) is bool and (reasons == []) == index["traversal_complete"],
             "OPAIR03", "The unknown reasons must be sorted unique adopted codes, empty exactly when the traversal is complete.")


def _pages(scope, inventory, identity, chain, files, closed):
    """Check page rows and bytes; return each earlier run whose page bytes this pair does not retain."""
    pages = inventory["pages"]
    requests = inventory["requests"]
    request_keys = [core._request_key(request) for request in requests]
    _require(request_keys == sorted(set(request_keys)), "OPAIR02", "Physical requests must be unique and canonically ordered.")
    for request in requests:
        units = [(kernel.canonical_json(core.canonical_root(unit[0])), unit[1]) for unit in request["units"]]
        _require(units == sorted(set(units)) and (not units or request["k"] == len(units)),
                 "OPAIR02", "The request's attempted units or packed width do not recompute.")
    keys = [(page["family"].encode("utf-8"), kernel.canonical_json(page["connection"]), page["index"])
            for page in pages]
    _require(keys == sorted(set(keys)), "OPAIR02", "Pages must be unique and in family, connection and index order.")
    outside = set()
    for page in pages:
        connection = page["connection"]
        _require(kernel.json_equal(core.canonical_root(connection), connection)
                 and connection[1] == scope["repository_id"],
                 "OPAIR02", "A page connection is not a canonical root of this repository.")
        if page["state"] != "complete":
            continue
        payload = page["payload"]
        owner = (payload["run_id"], payload["run_attempt"], page["completed_by"])
        completing = [row for row in requests if core._request_identity(row) == owner]
        _require(len(completing) == 1 and completing[0]["family"] == page["family"]
                 and [connection, page["index"]] in completing[0]["units"],
                 "OPAIR02", "A complete page must name exactly one physical request of the payload's run and attempt "
                            "that attempted the page.")
        run = _run(payload)
        raw = files.get((run["run_id"], run["run_attempt"], payload["member"]))
        if kernel.json_equal(run, identity):
            _require(raw is not None and kernel.sha256_digest(raw) == page["digest"],
                     "OPAIR02", "A page's bytes are absent from this run's artifact or differ from its digest.")
            continue
        _require(chain is not None and run["run_attempt"] == 1
                 and chain[0] <= int(run["run_id"]) <= chain[1],
                 "OPAIR02", "A page payload names a run outside this acquisition's chain.")
        if raw is None:
            outside.add((int(run["run_id"]), run["run_attempt"]))
        else:
            _require(kernel.sha256_digest(raw) == page["digest"],
                     "OPAIR02", "A retained earlier page differs from its page digest.")
    if not closed:
        return []
    entries = []
    for position, page in enumerate(pages):
        first = position == 0 or keys[position - 1][:2] != keys[position][:2]
        last = position + 1 == len(pages) or keys[position + 1][:2] != keys[position][:2]
        _require(page["index"] == (0 if first else pages[position - 1]["index"] + 1)
                 and (page["next"] is None) == last,
                 "OPAIR02", "Each connection's pages must run from index 0 to one terminal page.")
        entries.append({"source_domain": "runtime", "family": page["family"], "connection": page["connection"]})
    frontier = inventory["frontier"]
    recomputed = core.connection_set({"domain": "runtime", "entries": entries})
    completed = operational._instant(frontier["read_completed_at"])
    _require(frontier["connections_digest"] == kernel.canonical_digest(recomputed)
             and completed is not None and completed >= operational._instant(scope["capture_at"]),
             "OPAIR02", "The frontier's connections digest or completion time does not recompute.")
    return [_gap(f"Page bytes are in the artifact of run {run_id} attempt {attempt}, which this pair does not hold.")
            for run_id, attempt in sorted(outside)]


def _identity_rows(index, values):
    """Recompute completed_identity_sets from the one retained identity-row member.

    Return False when no single member holds identity rows: a supplied count
    and digest then prove nothing.
    """
    found = [value for value in values.values() if _identity_rows_shape(value)]
    if len(found) != 1:
        return False
    summary = {}
    for name, rows in found[0].items():
        _require(all(row[0] == index["repository_id"] for row in rows),
                 "OPAIR02", "An identity row names another repository.")
        encoded = sorted({kernel.canonical_json(row) for row in rows})
        summary[name] = {"count": len(encoded), "digest": kernel.sha256_digest(b"\n".join(encoded))}
    _require(kernel.json_equal(summary, index["completed_identity_sets"]),
             "OPAIR02", "The completed identity sets differ from the retained identity rows.")
    return True


def _references(value):
    """Yield each bound artifact member reference inside a journal part."""
    if isinstance(value, dict):
        payload = value.get("payload")
        if (set(value) == {"payload", "digest"} and isinstance(payload, dict)
                and set(payload) == {"run_id", "run_attempt", "member"}):
            yield value
            return
        for name, child in value.items():
            # Release bytes have their own missing-versus-invalid admission
            # rule; the generic reference check must not preempt that rule.
            if name != "reader_release":
                yield from _references(child)
    elif isinstance(value, list):
        for child in value:
            yield from _references(child)


class _PublicJournalEvidence(journal._Evidence):
    """Journal evidence for a public consumer of retained artifacts.

    The producer adapter's logs, controlled attempt records and released-source
    companions are not inputs. Attempts, witnesses and the released path are
    checked from retained metadata, markers, reports and derived JobWitness
    projections of this run or of a registry-bound earlier run.
    """

    def __init__(self, files, runs, expected, schemas):
        self.files, self.runs, self.expected, self.schemas = files, runs, expected, schemas
        self.cache, self.spans, self.witness_results, self.witnesses = {}, {}, {}, {}
        self.nonpublic_by_digest, self.attempts, self.calls, self.logs, self.records = {}, {}, {}, {}, {}
        self.release_pins = {pin["producer_revision"]: pin for pin in expected.get("release_pins", [])}
        self.values = []
        for key in sorted(files):
            if key[2].startswith("proof/source/"):
                try:
                    self.values.append(("raw_response", kernel.strict_loads(files[key])))
                except kernel.JSONDefect:
                    pass

    def bound(self, reference):
        if reference is None:
            raise journal._Missing("A required member reference is absent.")
        payload = reference["payload"]
        raw = self.files.get((payload["run_id"], payload["run_attempt"], payload["member"]))
        if raw is None:
            raise journal._Missing(f"run {payload['run_id']} attempt {payload['run_attempt']} member "
                                   f"{payload['member']} has no retained binding in this pair")
        if kernel.sha256_digest(raw) != reference["digest"]:
            raise journal._Missing(f"run {payload['run_id']} member {payload['member']} differs from its reference")
        return raw

    def slice(self, source, *, allow_nonpublic=False):
        """Select retained raw metadata only, never another assertion of the claim."""
        reference = source["member"]
        if allow_nonpublic or reference["payload"]["member"] != "proof/source/" + reference["digest"][7:] + ".bin":
            raise journal._Missing("A source slice must select retained raw metadata.")
        return super().slice(source)

    def report(self, run):
        raw = self.files.get((run["run_id"], run["run_attempt"], _REPORT))
        if raw is None:
            raise journal._Missing(f"The report of run {run['run_id']} attempt {run['run_attempt']} "
                                   "has no retained binding in this pair.")
        return kernel.strict_loads(raw)

    def part(self, reference, kind):
        """Load one journal part after its route, schema, claim and source-revision checks."""
        value = self.value(reference)
        payload = reference["payload"]
        route = _PROOF.fullmatch(payload["member"])
        invocation = value.get("produced_by" if kind == "census" else "verifier") if isinstance(value, dict) else None
        _require(route is not None and route[1] == kind and isinstance(invocation, dict)
                 and "sha256:" + route[2] == value["claim"]["claim_digest"]
                 and kernel.json_equal(invocation["run"], _run(payload))
                 and kernel.json_equal(invocation["run"], {"run_id": route[3], "run_attempt": int(route[4])}),
                 "OPAIR02", "A retained journal part's route differs from its claim and run.")
        if self.schemas is not None:
            error = self.schemas.first_error(value, _PROOF_SCHEMAS[kind])
            _require(error is None, "OPAIR02", f"{_PROOF_SCHEMAS[kind]}: {error}")
        metadata = self.runs.get((payload["run_id"], payload["run_attempt"]))
        _require(journal._claim_digest(value) == value["claim"]["claim_digest"]
                 and value["mode"] == invocation["mode"] == "operational"
                 and metadata is not None and metadata["head_sha"] == value["binding"]["producer_revision"],
                 "OPAIR03", "A retained journal part's claim, mode or executed source revision does not recompute.")
        return value

    def eligible(self, invocation, mode, binding, *, attempt=True):
        """Derive a served same-mode attempt from its marker, report, metadata and call witnesses."""
        try:
            run = invocation["run"]
            metadata = self.runs.get((run["run_id"], run["run_attempt"]))
            if (mode != "operational" or invocation["mode"] != mode or run["run_attempt"] != 1
                    or metadata is None or metadata["head_sha"] not in self.expected["accepted_source_revisions"]):
                return False
            marker, report = self.value(invocation["marker"]), self.value(invocation["report"])
            entry = next(row for row in report["items"] if row["item_id"] == binding["acquisition"]["item_id"])
            if (not kernel.json_equal(marker, {"mode": mode, **run}) or not kernel.json_equal(_run(report), run)
                    or report["part"]["execution_digest"] != binding["acquisition"]["execution_digest"]
                    or entry["unread_reason"] == "budget_paused"
                    or attempt and not self.witnessed(invocation["call_sources"])):
                return False
            return any(isinstance(row, dict) and str(row.get("id")) == run["run_id"] and row.get("run_attempt") == 1
                       and str(row["repository"]["id"]) == binding["repository_id"]
                       and row.get("path") == binding["workflow_path"] and row.get("event") == "schedule"
                       and row.get("head_sha") == metadata["head_sha"]
                       and row.get("head_branch") == self.expected["default_branch"]
                       for row in self.slices(invocation["attempt_sources"]))
        except (journal._Missing, ValueError, LookupError, TypeError, AttributeError, StopIteration):
            return False

    def call(self, request):
        """Return a valid public witness that holds this physical request, or None."""
        if request is None:
            return None
        key = journal._request_key(request)
        return next((witness for witness in self.witnesses.values() if self.witness(witness)[0]
                     and any(journal._request_key(row) == key for row in witness["request_ids"])), None)

    def witness(self, witness):
        """Check a public JobWitness projection and its independent metadata joins."""
        cache_key = kernel.canonical_json(witness)
        if cache_key in self.witness_results:
            return self.witness_results[cache_key]
        digest = journal._witness_digest(witness)
        self.witness_results[cache_key] = False, False
        try:
            job, join = witness["job"], witness["inventory_join"]
            sources = self.slices(join["sources"]) + self.slices(witness["evidence"]["source_rows"])
            fields = (("workflow_path", "workflow_path"), ("job_key", "job_key"), ("matrix", "matrix"),
                      ("name", "rendered_job_name"), ("runner_name", "runner_name"),
                      ("started_at", "job_started_at"), ("job_instance_id", "job_instance_id"))
            joined = join["workflow_path"] == self.expected["workflow_path"] and any(
                isinstance(source, dict) and str(source.get("id")) == job["job_id"]
                and str(source.get("run_id")) == job["run"]["run_id"]
                and source.get("run_attempt") == job["run"]["run_attempt"]
                and str(source.get("repository_id")) == self.expected["repository_id"]
                and str(source.get("runner_id")) == join["runner_id"]
                and all(kernel.json_equal(source.get(left), join[right]) for left, right in fields)
                for source in sources)
            if not joined:
                return self.witness_results[cache_key]
            requests = witness["request_ids"]
            keys = [journal._request_key(request) for request in requests]
            sequences = []
            for request in requests:
                instance, sequence = request["request"].rsplit("/", 1)
                if not kernel.json_equal(_run(request), job["run"]) or instance != join["job_instance_id"]:
                    self.witness_results[cache_key] = False, True
                    return self.witness_results[cache_key]
                sequences.append(int(sequence))
            count = len(requests)
            valid = (witness["state"] == "verified" and witness["evidence"]["witness_digests"] == []
                     and all(_matches(_DIGEST, witness[name]) for name in
                             ("log_digest", "job_open_digest", "job_close_digest", "close_observation_digest"))
                     and keys == sorted(set(keys)) and sequences == list(range(1, count + 1))
                     and witness["expected_request_count"] == witness["observed_request_count"] == count
                     and witness["expected_response_count"] == witness["observed_response_count"] == count
                     and witness["last_request_seq"] == witness["observed_last_request_seq"] == count
                     and witness["close_observation_digest"] == witness["recomputed_observation_digest"]
                     and not any(witness[name] for name in
                                 ("unacknowledged_ids", "sequence_gaps", "missing_responses",
                                  "conflicting_observation_ids", "collection_error_ids")))
            if witness["reused_from"] is not None:
                earlier = self.value(witness["reused_from"])
                prior = [row for row in earlier["jobs"] if journal._witness_digest(row) == digest]
                valid = valid and bool(prior) and self.witness(prior[0])[0]
            self.witness_results[cache_key] = bool(valid), True
        except (journal._Missing, ValueError, LookupError, TypeError, AttributeError):
            pass
        return self.witness_results[cache_key]

    def release_issue(self, phase, binding):
        """Return the owner's named unverified/invalid release issue, or None.

        This one predicate owns mismatch classification for the pair validator.
        The reader member contains raw released bytes, never a decoded envelope
        or a producer-only companion. Every historical part uses its own pin.
        """
        pin = self.release_pins.get(binding["producer_revision"])
        if pin is None:
            return "release_pin_missing"
        if pin["reader_source_digest"] != binding["reader_source_digest"]:
            return "release_source_differs"
        if pin["query_profile_digest"] != binding["query_profile_digest"]:
            return "release_profile_differs"
        reference = phase["reader_release"]
        if reference is None:
            return "release_member_missing"
        payload = reference["payload"]
        raw = self.files.get((payload["run_id"], payload["run_attempt"], payload["member"]))
        if raw is None:
            return "release_member_missing"
        digest = kernel.sha256_digest(raw)
        if (digest != reference["digest"] or digest != binding["reader_source_digest"]
                or payload["member"] != "proof/source/" + digest[7:] + ".bin"):
            return "release_bytes_differ"
        return None

    def phase_inputs_valid(self, phase, binding):
        """Check retained zero-item-send phase inputs, metadata and call witnesses.

        All field-dependent operations stay inside this guard. Missing evidence
        cannot prove a phase and cannot crash terminal-UNKNOWN reduction.
        """
        try:
            report = self.value(phase["phase_input_report"])
            selected = journal._Evidence.slice(self, phase["phase_input_part"])
            sources = self.slices(phase["attempt_sources"])
            for retained in phase["retained_pages"]:
                self.bound(retained["bytes"])
            run = phase["run"]
            source_matches = any(isinstance(row, dict) and str(row.get("id")) == run["run_id"]
                                 and row.get("run_attempt") == run["run_attempt"]
                                 and str(row["repository"]["id"]) == binding["repository_id"]
                                 and row.get("path") == binding["workflow_path"]
                                 and row.get("head_sha") == binding["producer_revision"] for row in sources)
            calls_match = all(kernel.json_equal(self.witnesses[digest]["job"]["run"], run)
                              for digest in phase["call_sources"])
            return (kernel.json_equal(selected, report["part"]) and source_matches and calls_match
                    and bool(phase["retained_pages"]) and phase["observed_item_sends"] == 0
                    and self.witnessed(phase["call_sources"]))
        except (journal._Missing, ValueError, LookupError, TypeError, AttributeError):
            return False

    def phase_valid(self, phase, binding):
        """Prove a public phase without producer-only source_utf8 or controlled attempts."""
        try:
            return self.release_issue(phase, binding) is None and self.phase_inputs_valid(phase, binding)
        except (journal._Missing, ValueError, LookupError, TypeError, AttributeError):
            return False

    def phase(self, part):
        """Check the asserting part's own phase; exclusions bind their exact run separately."""
        try:
            return (kernel.json_equal(part["phase"]["run"], part["verifier"]["run"])
                    and self.phase_valid(part["phase"], part["binding"]))
        except (ValueError, LookupError, TypeError):
            return False

    def phase_references(self, part):
        """Verify every retained page and report reference carried by the phase object."""
        phase = part["phase"]
        if phase["phase_input_report"] is not None:
            report = self.value(phase["phase_input_report"])
            if phase["phase_input_part"] is not None:
                selected = journal._Evidence.slice(self, phase["phase_input_part"])
                _require(kernel.json_equal(selected, report["part"]),
                         "OPAIR03", "The phase input slice differs from its bound predecessor report.")
        self.slices(phase["attempt_sources"])
        for retained in phase["retained_pages"]:
            self.bound(retained["bytes"])

def _journal_history(evidence, part, report):
    """Return the claim's verification parts, census parts and report chain, oldest first."""
    parts = [part]
    while parts[0]["previous"] is not None:
        earlier = evidence.part(parts[0]["previous"], "verification")
        _require(journal._run_key(earlier["verifier"]["run"]) < journal._run_key(parts[0]["verifier"]["run"]),
                 "OPAIR03", "A verification history must move to strictly earlier runs.")
        parts.insert(0, earlier)
    if part["census"] is None:
        raise journal._Missing("The final verification part names no census part.")
    censuses = [evidence.part(part["census"], "census")]
    while censuses[0]["previous"] is not None:
        earlier = evidence.part(censuses[0]["previous"], "census")
        _require(journal._run_key(earlier["produced_by"]["run"]) < journal._run_key(censuses[0]["produced_by"]["run"]),
                 "OPAIR03", "A census history must move to strictly earlier runs.")
        censuses.insert(0, earlier)
    # The oldest retained copy of a witness is its first read.
    for value in parts:
        for witness in value["jobs"]:
            evidence.witnesses.setdefault(journal._witness_digest(witness), witness)
    reports = [report]
    while reports[0]["continues"] is not None:
        previous = reports[0]["continues"]
        _require(journal._run_key(previous) < journal._run_key(reports[0]),
                 "OPAIR01", "A continuation must name a strictly earlier run.")
        reports.insert(0, evidence.report(previous))
    return parts, censuses, reports


def _derive_journal(evidence, reports, censuses, parts):
    """Derive the journal state from retained public evidence, in journal_progress order.

    Return the derived state, each derived target state and the newest census
    row. Missing public evidence leaves the journal open, never complete.
    """
    selected = parts[-1]
    binding, mode, claim = selected["binding"], selected["mode"], selected["claim"]
    item_id = binding["acquisition"]["item_id"]
    first = journal._run_key(claim["first_verifier"])
    for value in (*censuses, *parts):
        _require(kernel.json_equal(value["claim"], claim)
                 and all(cause["cause_digest"] == kernel.canonical_digest(
                             {"claim_digest": claim["claim_digest"], "subject": cause["subject"]})
                         for cause in value.get("causes", ()))
                 and not any(journal._run_key(row["target"]) == first for row in value.get("targets", ())),
                 "OPAIR03", "A retained journal part changes the claim, a cause identity or the first-verifier exclusion.")
    entries = []
    for report in reports:
        entry = next(row for row in report["items"] if row["item_id"] == item_id)
        inventory = entry["inventory"]
        _require(kernel.json_equal(inventory["acquisition"], binding["acquisition"])
                 and report["part_digest"] == kernel.canonical_digest(report["part"])
                 and inventory["query_profile_digest"] == binding["query_profile_digest"]
                 and (inventory["result_digest"] is None
                      or inventory["result_digest"] == journal._result_digest(report, entry))
                 and (not entries or kernel.json_equal(inventory["requests"][:len(entries[-1][1])], entries[-1][1])),
                 "OPAIR03", "The retained report chain changes the acquisition or drops a paid request.")
        entries.append((journal._run_key(report), inventory["requests"]))
    _require(reports[0]["continues"] is None and kernel.json_equal(_run(reports[0]), binding["acquisition"]["root"]),
             "OPAIR01", "The retained report chain does not start at the acquisition root.")
    before = [requests for key, requests in entries if key < first]
    _require(bool(before) and all(kernel.json_equal(requests, before[-1]) for key, requests in entries if key >= first),
             "OPAIR03", "A run at or after the first verifier added an item request under the claim.")
    fence = operational._instant(claim["fence"])
    starts = [operational._instant(row.get("run_started_at"))
              for invocation in [value["produced_by"] for value in censuses] + [value["verifier"] for value in parts]
              if journal._run_key(invocation["run"]) == first
              for row in evidence.slices(invocation["attempt_sources"])
              if isinstance(row, dict) and str(row.get("id")) == claim["first_verifier"]["run_id"]]
    _require(bool(starts) and all(start is not None and start <= fence for start in starts)
             and all(operational._instant(value["phase"]["started_at"]) >= fence for value in parts),
             "OPAIR03", "Retained first-verifier metadata and phase starts do not support the fixed fence.")
    history = []
    for census in censuses:
        row, possible, discovered = journal._census(evidence, census)
        history.append(row)
    census_state, causes = history[-1]["state"], history[-1]["causes"]
    supplied = {journal._run_key(row["target"]): row for row in selected["targets"]}
    known = {journal._run_key(request) for request in entries[-1][1]}
    targets = {key: {"target": journal._run(key), "state": "pending"}
               for key in (possible | set(supplied) | known) - {first}}
    failures, verified = defaultdict(set), {}
    source_ok = census_state == "closed"
    report_runs = {key for key, _ in entries}
    for part in parts:
        invocation = part["verifier"]
        identity = journal._run_key(invocation["run"])
        _require(identity in report_runs, "OPAIR03", "A verifier's report is outside the retained continuation chain.")
        if not evidence.eligible(invocation, mode, part["binding"]):
            continue
        _require(len(part["target_attempts"]) <= _TARGETS_PER_VERIFIER, "OPAIR03", "A verifier run may attempt at most one target.")
        by_digest = {journal._witness_digest(witness): witness for witness in part["jobs"]}
        for attempt in part["target_attempts"]:
            target = journal._run_key(attempt["target"])
            targets.setdefault(target, {"target": journal._run(target), "state": "pending"})
            oldest = journal.select_target(list(targets.values()))
            reads = [attempt[kind] for kind in ("archive", "fallback") if attempt[kind] is not None]
            _require((oldest is None or journal._run_key(oldest) == target)
                     and journal.log_read_plan_valid(attempt, [row["job"] for row in verified.values()])
                     and all(journal._run_key(request) == identity for read in reads for request in read["request_ids"]),
                     "OPAIR03", "A verifier attempt skips the oldest live target or breaks its log-read bound.")
            if not reads or not all(_log_read_valid(evidence, read, invocation, by_digest, fence) for read in reads):
                continue
            digests = {digest for read in reads for digest in read["witness_digests"]}
            new = set()
            for witness in part["jobs"]:
                if journal._run_key(witness["job"]["run"]) != target or witness["reused_from"] is not None:
                    continue
                valid, joined = evidence.witness(witness)
                source_ok = source_ok and joined
                if (valid and journal._witness_digest(witness) in digests
                        and kernel.json_equal(witness["first_read_by"], invocation["run"])):
                    verified[journal._job_key(witness["job"])] = witness
                    new.add(journal._job_key(witness["job"]))
            relevant = next((row["relevant_jobs"] for row in part["targets"]
                             if journal._run_key(row["target"]) == target), [])
            required = {journal._job_key(job) for job in relevant}
            if new and required and required <= verified.keys():
                targets[target]["state"] = "verified"
            elif not new:
                failures[target].add(identity)
            if len(failures[target]) >= 2 and targets[target]["state"] != "verified":
                targets[target]["state"] = "terminal_unresolved"
        for witness in part["jobs"]:
            if witness["reused_from"] is not None:
                source_ok = source_ok and evidence.witness(witness)[0]
    evidence.phase_references(selected)
    covered = set(supplied) if supplied else {key for key in possible if str(key[0]) in discovered}
    release_issues = []
    for part in parts:
        issue = evidence.release_issue(part["phase"], part["binding"])
        if issue is not None:
            release_issues.append((part["verifier"]["run"], issue))
    source_ok = (source_ok and not possible - covered and not release_issues
                 and kernel.json_equal(selected["phase"]["run"], selected["verifier"]["run"])
                 and evidence.phase_inputs_valid(selected["phase"], selected["binding"]))
    projected = [targets[key] for key in sorted(targets)]
    complete = source_ok and bool(projected) and all(row["state"] == "verified" for row in projected)
    terminal = journal.terminal_unknown(projected, causes) and not (census_state == "open" and not causes)
    state = "complete" if complete else "terminal_unknown" if terminal else "open"
    return state, {key: row["state"] for key, row in targets.items()}, history[-1], verified, failures, release_issues


def _log_read_valid(evidence, read, invocation, by_digest, fence):
    """Check a public LogRead against its control call witnesses, timestamps and held jobs."""
    if (not evidence.witnessed(invocation["call_sources"], read["request_ids"])
            or read["evidence"]["witness_digests"] != read["witness_digests"]):
        return False
    try:
        evidence.slices(read["evidence"]["source_rows"])
    except (journal._Missing, ValueError, LookupError, TypeError):
        return False
    if read["started_at"] is not None or read["completed_at"] is not None:
        started = operational._instant(read["started_at"])
        completed = operational._instant(read["completed_at"])
        if started is None or completed is None or not fence <= started <= completed:
            return False
    if read["outcome"] != "success":
        return read["held_jobs"] == [] and read["witness_digests"] == []
    if (read["started_at"] is None or read["completed_at"] is None
            or not _matches(_DIGEST, read["download_digest"])):
        return False
    held = {journal._job_key(job) for job in read["held_jobs"]}
    matched = set()
    for digest in read["witness_digests"]:
        witness = by_digest.get(digest)
        if witness is None or not evidence.witness(witness)[1]:
            return False
        key = journal._job_key(witness["job"])
        if key in held:
            matched.add(key)
            if read["kind"] == "job_fallback" and read["download_digest"] != witness["log_digest"]:
                return False
    return matched == held


def _reconcile(evidence, part, census, states, census_row, verified, failures, inventory):
    """Require the asserting part and its census to state exactly the derived journal."""
    phase = part["phase"]
    retained = [{"page": {"family_id": page["family"], "connection": page["connection"], "index": page["index"]},
                 "bytes": {"payload": page["payload"], "digest": page["digest"]}} for page in inventory["pages"]]
    supplied = {journal._run_key(row["target"]): row["state"] for row in part["targets"]}
    causes = sorted(census["causes"], key=lambda cause: cause["cause_digest"])
    _require(census["invalidation"] is None and census["state"] == census_row["state"]
             and [cause["state"] for cause in causes] == [row["state"] for row in census_row["causes"]]
             and supplied == states and phase["observed_item_sends"] == 0
             and part["item_requests_digest"] == kernel.canonical_digest(inventory["requests"])
             and kernel.json_equal(phase["retained_pages"], retained),
             "OPAIR03", "The final journal part or census states differ from the derived journal.")
    for row in part["targets"]:
        key = journal._run_key(row["target"])
        for summary in row["attempts"]:
            if summary["part"] is not None:
                evidence.bound(summary["part"])
        if row["state"] == "verified":
            relevant = [journal._job_key(job) for job in row["relevant_jobs"]]
            got = [journal._job_key(job) for job in row["verified_jobs"]]
            sources = evidence.slices(row["source_rows"])
            _require(bool(relevant) and not row["pending_jobs"] and got == relevant
                     and all(job_key in verified for job_key in relevant)
                     and all(any(isinstance(src, dict) and str(src.get("id")) == str(job_key[2])
                                 and str(src.get("run_id")) == str(job_key[0])
                                 and src.get("run_attempt") == job_key[1] for src in sources)
                             for job_key in relevant),
                     "OPAIR03", "A verified target does not match its derived witnesses or job metadata.")
        elif row["state"] == "terminal_unresolved":
            failed_runs = {journal._run_key(summary["verifier"]) for summary in row["attempts"]
                           if summary["mode"] == "operational" and summary["outcome"] == "failure"}
            _require(len(failures[key]) >= 2 and failures[key] <= failed_runs,
                     "OPAIR03", "A terminal target does not match its derived failed attempts.")
    jobs = {name: {journal._job_key(job): job for target in part["targets"] for job in target[name]}
            for name in ("verified_jobs", "pending_jobs")}
    progress = {name: sorted((row["target"] for row in part["targets"] if row["state"] == state), key=journal._run_key)
                for name, state in (("verified_targets", "verified"), ("pending_targets", "pending"),
                                    ("terminal_targets", "terminal_unresolved"))}
    progress.update({name: [rows[key] for key in sorted(rows)] for name, rows in jobs.items()})
    for name, state in (("closed_causes", "closed"), ("pending_causes", "pending"),
                        ("terminal_causes", "terminal_unresolved")):
        progress[name] = [cause["cause_digest"] for cause in causes if cause["state"] == state]
    _require(kernel.json_equal(part["progress"], progress),
             "OPAIR03", "The journal progress differs from its targets and census causes.")


def _journal(parts, scope, inventory, identity, provenance, expected, members, transport, files, runs, schemas):
    """Check this run's journal parts and return the admitted journal state."""
    closed = inventory["result_digest"] is not None
    digests = {name: kernel.sha256_digest(raw) for name, raw in transport.items()}
    verifications = []
    for name, kind, value in parts:
        invocation = value["produced_by" if kind == "census" else "verifier"]
        route = _PROOF.fullmatch(name)
        _require(route is not None and route[1] == kind and "sha256:" + route[2] == value["claim"]["claim_digest"]
                 and kernel.json_equal(invocation["run"], {"run_id": route[3], "run_attempt": int(route[4])}),
                 "OPAIR02", "A journal part's member name differs from its claim and run.")
        _require(kernel.json_equal(invocation["run"], identity),
                 "OPAIR03", "A journal part in this artifact must come from this run.")
        binding = value["binding"]
        _require(closed and value["mode"] == invocation["mode"] == "operational"
                 and kernel.json_equal(binding["acquisition"], inventory["acquisition"])
                 and binding["result_digest"] == inventory["result_digest"]
                 and all(kernel.json_equal(binding[key], scope[key]) for key in scope),
                 "OPAIR03", "A journal part does not bind this closed acquisition.")
        _require(binding["producer_revision"] == provenance["head_sha"]
                 and binding["workflow_path"] == expected["workflow_path"],
                 "OPAIR04", "A journal part's source revision or workflow differs from the accepted context.")
        _require(journal._claim_digest(value) == value["claim"]["claim_digest"],
                 "OPAIR03", "A journal claim digest does not recompute.")
        for field, member in (("report", _REPORT), ("marker", _MARKER)):
            _require(kernel.json_equal(invocation[field], {"payload": {**identity, "member": member},
                                                          "digest": digests[member]}),
                     "OPAIR03", "A journal part must bind this run's exact report and marker bytes.")
        for reference in _references(value):
            payload = reference["payload"]
            if kernel.json_equal(_run(payload), identity):
                member = payload["member"]
                actual = digests.get(member) or (
                    kernel.sha256_digest(members[member]) if member in members else None)
                _require(actual == reference["digest"],
                         "OPAIR02", "A journal reference into this run's artifacts differs from the retained bytes.")
        if kind == "verification":
            verifications.append(value)
    _require(len(verifications) <= 1, "OPAIR03", "This run's artifact holds more than one verification part.")
    if not verifications or verifications[0]["journal_state"] in ("open", "invalidated"):
        return "open"
    part = verifications[0]
    asserted = part["journal_state"]
    evidence = _PublicJournalEvidence(files, runs, expected, schemas)
    try:
        history, censuses, reports = _journal_history(evidence, part, evidence.report(identity))
        derived, states, census_row, verified, failures, release_issues = _derive_journal(
            evidence, reports, censuses, history)
        if derived != asserted:
            if release_issues:
                issues = ", ".join(f"{issue} ({_RELEASE_ISSUES[issue]})" for _, issue in release_issues)
                raise Refusal("OPAIR03", f"The asserted {asserted} journal relies on an unqualified phase: {issues}.")
            raise Refusal("OPAIR03", f"The asserted {asserted} journal does not follow from its retained public evidence.")
        _reconcile(evidence, part, censuses[-1], states, census_row, verified, failures, inventory)
    except journal._Missing as missing:
        raise Refusal("OPAIR03", f"The {asserted} journal lacks retained public evidence: {missing}") from missing
    return derived


def _history(registry, schemas, expected, provenance, part, inventory, members, transport):
    """Return retained bytes by (run ID, attempt, member) and accepted run metadata by run.

    This run's members come from the pair. An earlier artifact counts only
    through a registry entry that passes the same repository, workflow, branch,
    source and digest checks as this run. The registry cannot bind this run.
    """
    identity = _run(provenance)
    current = (identity["run_id"], identity["run_attempt"])
    files = {(*current, name): raw for name, raw in {**members, **transport}.items()}
    runs = {current: {"head_sha": provenance["head_sha"]}}
    if registry is None:
        return files, runs
    value, local = registry
    scope = part["items"][0]["inventory"]
    repository = expected["repository"]
    previous, artifact_ids = None, set()
    for entry in value["runs"]:
        run_id, attempt = entry["run_id"], entry["run_attempt"]
        _require(entry["repository"] == repository and entry["repository_id"] == expected["repository_id"],
                 "OPAIR02", "A retained earlier run belongs to another repository.")
        _require(attempt == 1 and int(run_id) < int(identity["run_id"])
                 and (previous is None or previous < int(run_id)),
                 "OPAIR01", "Retained earlier runs must be distinct, ordered attempt-1 runs before this run.")
        previous = int(run_id)
        base = f"/repos/{repository}/actions/runs/{run_id}"
        metadata = []
        for field, request in (("run", base), ("attempt", f"{base}/attempts/{attempt}")):
            _require(entry[field]["request"] == request,
                     "OPAIR02", "A retained metadata response is not the allowed GET of its run.")
            metadata.append(kernel.strict_loads(local[entry[field]["response"]["path"]]))
        for row in metadata:
            _require(isinstance(row, dict) and str(row.get("id")) == run_id and isinstance(row.get("repository"), dict)
                     and str(row["repository"].get("id")) == expected["repository_id"]
                     and row["repository"].get("full_name") == repository,
                     "OPAIR02", "Retained run metadata names another run or repository.")
            _require(row.get("event") == "schedule" and row.get("path") == expected["workflow_path"]
                     and row.get("head_branch") == expected["default_branch"],
                     "OPAIR01", "A retained earlier run is not a scheduled run of the pinned default-branch workflow.")
            _require(row.get("head_sha") == metadata[1].get("head_sha")
                     and row.get("head_sha") in expected["accepted_source_revisions"],
                     "OPAIR04", "A retained earlier run's source revision is not accepted.")
        _require(metadata[1].get("run_attempt") == attempt,
                 "OPAIR01", "The retained attempt metadata names another attempt.")
        runs[(run_id, attempt)] = metadata[1]
        names = [artifact["name"] for artifact in entry["artifacts"]]
        _require(names == sorted(set(names), key=lambda name: name.encode("utf-8")),
                 "OPAIR02", "A retained run's artifacts must be unique and ordered by name.")
        for artifact in entry["artifacts"]:
            _require(artifact["mode"] == "operational",
                     "OPAIR05", "A seeded artifact cannot bind an operational pair's history.")
            _require(artifact["artifact_id"] not in artifact_ids,
                     "OPAIR02", "Two retained artifacts cannot share one artifact ID.")
            artifact_ids.add(artifact["artifact_id"])
            name = _ARTIFACT_NAMES.get(artifact["kind"], "ci-inventory-day-" + scope["read_day"]["start"][:10])
            listing, download = artifact["listing"], artifact["download"]
            _require(artifact["name"] == name
                     and listing["request"] == f"{base}/artifacts?name={name}&per_page=100"
                     and download["request"] == f"/repos/{repository}/actions/artifacts/{artifact['artifact_id']}/zip",
                     "OPAIR02", "An earlier artifact's kind, mode, name or GET does not match its operational route.")
            listed = kernel.strict_loads(local[listing["response"]["path"]])
            rows = listed.get("artifacts") if isinstance(listed, dict) else None
            _require(isinstance(rows, list) and listed.get("total_count") == len(rows) == 1
                     and isinstance(rows[0], dict) and str(rows[0].get("id")) == artifact["artifact_id"]
                     and rows[0].get("name") == name and rows[0].get("expired") is False
                     and rows[0].get("digest") == download["archive_digest"]
                     and isinstance(rows[0].get("workflow_run"), dict)
                     and str(rows[0]["workflow_run"].get("id")) == run_id
                     and rows[0]["workflow_run"].get("head_branch") == expected["default_branch"]
                     and rows[0]["workflow_run"].get("head_sha") == metadata[1]["head_sha"],
                     "OPAIR02", "The retained artifact listing does not identify this run's artifact.")
            bound = {row["member"]: local[row["path"]] for row in artifact["members"]}
            _require(len(bound) == len(artifact["members"]), "OPAIR02", "An earlier artifact lists a member twice.")
            for member in bound:
                kernel.check_member_name(member)
            if artifact["kind"] == "mode_marker":
                _require(set(bound) == {_MARKER} and kernel.json_equal(
                             kernel.strict_loads(bound[_MARKER]),
                             {"mode": "operational", "run_id": run_id, "run_attempt": attempt}),
                         "OPAIR05", "An earlier marker does not select operational mode for its run.")
            elif artifact["kind"] == "run_report":
                report = kernel.strict_loads(bound[_REPORT]) if set(bound) == {_REPORT} else None
                if schemas is not None and report is not None:
                    error = schemas.first_error(report, "wire-forms.schema.json#/$defs/RunReport")
                    _require(error is None, "OPAIR02", f"RunReport schema: {error}")
                _require(report is not None
                         and kernel.json_equal(_run(report), {"run_id": run_id, "run_attempt": attempt})
                         and kernel.json_equal(report["part"], part)
                         and report["part_digest"] == kernel.canonical_digest(part),
                         "OPAIR02", "An earlier report belongs to another run or execution.")
            else:
                _require("index.json" in bound and not {_MARKER, _REPORT} & set(bound),
                         "OPAIR02", "An earlier day artifact needs its index and no report or marker member.")
                index = kernel.strict_loads(bound["index.json"])
                _closed(index, _INDEX_FIELDS, check="OPAIR02")
                _require(isinstance(index["parts"], list), "OPAIR02", "An earlier index must list its parts.")
                listed_parts, order = {}, []
                for row in index["parts"]:
                    _closed(row, ("name", "digest"), check="OPAIR02")
                    kernel.check_member_name(row["name"])
                    listed_parts[row["name"]] = row["digest"]
                    order.append(row["name"].encode("utf-8"))
                reference = index["request_inventory_view"]["inventory_ref"]
                _require(index["repository"] == repository and index["repository_id"] == expected["repository_id"]
                         and index["day"] == scope["read_day"]["start"][:10]
                         and index["capture_at"] == scope["capture_at"]
                         and index["producer_revision"] == metadata[1]["head_sha"]
                         and order == sorted(set(order))
                         and index["source_digest"] == kernel.canonical_digest(index["parts"])
                         and all(kernel.json_equal(reference[key], inventory["acquisition"][key])
                                 for key in ("execution_digest", "item_id", "root"))
                         and all(listed_parts.get(member) == kernel.sha256_digest(raw)
                                 for member, raw in bound.items() if member != "index.json"),
                         "OPAIR02", "An earlier day artifact is outside this acquisition or its own index manifest.")
            for member, raw in bound.items():
                files[(run_id, attempt, member)] = raw
    return files, runs


def _pair(provenance, marker, report, index, expected, members, transport, registry=None, schemas=None):
    """Check semantic joins after the public entry point checks the schemas.

    ``members`` maps each index part name to its exact bytes. ``transport`` maps
    the report and marker member names to their exact retained bytes.
    ``registry`` is the parsed earlier-artifact registry with its local bytes.
    """
    _context(expected)
    _closed(provenance, ("event", "head_branch", "head_sha", "run_id", "run_attempt", "workflow_path",
                         "repository", "repository_id", "artifacts"), check="OPAIR01")
    _require(provenance["event"] == "schedule"
             and provenance["head_branch"] == expected["default_branch"]
             and type(provenance["run_attempt"]) is int and provenance["run_attempt"] == expected["expected_run_attempt"]
             and provenance["run_id"] == expected["expected_run_id"]
             and all(provenance[name] == expected[name] for name in ("workflow_path", "repository", "repository_id")),
             "OPAIR01", "The pair must be the expected scheduled first attempt in the expected repository, branch and workflow.")
    _require(provenance["head_sha"] in expected["accepted_source_revisions"],
             "OPAIR04", "The source revision is not accepted.")
    identity = _run(provenance)
    _require(marker.get("mode") == "operational", "OPAIR05", "The marker must select operational mode.")
    _require(kernel.json_equal(marker, {"mode": "operational", **identity})
             and kernel.json_equal(_run(report), identity),
             "OPAIR01", "The marker and report must identify the retained run and attempt.")
    part = report["part"]
    _require(len(part["items"]) == len(report["items"]) == 1
             and "inventory" in part["items"][0] and "inventory" in report["items"][0],
             "OPAIR05", "A pair must serve exactly one operational inventory item, never a seeded item.")
    item, entry = part["items"][0], report["items"][0]
    scope, inventory = item["inventory"], entry["inventory"]
    chain = _chain(report, inventory["acquisition"]["root"], identity)
    _require(scope["query_profile_digest"] == expected["query_profile_digest"],
             "OPAIR04", "The query profile differs from the expected profile.")
    _require(operational._utc_day(scope["read_day"]), "OPAIR02", "The read day must be one UTC calendar day.")
    derived_scope = operational._scope(expected, scope["read_day"])
    derived_part = operational._part(derived_scope)
    _require(kernel.json_equal(part, derived_part) and entry["item_id"] == "item-1"
             and report["part_digest"] == kernel.canonical_digest(part),
             "OPAIR02", "The operational scope, execution identity, caps or part digest is invalid.")
    _require(operational._inventory_binding(part, item, report, entry),
             "OPAIR02", "The acquisition or data-result digest is invalid.")
    day = scope["read_day"]["start"][:10]
    _require(kernel.json_equal(provenance["artifacts"], {
        "mode_marker_name": "ci-reader-mode", "report_artifact_name": "ci-operational-inventory-report",
        "day_artifact_name": "ci-inventory-day-" + day}), "OPAIR02", "The artifact names do not match the operational routes.")
    _closed(index, _INDEX_FIELDS, check="OPAIR02")
    _require(index["producer_revision"] == provenance["head_sha"],
             "OPAIR04", "The index producer revision differs from the retained source revision.")
    _require(index["repository"] == expected["repository"] and index["repository_id"] == expected["repository_id"]
             and index["day"] == day and index["capture_at"] == scope["capture_at"],
             "OPAIR02", "The index repository, day or capture fence differs from the assigned scope.")
    _index_values(index)
    rows = index["parts"]
    _require(isinstance(rows, list), "OPAIR02", "The index parts must be an ordered list.")
    names = []
    for row in rows:
        _closed(row, ("name", "digest"), check="OPAIR02")
        kernel.check_member_name(row["name"])
        names.append(row["name"])
        _require(row["name"] not in (*_PAIR_FILES, _REGISTRY) and _matches(_DIGEST, row["digest"])
                 and row["name"] in members and kernel.sha256_digest(members[row["name"]]) == row["digest"],
                 "OPAIR02", "An index member is missing, names a pair file or is byte-corrupt.")
    _require(names == sorted(set(names), key=lambda name: name.encode("utf-8"))
             and index["source_digest"] == kernel.canonical_digest(rows),
             "OPAIR02", "The parts must be unique, ordered and bound by the index source digest.")
    reference = {**inventory["acquisition"], "result_digest": inventory["result_digest"]}
    _require(kernel.json_equal(index["request_inventory_view"], {"inventory_ref": reference}),
             "OPAIR02", "The request inventory view differs from the report acquisition.")
    closed = inventory["result_digest"] is not None
    _require(index["traversal_complete"] == closed
             and (not closed or index["ambiguous_attempts"] == index["deleted_runs"] == []),
             "OPAIR03", "The index and report disagree about data closure.")
    files, runs = _history(registry, schemas, expected, provenance, part, inventory, members, transport)
    values = {name: kernel.strict_loads(raw) for name, raw in members.items() if name.endswith(".json")}
    gaps = _pages(scope, inventory, identity, chain, files, closed)
    if closed and not _identity_rows(index, values):
        gaps.append(_gap("No single retained identity-row member recomputes completed_identity_sets."))
    parts = [(name, _proof_kind(name), kernel.strict_loads(members[name])) for name in names if _proof_kind(name)]
    journal_state = _journal(
        parts, scope, inventory, identity, provenance, expected, members, transport, files, runs, schemas)
    _require(inventory["request_journal_complete"] == (journal_state == "complete")
             and kernel.json_equal(journal.project_entry(entry, journal_state), entry),
             "OPAIR03", "The item state disagrees with the retained journal state.")
    data = closed and not gaps
    state = ("partial" if not data else "terminal_complete" if journal_state == "complete"
             else "terminal_unknown" if journal_state == "terminal_unknown" else "data_closed")
    return _report(True, state=state, closed=data, unverified=gaps)


def _registry(root, reserved):
    """Read the optional earlier-artifact registry and every local file it binds."""
    path = root / _REGISTRY
    if not path.exists() and not path.is_symlink():
        return None, set()
    value = kernel.strict_loads(_regular_bytes(path))
    schema = kernel.strict_loads(_regular_bytes(_REGISTRY_SCHEMA))
    error = kernel.SchemaRegistry({schema["$id"]: schema}).first_error(value, schema["$id"])
    _require(error is None, "OPAIR02", f"{_REGISTRY}: {error}")
    reserved_inodes = set()
    for name in reserved:
        target = root / name
        if target.exists():
            info = os.lstat(target)
            reserved_inodes.add((info.st_dev, info.st_ino))
    local = {}
    for run in value["runs"]:
        retained = [run["run"]["response"], run["attempt"]["response"]]
        for artifact in run["artifacts"]:
            retained.append(artifact["listing"]["response"])
            retained.extend(artifact["members"])
        for row in retained:
            name = row["path"]
            kernel.check_member_name(name)
            _require(name not in reserved and name not in local,
                     "OPAIR02", "A retained earlier file aliases a current pair file or another retained file.")
            target = root / name
            raw = _regular_bytes(target)
            info = os.lstat(target)
            _require((info.st_dev, info.st_ino) not in reserved_inodes,
                     "OPAIR02", "A retained earlier file aliases a current pair file.")
            _require(kernel.sha256_digest(raw) == row["digest"],
                     "OPAIR02", "A retained earlier file differs from its registry digest.")
            local[name] = raw
    return (value, local), set(local) | {_REGISTRY}


def validate_operational_pair(pair_dir, expected_context_path, catalogue_path):
    """Admit one offline pair, or return a deterministic refusal with no credit."""
    try:
        expected = kernel.strict_loads(_regular_bytes(expected_context_path))
        _context(expected)
        bundle = kernel.Bundle(catalogue_path)
        _require(not bundle.digest_failures, "OPAIR02", "The catalogue has digest failures.")
        root, retained = _tree(pair_dir)
        raw = {name: _regular_bytes(root / name) for name in _PAIR_FILES}
        provenance, marker, report, index = (kernel.strict_loads(raw[name]) for name in _PAIR_FILES)
        for value, definition in ((marker, "ModeMarker"), (report, "RunReport")):
            error = bundle.schemas.first_error(value, "wire-forms.schema.json#/$defs/" + definition)
            _require(error is None, "OPAIR01" if definition == "ModeMarker" else "OPAIR02",
                     f"{definition} schema: {error}")
        _require(isinstance(index, dict) and isinstance(index.get("parts"), list),
                 "OPAIR02", "The index must contain a parts list.")
        members = {}
        for row in index["parts"]:
            _closed(row, ("name", "digest"), check="OPAIR02")
            kernel.check_member_name(row["name"])
            _require(row["name"] not in (*_PAIR_FILES, _REGISTRY), "OPAIR02", "An index member names a pair file.")
            members[row["name"]] = _regular_bytes(root / row["name"])
            kind = _proof_kind(row["name"])
            if kind:
                schema = _PROOF_SCHEMAS[kind]
                error = bundle.schemas.first_error(kernel.strict_loads(members[row["name"]]), schema)
                _require(error is None, "OPAIR02", f"{schema}: {error}")
        context = Path(os.path.abspath(expected_context_path))
        exempt = set(_PAIR_FILES)
        if root in context.parents:
            exempt.add(context.relative_to(root).as_posix())
        registry, history = _registry(root, exempt | set(members) | {_REGISTRY})
        _require(retained - exempt - history == set(members),
                 "OPAIR02", "The index parts and the registry must list every retained file.")
        transport = {name: raw[name] for name in (_REPORT, _MARKER)}
        return _pair(provenance, marker, report, index, expected, members, transport, registry, bundle.schemas)
    except (OSError, ValueError, LookupError, TypeError, AttributeError, RecursionError,
            kernel.BundleError, kernel.SchemaError) as exc:
        return _report(errors=[{"check": getattr(exc, "check", "OPAIR02"),
                                "detail": " ".join(str(exc).split())}])


def _stamp(value):
    _require(isinstance(value, str) and kernel.is_rfc3339_date_time(value), "K03", "A snapshot timestamp is invalid.")
    return datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))


def _membership(snapshot):
    """Return immutable identities, the T0 members and the later additions of a snapshot history."""
    chain, seen = [], set()
    while snapshot is not None:
        _closed(snapshot, ("captured_at", "t0", "projects"), ("previous",), check="K03")
        _require(id(snapshot) not in seen, "K03", "Snapshot history must not repeat a snapshot.")
        seen.add(id(snapshot))
        chain.append(snapshot)
        snapshot = snapshot.get("previous")
    chain.reverse()
    t0 = _stamp(chain[-1]["t0"])
    stamps = [_stamp(value["captured_at"]) for value in chain]
    _require(all(value["t0"] == chain[-1]["t0"] for value in chain)
             and all(earlier < later for earlier, later in zip(stamps, stamps[1:])),
             "K03", "Snapshot history must be in strict time order and keep one T0.")
    identities, owners, required, later = {}, {}, None, set()
    for value, captured in zip(chain, stamps):
        _require(isinstance(value["projects"], list) and bool(value["projects"]),
                 "K03", "The project snapshot is empty or unreadable.")
        names = set()
        for project in value["projects"]:
            _closed(project, ("default_repo", "repository_id", "default_branch"), check="K03")
            name, number = project["default_repo"], project["repository_id"]
            _require(_matches(_REPOSITORY, name) and _matches(_ID, number)
                     and isinstance(project["default_branch"], str) and bool(project["default_branch"]),
                     "K03", "A project repository identity is invalid.")
            identity = {"repository_id": number, "default_branch": project["default_branch"]}
            _require(identities.setdefault(name, identity) == identity,
                     "K03", "Repository IDs and default branches must remain immutable.")
            _require(owners.setdefault(number, name) == name,
                     "K03", "Two repository names cannot share one repository ID.")
            names.add(name)
        if captured == t0:
            required = names
        elif captured > t0:
            later |= names
    _require(required is not None, "K03", "No snapshot observes the repository mapping at T0.")
    return identities, sorted(required), sorted(later - required)


def _repository(record, identity, capacity_stream):
    """Check one repository record; return whether a supplied measurement binds it."""
    demand, population = record["demand"], record["population"]
    _require(population["repository_id"] == identity["repository_id"]
             and demand["repository"]["default_branch"] == identity["default_branch"]
             and record["budget_owner_id"] == population["repository_id"],
             "K03", "The repository, branch or budget owner differs from the frozen snapshot.")
    _require(demand["reader"]["workflow_path"] == population["reader_schedule"]["workflow_path"]
             == record["operational_workflow_path"] == _WORKFLOW,
             "K03", "Both modes must use one ci-reading workflow.")
    wanted = {resource: "actions-run/ci-reading.yaml/" + resource for resource in ("core", "graphql")}
    _require(demand["reader"]["callers"] == wanted
             and record["excluded_workflow_paths"] == [_WORKFLOW]
             and sorted(record["excluded_caller_ids"]) == sorted(wanted.values()),
             "K03", "The reader runs and caller pair must each be excluded once.")
    _require(type(record["capacity_replay"]) is bool and bool(demand["items"]),
             "K03", "Every repository requires an explicit demand scope.")
    scopes, references = set(), []
    for item in demand["items"]:
        if "inventory" in item:
            _require("control" not in item and item["kind"] == "inventory_day"
                     and item["inventory"]["repository_id"] == population["repository_id"],
                     "K03", "An inventory item belongs to another repository or has an invalid kind.")
            branch = "inventory"
        elif "control" in item:
            _require(item["kind"] == "dispatch", "K03", "A control item must be a dispatch.")
            branch = "control"
        else:
            _require(item["kind"] in ("r1_window", "dispatch"), "K03", "A legacy item has an invalid kind.")
            scopes.add("legacy")
            continue
        scopes.add(branch)
        references.append(item[branch]["population_ref"])
    _require({"inventory", "control"} <= scopes
             and all(kernel.json_equal(reference, references[0]) for reference in references),
             "K03", "Inventory and control items must share one population reference.")
    reference = references[0]
    _require(reference["digest"] == kernel.canonical_digest(reference["files"])
             and len(reference["files"]) == 1
             and reference["files"][0]["digest"] == kernel.canonical_digest(population),
             "K03", "The shared population reference does not bind this repository's population.")
    _require(record["capacity_replay"] is capacity_stream and ("legacy" in scopes) is capacity_stream,
             "K03", "Only cybermonklabs/legion carries the capacity-replay stream and legacy windows; "
                    "other repositories are inventory/control-only.")
    measured = record.get("measured")
    if measured is None:
        _require(record.get("measurement_ref") is None,
                 "K03", "A service reference has no independent measurement.")
        return False
    result = core.service_binding(demand, population, record["measurement_ref"], measured)
    _require(result.outcome == "accept", "K03", "Service evidence belongs to another repository or demand.")
    return True


_RECORD_ERRORS = (ValueError, LookupError, TypeError, AttributeError, RecursionError)


def validate_mapped_repositories(snapshot, repo_records):
    """Validate the repository class without transferring a result across members."""
    refused = kernel.Result("reject", (("reader_binding", None),), observations={"r5_credit": False})
    try:
        identities, required, later = _membership(snapshot)
        _require(_CAPACITY_REPOSITORY in required and identities[_CAPACITY_REPOSITORY] == _CAPACITY_IDENTITY,
                 "K03", "The T0 mapping must hold cybermonklabs/legion with its pinned ID and default branch.")
        _require(isinstance(repo_records, list), "K03", "Repository records must be a list.")
        records = {}
        for record in repo_records:
            name = record["demand"]["repository"]["name"]
            _require(name in identities and (name in required or name in later) and name not in records,
                     "K03", "A repository record is unknown or repeated.")
            records[name] = record
    except _RECORD_ERRORS:
        return refused
    status, bound = {}, {}
    for name in required + later:
        record = records.get(name)
        if record is None:
            status[name] = "missing"
            continue
        try:
            bound[name] = _repository(record, identities[name], name == _CAPACITY_REPOSITORY)
        except _RECORD_ERRORS:
            status[name] = "invalid"
            continue
        status[name] = "valid"
    accepted = all(status[name] == "valid" for name in required)
    return kernel.Result("accept" if accepted else "reject", () if accepted else (("reader_binding", None),),
                         observations={
                             "required_repositories": required, "later_repositories": later,
                             "repository_status": status,
                             "capacity_repository":
                                 _CAPACITY_REPOSITORY if status[_CAPACITY_REPOSITORY] == "valid" else None,
                             "measurement_bound": bound, "proven_service": {name: False for name in status},
                             "r5_credit": False})


def _self_pair():
    """Native synthetic semantic vectors, without a catalogue or filesystem."""
    assignment = operational._self_assignment()
    report = assignment["report"]
    scope = report["part"]["items"][0]["inventory"]
    part = operational._part(scope)
    report["part"] = part
    report["part_digest"] = kernel.canonical_digest(part)
    inventory = report["items"][0]["inventory"]
    inventory["acquisition"]["execution_digest"] = part["execution_digest"]
    report["items"][0]["unread_reason"] = "failed"
    report["items"][0]["state"] = "partial"
    expected = {"repository": "example-org/repo-1", "repository_id": scope["repository_id"],
        "default_branch": "custom-default-branch", "workflow_path": _WORKFLOW,
        "accepted_source_revisions": ["1" * 40], "query_profile_digest": scope["query_profile_digest"],
        "expected_run_id": report["run_id"], "expected_run_attempt": 1}
    provenance = {"event": "schedule", "head_branch": expected["default_branch"], "head_sha": "1" * 40,
        "run_id": report["run_id"], "run_attempt": 1, "workflow_path": _WORKFLOW,
        "repository": expected["repository"], "repository_id": expected["repository_id"],
        "artifacts": {"mode_marker_name": "ci-reader-mode", "report_artifact_name": "ci-operational-inventory-report",
                      "day_artifact_name": "ci-inventory-day-" + scope["read_day"]["start"][:10]}}
    marker = {"mode": "operational", "run_id": report["run_id"], "run_attempt": 1}
    empty = {"count": 0, "digest": kernel.sha256_digest(b"")}
    # Unknown charges stay null, never zero.
    index = {"repository": expected["repository"], "repository_id": expected["repository_id"],
        "day": scope["read_day"]["start"][:10], "capture_at": scope["capture_at"], "producer_revision": "1" * 40,
        "source_digest": kernel.canonical_digest([]), "parts": [], "traversal_complete": False,
        "unknown_reasons": ["traversal_incomplete"], "completed_identity_sets": {"jobs": empty, "run_attempts": empty},
        "ambiguous_attempts": [], "deleted_runs": [],
        "cost": {"raw_requests": 0, "charged_rest_units": 0, "graphql_points": 0, "unknown_requests": None},
        "request_inventory_view": {"inventory_ref": {**inventory["acquisition"], "result_digest": None}}}
    transport = {_REPORT: kernel.canonical_json(report), _MARKER: kernel.canonical_json(marker)}
    return provenance, marker, report, index, expected, {}, transport


def _refused(values, check):
    try:
        _pair(*values)
    except Refusal as error:
        assert error.check == check, (error.check, str(error))
    else:
        raise AssertionError(f"{check} accepted a refused vector")


@kernel.self_test("operational_pair.OPAIR01-05")
def _pair_vectors():
    values = _self_pair()
    result = _pair(*values)
    assert result["state"] == "partial" and not result["closed_data_credit"] and result["unverified"] == []
    for position, key, bad, check in (
        (0, "event", "push", "OPAIR01"), (0, "run_attempt", 2, "OPAIR01"),
        (0, "head_branch", "wrong", "OPAIR01"), (0, "head_sha", "2" * 40, "OPAIR04"),
        (1, "mode", "seeded", "OPAIR05"), (2, "continues", {"run_id": "800", "run_attempt": 1}, "OPAIR01"),
        (3, "source_digest", kernel.canonical_digest("wrong"), "OPAIR02"),
        (3, "cost", {**values[3]["cost"], "extra": 0}, "OPAIR02"),
        (3, "unknown_reasons", [], "OPAIR03"), (3, "unknown_reasons", ["unfinished"], "OPAIR03"),
        (4, "query_profile_digest", kernel.canonical_digest("wrong-profile"), "OPAIR04"),
        (4, "expected_run_id", "701", "OPAIR01"),
    ):
        changed = copy.deepcopy(values)
        changed[position][key] = bad
        _refused(changed, check)
    changed = copy.deepcopy(values)
    del changed[4]["expected_run_attempt"]
    _refused(changed, "OPAIR01")
    changed = copy.deepcopy(values)
    changed[2]["items"][0]["inventory"]["request_journal_complete"] = True
    _refused(changed, "OPAIR03")


def _self_repositories():
    """Legion's capacity stream and six neutral repositories, one with a non-main default branch."""
    snapshot = {"captured_at": "2026-02-01T00:00:00Z", "t0": "2026-02-01T00:00:00Z", "projects": []}
    records = []
    for number in range(1, 8):
        if number == 1:
            name, identity = _CAPACITY_REPOSITORY, _CAPACITY_IDENTITY["repository_id"]
            branch = _CAPACITY_IDENTITY["default_branch"]
        else:
            name, identity = f"example-org/repo-{number}", str(number)
            branch = "custom-default-branch" if number == 7 else "main"
        snapshot["projects"].append({"default_repo": name, "repository_id": identity, "default_branch": branch})
        population = {"repository_id": identity,
                      "reader_schedule": {"workflow_path": _WORKFLOW, "source_revision": "1" * 40}}
        files = [{"artifact": "https://example.invalid/population/" + identity, "version": "1",
                  "digest": kernel.canonical_digest(population)}]
        reference = {"files": files, "digest": kernel.canonical_digest(files)}
        items = [{"item_id": "item-1", "kind": "inventory_day", "inventory": {
                     "repository_id": identity, "population_ref": reference}},
                 {"item_id": "item-2", "kind": "dispatch", "control": {"population_ref": reference}}]
        if number == 1:
            items.append({"item_id": "item-3", "kind": "r1_window"})
        records.append({"demand": {"repository": {"name": name, "default_branch": branch},
                         "reader": {"workflow_path": _WORKFLOW, "callers": {
                             resource: "actions-run/ci-reading.yaml/" + resource for resource in ("core", "graphql")}},
                         "items": items},
            "population": population, "capacity_replay": number == 1, "budget_owner_id": identity,
            "operational_workflow_path": _WORKFLOW, "excluded_workflow_paths": [_WORKFLOW],
            "excluded_caller_ids": ["actions-run/ci-reading.yaml/core", "actions-run/ci-reading.yaml/graphql"]})
    return snapshot, records


def _self_service(record):
    """Bind an independently supplied synthetic service measurement."""
    demand, population = record["demand"], record["population"]
    profile = kernel.canonical_digest("synthetic-query-profile")
    demand["query_plan"] = {"revision": profile}
    measurement = {"run_ids": ["100"], "start": "2026-02-01T00:00:00Z", "end": "2026-02-01T01:00:00Z",
                   "core_units": 100, "graphql_units": 50, "slice_transitions": 1,
                   "items_digest": kernel.canonical_digest(demand["items"])}
    measured = {**measurement, "provenance": "derived", "repository_id": population["repository_id"],
                "workflow_path": _WORKFLOW, "source_revision": population["reader_schedule"]["source_revision"],
                "query_profile_digest": profile}
    files = [{"artifact": "dispatch://EXAMPLE-1/artifact/service-" + population["repository_id"],
              "version": "1", "digest": kernel.canonical_digest(measured)}]
    reference = {"files": files, "digest": kernel.canonical_digest(files)}
    demand["proven_service"] = {"core": 100, "graphql": 50, "measurement": measurement, "evidence_ref": reference}
    record["measured"], record["measurement_ref"] = measured, reference


@kernel.self_test("inventory.K03-mapped-repositories")
def _repository_vectors():
    snapshot, records = _self_repositories()
    accepted = validate_mapped_repositories(snapshot, records)
    assert accepted.outcome == "accept" and accepted.observations["capacity_repository"] == _CAPACITY_REPOSITORY
    assert not any(accepted.observations["proven_service"].values())
    assert validate_mapped_repositories(snapshot, records[:-1]).outcome == "reject"
    # The capacity role stays with Legion: a coherent move of the flag and
    # legacy windows to another T0 repository, or a class without Legion, fails.
    moved = copy.deepcopy(records)
    legacy = [item for item in moved[0]["demand"]["items"] if "inventory" not in item and "control" not in item]
    moved[0]["demand"]["items"] = [item for item in moved[0]["demand"]["items"] if item not in legacy]
    moved[1]["demand"]["items"].extend(legacy)
    moved[0]["capacity_replay"], moved[1]["capacity_replay"] = False, True
    assert legacy and validate_mapped_repositories(snapshot, moved).outcome == "reject"
    without = {**snapshot, "projects": snapshot["projects"][1:]}
    assert validate_mapped_repositories(without, moved[1:]).outcome == "reject"
    for field, bad in (("budget_owner_id", "100"), ("excluded_workflow_paths", [_WORKFLOW, _WORKFLOW]),
                       ("excluded_caller_ids", [])):
        changed = copy.deepcopy(records)
        changed[1][field] = bad
        assert validate_mapped_repositories(snapshot, changed).outcome == "reject"
    changed = copy.deepcopy(records)
    changed[6]["demand"]["repository"]["default_branch"] = "main"
    assert validate_mapped_repositories(snapshot, changed).outcome == "reject"
    shared = copy.deepcopy(snapshot)
    shared["projects"][1]["repository_id"] = shared["projects"][0]["repository_id"]
    assert validate_mapped_repositories(shared, records).outcome == "reject"
    earlier = copy.deepcopy(snapshot)
    earlier["captured_at"] = "2026-01-31T00:00:00Z"
    earlier["projects"].pop()
    at_t0 = {**snapshot, "previous": earlier}
    assert validate_mapped_repositories(at_t0, records[:-1]).outcome == "reject"
    # Snapshots at 01-31 and 02-02 leave repo-7's T0 membership unknown.
    unobserved = {**at_t0, "captured_at": "2026-02-02T00:00:00Z"}
    assert validate_mapped_repositories(unobserved, records[:-1]).outcome == "reject"
    later = {**snapshot, "captured_at": "2026-02-02T00:00:00Z", "previous": {**earlier, "captured_at": snapshot["t0"]}}
    invalid = records[:-1] + [{**records[-1], "budget_owner_id": "999"}]
    for supplied, status in ((records[:-1], "missing"), (invalid, "invalid"), (records, "valid")):
        result = validate_mapped_repositories(later, supplied)
        assert result.outcome == "accept" and result.observations["later_repositories"] == ["example-org/repo-7"]
        assert result.observations["repository_status"]["example-org/repo-7"] == status
        assert len(result.observations["required_repositories"]) == 6
    _self_service(records[1])
    bound = validate_mapped_repositories(snapshot, records)
    assert bound.outcome == "accept" and bound.observations["measurement_bound"]["example-org/repo-2"]
    assert not any(bound.observations["proven_service"].values())
    records[1]["measured"]["repository_id"] = records[0]["population"]["repository_id"]
    files = records[1]["measurement_ref"]["files"]
    files[0]["digest"] = kernel.canonical_digest(records[1]["measured"])
    records[1]["measurement_ref"]["digest"] = kernel.canonical_digest(files)
    assert validate_mapped_repositories(snapshot, records).outcome == "reject"
