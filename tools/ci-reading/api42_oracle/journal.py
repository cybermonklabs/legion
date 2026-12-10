"""Offline journal, fixed-fence census and independent data-day predicates.

The proof parts are assertions. Positive facts come from their retained source
slices, served-run metadata and independent recorder inputs. Reductions below
operate only after those joins. No derived fixture grants actual R5 credit.
"""

import ast
import base64
from collections import defaultdict
from copy import deepcopy
from datetime import datetime, timedelta
import io
import json
import tarfile

from . import kernel


H = kernel.canonical_digest
B = kernel.sha256_digest


def _run_key(run):
    return int(run["run_id"]), int(run["run_attempt"])


def _run(identity):
    return {"run_id": str(identity[0]), "run_attempt": identity[1]}


def _job_key(job):
    return _run_key(job["run"]) + (int(job["job_id"]),)


def _request_key(request):
    return _run_key(request) + (request["request"],)


def _time(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def select_target(targets):
    """Select the numeric oldest live target without mutating its proof rows."""
    live = [row["target"] for row in targets if row["state"] == "pending"]
    return deepcopy(min(live, key=_run_key)) if live else None


def terminal_unknown(targets, causes):
    """Require all work terminal and at least one unresolved terminal unit."""
    return (
        all(row["state"] in ("verified", "terminal_unresolved") for row in targets)
        and all(row["state"] in ("closed", "terminal_unresolved") for row in causes)
        and any(row["state"] == "terminal_unresolved" for row in [*targets, *causes])
    )


def cause_attempt_counts(cause, mode):
    """Reduce already-admitted cause attempts, once per served same-mode pair."""
    failures, progress = set(), set()
    for attempt in cause["attempts"]:
        invocation = attempt["invocation"]
        if invocation["mode"] != mode:
            continue
        identity = _run_key(invocation["run"])
        if attempt["outcome"] == "progress":
            progress.add(identity)
        elif attempt["outcome"] == "failure":
            failures.add(identity)
    return [_run(key) for key in sorted(failures - progress)], len(progress)


def log_read_plan_valid(attempt, verified_jobs):
    """Enforce archive/fallback job disjointness after physical-call checks."""
    verified = {_job_key(job) for job in verified_jobs}
    target = _run_key(attempt["target"])
    archive = attempt["archive"]
    fallback = attempt["fallback"]
    held = set()
    if archive is not None:
        if archive["kind"] != "archive" or archive["selected_job"] is not None:
            return False
        held = {_job_key(job) for job in archive["held_jobs"]}
        if len(held) != len(archive["held_jobs"]):
            return False
        if any(job[:2] != target for job in held) or held & verified:
            return False
    if fallback is not None:
        selected = fallback["selected_job"]
        if fallback["kind"] != "job_fallback" or selected is None:
            return False
        key = _job_key(selected)
        fallback_jobs = {_job_key(job) for job in fallback["held_jobs"]}
        if (key[:2] != target or key in held or key in verified
                or not fallback_jobs <= {key}):
            return False
    return True


def project_entry(entry, journal_state):
    """Project journal closure without changing retained requests or data."""
    result = deepcopy(entry)
    complete = journal_state == "complete"
    begun = bool(entry["inventory"]["requests"]) or entry["state"] != "not_started"
    result["state"] = "complete" if complete else "partial" if begun else "not_started"
    for row in result["slices"]:
        row["state"] = "complete" if complete else "pending"
    result["inventory"]["request_journal_complete"] = complete
    if complete:
        result["unread_reason"] = None
    elif result["unread_reason"] not in ("budget_paused", "timeout", "cancelled"):
        result["unread_reason"] = "failed"
    return result


class _Missing(ValueError):
    """A missing independent premise, not a contradictory demand."""


def _token_spans(raw):
    """Return exact UTF-8 token spans, with strict parsing before selection."""
    kernel.strict_loads(raw)
    text = raw.decode("utf-8")
    decoder = json.JSONDecoder()
    spans = {}

    def whitespace(pos):
        while pos < len(text) and text[pos] in " \t\r\n":
            pos += 1
        return pos

    def visit(pos, pointer):
        pos = whitespace(pos)
        start = pos
        if text[pos] == "{":
            pos = whitespace(pos + 1)
            while text[pos] != "}":
                key, pos = decoder.raw_decode(text, pos)
                pos = whitespace(pos)
                escaped = key.replace("~", "~0").replace("/", "~1")
                pos = visit(pos + 1, pointer + "/" + escaped)
                pos = whitespace(pos)
                if text[pos] == "}":
                    break
                pos = whitespace(pos + 1)
            pos += 1
        elif text[pos] == "[":
            pos = whitespace(pos + 1)
            index = 0
            while text[pos] != "]":
                pos = visit(pos, pointer + "/" + str(index))
                index += 1
                pos = whitespace(pos)
                if text[pos] == "]":
                    break
                pos = whitespace(pos + 1)
            pos += 1
        else:
            _, pos = decoder.raw_decode(text, pos)
        spans[pointer] = text[start:pos].encode("utf-8")
        return pos

    visit(0, "")
    return spans


def _witness_digest(witness):
    value = {key: value for key, value in witness.items()
             if key not in ("evidence", "reused_from")}
    value["inventory_join"] = {key: value for key, value in witness["inventory_join"].items() if key != "sources"}
    return H(value)


class _Evidence:
    """Resolve only capabilities and bindings supplied by public CaseInputs."""

    def __init__(self, inputs):
        self.inputs = inputs
        self.values = [(document.role, document.json()) for document in inputs.documents]
        self.nonpublic_by_digest = {B(document.raw): document.raw for document in inputs.documents
                                    if document.role == "producer_source"}
        self.members = {}
        self.cache = {}
        self.spans = {}
        self.calls = {}
        self.records = defaultdict(list)
        self.attempts = {}
        self.logs = {}
        self.witnesses = {}
        self.witness_results = {}
        self.source_conflict = False
        for role, value in self.values:
            if role == "source_mapping" and isinstance(value, dict):
                for member in value.get("members", []):
                    if not isinstance(member, dict) or "payload" not in member:
                        continue
                    key = kernel.canonical_json(member["payload"])
                    previous = self.members.get(key)
                    if previous is not None and previous != member:
                        self.source_conflict = True
                    self.members[key] = member
                if "phase_started_at" in value and "served" in value:
                    self.attempts[_run_key(value["run"])] = value
            if isinstance(value, dict) and "logical_observations" in value:
                observations = value["logical_observations"]
                rendered = b"".join(kernel.canonical_json(row) + b"\n" for row in observations)
                self.logs[B(rendered)] = value
                starts = {(_run_key(row), str(row["job_instance_id"]) + "/" + str(row["request_seq"])): row
                          for row in observations if row["kind"] == "request_start"}
                for row in observations:
                    if row["kind"] == "response":
                        request = {"run_id": row["run_id"], "run_attempt": int(row["run_attempt"]),
                                   "request": row["job_instance_id"] + "/" + str(row["request_seq"])}
                        self.calls[_request_key(request)] = row
                for (run, request), row in starts.items():
                    self.calls.setdefault(run + (request,), row)
            if isinstance(value, dict) and "records" in value and "run" in value:
                self.records[_run_key(value["run"])].extend(value["records"])
                for row in value["records"]:
                    if isinstance(row, dict) and isinstance(row.get("request"), dict) and "run_id" in row["request"]:
                        self.calls.setdefault(_request_key(row["request"]), row)
            if (role == "producer_source" and isinstance(value, dict)
                    and isinstance(value.get("request"), dict) and "run_id" in value["request"]):
                self.calls.setdefault(_request_key(value["request"]), value)
            events = value if isinstance(value, list) else [value.get("event")] if isinstance(value, dict) else []
            for event in events:
                if isinstance(event, dict) and "request_seq" in event and "job_instance_id" in event:
                    request = {"run_id": event["run_id"], "run_attempt": int(event["run_attempt"]),
                               "request": event["job_instance_id"] + "/" + str(event["request_seq"])}
                    self.calls[_request_key(request)] = event
            if isinstance(value, dict):
                for witness in value.get("jobs", []):
                    if "inventory_join" in witness:
                        self.witnesses[_witness_digest(witness)] = witness
                if "witness" in value and "inventory_join" in value["witness"]:
                    witness = value["witness"]
                    self.witnesses[_witness_digest(witness)] = witness

    def bound(self, bound):
        if bound is None:
            raise _Missing("absent member")
        key = kernel.canonical_json(bound["payload"])
        cache_key = key, bound["digest"]
        if cache_key not in self.cache:
            row = self.members.get(key)
            if row is None or row["digest"] != bound["digest"]:
                raise _Missing("member has no matching retained locator")
            try:
                raw = self.inputs.read_bound(row["member"], bound["digest"])
            except (ValueError, OSError) as error:
                raise _Missing(str(error)) from error
            if B(raw) != bound["digest"]:
                raise _Missing("member digest differs")
            self.cache[cache_key] = raw
        return self.cache[cache_key]

    def value(self, bound):
        return kernel.strict_loads(self.bound(bound))

    def slice(self, source, *, allow_nonpublic=False):
        try:
            raw = self.bound(source["member"])
        except _Missing:
            digest = source["member"]["digest"] if source.get("member") else None
            if allow_nonpublic and digest in self.nonpublic_by_digest:
                raw = self.nonpublic_by_digest[digest]
            else:
                raise
        pointer = source["pointer"]
        value = kernel.resolve_pointer(kernel.strict_loads(raw), pointer)
        if pointer:
            if raw not in self.spans:
                self.spans[raw] = _token_spans(raw)
            digest = B(self.spans[raw][pointer])
        else:
            digest = B(raw)
        if digest != source["value_digest"]:
            raise _Missing("source token digest differs")
        return value

    def slices(self, sources):
        return [self.slice(source) for source in sources]

    def eligible(self, invocation, mode, binding, *, attempt=True):
        identity = _run_key(invocation["run"])
        source = self.attempts.get(identity)
        if (source is None or invocation["mode"] != mode or source["mode"] != mode
                or not source["served"] or source["budget_paused"]
                or (attempt and not source["attempted"])
                or (source["event"] == "schedule" and identity[1] != 1)):
            return False
        if mode == "operational" and source["event"] != "schedule":
            return False
        if (source["repository_id"] != binding["repository_id"]
                or source["workflow_path"] != binding["workflow_path"]
                or source["head_sha"] != binding["producer_revision"]):
            return False
        try:
            marker = self.value(invocation["marker"])
            report = self.value(invocation["report"])
            if marker["mode"] != mode or _run_key(marker) != identity or _run_key(report) != identity:
                return False
            if report["part"]["execution_digest"] != binding["acquisition"]["execution_digest"]:
                return False
            metadata = self.slices(invocation["attempt_sources"])
            for row in metadata:
                if (str(row.get("id")) != str(identity[0]) or int(row["run_attempt"]) != identity[1]
                        or row["repository"]["id"] != binding["repository_id"]
                        or row["path"] != binding["workflow_path"]
                        or row["event"] != source["event"] or row["head_sha"] != source["head_sha"]):
                    return False
            return True
        except (_Missing, ValueError, KeyError, TypeError):
            return False

    def call(self, request):
        return self.calls.get(_request_key(request))

    def witness(self, witness):
        key = _witness_digest(witness)
        if key in self.witness_results:
            return self.witness_results[key]
        self.witness_results[key] = (False, True)
        source_ok = True
        try:
            inventory = self.slices(witness["inventory_join"]["sources"])
            if not inventory:
                return False, False
            join = witness["inventory_join"]
            job = witness["job"]
            matches = [row for row in inventory if str(row.get("id")) == job["job_id"]
                       and str(row.get("run_id")) == job["run"]["run_id"]
                       and row.get("run_attempt") == job["run"]["run_attempt"]]
            if not matches:
                return False, False
            raw = matches[0]
            for source_name, proof_name in (("workflow_path", "workflow_path"), ("job_key", "job_key"),
                                            ("matrix", "matrix"), ("name", "rendered_job_name"),
                                            ("runner_id", "runner_id"), ("runner_name", "runner_name"),
                                            ("started_at", "job_started_at")):
                if raw.get(source_name) != join[proof_name]:
                    return False, False
            if "job_instance_id" in raw and raw["job_instance_id"] != join["job_instance_id"]:
                return False, False
            log = self.logs.get(witness["log_digest"])
            if log is None:
                return False, True
            unique = {}
            for observation in log["logical_observations"]:
                identifier = observation["observation_id"]
                if identifier in unique and unique[identifier] != observation:
                    return False, True
                unique[identifier] = observation
            observations = list(unique.values())
            opens = [row for row in observations if row["kind"] == "job_open"]
            closes = [row for row in observations if row["kind"] == "job_close"]
            if len(opens) != 1:
                return False, True
            opened = opens[0]
            source_ok = (str(opened["run_id"]) == job["run"]["run_id"]
                         and int(opened["run_attempt"]) == job["run"]["run_attempt"]
                         and opened["job_instance_id"] == join["job_instance_id"]
                         and opened["workflow_path"] == join["workflow_path"]
                         and opened["job_name"] == join["rendered_job_name"]
                         and opened["matrix"] == join["matrix"]
                         and opened["runner_name"] == join["runner_name"])
            if not source_ok:
                return False, False
            if len(closes) != 1:
                return False, True
            closed = closes[0]
            normalized = []
            for row in observations:
                if row["kind"] != "job_close":
                    normalized.append({key: value for key, value in row.items() if key != "written_at"})
            normalized.sort(key=lambda row: row["observation_id"].encode("utf-8"))
            digest = H(normalized)
            starts = [row for row in observations if row["kind"] == "request_start"]
            responses = [row for row in observations if row["kind"] == "response"]
            sequences = sorted(int(row["request_seq"]) for row in starts)
            last = max(sequences, default=0)
            summary = closed["summary"]
            valid = (
                B(kernel.canonical_json(opened)) == witness["job_open_digest"]
                and B(kernel.canonical_json(closed)) == witness["job_close_digest"]
                and "sha256:" + summary["observation_digest"] == digest
                and digest == witness["close_observation_digest"] == witness["recomputed_observation_digest"]
                and len(starts) == int(summary["expected_request_count"]) == witness["expected_request_count"]
                == witness["observed_request_count"]
                and len(responses) == int(summary["response_count"]) == witness["expected_response_count"]
                == witness["observed_response_count"]
                and last == int(summary["last_request_seq"]) == witness["last_request_seq"]
                == witness["observed_last_request_seq"]
                and sequences == list(range(1, last + 1))
                and {row["request_seq"] for row in starts} == {row["request_seq"] for row in responses}
                and not summary["unacknowledged_ids"]
                and not any(witness[name] for name in ("sequence_gaps", "missing_responses", "collection_error_ids",
                                                       "conflicting_observation_ids", "unacknowledged_ids"))
            )
            request_ids = [{"run_id": row["run_id"], "run_attempt": int(row["run_attempt"]),
                            "request": row["job_instance_id"] + "/" + str(row["request_seq"])} for row in starts]
            valid = valid and sorted(map(_request_key, request_ids)) == sorted(map(_request_key, witness["request_ids"]))
            if "archive_recipe" in log:
                recipe = log["archive_recipe"]
                content = b"".join(kernel.canonical_json(row) + b"\n" for row in log["logical_observations"])
                stream = io.BytesIO()
                with tarfile.open(fileobj=stream, mode="w", format=tarfile.USTAR_FORMAT) as archive:
                    info = tarfile.TarInfo(recipe["member"])
                    info.size = len(content)
                    for field in ("gid", "uid", "mtime", "mode"):
                        setattr(info, field, recipe[field])
                    archive.addfile(info, io.BytesIO(content))
                valid = valid and B(stream.getvalue()) == log["unexported_archive_digest"]
            result = bool(valid), source_ok
        except (_Missing, KeyError, ValueError, TypeError):
            result = False, source_ok
        self.witness_results[key] = result
        return result

    def witnessed(self, digests, requests=()):
        if not digests:
            return False
        covered = set()
        for digest in digests:
            witness = self.witnesses.get(digest)
            if witness is None or not self.witness(witness)[0]:
                return False
            covered.update(map(_request_key, witness["request_ids"]))
        return all(_request_key(request) in covered for request in requests)

    def phase_valid(self, phase, binding):
        """Use the producer adapter's existing phase predicate.

        A public-consumer adapter overrides this capability instead of
        synthesizing producer-only source or controlled-attempt inputs.
        """
        return _phase_valid(self, phase, binding)


def _read_projection(read):
    return {key: read[key] for key in ("scope", "request", "family_id", "request_shape_digest", "started_at",
                                      "completed_at", "outcome", "http_status")} | {
        "raw_digest": read["raw"]["digest"] if read["raw"] else None}


def _read_valid(evidence, read, census, *, positive=False):
    binding, claim = census["binding"], census["claim"]
    if (H(_read_projection(read)) != read["read_digest"]
            or read["scope"]["fence"] != claim["fence"]
            or read["scope"]["repository_id"] != binding["repository_id"]
            or read["scope"]["workflow_path"] != binding["workflow_path"]
            or _time(read["started_at"]) < _time(claim["fence"])
            or _time(read["completed_at"]) < _time(read["started_at"])):
        return False
    if evidence.call(read["request"]) is None:
        return False
    if positive and not evidence.witnessed(read["call_sources"], [read["request"]]):
        return False
    if read["raw"] is not None:
        try:
            evidence.bound(read["raw"])
        except _Missing:
            return False
    return True


def _boundary_valid(evidence, census):
    boundary = census["history_boundary"]
    if boundary["at"] is None or boundary["retained_from"] is None:
        return False
    binding = census["binding"]
    fence = _time(census["claim"]["fence"])
    try:
        sources = evidence.slices(boundary["sources"])
        if not sources:
            return False
        for source in sources:
            if not isinstance(source, dict):
                continue
            if (source.get("repository", {}).get("id") == binding["repository_id"]
                    and source.get("workflow_path") == binding["workflow_path"]
                    and source.get("retained_history_start") == boundary["at"]
                    and _time(source["retained_history_end"]) >= fence
                    and not source.get("workflow_commits_next")
                    and source.get("workflow_commits_total_count") == len(source.get("workflow_commits", []))
                    and source.get("workflow_commits")
                    and any(not row["parents"] for row in source["workflow_commits"])):
                return True
            if (isinstance(source.get("history"), dict)
                    and source.get("repository", {}).get("id") == binding["repository_id"]
                    and source.get("repository", {}).get("created_at") == boundary["at"]):
                history = source["history"]
                commits = history.get("commits", [])
                if (history.get("next") is None and history.get("total_count") == len(commits)
                        and any(not row["parents"] and binding["workflow_path"] in row.get("workflow_paths", [])
                                for row in commits)):
                    return True
        if boundary["method"] == "complete_checkpoint" and boundary["checkpoint"] is not None:
            ckpt = evidence.value(boundary["checkpoint"])
            if (ckpt.get("complete_checkpoint_input") is True
                    and ckpt.get("repository_id") == binding["repository_id"]
                    and ckpt.get("workflow_path") == binding["workflow_path"]
                    and ckpt.get("snapshot_start") == boundary["at"] == boundary["retained_from"]
                    and _time(ckpt["snapshot_end"]) >= fence):
                return True
    except (_Missing, KeyError, ValueError, TypeError):
        pass
    return False


def _exclusion_valid(evidence, exclusion, binding):
    try:
        sources = evidence.slices(exclusion["evidence"]["source_rows"])
        if exclusion["kind"] == "source_no_item_calls":
            return any(source.get("run") == exclusion["run"]
                       and source.get("repository_id") == binding["repository_id"]
                       and source.get("all_instrumented_job_identities")
                       and source.get("item_scoped_request_identities") == [] for source in sources)
        if exclusion["phase"] is not None:
            return (kernel.json_equal(exclusion["phase"]["run"], exclusion["run"])
                    and evidence.phase_valid(exclusion["phase"], binding))
    except (_Missing, KeyError, ValueError):
        pass
    return False


def _phase_valid(evidence, phase, binding):
    try:
        release = evidence.value(phase["reader_release"])
        source = base64.b64decode(release["content"], validate=True)
        if (B(source) != release["decoded_source_digest"] or B(source) != binding["reader_source_digest"]
                or release["sha"] != binding["producer_revision"]
                or release["query_profile_digest"] != binding["query_profile_digest"]
                or release["archive_bound"] != 1 or release["conditional_fallback_bound"] != 1):
            return False
        released = [value for _, value in evidence.values if isinstance(value, dict)
                    and "source_utf8" in value and value.get("release_metadata") == phase["reader_release"]]
        if not any(value["source_utf8"].encode("utf-8") == source for value in released):
            return False
        tree = ast.parse(source)
        # This released path takes retained bytes and a control capability.
        # It cannot name an item-send capability, import it, or use dynamic code.
        names = {node.id for node in ast.walk(tree) if isinstance(node, ast.Name)}
        attributes = {node.attr for node in ast.walk(tree) if isinstance(node, ast.Attribute)}
        if names & {"eval", "exec", "__import__", "open", "getattr"}:
            return False
        if not attributes <= {"sha256", "hexdigest", "census_once_per_family", "predecessor_archive_once",
                               "selected_missing_job_fallback_at_most_once", "write_same_mode_report_and_index"}:
            return False
        controlled = evidence.attempts.get(_run_key(phase["run"]))
        if controlled is None or controlled["observed_item_sends"] != 0 or phase["observed_item_sends"] != 0:
            return False
        report = evidence.value(phase["phase_input_report"])
        if evidence.slice(phase["phase_input_part"]) != report["part"]:
            return False
        if not phase["attempt_sources"] or not evidence.witnessed(phase["call_sources"]):
            return False
        evidence.slices(phase["attempt_sources"])
        for retained in phase["retained_pages"]:
            evidence.bound(retained["bytes"])
        return bool(phase["retained_pages"])
    except (_Missing, KeyError, ValueError, SyntaxError, TypeError):
        return False


def _census(evidence, census):
    """Derive closure and per-cause history from one retained snapshot."""
    reads = {row["read_digest"]: row for row in census["raw_sources"]}
    binding = census["binding"]
    exclusions = {_run_key(row["run"]) for row in census["exclusions"]
                  if _exclusion_valid(evidence, row, binding)}
    boundary = _boundary_valid(evidence, census)
    ranges_ok = bool(census["ranges"])
    run_ids = set()
    for interval in census["ranges"]:
        if interval["children"]:
            ranges_ok = False
            continue
        pages = interval["pages"]
        if not pages or pages[-1]["next"] is not None:
            ranges_ok = False
        rows_seen = []
        for index, page in enumerate(pages):
            try:
                raw = evidence.value(page["raw"])
                rows = evidence.slices(page["rows"])
                source_rows = raw.get("workflow_runs", [])
                count = raw.get("total_count")
                selected = reads.get(page["completed_by"])
                valid = (page["state"] == "complete" and page["index"] == index
                         and count == page["source_count"] and len(rows) == page["row_count"]
                         and rows == source_rows and selected is not None
                         and selected["raw"] == page["raw"] and _read_valid(evidence, selected, census, positive=True)
                         and selected["outcome"] == "success" and count <= census["range_policy"]["result_limit"])
                if index:
                    valid = valid and page["requested"] == pages[index - 1]["next"]
                else:
                    valid = valid and page["requested"] is None
                ranges_ok = ranges_ok and valid
                rows_seen.extend(str(row["id"]) for row in rows)
            except (_Missing, KeyError, ValueError, TypeError):
                ranges_ok = False
        run_ids.update(rows_seen)
        ranges_ok = ranges_ok and sorted(set(rows_seen), key=int) == interval["run_ids"]
        ranges_ok = ranges_ok and interval["source_count"] == len(rows_seen)
    if boundary:
        leaves = sorted(census["ranges"], key=lambda row: row["connection"][2:4])
        cursor = census["history_boundary"]["at"]
        for interval in leaves:
            if _time(interval["connection"][2]) > _time(cursor):
                ranges_ok = False
            cursor = max(cursor, interval["connection"][3])
        ranges_ok = ranges_ok and cursor >= census["claim"]["fence"]
    traversals_ok = bool(census["attempt_traversals"])
    traversal_complete = {}
    for traversal in census["attempt_traversals"]:
        try:
            rows = evidence.slices(traversal["mapping_sources"])
            numbers = sorted({int(row.get("run_attempt", row.get("run", {}).get("run_attempt", 0))) for row in rows})
            valid = (numbers == traversal["attempt_numbers"]
                     and numbers == list(range(1, traversal["maximum_attempt"] + 1)))
        except (_Missing, KeyError, ValueError):
            valid = False
        traversal_complete[traversal["run_id"]] = valid
        traversals_ok = traversals_ok and valid
    identities_ok = set(row["run_id"] for row in census["runs"]) == run_ids
    for row in census["runs"]:
        try:
            sources = evidence.slices(row["source_rows"])
            identities_ok = identities_ok and any(str(source.get("id")) == row["run_id"]
                                                  and source.get("path") == row["workflow_path"]
                                                  and source.get("created_at") == row["created_at"] for source in sources)
        except (_Missing, KeyError, ValueError):
            identities_ok = False
    possible = set()
    attempts_ok = True
    first = _run_key(census["claim"]["first_verifier"])
    for row in census["attempts"]:
        try:
            sources = evidence.slices(row["source_rows"])
            identity = _run_key(row["run"])
            matched = any((source.get("run") == row["run"] or
                           (str(source.get("run_id")) == str(identity[0])
                            and source.get("run_attempt") == identity[1]))
                          and source.get("run_started_at") == row["run_started_at"] for source in sources)
            attempts_ok = attempts_ok and matched
            if identity != first and identity not in exclusions:
                if row["run_started_at"] is None or _time(row["run_started_at"]) < _time(census["claim"]["fence"]):
                    possible.add(identity)
                elif row["membership"] not in ("outside_fence", "verifier_only"):
                    attempts_ok = False
        except (_Missing, KeyError, ValueError):
            attempts_ok = False
    # Discover omissions independently of the asserted attempts list.
    for role, raw in evidence.values:
        if role != "raw_response" or not isinstance(raw, dict):
            continue
        for candidate in raw.get("workflow_runs", []):
            if candidate.get("path") != binding["workflow_path"]:
                continue
            for attempt in candidate.get("attempts", []):
                identity = int(candidate["id"]), int(attempt["run_attempt"])
                if (identity != first and identity not in exclusions
                        and (attempt["run_started_at"] is None
                             or _time(attempt["run_started_at"]) < _time(census["claim"]["fence"]))):
                    possible.add(identity)
    cause_rows = []
    for cause in sorted(census["causes"], key=lambda row: row["cause_digest"]):
        failures, progress = set(), set()
        facts = set()
        subject = cause["subject"]
        resolved = False
        for attempt in sorted(cause["attempts"], key=lambda row: _run_key(row["invocation"]["run"])):
            invocation = attempt["invocation"]
            if not evidence.eligible(invocation, census["mode"], binding):
                continue
            selected = [reads[digest] for digest in attempt["read_digests"] if digest in reads]
            selected = [read for read in selected if _read_valid(evidence, read, census)]
            if not selected:
                continue
            advances = set()
            for read in selected:
                if read["outcome"] != "success" or read["raw"] is None:
                    continue
                try:
                    raw = evidence.value(read["raw"])
                except _Missing:
                    continue
                if subject["kind"] == "attempt_traversal" and raw.get("run", {}).get("run_id") == subject["run_id"]:
                    normalized = {key: raw[key] for key in ("run", "run_started_at", "completed_at", "membership")}
                    key = H(["attempt", raw["run"]["run_id"], str(raw["run"]["run_attempt"])])
                    advances.add(("attempt_identity", key, H(normalized)))
                elif subject["kind"] == "identity" and str(raw.get("run_id", raw.get("id"))) == subject["run_id"]:
                    normalized = {key: raw[key] for key in ("run_id", "created_at", "workflow_path", "status")}
                    advances.add(("run_identity", H(["run", raw["run_id"]]), H(normalized)))
                    resolved = True
                elif subject["kind"] == "history_boundary" and boundary:
                    resolved = True
            known_keys = {(kind, key) for kind, key, _ in facts}
            new = {fact for fact in advances if fact[:2] not in known_keys}
            facts.update(new)
            identity = _run_key(invocation["run"])
            if new:
                progress.add(identity)
            else:
                failures.add(identity)
        kind = subject["kind"]
        if kind == "history_boundary":
            resolved = boundary
        elif kind == "attempt_traversal":
            resolved = traversal_complete.get(subject["run_id"], False)
        elif kind in ("range", "creation_range", "range_page"):
            resolved = ranges_ok
        failures -= progress
        state = "closed" if resolved else "terminal_unresolved" if not cause["addressing_families"] or len(failures) >= 2 else "pending"
        cause_rows.append({"cause_digest": cause["cause_digest"], "state": state,
                           "failure_count": len(failures), "failure_runs": [_run(key) for key in sorted(failures)],
                           "progress_count": len(progress)})
    closed = (boundary and ranges_ok and traversals_ok and identities_ok and attempts_ok
              and all(row["state"] == "closed" for row in cause_rows)
              and len(exclusions) == len(census["exclusions"]))
    cause_kinds = {cause["subject"]["kind"] for cause in census["causes"]}
    all_gaps_covered = (
        (boundary or "history_boundary" in cause_kinds)
        and (bool(census["ranges"]) or bool(cause_kinds & {"range", "creation_range", "range_page"}))
        and (len(exclusions) == len(census["exclusions"]) or "exclusion" in cause_kinds)
    )
    is_terminal = (
        bool(cause_rows)
        and all(row["state"] in ("closed", "terminal_unresolved") for row in cause_rows)
        and any(row["state"] == "terminal_unresolved" for row in cause_rows)
        and all_gaps_covered
    )
    state = "closed" if closed else "terminal_unknown" if is_terminal else "open"
    if census["invalidation"] is not None:
        state = "invalidated"
    return {"produced_by": deepcopy(census["produced_by"]["run"]), "state": state, "causes": cause_rows}, possible, run_ids


def _result_digest(report, entry):
    inventory = entry["inventory"]
    selector = next(row["inventory"] for row in report["part"]["items"] if row["item_id"] == entry["item_id"])
    pages = [{key: row[key] for key in ("family", "connection", "index", "digest")} for row in inventory["pages"]]
    return H({key: selector[key] for key in ("repository_id", "read_day", "capture_at", "query_profile_digest")}
             | {"connections_digest": inventory["frontier"]["connections_digest"], "pages": pages})


def _claim_digest(part):
    binding = part["binding"]
    subject = {key: binding[key] for key in ("acquisition", "result_digest", "repository_id", "read_day", "capture_at",
                                             "query_profile_digest", "workflow_path")}
    return H({"schema_revision": 1, "mode": part["mode"], "subject": subject,
              "first_verifier": part["claim"]["first_verifier"], "fence": part["claim"]["fence"]})


def _paid_requests(evidence, reports, censuses, parts):
    requests = {}

    def add(request):
        if request is not None:
            requests[_request_key(request)] = request

    for report in reports:
        for entry in report["items"]:
            for request in entry.get("inventory", {}).get("requests", []):
                add(request)
    for census in censuses:
        for read in census["raw_sources"]:
            add(read["request"])
    for part in parts:
        for attempt in part["target_attempts"]:
            for name in ("archive", "fallback"):
                if attempt[name] is not None:
                    for request in attempt[name]["request_ids"]:
                        add(request)
    for key in evidence.calls:
        add({"run_id": str(key[0]), "run_attempt": key[1], "request": key[2]})
    for records in evidence.records.values():
        for row in records:
            if evidence.call(row["request"]) is not None:
                add(row["request"])
    return requests


def _combined_day(evidence, combined):
    """Validate the independent receipt/stream/raw-inventory data projection."""
    context = combined["context"]
    day = combined["day_file"]
    receipt = combined["receipt_evidence"]
    index = combined["inventory_index"]
    traversal = combined["raw_traversal"]
    good = True

    def same_ref(reference, expected):
        files = evidence.inputs.resolve_evidence(reference)
        return len(files) == 1 and kernel.strict_loads(files[0].raw) == expected

    try:
        good = same_ref(combined["day_file_ref"], day)
        artifact_files = evidence.inputs.resolve_evidence(combined["inventory_artifact_ref"])
        artifact = kernel.strict_loads(artifact_files[0].raw)
        good = good and artifact["event"] == "schedule" and artifact["run"]["run_attempt"] == 1
        good = good and artifact["workflow_path"] == context["expected_workflow_path"]
        good = good and artifact["source_revision"] == context["expected_source_revision"]
        good = good and len(artifact_files) == 1
        for key in ("repository", "repository_id"):
            good = good and artifact[key] == context[key] == day[key] == index[key]
        good = good and artifact["artifact_name"] == "ci-inventory-day-" + context["day"]
        good = good and evidence.value(combined["inventory_index_member"]) == index
        good = good and index["request_inventory_view"]["inventory_ref"] == context["inventory_ref"]
        good = good and index["source_digest"] == H(index["parts"])
        names = [row["name"] for row in index["parts"]]
        good = good and names == sorted(set(names), key=lambda name: name.encode("utf-8"))
        manifest = {row["name"]: row["digest"] for row in artifact["members"]}
        for part in index["parts"]:
            good = good and manifest.get(part["name"]) == part["digest"]
            evidence.bound({"payload": artifact["run"] | {"member": part["name"]}, "digest": part["digest"]})
        coverage = day["coverage"]
        good = good and same_ref(coverage["evidence_ref"], receipt)
        good = good and same_ref(coverage["scope_ref"], receipt["scope"])
        scope = receipt["scope"]
        good = good and scope["source_app_id"] == context["source_app_id"]
        good = good and context["repository_id"] in scope["repository_ids"]
        good = good and scope["observed_at"] == context["capture_at"]
        required_start = _time(context["read_day"]["start"]) - timedelta(hours=12)
        cursor = required_start
        expected_guids = set()
        certificates = receipt["listing_certificates"]
        for certificate, interval in zip(certificates, coverage["listed_intervals"]):
            start, end = map(_time, (certificate["interval"]["start"], certificate["interval"]["end"]))
            good = good and start <= cursor and end > start
            cursor = max(cursor, end)
            good = good and certificate["interval"] == {key: interval[key] for key in ("start", "end")}
            good = good and certificate["source_app_id"] == context["source_app_id"]
            good = good and certificate["repository_id"] == context["repository_id"]
            good = good and _time(certificate["scan_started_at"]) >= _time(context["capture_at"])
            pages = certificate["pages"]
            good = good and bool(pages) and pages[-1]["next"] is None
            guids = set()
            for number, page in enumerate(pages):
                good = good and page["index"] == number
                for delivery in page["deliveries"]:
                    good = good and delivery["repository_id"] == context["repository_id"]
                    good = good and delivery["event"] in scope["subscribed_events"]
                    guids.add(delivery["guid"])
            good = good and all(page["total_count"] == len(guids) for page in pages)
            digest = B(b"\n".join(value.encode("utf-8") for value in sorted(guids)))
            good = good and interval["expected_guid_count"] == len(guids)
            good = good and interval["expected_guid_digest"] == digest
            expected_guids.update(guids)
        good = good and len(certificates) == len(coverage["listed_intervals"])
        good = good and cursor >= _time(context["capture_at"])
        good = good and expected_guids == set(receipt["expected_guids"])
        policy = receipt["policy"]
        good = good and _time(policy["enabled_since"]) <= _time(context["read_day"]["start"])
        good = good and _time(policy["protected_since"]) <= _time(context["read_day"]["start"])
        policy_cursor = _time(context["read_day"]["start"])
        probes = policy["authorization_probes"]
        authorized = {row["principal"] for row in probes if row["operation"] == "publish_ci" and row["allowed"]}
        refused = {row["principal"] for row in probes if row["operation"] == "publish_ci" and not row["allowed"]}
        for applied in policy["applied_intervals"]:
            if _time(applied["start"]) <= policy_cursor:
                good = good and applied["publisher_enabled"] and set(applied["ci_publish_principals"]) == authorized
                good = good and all(applied[key] == policy[key] for key in ("listener_revision", "broker_revision", "static_grant_revision"))
                policy_cursor = max(policy_cursor, _time(applied["end"]))
        good = good and policy_cursor >= _time(context["read_day"]["end"])
        good = good and bool(authorized) and bool(refused) and not authorized & refused
        stream = receipt["stream_snapshot"]
        seen = set()
        receipt_jobs, receipt_attempts = set(), set()
        for observation in receipt["observations"]:
            payload = observation["payload"]
            guid = observation["guid"]
            good = good and guid in expected_guids and payload["delivery_guid"] == guid
            good = good and observation["stream_id"] == stream["stream_id"] == coverage["stream_id"]
            good = good and observation["sequence"] in stream["retained_sequences"]
            good = good and stream["first_seq"] <= observation["sequence"] <= stream["upper_sequence"]
            good = good and B(kernel.canonical_json(payload)) == observation["payload_digest"]
            good = good and payload["repository_id"] == context["repository_id"]
            good = good and _time(observation["acknowledged_at"]) <= _time(stream["read_completed_at"])
            seen.add(guid)
            if payload["action"] == "completed" and payload["kind"] == "workflow_run":
                run = payload["workflow_run"]
                if context["read_day"]["start"] <= run["updated_at"] < context["read_day"]["end"]:
                    receipt_attempts.add((context["repository_id"], run["run_id"], run["run_attempt"]))
            elif payload["action"] == "completed":
                good = False
        if not receipt_jobs:
            good = good and day["job_rows"] == []
        if not receipt_attempts:
            good = good and day["run_rows"] == []
        good = good and seen == expected_guids
        good = good and not any(receipt[key] or coverage[key] for key in ("unresolved_guids", "expired_guids"))
        good = good and not stream["expired_sequences"]
        population = combined["read_day_population"]
        boundary = evidence.value(population["coverage"]["history_boundary"])
        history = boundary["history"]
        commits = history["commits"]
        good = good and boundary["repository"]["id"] == context["repository_id"]
        good = good and boundary["repository"]["created_at"] == traversal["history_boundary"]["at"]
        good = good and history["next"] is None and history["total_count"] == len(commits)
        good = good and any(not row["parents"] and context["expected_workflow_path"] in row["workflow_paths"]
                            for row in commits)
        roots = {row["source_run_id"] for row in population["opening_runs"]}
        roots.update(row["target_run_id"] for row in population["source_events"])
        discovered = {}
        for page in traversal["discovery_pages"]:
            raw = evidence.value(page["source"])
            good = good and page["state"] == "complete" and page["next"] == raw.get("next")
            good = good and raw["total_count"] == page["source_count"] == len(raw["workflow_runs"])
            discovered.update((str(row["id"]), row) for row in raw["workflow_runs"])
        roots.update(discovered)
        good = good and {root[2] for root in traversal["frontier_roots"]} == roots
        pages_by_run = defaultdict(list)
        inventory_jobs, inventory_attempts = set(), set()
        jobs_from_sources = set()
        for page in traversal["run_pages"]:
            raw = evidence.value(page["source"])
            pages_by_run[page["connection"][2]].append(page)
            good = good and page["state"] == "complete" and page["row_count"] == len(raw["jobs"])
            good = good and page["next"] == raw.get("next")
            for job in raw["jobs"]:
                job_run = str(job["run_id"]), int(job["run_attempt"])
                jobs_from_sources.add(job_run + (str(job["id"]),))
                if job["completed_at"] is not None and context["read_day"]["start"] <= job["completed_at"] < context["read_day"]["end"]:
                    inventory_jobs.add((context["repository_id"], job_run[0], str(job_run[1]), str(job["id"])))
        for run_id in roots:
            pages = sorted(pages_by_run[run_id], key=lambda row: row["index"])
            good = good and bool(pages) and pages[-1]["next"] is None
            good = good and [page["index"] for page in pages] == list(range(len(pages)))
            for previous, page in zip(pages, pages[1:]):
                good = good and previous["next"] == page["requested"]
        good = good and jobs_from_sources == {(row["run_id"], row["run_attempt"], row["job_id"]) for row in combined["source_jobs"]}
        for metadata in combined["source_run_metadata"]:
            raw_run = discovered.get(metadata["run_id"])
            good = good and raw_run is not None
            for attempt in metadata["attempts"]:
                evidence.bound(attempt["source"])
                if raw_run is None:
                    continue
                good = good and raw_run["path"] == metadata["workflow_path"]
                good = good and raw_run["event"] == metadata["event"]
                good = good and raw_run["created_at"] == metadata["created_at"]
                good = good and raw_run["run_attempt"] == attempt["run_attempt"]
                good = good and raw_run["status"] == attempt["status"]
                good = good and raw_run["run_started_at"] == attempt["run_started_at"]
                completed = raw_run["updated_at"] if raw_run["status"] == "completed" else None
                good = good and completed == attempt["completed_at"]
                if completed is not None and context["read_day"]["start"] <= completed < context["read_day"]["end"]:
                    inventory_attempts.add((context["repository_id"], metadata["run_id"], str(attempt["run_attempt"])))
        for row in combined["source_jobs"]:
            evidence.bound(row["source"])
        for read in combined["source_reads"]:
            good = good and read["outcome"] == "success" and read["http_status"] == 200
            evidence.bound(read["response"])
        good = good and not traversal["ambiguous_attempts"] and not traversal["deleted_runs"]
        good = good and inventory_jobs == receipt_jobs and inventory_attempts == receipt_attempts
        for name, identities in (("jobs", inventory_jobs), ("run_attempts", inventory_attempts)):
            encoded = sorted(kernel.canonical_json(list(identity)) for identity in identities)
            projection = {"count": len(encoded), "digest": B(b"\n".join(encoded))}
            good = good and index["completed_identity_sets"][name] == projection == day["completed_identity_sets"][name]
        counts = {"inventory": len(inventory_jobs), "receipts": len(receipt_jobs)}
        return bool(good), counts
    except (_Missing, ValueError, KeyError, TypeError, OSError):
        return False, None


@kernel.register("journal_progress", "journal-verification")
def journal_progress(inputs, component):
    evidence = _Evidence(inputs)
    reports = sorted((value for role, value in evidence.values if role == "run_report"), key=_run_key)
    censuses = sorted((value for role, value in evidence.values if role == "census_proof"),
                      key=lambda value: _run_key(value["produced_by"]["run"]))
    parts = sorted((value for role, value in evidence.values if role == "verification_part"),
                   key=lambda value: _run_key(value["verifier"]["run"]))
    if not parts or not reports:
        raise ValueError("journal verification requires a report and a verification part")
    selected = parts[-1]
    binding = selected["binding"]
    item_id = binding["acquisition"]["item_id"]
    mode = selected["mode"]
    active_claim = selected["claim"]
    first_claim = parts[0]["claim"]
    rejected = evidence.source_conflict or any(not check.valid for check in inputs.schema_checks())
    latest_report = reports[-1]
    latest_entry = next(row for row in latest_report["items"] if row["item_id"] == item_id)
    paid = _paid_requests(evidence, reports, censuses, parts)
    core, graphql, unknown = 0, 0, 0
    graphql_requests = 0
    for key in paid:
        call = evidence.calls.get(key)
        units = None
        if call is not None:
            units = call.get("charged_units")
            if units is None:
                units = call.get("charged_core_units")
            if units is None and isinstance(call.get("primary_charge"), dict):
                units = call["primary_charge"].get("units")
        if call is None or units is None:
            unknown += 1
        elif call.get("rate_resource") == "graphql":
            graphql_requests += 1
            if call.get("graphql_cost") is None:
                unknown += 1
            else:
                graphql += int(call["graphql_cost"])
        else:
            core += int(units)
    latest_run = _run_key(selected["verifier"]["run"])
    latest_invocation = selected["verifier"]
    for role, value in evidence.values:
        if role == "source_mapping" and isinstance(value, dict) and isinstance(value.get("invocation"), dict):
            candidate = value["invocation"]
            if _run_key(candidate["run"]) > latest_run:
                latest_run = _run_key(candidate["run"])
                latest_invocation = candidate
    for run_key in evidence.attempts:
        if run_key > latest_run:
            latest_run = run_key
            latest_invocation = None
    served_mode = "none"
    latest_attempt = evidence.attempts.get(latest_run)
    if latest_attempt is not None and (not latest_attempt["served"]
                                       or (latest_attempt["event"] == "schedule" and latest_run[1] != 1)):
        served_mode = "none"
    elif latest_invocation is not None:
        try:
            marker = evidence.value(latest_invocation["marker"])
            if _run_key(marker) == _run_key(latest_invocation["run"]):
                served_mode = marker["mode"]
        except (_Missing, KeyError, ValueError):
            pass
    elif latest_attempt is not None:
        served_mode = latest_attempt["mode"]
    connections = {(row["family"], kernel.canonical_json(row["connection"])) for row in latest_entry["inventory"]["pages"]}
    connection_rows = [[family, kernel.strict_loads(connection)] for family, connection in connections]
    connection_rows.sort(key=kernel.canonical_json)
    observations = {"journal_complete": False, "journal_mode": mode, "r5_credit": False,
                    "result_digest": binding["result_digest"], "cursor_advance": False,
                    "journal_old_claim_invalidated": False, "served_mode": served_mode,
                    "observed_core_requests": len(paid) - graphql_requests,
                    "primary_core": None if unknown else core,
                    "graphql_requests": graphql_requests, "graphql_points": graphql,
                    "unknown_requests": unknown, "connections_digest": H(connection_rows)}
    # J04 precedes every fence, census, target and failure admission.
    data_open = (binding["result_digest"] is None or latest_entry["inventory"]["frontier"]["state"] != "closed"
                 or any(row["state"] != "complete" for row in latest_entry["inventory"]["pages"]))
    if data_open:
        observations.update(journal_census_history=[], journal_targets=[], journal_missing_targets=[],
                            journal_target_selection_history=[], selected_target=None, connections_digest=None)
        return kernel.Result("reject", [("demand_invalid", item_id)], observations=observations)
    previous_requests = []
    for report in reports:
        entry = next(row for row in report["items"] if row["item_id"] == item_id)
        inventory = entry["inventory"]
        if inventory["requests"][:len(previous_requests)] != previous_requests:
            rejected = True
        previous_requests = inventory["requests"]
        if (inventory["acquisition"] != binding["acquisition"] or report["part_digest"] != H(report["part"])
                or inventory["query_profile_digest"] != binding["query_profile_digest"]
                or inventory["result_digest"] != _result_digest(report, entry)):
            rejected = True
    transition = next((value for role, value in evidence.values if role == "source_mapping"
                       and isinstance(value, dict) and "events" in value and "old_paid_requests" in value), None)
    reopened = False
    if active_claim != first_claim:
        invalidations = [part for part in parts if part["invalidation"] is not None]
        if transition is not None and invalidations and selected["replaces_claim"] == first_claim["claim_digest"]:
            events = transition["events"]
            kinds = [row["kind"] for row in events]
            reopened = (kinds == ["invalidate_before_item_send", "explicit_data_reopen", "new_first_verifier"]
                        and events[0]["item_sends"] == 0 and events[0]["at"] < events[1]["at"] < events[2]["at"]
                        and events[2]["claim"] == active_claim["claim_digest"])
            try:
                reopened = reopened and evidence.value(events[1]["report"]) == next(
                    report for report in reports if _run_key(report) == _run_key(events[1]["run"]))
                evidence.slice(events[1]["paid_send_source"], allow_nonpublic=True)
                evidence.slice(events[1]["attempt_source"])
                reopened = reopened and transition["new_paid_requests"][:len(transition["old_paid_requests"])] == transition["old_paid_requests"]
            except (_Missing, ValueError, KeyError, StopIteration):
                reopened = False
            observations["journal_item_request_counts"] = {"before": len(transition["old_paid_requests"]),
                                                            "after": len(transition["new_paid_requests"])}
        if not reopened:
            rejected = True
            active_claim = first_claim
    if "journal_item_request_counts" not in observations:
        first_entry = next(row for row in reports[0]["items"] if row["item_id"] == item_id)
        observations["journal_item_request_counts"] = {
            "before": len(first_entry["inventory"]["requests"]),
            "after": len(latest_entry["inventory"]["requests"]),
        }
    if not reopened and any(
            len(next(row for row in report["items"] if row["item_id"] == item_id)["inventory"]["requests"])
            > len(next(row for row in reports[0]["items"] if row["item_id"] == item_id)["inventory"]["requests"])
            for report in reports[1:]):
        rejected = True
    observations["journal_old_claim_invalidated"] = reopened
    observations["journal_fence"] = active_claim["fence"]
    observations["journal_first_verifier"] = deepcopy(active_claim["first_verifier"])
    for part in [*censuses, *parts]:
        if part["claim"]["claim_digest"] != _claim_digest(part):
            rejected = True
        if part["claim"]["claim_digest"] == active_claim["claim_digest"] and part["claim"] != active_claim:
            rejected = True
        subject = part["binding"]
        if part["mode"] == "operational":
            execution = {"schema_version": 1, "kind": "operational_inventory_day"}
            execution.update({key: subject[key] for key in ("repository_id", "read_day", "capture_at", "query_profile_digest")})
            if H(execution) != subject["acquisition"]["execution_digest"]:
                rejected = True
        for key in ("acquisition", "query_profile_digest", "repository_id", "read_day", "capture_at", "workflow_path"):
            if subject[key] != binding[key]:
                rejected = True
        if any(_run_key(target["target"]) == _run_key(part["claim"]["first_verifier"])
               for target in part.get("targets", [])):
            rejected = True
        for cause in part.get("causes", []):
            if cause["cause_digest"] != H({"claim_digest": part["claim"]["claim_digest"], "subject": cause["subject"]}):
                rejected = True
    first_source = evidence.attempts.get(_run_key(active_claim["first_verifier"]))
    if first_source is not None and first_source["phase_started_at"] != active_claim["fence"]:
        rejected = True
    census_history, possible, discovered_runs = [], set(), set()
    census_state = "open"
    for census in censuses:
        # A moved fence cannot acquire a new snapshot under an old subject.
        if census["claim"]["claim_digest"] != active_claim["claim_digest"] and not reopened:
            continue
        row, candidates, range_runs = _census(evidence, census)
        census_history.append(row)
        if census["claim"] == active_claim:
            possible = candidates
            discovered_runs = range_runs
            census_state = row["state"]
    observations["journal_census_history"] = census_history
    current_parts = [part for part in parts if part["claim"] == active_claim]
    current = current_parts[-1] if current_parts else parts[0]
    supplied = {_run_key(row["target"]): row for row in current["targets"]}
    target_keys = (possible | set(supplied)) - {_run_key(active_claim["first_verifier"])}
    targets = {key: {"target": _run(key), "state": "pending", "failure_count": 0, "failure_runs": []}
               for key in target_keys}
    failures = defaultdict(set)
    verified_jobs = {}
    selections = []
    source_ok = census_state == "closed"
    cost_ok = unknown == 0
    report_by_run = {_run_key(report): report for report in reports}
    phase_sends = None
    for part in current_parts:
        invocation = part["verifier"]
        identity = _run_key(invocation["run"])
        controlled = evidence.attempts.get(identity)
        run_report = report_by_run.get(identity)
        added_sends = 0
        if run_report is not None:
            run_entry = next(row for row in run_report["items"] if row["item_id"] == item_id)
            added_sends = sum(1 for req in run_entry["inventory"]["requests"] if _run_key(req) == identity)
        if controlled is not None:
            phase_sends = max(controlled["observed_item_sends"], added_sends, part["phase"]["observed_item_sends"])
        elif added_sends > 0 or part["phase"]["observed_item_sends"] > 0:
            phase_sends = max(added_sends, part["phase"]["observed_item_sends"])
        if phase_sends:
            rejected = True
        if not evidence.eligible(invocation, mode, part["binding"]):
            continue
        if len(part["target_attempts"]) > 1:
            rejected = True
            continue
        physical = defaultdict(set)
        for key, call in evidence.calls.items():
            if key[:2] == identity:
                route = call.get("route", "")
                if "/logs" in route:
                    physical["fallback" if "/jobs/" in route else "archive"].add(key)
        if any(len(calls) > 1 for calls in physical.values()):
            rejected = True
            continue
        for attempt in part["target_attempts"]:
            target = _run_key(attempt["target"])
            if target not in targets:
                targets[target] = {"target": _run(target), "state": "pending", "failure_count": 0, "failure_runs": []}
            selections.append(deepcopy(attempt["target"]))
            oldest = select_target(list(targets.values()))
            if oldest is not None and _run_key(oldest) != target:
                rejected = True
            prior_jobs = [witness["job"] for witness in verified_jobs.values()]
            if not log_read_plan_valid(attempt, prior_jobs):
                rejected = True
                continue
            attempted = False
            for kind in ("archive", "fallback"):
                read = attempt[kind]
                if read is not None:
                    attempted = attempted or any(evidence.call(request) is not None for request in read["request_ids"])
                    if any(_run_key(request) != identity for request in read["request_ids"]):
                        rejected = True
            if not attempted:
                continue
            new = set()
            read_witnesses = set()
            for name in ("archive", "fallback"):
                read = attempt[name]
                if read is not None:
                    read_witnesses.update(read["witness_digests"])
            for witness in part["jobs"]:
                if _run_key(witness["job"]["run"]) != target or witness["reused_from"] is not None:
                    continue
                valid, joined = evidence.witness(witness)
                source_ok = source_ok and joined
                key = _job_key(witness["job"])
                if (valid and _witness_digest(witness) in read_witnesses
                        and witness["first_read_by"] == invocation["run"]):
                    verified_jobs[key] = witness
                    new.add(key)
            relevant = next((row["relevant_jobs"] for row in part["targets"] if _run_key(row["target"]) == target), [])
            required = {_job_key(job) for job in relevant}
            if new and required and required <= verified_jobs.keys():
                targets[target]["state"] = "verified"
            elif not new:
                failures[target].add(identity)
            if len(failures[target]) >= 2 and targets[target]["state"] != "verified":
                targets[target]["state"] = "terminal_unresolved"
        for witness in part["jobs"]:
            if witness["reused_from"] is not None:
                try:
                    earlier = evidence.value(witness["reused_from"])
                    valid = any(_witness_digest(row) == _witness_digest(witness) for row in earlier["jobs"])
                    if not valid:
                        source_ok = False
                except (_Missing, KeyError, ValueError):
                    source_ok = False
    for key, row in targets.items():
        row["failure_runs"] = [_run(identity) for identity in sorted(failures[key])]
        row["failure_count"] = len(failures[key])
    projected_targets = [targets[key] for key in sorted(targets)]
    observations["journal_targets"] = projected_targets
    observations["journal_target_selection_history"] = selections
    covered = set(supplied) if supplied else {key for key in possible if str(key[0]) in discovered_runs}
    observations["journal_missing_targets"] = [_run(key) for key in sorted(possible - covered)]
    observations["selected_target"] = select_target(projected_targets)
    observations["journal_phase_item_sends"] = phase_sends
    source_ok = source_ok and not observations["journal_missing_targets"]
    phase_ok = _phase_valid(evidence, current["phase"], current["binding"])
    source_ok = source_ok and phase_ok
    complete = (source_ok and bool(projected_targets)
                and all(row["state"] == "verified" for row in projected_targets))
    # The separately owned live control tail affects cost, not finite item closure.
    tail = current["phase"]["control_tail_sources"]
    cost_ok = cost_ok and evidence.witnessed(tail)
    for role, value in evidence.values:
        if isinstance(value, dict) and "conditional_fallback" in value:
            premise = value["conditional_fallback"]
            cost_ok = cost_ok and premise["charge_basis"] == "upper_bound" and premise["max_requests"] == 1
    combined = [value for role, value in evidence.values if role == "operation_input"
                and isinstance(value, dict) and value.get("schema_id") == kernel.SCHEMA_BASE + "combined-day-input.schema.json"]
    if combined:
        r7, counts = _combined_day(evidence, combined[0])
        observations["r7_complete"] = r7
        if counts is not None:
            observations["journal_r7_completed_counts"] = counts
        source_ok = source_ok and r7
    causes = census_history[-1]["causes"] if census_history else []
    terminal = terminal_unknown(projected_targets, causes)
    if not census_history or census_state == "open" and not causes:
        terminal = False
    if rejected:
        complete = False
    observations["journal_complete"] = complete
    observations["cursor_advance"] = mode == "operational" and not rejected and (complete or terminal)
    if rejected:
        return kernel.Result("reject", [("demand_invalid", item_id)], observations=observations)
    reasons = []
    if not complete or not cost_ok:
        reasons.append(("cost_unknown", item_id))
    if not source_ok:
        reasons.append(("source_coverage", item_id))
    outcome = "terminal_unknown" if terminal else "accept" if complete and cost_ok else "incomplete"
    projected = project_entry(latest_entry, "complete" if complete else "terminal_unknown" if terminal else "open")
    return kernel.Result(outcome, reasons, [{"item_id": item_id, "state": projected["state"]}], observations)


@kernel.self_test("K22")
def _k22():
    rows = [{"target": _run((number, 1)), "state": "pending"} for number in range(140, 1, -1)]
    for number in range(2, 141):
        assert select_target(rows) == _run((number, 1))
        next(row for row in rows if row["target"] == _run((number, 1)))["state"] = "verified"
    assert select_target(rows) is None
    job = {"run": _run((2, 1)), "job_id": "4"}
    attempt = {"target": _run((2, 1)), "archive": {"kind": "archive", "selected_job": None, "held_jobs": [job]}, "fallback": None}
    assert log_read_plan_valid(attempt, [])
    assert not log_read_plan_valid(attempt, [job])


@kernel.self_test("K23")
def _k23():
    targets = [{"state": "terminal_unresolved"}, {"state": "verified"}]
    assert terminal_unknown(targets, [{"state": "closed"}])
    assert not terminal_unknown(targets, [{"state": "pending"}])
    assert not terminal_unknown(targets + [{"state": "pending"}], [])
    assert not terminal_unknown([], [])


@kernel.self_test("K24")
def _k24():
    raw = b'{"id":9007199254740993, "rows":[ {"id":"2"} ]}'
    assert _token_spans(raw)["/id"] == b"9007199254740993"
    assert _token_spans(raw)["/rows/0"] == b'{"id":"2"}'
    try:
        _token_spans(b'{"id":1,"id":2}')
    except kernel.JSONDefect:
        pass
    else:
        raise AssertionError("duplicate source key accepted")


@kernel.self_test("K25")
def _k25():
    entry = {"state": "partial", "unread_reason": None, "slices": [{"state": "pending"}],
             "inventory": {"requests": [{"request": "paid"}], "result_digest": "retained", "request_journal_complete": False}}
    before = deepcopy(entry)
    projected = project_entry(entry, "terminal_unknown")
    assert projected["inventory"]["requests"] == entry["inventory"]["requests"]
    assert projected["inventory"]["result_digest"] == "retained" and entry == before


@kernel.self_test("K26")
def _k26():
    attempts = [{"invocation": {"mode": "seeded", "run": _run((number, 1))}, "outcome": "progress"} for number in range(3, 7)]
    assert cause_attempt_counts({"attempts": attempts}, "seeded") == ([], 4)
    attempts.append({"invocation": {"mode": "seeded", "run": _run((8, 1))}, "outcome": "failure"})
    attempts.append(deepcopy(attempts[-1]))
    assert cause_attempt_counts({"attempts": attempts}, "seeded") == ([_run((8, 1))], 4)


@kernel.self_test("K27")
def _k27():
    cause = {"attempts": [{"invocation": {"mode": "operational", "run": _run((3, 2))}, "outcome": "failure"}]}
    assert cause_attempt_counts(cause, "seeded") == ([], 0)
    entry = {"state": "partial", "unread_reason": "timeout", "slices": [{"state": "pending"}],
             "inventory": {"requests": [1], "request_journal_complete": False}}
    assert project_entry(entry, "open")["unread_reason"] == "timeout"
    assert project_entry(entry, "complete")["unread_reason"] is None


@kernel.self_test("K28")
def _k28():
    assert B(b"") != H([])
    entry = {"state": "partial", "unread_reason": "failed", "slices": [{"state": "pending"}],
             "inventory": {"requests": [1], "result_digest": B(b"retained data"), "request_journal_complete": False}}
    assert project_entry(entry, "terminal_unknown")["inventory"]["result_digest"] == entry["inventory"]["result_digest"]
