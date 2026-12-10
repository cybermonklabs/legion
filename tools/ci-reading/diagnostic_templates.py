"""Extract and check the reader's closed diagnostic and artifact-name templates (stdlib only).

The table is data, not code evaluated from an artifact. Extraction reads Python syntax and has no network or
subprocess side effects. An interpolation not assigned a type here is an extraction error, not a wildcard.

The closed-state binding at the end of this module is the one validator a ci-reading-report's producer (the reader's
read job) and an independent validator both run, with no reader code: each passes its own acquisition (the artifact
bytes, the report's run metadata and the slice outcomes) as trusted input. The module has no side effects and makes
no request.
"""
import ast
import copy
import hashlib
import itertools
import json
import math
import re
from pathlib import Path

# Schema 2 adds line_templates (the rendered reports' line templates), their slot kinds (a retained slot's named
# document paths, a validated field, an unbound slot, an empty join) and unbound_slots; table 2 holds them.
# Schema 3 adds the contract owner's five line-slot rules: a slot of the same state's identity, a retained value's
# derivation (str.lower, a job name's suite family), a changed-file path, listed unbound, and embeds (a rendering
# held whole, byte for byte); table 3 holds them.
# Schema/table 4 add G26's per-slot comparison marks and the actual report members' comparison classes.
SCHEMA_VERSION = 4
TABLE_VERSION = 4
FIELDS = (
    "own_requests[].label", "admission[].label", "admission[].outcome", "waits[].cause", "waits[].label",
    "parts[].notes[][1]", "detail.jobs[].reasons[]", "coverage.unknown[]", "recovery.unknown[].why",
    "state.terminal_ceiling", "state.windows[].list_errors[]", "state.windows[].merge_path.detail",
    "state.windows[].merged_changes.why", "state.windows[].merged_changes.source",
    "recovery.not_run[].why", "recovery.coverage.source",
    "parts[].attempt_started_at_source", "parts[].archive.detail", "parts[].fallbacks[].error",
    "parts[kind=merge_path].unknown[][1]",
    "index.why", "index.windows[].unread_reason",
    "detail.merged_changes.why", "detail.merged_changes.source", "coverage.scope",
    "bindings.jobs[].coverage", "bindings.jobs[].timing.reasons[]", "reference.scope.inventory_capture",
)
ARTIFACTS = [
    {"template": "ci-reading-lease-a{attempt}-s{slice}", "members": ["lease.json"],
     "member_fields": {"lease.json": {
         "admission[].label": "admission[].label", "admission[].outcome": "admission[].outcome",
         "checkpoint.own_requests[].label": "own_requests[].label",
         "checkpoint.admission[].label": "admission[].label", "checkpoint.admission[].outcome": "admission[].outcome",
         "checkpoint.waits[].cause": "waits[].cause", "checkpoint.waits[].label": "waits[].label",
         "checkpoint.recovery.unknown[].why": "recovery.unknown[].why",
         "checkpoint.recovery.not_run[].why": "recovery.not_run[].why",
         "checkpoint.recovery.coverage.source": "recovery.coverage.source",
         "checkpoint.terminal_ceiling": "state.terminal_ceiling",
         "checkpoint.windows[].list_errors[]": "state.windows[].list_errors[]",
         "checkpoint.windows[].merge_path.detail": "state.windows[].merge_path.detail",
         "checkpoint.windows[].merged_changes.why": "state.windows[].merged_changes.why",
         "checkpoint.windows[].merged_changes.source": "state.windows[].merged_changes.source"}},
     "line_renderings": []},
    {"template": "ci-reading-state-a{attempt}-s{slice}", "members": ["state.json", "manifest.json", "parts/{hex64}.json",
        "gh-cache/{sha1_hex40}.json", "logs/{job_id}.log.gz", "logs/{job_id}.err"],
     "member_fields": {
         "state.json": {
             "own_requests[].label": "own_requests[].label", "admission[].label": "admission[].label",
             "admission[].outcome": "admission[].outcome", "waits[].cause": "waits[].cause",
             "waits[].label": "waits[].label", "recovery.unknown[].why": "recovery.unknown[].why",
             "recovery.not_run[].why": "recovery.not_run[].why", "recovery.coverage.source": "recovery.coverage.source",
             "terminal_ceiling": "state.terminal_ceiling", "windows[].list_errors[]": "state.windows[].list_errors[]",
             "windows[].merge_path.detail": "state.windows[].merge_path.detail",
             "windows[].merged_changes.why": "state.windows[].merged_changes.why",
             "windows[].merged_changes.source": "state.windows[].merged_changes.source"},
         "parts/{hex64}.json": {
             "notes[][1]": "parts[].notes[][1]", "attempt_started_at_source": "parts[].attempt_started_at_source",
             "archive.detail": "parts[].archive.detail", "fallbacks[].error": "parts[].fallbacks[].error",
             "unknown[][1]": "parts[kind=merge_path].unknown[][1]"}},
     "line_renderings": ["parts[kind=merge_path].markdown"]},
    {"template": "ci-reading-report", "members": ["index.json", "windows/{hex64}/reading.md", "windows/{hex64}/detail.json",
        "windows/{hex64}/coverage.json", "windows/{hex64}/execution-part.json", "windows/{hex64}/own-requests.jsonl"],
     "member_fields": {
         "index.json": {
             "why": "index.why", "windows[].unread_reason": "index.windows[].unread_reason",
             "recovery.unknown[].why": "recovery.unknown[].why", "recovery.not_run[].why": "recovery.not_run[].why",
             "recovery.coverage.source": "recovery.coverage.source",
             "waits[].cause": "waits[].cause", "waits[].label": "waits[].label"},
         "windows/{hex64}/own-requests.jsonl": {"label": "own_requests[].label"},
         "windows/{hex64}/detail.json": {
             "jobs[].reasons[]": "detail.jobs[].reasons[]",
             "merged_changes.why": "detail.merged_changes.why", "merged_changes.source": "detail.merged_changes.source"},
         "windows/{hex64}/coverage.json": {"unknown[]": "coverage.unknown[]", "scope": "coverage.scope"}},
     "line_renderings": ["windows/{hex64}/reading.md"]},
    {"template": "reading-run-report", "members": ["reading-run-report.json", "api-replay/traces.json",
        "api-replay/bindings.json", "api-replay/reference.jsonl"],
     "member_fields": {
         "api-replay/bindings.json": {
             "jobs[].coverage": "bindings.jobs[].coverage",
             "jobs[].timing.reasons[]": "bindings.jobs[].timing.reasons[]"},
         "api-replay/reference.jsonl": {
             "scope.inventory_capture": "reference.scope.inventory_capture"}},
     "line_renderings": []},
]
BASE_TYPES = {
    "integer": {"regex": r"0|-?[1-9][0-9]*", "example": "1"},
    "count": {"regex": r"0|[1-9][0-9]*", "example": "1"},
    "positive": {"regex": r"[1-9][0-9]*", "example": "1"},
    "http_status": {"regex": r"[1-5][0-9]{2}", "example": "503"},
    "nullable_status": {"regex": r"None|[1-5][0-9]{2}", "example": "503"},
    "utc": {"regex": r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?Z",
            "example": "2026-12-01T00:00:00Z"},
    "item_id": {"regex": r"item-[0-9]{1,6}", "example": "item-1"},
    "hex64": {"regex": r"[0-9a-f]{64}", "example": "a" * 64},
    "sha1_hex40": {"regex": r"[0-9a-f]{40}", "example": "a" * 40},
    "job_id": {"regex": r"[1-9][0-9]*", "example": "7001"},
    "run_id": {"regex": r"[1-9][0-9]*", "example": "7001"},
    "attempt": {"regex": r"[1-9][0-9]*", "example": "1"},
    "slice": {"regex": r"[1-8]", "example": "1"},
    "resource": {"enum": ["core", "graphql"], "example": "core"},
    "uuid": {"regex": r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}",
             "example": "00000000-0000-4000-8000-000000000001"},
    "observation_id": {"regex": r"[0-9a-fA-F-]{36}/(?:[1-9][0-9]*/(?:start|response)|open|close|error/[1-9][0-9]*)",
                       "example": "00000000-0000-4000-8000-000000000001/open"},
    "attempt_key": {"regex": r"[1-9][0-9]*/[1-9][0-9]*", "example": "7001/1"},
    "request_seq": {"regex": r"[1-9][0-9]*", "example": "1"},
    "timing_event": {"enum": ["request_start", "response"], "example": "response"},
    "anchor_field": {"enum": ["mono_clock", "mono_ns", "offset_origin_mono_ns", "utc_ns", "utc_source",
                               "utc_resolution_ns", "sample_gap_ns"], "example": "mono_ns"},
    "github": {"retained_github": "exact text from this artifact's retained GitHub source values", "example": "public-value"},
    "github_repr": {"retained_github": "repr(value) of this artifact's retained GitHub source values", "example": "'public-value'"},
    "github_keys": {"retained_github": "comma-space joined keys of one retained GitHub source object", "example": "public-value"},
    "github_uuids": {"retained_github": "comma-space joined job_instance_id values from retained records", "example": "00000000-0000-4000-8000-000000000001"},
    "github_ids": {"regex": r"[1-9][0-9]*(?:, [1-9][0-9]*)*", "example": "7001"},
    "anchor_fields": {"regex": r"(?:mono_clock|mono_ns|offset_origin_mono_ns|utc_ns|utc_source|utc_resolution_ns|sample_gap_ns)(?:, (?:mono_clock|mono_ns|offset_origin_mono_ns|utc_ns|utc_source|utc_resolution_ns|sample_gap_ns))*", "example": "mono_ns"},
    "runtime_path": {"runtime_path": "exact artifact directory/member path supplied to the validator", "example": "/runner/ci-reading/state"},
    "gh_error": {"retained_stderr": {"member": "own_requests[].error", "identity": ["label", "route", "admission_id"],
        "granularity": "Use the ApiError template's exact label and route, admission_id/n when supplied by its enclosing artifact. Exactly one call identity must remain; ambiguity fails even if one error value equals the text."}, "example": "fixture gh failure"},
}

# Expression -> type. These are code variables, not a private-name or token-pattern list.
SLOTS = {
    "route": "route", "path": "request_path", "resource": "resource", "label": "label", "why": "probe_reason",
    "outcome": "outcome_base", "cause": "pace_cause", "status": "nullable_status", "p.returncode": "integer",
    "cost": "count", "entry['reserved_units']": "count", "run_id": "run_id", "rid": "run_id",
    "attempt": "attempt", "attempt + 1": "attempt", "run.attempt": "attempt", "run.id": "run_id",
    "run['id']": "run_id", "run['run_attempt']": "attempt", "r['id']": "run_id", "jid": "job_id",
    "job_id": "job_id", "key": "attempt_key", "seq": "request_seq", "kind": "timing_event",
    "where": "log_location", "line": "log_location", "place": "log_place", "n": "positive", "page": "positive",
    "per": "positive", "per_page": "positive", "match[2]": "job_id", "len(candidates)": "count",
    "error": "api_error", "e": "api_error", "err": "gh_error", "fb['error']": "api_error",
    "problem": "report_error", "message": "note", "census['why']": "merge_reason",
    "row['observation_id']": "observation_id", "event['observation_id']": "observation_id",
    "r['observation_id']": "observation_id", "refused": "observation_id", "reason": "github",
    "error['bytes']": "count", "utc": "utc", "expected": "expected_time", "anchor['mono_clock']": "github",
    "f": "anchor_field", "o['used']": "count", "o['limit']": "positive", "self.percent": "positive",
    "self.threshold(o['limit'])": "count", "bound['shape']": "graphql_shape", "directory": "runtime_path",
    "digest": "digest", "name": "github", "part_digest": "digest", "uid": "github", "item['item_id']": "item_id",
    "entry['item_id']": "item_id", "w['window_id']": "hex64", "run['path']": "workflow_path",
    "c['item_id']": "item_id", "value": "github", "field": "github", "k": "github", "what": "listing_subject",
    "page_sizes": "github", "key_": "github", "len(out)": "count", "len(items)": "count", "total": "count",
    "answer['total_count']": "count", "j['id']": "job_id", "len(item)": "count", "v": "api_error",
    "artifact_id": "positive", "seen": "count", "s['issueCount']": "count", "cur.status": "nullable_status",
    "self.gql_floor": "count", "self.gql_remaining": "count", "index": "count",
    "h": "sha1_hex40", "target": "sha1_hex40", "oid": "sha1_hex40", "filt": "job_filter",
    "w['window_id'][:12]": "hex12", "run['run_attempt']": "attempt", "r['run_attempt']": "attempt",
    "lo": "utc", "hi": "utc", "b": "utc", "a": "utc", "number": "slice",
    "i": "positive", "since": "utc", "workflow_id": "positive",
    "digest.split(':', 1)[1]": "hex64", "hashlib.sha1(key.encode()).hexdigest()": "sha1_hex40",
    "w['check']['merges']": "positive", "w['check']['start']": "utc", "j.id": "job_id", "sg": "api_error",
    "len(analysis['inventoried_runs'])": "count", "len(listing)": "count",
    "hashlib.sha256(canonical(listing)).hexdigest()": "hex64", "r['pr']": "positive",
    "self.offline": "offline_reason",
    "ans.status": "nullable_status", "result['error']": "api_error",
}


def literal(text):
    return [(text, None)]


def slot(kind):
    return [(None, kind)]


def join_tokens(parts):
    out = []
    for text, kind in parts:
        if text == "":
            continue
        if text is not None and out and out[-1][0] is not None:
            out[-1] = (out[-1][0] + text, None)
        else:
            out.append((text, kind))
    return out


def product(left, right):
    return [join_tokens(a + b) for a in left for b in right]


def template_row(tokens, writer, expression):
    template, slots = "", {}
    for text, kind in tokens:
        if text is not None:
            template += text.replace("{", "{{").replace("}", "}}")
        else:
            name = f"s{len(slots)}"
            template += "{" + name + "}"
            slots[name] = kind
    return dict(template=template, slots=slots, writer=writer, expression=expression)


class Source:
    def __init__(self, text):
        self.text, self.tree = text, ast.parse(text)
        self.functions, self.parents = {}, {}
        self.untyped = []
        self.constants = {}
        for statement in self.tree.body:
            if isinstance(statement, ast.Assign) and isinstance(statement.targets[0], ast.Name):
                name = statement.targets[0].id
                value = statement.value
                if isinstance(value, ast.Constant) and isinstance(value.value, str):
                    self.constants[name] = value.value
                elif isinstance(value, ast.JoinedStr) and all(isinstance(v, ast.Constant) or
                        isinstance(v, ast.FormattedValue) and isinstance(v.value, ast.Name)
                        and v.value.id in self.constants for v in value.values):
                    self.constants[name] = "".join(v.value if isinstance(v, ast.Constant) else self.constants[v.value.id]
                                                   for v in value.values)
        def walk(node, scope=()):
            for child in ast.iter_child_nodes(node):
                self.parents[child] = node
                nested = scope
                if isinstance(child, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
                    nested = scope + (child.name,)
                    if isinstance(child, (ast.FunctionDef, ast.AsyncFunctionDef)):
                        self.functions[".".join(nested)] = child
                walk(child, nested)
        walk(self.tree)
        self.lines = {}

    def nodes(self, function):
        root = self.functions[function]
        def walk(node):
            yield node
            for child in ast.iter_child_nodes(node):
                if isinstance(child, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
                    continue
                yield from walk(child)
        return list(walk(root))

    def resolve(self, function, name):
        values = []
        for n in self.nodes(function):
            if isinstance(n, ast.Assign) and any(isinstance(t, ast.Name) and t.id == name for t in n.targets):
                values.append(n.value)
            elif isinstance(n, ast.Assign) and isinstance(n.targets[0], ast.Tuple) and isinstance(n.value, ast.Tuple):
                values += [v for t, v in zip(n.targets[0].elts, n.value.elts) if isinstance(t, ast.Name) and t.id == name]
        return values

    def expression(self, node, function, trail=()):
        text = ast.unparse(node)
        if isinstance(node, ast.Name) and node.id in self.constants:
            return [literal(self.constants[node.id])]
        if isinstance(node, ast.Constant) and node.value is None:
            return []
        if isinstance(node, ast.Constant) and isinstance(node.value, str):
            return [literal(node.value)]
        if isinstance(node, ast.JoinedStr):
            result = [[]]
            for part in node.values:
                if isinstance(part, ast.Constant):
                    result = product(result, [literal(part.value)])
                else:
                    value = ast.unparse(part.value)
                    if isinstance(part.value, ast.Name) and part.value.id in self.constants:
                        result = product(result, [literal(self.constants[part.value.id])])
                        continue
                    if isinstance(part.value, ast.IfExp) and not part.format_spec and part.conversion == -1:
                        # A conditional inside an f-string contributes each branch, as a bare conditional does.
                        result = product(result, self.expression(part.value, function, trail))
                        continue
                    if part.format_spec:
                        raise ValueError(f"untyped format spec in {function}: {ast.unparse(part)}")
                    kind = self.slot_type(part.value, function)
                    if part.conversion == 114:
                        kind = "github_repr" if kind == "github" else "repr_" + kind
                    result = product(result, [slot(kind)])
            return result
        if isinstance(node, ast.IfExp):
            return self.expression(node.body, function, trail) + self.expression(node.orelse, function, trail)
        if isinstance(node, ast.BinOp) and isinstance(node.op, ast.Add):
            return product(self.expression(node.left, function, trail), self.expression(node.right, function, trail))
        if isinstance(node, ast.BoolOp) and isinstance(node.op, ast.Or):
            return [t for v in node.values for t in self.expression(v, function, trail)]
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute) and node.func.attr == "join":
            if text.startswith("', '.join(instances)"):
                return [slot("github_uuids")]
            if text == "', '.join(missing)":
                return [slot("anchor_fields")]
            if text == "', '.join(extra)":
                return [slot("github_keys")]
            if "str(k[2])" in text:
                return [slot("github_ids")]
            if isinstance(node.func.value, ast.Constant) and node.func.value.value == " " and node.args \
                    and isinstance(node.args[0], ast.GeneratorExp) and isinstance(node.args[0].generators[0].iter, ast.Tuple):
                result = [[]]
                for element in node.args[0].generators[0].iter.elts:
                    choices = self.expression(element, function, trail)
                    combined = []
                    for previous in result:
                        for choice in choices:
                            choice = join_tokens(choice)
                            combined.append(join_tokens(previous + (literal(" ") if previous and choice else []) + choice))
                    result = combined
                return result
        if isinstance(node, ast.Name) and (function, node.id) not in trail:
            # Forwarded diagnostic parameters have explicit sub-grammars, not every local assignment to that name.
            if node.id not in ("label", "cause", "where", "place", "line", "outcome", "problem", "message", "e", "error", "v"):
                values = self.resolve(function, node.id)
                if values and all(not isinstance(v, (ast.Constant, ast.Dict, ast.List, ast.Tuple)) or
                                  (isinstance(v, ast.Constant) and (v.value is None or isinstance(v.value, str)))
                                  for v in values):
                    return [t for v in values for t in self.expression(v, function, trail + ((function, node.id),))]
        return [slot(self.slot_type(node, function))]

    def slot_type(self, node, function):
        text = ast.unparse(node)
        if function == "listing_pages" and text == "key":
            return "listing_key"
        if function in ("list_runs_slice.walk", "list_runs_slice.page") and text == "label":
            return "listing_label"
        if function == "read_attempt" and text == "label":
            return "attempt_label"
        if function == "render_window" and text == "k":
            return "list_slice_key"
        if function == "read_prs" and text == "v":
            return "pr_error"
        if function == "api_archive_members" and text == "error":
            return "zip_error"
        if function == "api_archive_members" and text == "type(error).__name__":
            return "archive_exception"
        if function == "merged_split" and text == "why":
            return "merged_split_why"
        if function == "api_analyze" and text == "key[2]":
            return "job_id"
        if function == "api_analyze" and text == "jobs[i]['instance']":
            return "github_uuids"
        if function == "api_analyze" and text == "held":
            return "held_instances"
        if function == "actions_report" and text == "handoff":
            return "state_errors"
        if isinstance(node, ast.Call) and ast.unparse(node.func) == "json.dumps" and ast.unparse(node.args[0]) == "info.filename":
            return "github_json"
        if isinstance(node, ast.Call):
            name = ast.unparse(node.func)
            if name in ("utc_text", "iso", "ctl_ts"):
                return "utc"
            if name in ("gh_cause", "gh_text_named"):
                return "gh_error"
            if name == "len":
                return "count"
        if text in SLOTS:
            return SLOTS[text]
        if text in ("s['state']", "entry['state']", "state"):
            return "report_state"
        if text in ("w['run_id']", "state['run_id']", "run_id"):
            return "run_id"
        if text in ("state['run_attempt']", "run_attempt"):
            return "attempt"
        if text.startswith("type(") and text.endswith(").__name__"):
            return "python_type"
        if isinstance(node, ast.Subscript) and text.endswith("['id']"):
            return "positive"
        self.untyped.append(f"{function}:{getattr(node, 'lineno', '?')}: {text}")
        return "UNRESOLVED"

    def rows(self, function, expressions, lines):
        rows = []
        for expr in expressions:
            writer = function
            for tokens in self.expression(expr, function):
                row = template_row(tokens, writer, ast.unparse(expr))
                if lines:
                    row["line"] = expr.lineno
                rows.append(row)
        return rows


def call_nodes(source, function, attr):
    return [n for n in source.nodes(function) if isinstance(n, ast.Call) and isinstance(n.func, ast.Attribute)
            and n.func.attr == attr]


def appended(source, function, target):
    result = []
    for n in source.nodes(function):
        if isinstance(n, ast.Call) and isinstance(n.func, ast.Attribute) and n.func.attr in ("append", "extend", "add") \
                and ast.unparse(n.func.value) == target:
            for value in n.args:
                if isinstance(value, ast.GeneratorExp):
                    value = value.elt
                if isinstance(value, (ast.Tuple, ast.List)):
                    value = value.elts[1]
                result.append(value)
    return result


def keyword_values(source, function, keyword):
    return [k.value for n in source.nodes(function) if isinstance(n, ast.Call) for k in n.keywords if k.arg == keyword]


def assignments(source, function, target):
    return [n.value for n in source.nodes(function) if isinstance(n, ast.Assign)
            and any(ast.unparse(t) == target for t in n.targets)]

# ---------------------------------------------------------------------------------------------- rendered-report lines
# A rendering is the closed set of line templates of its render functions, read from their syntax: each line those
# functions build is one template of literal text and typed slots (contract rule "Rendered-report line templates").
# Each line of a rendering must match exactly one writer line; the renderer's line order is no part of the format.
# documents names the retained GitHub sources of the rendering's own artifact (its gh-cache answers, its closed-state
# parts' GitHub-text fields), and validated the fields of that artifact the validator checks first. bound_states marks
# a rendering whose GitHub-text slots may also take a value from the GitHub-text fields of the verified closed-state
# parts of its own run attempt (the owner's option 1); its caller lists and verifies those states, and the newest of
# them gives the identity its slice_job slots name. A merge part's own state artifact already holds every part of its
# attempt so far, so its rendering binds to that artifact alone.
RENDERINGS = {
    "parts[kind=merge_path].markdown": dict(
        artifact="ci-reading-state-a{attempt}-s{slice}", member="parts/{hex64}.json", field="markdown",
        when={"kind": "merge_path"}, functions=["reading.head", "reading"], final_newline=False,
        documents=["gh-cache", "part-run", "part-inventory", "part-entry", "part-ceiling"], validated=[],
        bound_states=False),
    "windows/{hex64}/reading.md": dict(
        artifact="ci-reading-report", member="windows/{hex64}/reading.md", field=None, when=None,
        functions=["render_window"], final_newline=True, documents=[],
        validated=["coverage.unknown[]", "detail.merged_changes.why", "detail.merged_changes.source",
                   "detail.jobs[].reasons[]"], bound_states=True),
}
# The line list each render function builds; None: the function returns its lines.
LINE_LISTS = {"reading": "out", "reading.head": None, "cancelled_jobs": None, "render_window": "lines",
              "api_render": "out", "api_archive_render": "out", "api_pace_render": "out"}
# Module functions whose returned text a line holds as one slot of its own sub-grammar.
GRAMMAR_FUNCTIONS = {"m1": "m1", "p50_90": "p50_90", "window_status": "window_status", "read_time": "GitHub.read_time"}
# A function that builds one line by appending to one string.
ACCUMULATORS = {"api_mode_label": "text"}
# A parameter whose value is the Namespace another function returns, as the rendering's writer passes it.
NAMESPACES = {("reading", "a"): "reading_args", ("reading.head", "a"): "reading_args"}
# A line that embeds another rendering whole: the block must be byte-identical to the rendering of a part the check
# verified first (digest, field and line checks); the embedded lines are never matched line by line as a source.
LINE_INCLUDES = {"render_window: merge['markdown']": "parts[kind=merge_path].markdown"}
# The writer's join of each rendering, and the table helper's lines, as the extractor reads them.
RENDERING_SHAPES = {
    "run_merge_path": r"'\n'.join(head(gh) + body).rstrip('\n')",
    "render_window": r"'\n'.join(lines).rstrip('\n') + '\n'",
    "table": "out = ['| ' + ' | '.join(head) + ' |', '| ' + ' | '.join(('---' for _ in head)) + ' |']\n"
             "return out + ['| ' + ' | '.join((str(c) for c in r)) + ' |' for r in rows]",
}
FORMAT_TYPES = {
    ",": (r"-?[0-9]{1,3}(?:,[0-9]{3})*", "1"), ",.0f": (r"-?[0-9]{1,3}(?:,[0-9]{3})*", "1"),
    ",.1f": (r"-?[0-9]{1,3}(?:,[0-9]{3})*\.[0-9]", "1.0"), ".0f": (r"-?[0-9]+", "1"),
    ".1f": (r"-?[0-9]+\.[0-9]", "1.0"), ".3f": (r"-?[0-9]+\.[0-9]{3}", "1.000"),
}


def retained(description, *sources, example="public-value", derive=None, source_example=None):
    """A GitHub-text slot: its value equals a value at one of these paths of a retained document of the named kind or,
    with derive, that derivation of one (DERIVATIONS); source_example is the retained value its example derives from."""
    spec = {"retained_github": description, "sources": [list(s) for s in sources], "example": example}
    if derive:
        spec.update(derive=derive, source_example=source_example)
    return spec


# The two derivations a retained slot may name, each exactly as its writer computes it, and no other transformation.
DERIVATIONS = {"str.lower": lambda value: value.lower(),              # slim_pr's removal reason
               "suite_family": lambda value: value.split(" / ", 1)[0].strip()}   # a job name's suite family


# The rendering slot types. A retained slot names the writer's own source of its value: an answer kept in gh-cache/,
# or a field of a verified closed-state part (part-run, part-inventory, part-entry: a record, part-ceiling).
LINE_TYPES = {
    "pct_count": {"regex": r"None|0|[1-9][0-9]*", "example": "1"},
    "count_or_none": {"regex": r"None|0|[1-9][0-9]*", "example": "1"},
    "hex8": {"regex": r"[0-9a-f]{8}", "example": "a" * 8},
    "read_mode": {"enum": ["full", "skip_archives"], "example": "full"},
    "identity_mode": {"enum": ["acceptance", "diagnostic"], "example": "acceptance"},
    "job_name": retained("a job's name in an Actions jobs answer", ("gh-cache", "jobs", "[]", "name"),
                         ("part-inventory", "name"), example="build (JDK-17)"),
    "step_name": retained("a step's name in an Actions jobs answer", ("gh-cache", "jobs", "[]", "steps", "[]", "name"),
                          ("part-inventory", "steps", "[]", "name"), example="Run tests"),
    "run_state": retained("a run's conclusion or status in an Actions runs answer",
                          ("gh-cache", "workflow_runs", "[]", "conclusion"), ("gh-cache", "workflow_runs", "[]", "status"),
                          ("gh-cache", "conclusion"), ("gh-cache", "status"), ("part-run", "conclusion"),
                          ("part-run", "status"), example="success"),
    "run_event": retained("a run's event in an Actions runs answer", ("gh-cache", "workflow_runs", "[]", "event"),
                          ("gh-cache", "event"), ("part-run", "event"), example="merge_group"),
    "pr_actor": retained("a timeline event's actor login in a pull-request GraphQL answer",
                         ("gh-cache", "data", "repository", "*", "timelineItems", "nodes", "[]", "actor", "login"),
                         ("gh-cache", "data", "repository", "pullRequest", "timelineItems", "nodes", "[]", "actor", "login"),
                         example="github-merge-queue"),
    "removal_reason": retained("Python's str.lower() of a RemovedFromMergeQueueEvent's reason in a retained "
                               "pull-request timeline answer (slim_pr lower-cases it)",
                               ("gh-cache", "data", "repository", "*", "timelineItems", "nodes", "[]", "reason"),
                               ("gh-cache", "data", "repository", "pullRequest", "timelineItems", "nodes", "[]", "reason"),
                               example="failed_checks", derive="str.lower", source_example="FAILED_CHECKS"),
    "record_workflow_path": retained("a record's workflow_path, or its run's path where no record joins its job",
                                     ("part-entry", "workflow_path"), ("part-run", "path"),
                                     example=".github/workflows/ci.yaml"),
    "record_job_key": retained("a record's job_key, or an inventoried job's name where no record joins it",
                               ("part-entry", "job_key"), ("part-inventory", "name"), example="ci.yaml:build"),
    "budget_owner_kind": retained("a record's budget_owner_kind", ("part-entry", "budget_owner_kind"),
                                  example="actions_repository"),
    "budget_owner_id": retained("a record's budget_owner_id", ("part-entry", "budget_owner_id"), example="1"),
    "job_instance": retained("a record's job_instance_id", ("part-entry", "job_instance_id"),
                             example="00000000-0000-4000-8000-000000000001"),
    "rate_resource": retained("a record's rate_resource (its answer's x-ratelimit-resource)", ("part-entry", "rate_resource"),
                              example="core"),
    "ceiling_text": retained("a field of an api-ceiling line", ("part-ceiling", "where"), ("part-ceiling", "method"),
                             ("part-ceiling", "route"), ("part-ceiling", "workflow"), ("part-ceiling", "event"),
                             ("part-ceiling", "job"), ("part-ceiling", "logged_at"), example="GET"),
    "ceiling_leg": retained("json.dumps of an api-ceiling line's leg", ("part-ceiling", "leg json"), example='"1"'),
    "localgit_file": {"computed": "changed_file_rendering", "example": "test.py",
                      "binding": "the exact writer rendering for the uniquely named removal row and its fixed "
                                 "commit pair, computed by the caller after the state's provenance and field checks"},
    "slice_job": {"regex": r"slice-[1-8]|read", "state_identity": "job", "example": "slice-1"},
    "job_family": retained("a job's suite family: name.split(' / ', 1)[0].strip() of a retained job name",
                           ("gh-cache", "jobs", "[]", "name"), ("part-inventory", "name"), example="build",
                           derive="suite_family", source_example="build / test"),
    "stored_utc_json": {"regex": r'null|"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{6}Z"',
                        "example": '"2026-12-01T00:00:00.000000Z"'},
    # Validated fields of the rendering's own artifact, checked before its lines.
    "coverage_unknown": {"validated_field": "coverage.unknown[]", "example": "UNKNOWN job 7001: no readable record"},
    "merged_changes_why": {"validated_field": "detail.merged_changes.why", "example": "the window's own reading gave no count"},
    "merged_changes_source": {"validated_field": "detail.merged_changes.source", "example": "the window's own reading"},
    "job_reason": {"validated_field": "detail.jobs[].reasons[]", "example": "missing job_open"},
}

# Rendering expression -> type: "<function>: <expression>", with " in <iterable>" for a name a loop binds. A value is
# a slot type, a list of alternatives, ("lit", text), ("node", function, expression) for that writer expression,
# ("elements", function, name) for the elements of that list, ("appended", function, list) for the values appended to
# it, ("cells", [...]) for a starred table row's cells, or ("rows", separator) for a table row printed again.
IDENT_NAME = [("node", "api_reading_identity",
               "f'the GITHUB_TOKEN of {REPO} {READER_WORKFLOW} run {run} attempt {attempt} job {job}'"),
              ("node", "ActionsContext.identity", "'the Actions steps outside the reading job'")]
IDENT_PERCENT = [("node", "api_reading_identity", "API_PACE_READER_PERCENT"),
                 ("node", "api_reading_identity", "API_PACE_DIAGNOSTIC_PERCENT")]
BUDGET_TEXT = ("node", "api_render", "str(r['budget_owner_kind']) + ':' + str(r['budget_owner_id'])")
NONE = ("lit", "None")
LINE_SLOTS = {
    # render_window: the window's header and its own validated fields (detail.json, coverage.json).
    "render_window: w['window_id']": "hex64", "render_window: w['item_id']": "item_id",
    "render_window: w['read_mode']": "read_mode",
    "render_window: bounds.get('start', 'UNKNOWN')": ["utc", ("lit", "UNKNOWN")],
    "render_window: bounds.get('end', 'UNKNOWN')": ["utc", ("lit", "UNKNOWN")],
    "render_window: u in sorted(unknown)": "coverage_unknown",
    "render_window: census['why']": "merged_changes_why", "render_window: census['source']": "merged_changes_source",
    "render_window: census['value']": "count", "render_window: census['start']": "utc", "render_window: census['end']": "utc",
    # api_render, as render_window calls it with the run's own requests (actions_own).
    **{f"api_render: totals['{k}']": "count" for k in (
        "raw_requests", "free_requests", "charged_rest_units", "graphql_points", "graphql_unknown_cost",
        "bounded_requests", "unknown_requests", "bounded_units")},
    "api_render: *k in sorted(by.items())": ("cells", ["record_workflow_path", BUDGET_TEXT]),
    "api_render: r['workflow_path'] in analysis['requests']": "record_workflow_path",
    "api_render: r['budget_owner_kind'] in analysis['requests']": "budget_owner_kind",
    "api_render: r['budget_owner_id'] in analysis['requests']": "budget_owner_id",
    "api_render: v in sorted(by.items())": "count", "api_render: v in sorted(counts.items())": "count",
    "api_render: k in sorted(counts.items())": ["record_workflow_path", BUDGET_TEXT],
    "api_render: *k in sorted(distributions.items())": ("cells", ["record_workflow_path", "record_job_key"]),
    "api_render: *key in sorted(distributions.items())": ("cells", ["record_workflow_path", "record_job_key"]),
    "api_render: max((n for n, _ in v))": "count",
    "api_render: x in identity": ["run_id", "job_instance", NONE],
    "api_render: n in sorted(values, key=lambda x: (-x[0], str(x[1])))[:10]": "count",
    "api_render: job['run_id'] in analysis['jobs']": "run_id", "api_render: job['attempt'] in analysis['jobs']": "attempt",
    "api_render: job['job_id'] in analysis['jobs']": "job_id",
    "api_render: job['job_key'] in analysis['jobs']": "record_job_key",
    "api_render: job['reasons'][] in analysis['jobs']": "job_reason",
    "api_render: timing['reasons'][]": "bindings.jobs[].timing.reasons[]",
    "api_render: run in sorted(complete_attempts.items())": "run_id",
    "api_render: attempt in sorted(complete_attempts.items())": "attempt",
    "api_render: bases[b]": "count",
    "api_render: archives + logs": "count",
    # The rate tables (api_rate_windows): a budget is its records' owner kind and id, a resource its records'
    # x-ratelimit-resource, an hour its UTC label, a window its records' x-ratelimit-reset.
    **{f"api_render: r['budget'] in rates['{t}']": ("node", "api_rate_windows.owner", "budget[0] + ':' + str(budget[1])")
       for t in ("hours", "windows", "apart")},
    "api_rate_windows.owner: budget[0]": "budget_owner_kind", "api_rate_windows.owner: budget[1]": "budget_owner_id",
    **{f"api_render: r['resource'] in rates['{t}']": "rate_resource" for t in ("hours", "windows", "apart")},
    "api_render: r['interval'] in rates['hours']": "utc", "api_render: r['interval'] in rates['windows']": "count",
    "api_render: r['resets'][] in rates['hours']": "count",
    "api_render: r['remaining'] in rates['windows']": "count", "api_render: r['remaining'] in rates['apart']": "count",
    "api_render: r['answers'] in rates['apart']": "count",
    "api_render: r['highest_used'] in rates['windows']": "count", "api_render: r['explained'] in rates['windows']": "count",
    "api_render: r['unexplained'] in rates['windows']": "integer",
    "api_render: r['gaps'][] in rates['windows']": "rate_gap",
    "api_render.hour_remaining: r['remaining']": "count",
    "api_render.hour_unknown: u['answers']": "count", "api_render.hour_unknown: u['remaining']": "count",
    "api_render.window_unknown: u['answers']": "count", "api_render.window_unknown: u['remaining']": "count",
    "api_render.window_known: k['answers']": "count", "api_render.window_known: k['highest_used']": "count",
    "api_render.window_known: k['explained']": "count", "api_render.window_known: k['unexplained']": "integer",
    "api_incomplete_intervals: job['run_id'] in analysis['jobs']": "run_id",
    "api_incomplete_intervals: job['attempt'] in analysis['jobs']": "attempt",
    "api_incomplete_intervals: job['job_id'] in analysis['jobs']": "job_id",
    "api_incomplete_intervals: job['timing']['reasons'][] in analysis['jobs']": "bindings.jobs[].timing.reasons[]",
    "api_incomplete_intervals: reset in sorted({int(r['rate_reset']) for r in job['requests'] if r['rate_reset'] is not "
    "None and r['response_at'] is not None})": "count",
    "api_incomplete_intervals: run_id in by_run.items()": "run_id",
    "api_incomplete_intervals: note in analysis['notes']": "analysis_note",
    "api_render: json.dumps(dict(run_attempt_started_at=filled[0]['run_attempt_started_at'], "
    "job_started_at=filled[0]['job_started_at'], sources=filled[0]['time_sources']), sort_keys=True)": "filled_times",
    "api_render: note in analysis['notes']": "analysis_note",
    "api_render: r.id in sorted(analysis['runs'].values(), key=lambda r: r.id)": "run_id",
    "api_render: c['run_id'] in analysis.get('ceilings', [])": "run_id",
    "api_render: c['attempt'] in analysis.get('ceilings', [])": "attempt",
    "api_render: c['job_id'] in analysis.get('ceilings', [])": "job_id",
    "api_render: c['where'] in analysis.get('ceilings', [])": "log_location",
    "api_render: c['logged_at'] in analysis.get('ceilings', [])": "utc",
    "api_render: c['copies'] in analysis.get('ceilings', [])": "count",
    "api_render: c['allocation'] in analysis.get('ceilings', [])": "count",
    "api_render: c['run_ceiling'] in analysis.get('ceilings', [])": "count",
    **{f"api_render: c['{k}'] in analysis.get('ceilings', [])": "ceiling_text"
       for k in ("method", "route", "workflow", "event", "job")},
    "api_render: json.dumps(c['leg'])": "ceiling_leg",
    "api_render: ident['name']": IDENT_NAME, "api_render: ident['mode']": "identity_mode",
    "api_render: ident['percent']": IDENT_PERCENT,
    "api_render: ident['budget_owner_kind']": [("node", "api_reading_identity", "'actions_repository'"),
                                                ("node", "api_reading_identity", "'unknown'")],
    "api_render: ident['budget_owner_id']": "positive",
    "api_render: ident['reasons'][]": ("appended", "api_reading_identity", "reasons"),
    **{f"api_render: own.get('{k}', 0)": "count" for k in (
        "rest", "graphql", "points", "inventory", "archives", "logs", "archives_cached", "logs_cached", "rate")},
    "api_render: [shown(b.get(k)) for k in ('resource', 'limit', 'used', 'remaining', 'reset')]": (
        "cells", [["resource", ("lit", "UNKNOWN")]] + [["count", ("lit", "UNKNOWN")]] * 4),
    "api_mode_label: ident['name']": IDENT_NAME, "api_mode_label: ident['percent']": IDENT_PERCENT,
    "api_mode_label: audit['over_cap'][]": ("elements", "api_pace_audit", "over"),
    "api_pace_audit: resource in sorted(peaks.items())": "resource",
    "api_pace_audit: best in sorted(peaks.items())": "count",
    "api_pace_audit: CAPS[resource]": "count",
    "api_pace_audit: basis['used']": "count", "api_pace_audit: basis['limit']": "positive",
    "api_pace_audit: percent": IDENT_PERCENT,
    "api_reading_identity: run": "run_id", "api_reading_identity: attempt": "attempt",
    "api_reading_identity: job": "slice_job",
    # api_pace_render
    "api_pace_render: ident['percent']": IDENT_PERCENT,
    "api_pace_render: kind in sorted(kinds.items())": "call_kind",
    "api_pace_render: resource in sorted(kinds.items())": "resource",
    "api_pace_render: wait_kinds[kind, resource]": "count",
    "api_pace_render: min((r['admitted_at'] for r in rs if r['admitted_at']), default='n/a')": ["utc", ("lit", "n/a")],
    "api_pace_render: max((r['admitted_at'] for r in rs if r['admitted_at']), default='n/a')": ["utc", ("lit", "n/a")],
    "api_pace_render: resource in sorted(groups.items())": "resource",
    "api_pace_render: min((a['limit'] for a in answers))": "positive",
    "api_pace_render: min((a['limit'] for a in answers)) * pct // 100": "count",
    "api_pace_render: max((a['used'] for a in answers))": "count",
    "api_pace_render: min((a['remaining'] for a in answers))": "count",
    "api_pace_render: i in enumerate(waits, 1)": "positive",
    "api_pace_render: w['resource'] in enumerate(waits, 1)": "resource",
    "api_pace_render: w['label'] in enumerate(waits, 1)": "waits[].label",
    "api_pace_render: w['cause'] in enumerate(waits, 1)": "waits[].cause",
    "api_pace_render: resource in sorted(audit['peaks'].items())": "resource",
    "api_pace_render: best in sorted(audit['peaks'].items())": "count",
    "api_pace_render: CAPS.get(resource, 'n/a')": ["count", ("lit", "n/a")],
    "api_pace_render: r['n'] in audit['outside']": "positive", "api_pace_render: r['resource'] in audit['outside']": "resource",
    "api_pace_render: r['label'] in audit['outside']": "own_requests[].label",
    "api_pace_render: r['admitted_at'] in audit['outside']": "utc",
    "api_pace_render: why in audit['outside']": ("appended", "api_pace_audit", "outside"),
    "api_pace_render: r['n'] in audit['breaches']": "positive",
    "api_pace_render: r['label'] in audit['breaches']": "own_requests[].label",
    "api_pace_render: r['reserved_units'] in audit['breaches']": "count",
    "api_pace_render: r['primary_units'] in audit['breaches']": "count",
    # reading (the merge path's reading of the dispatch window) and its head
    "reading.head: a.extra_pr[]": "positive", "reading.head: gh.remaining": "count_or_none",
    "reading_args: check['merges']": "positive", "reading_args: check['start']": "utc",
    "reading: n in elsewhere": "positive", "reading: ready_not_final": "count",
    "reading: k in parts.items()": "split_part", "reading: k in times.items()": "time_to_merge",
    "reading: k in conc.most_common()": "run_state",
    "reading: smax[0]": "count_or_none", "reading: smax[1]": ["run_id", NONE],
    "reading: mx[0]": "count_or_none", "reading: mx[1]": ["run_id", NONE],
    "reading: late[:10][]": "run_id",
    "reading: k in sorted(dist.items())": "count", "reading: v in sorted(dist.items())": "count",
    "reading: med[0]": "run_id",
    "reading: nm in med[1]['chain']": "job_name", "reading: nm in ch": "job_name", "reading: nm in ctl['chain']": "job_name",
    "reading: rs[] in sorted(by_chain.items(), key=lambda kv: -len(kv[1]))": "run_id",
    "reading: mg[CONTROL_RUN].head_sha[:8]": "hex8",
    "reading: c in fam.items()": "job_family",
    "reading: k in other_events.most_common()": "run_event",
    "reading: k[0] in by.most_common()": "removal_reason", "reading: k[1] in by.most_common()": ["pr_actor", NONE],
    "reading: v in by.most_common()": "count",
    "reading: k in sorted(cls.items(), key=lambda kv: -kv[1][0])": "removal_reason",
    "reading: *v in sorted(cls.items(), key=lambda kv: -kv[1][0])": ("cells", ["count"] * 4),
    "reading: k in fc.most_common()": ("node", "reading", "'merged later at the same head' if x['same_head'] else "
                                       "'merged after a new push' if x['merged'] else 'not merged since'"),
    "reading: v in fc.most_common()": "count", "reading: n_read": "count", "reading: n_logs": "count",
    "reading: k in sorted(causes.items(), key=lambda kv: -kv[1][0])": "fc_cause",
    "reading: *v in sorted(causes.items(), key=lambda kv: -kv[1][0])": ("cells", ["count"] * 2),
    "reading: cause in sorted(causes.items(), key=lambda kv: -kv[1][0])": "fc_cause",
    "reading: x['pr'] in sorted(fc_rows, key=lambda x: x['t'])": "positive",
    "reading: x['group'].id in sorted(fc_rows, key=lambda x: x['t'])": "run_id",
    "reading: x['job'].id in sorted(fc_rows, key=lambda x: x['t'])": "job_id",
    "reading: x['job'].name in sorted(fc_rows, key=lambda x: x['t'])": "job_name",
    "reading: x['limit'] in sorted(fc_rows, key=lambda x: x['t'])": [
        "time_limit_hit", ("node", "classify_failed_checks", "'a timeout named in its log'")],
    "reading: x['evidence'] in sorted(fc_rows, key=lambda x: x['t'])": "follows_head_decision",
    "reading: own[c]['pr']": "positive", "reading: own[c]['cause']": "fc_cause",
    "reading: own[c]['evidence']": "follows_head_decision",
    "reading: n in q": "positive",
    "reading: k in sorted(set(unknown))": "merge_unknown_key",
    "reading: why in sorted(set(unknown))": "parts[kind=merge_path].unknown[][1]",
    "follows_head_decision: f in touched[:3]": "localgit_file", "follows_head_decision: failed_again": "run_id",
    "time_limit_hit: d['timeout']": "positive", "time_limit_hit: name in job.bad_steps": "step_name",
    "time_limit_hit: lim in d.get('steps') or []": "positive",
    # cancelled_jobs
    "cancelled_jobs: r.id in sorted(mg.items())": "run_id", "cancelled_jobs: int(m.group(1))": ["positive", NONE],
    "cancelled_jobs: j.name in cancelled": "job_name", "cancelled_jobs: j.id in cancelled": "job_id",
    "cancelled_jobs: r.conclusion in sorted(mg.items())": "run_state",
    "cancelled_jobs: r.status in sorted(mg.items())": "run_state",
    "cancelled_jobs: rem[1]": "removal_reason", "cancelled_jobs: rep.id": "run_id",
    "cancelled_jobs: len(rows) - len(gaps)": "count",
    "cancelled_jobs: c in ctl": ("elements", "cancelled_jobs", "ctl"),
    "cancelled_jobs: ' | '.join(map(str, x))": ("rows", " | "),
}

UNKNOWN = object()


class Rendering:
    """The line templates of the renderings, read from the reader's source (no code is run)."""

    def __init__(self, source, with_lines=False):
        self.source, self.with_lines = source, with_lines
        self.grammars, self.types, self.untyped, self.includes = {}, {}, [], {}
        self.values = {}
        for statement in source.tree.body:
            if isinstance(statement, ast.Assign) and len(statement.targets) == 1 and isinstance(statement.targets[0], ast.Name):
                try:
                    self.values[statement.targets[0].id] = ast.literal_eval(statement.value)
                except (ValueError, TypeError, SyntaxError, RecursionError):
                    pass
        self.values.update(source.constants)
        self.verify()

    def verify(self):
        """The joins and the table helper are read once and refused when they change, since the rules below hold them."""
        joined = {ast.unparse(k.value) for n in self.source.nodes("run_merge_path") if isinstance(n, ast.Call)
                  for k in n.keywords if k.arg == "markdown"}
        window = {ast.unparse(n.value.elts[0]) for n in self.source.nodes("render_window")
                  if isinstance(n, ast.Return) and isinstance(n.value, ast.Tuple)}
        table = "\n".join(ast.unparse(s) for s in self.source.functions["table"].body)
        called = {ast.unparse(n) for n in self.source.nodes("run_merge_path") if isinstance(n, (ast.Assign, ast.Call))}
        if (joined != {RENDERING_SHAPES["run_merge_path"]} or window != {RENDERING_SHAPES["render_window"]}
                or table != RENDERING_SHAPES["table"] or "a = reading_args(w['check'], logs_dir)" not in called
                or not any(c.startswith("reading(gh, a, ") for c in called)):
            raise ValueError("a rendering's join, its table helper or the merge path's reading arguments changed")

    # -- names, loops and values
    def scopes(self, function):
        parts = function.split(".")
        return [".".join(parts[:i]) for i in range(len(parts), 0, -1) if ".".join(parts[:i]) in self.source.functions]

    def binding(self, name, function):
        """(target, iterable) of the loop or comprehension that binds name where it is used, else None."""
        node, top = name, self.source.functions.get(function)
        while node is not top and node in self.source.parents:
            parent = self.source.parents[node]
            bound = lambda target: name.id in {n.id for n in ast.walk(target) if isinstance(n, ast.Name)}
            if isinstance(parent, (ast.ListComp, ast.GeneratorExp, ast.SetComp, ast.DictComp)):
                for g in parent.generators:
                    if bound(g.target):
                        return g.target, g.iter
            if isinstance(parent, ast.For) and node is not parent.iter and node is not parent.target and bound(parent.target):
                return parent.target, parent.iter
            node = parent
        return None

    def key(self, node, function):
        root = node.value if isinstance(node, ast.Starred) else node
        while isinstance(root, (ast.Subscript, ast.Attribute, ast.Call)):
            root = root.func if isinstance(root, ast.Call) else root.value
        loop = self.binding(root, function) if isinstance(root, ast.Name) else None
        return f"{function}: {ast.unparse(node)}" + (f" in {ast.unparse(loop[1])}" if loop else "")

    def loop_values(self, name, function):
        """The alternatives of a name a loop binds over a literal tuple (or a module constant tuple), else None."""
        found = self.binding(name, function)
        if not found:
            return None
        target, iterable = found
        if isinstance(iterable, ast.Name) and isinstance(self.values.get(iterable.id), (tuple, list)) \
                and isinstance(target, ast.Name):
            return [ast.Constant(v) for v in self.values[iterable.id]]
        if not isinstance(iterable, (ast.Tuple, ast.List)):
            return None
        if isinstance(target, ast.Name):
            return list(iterable.elts)
        if isinstance(target, ast.Tuple) and all(isinstance(e, ast.Name) for e in target.elts) and all(
                isinstance(e, ast.Tuple) and len(e.elts) == len(target.elts) for e in iterable.elts):
            i = [e.id for e in target.elts].index(name.id)
            return [e.elts[i] for e in iterable.elts]
        return None

    def params(self, function):
        args = self.source.functions[function].args
        names = [a.arg for a in args.posonlyargs + args.args]
        defaults = dict(zip(names[len(names) - len(args.defaults):], args.defaults))
        defaults.update({a.arg: d for a, d in zip(args.kwonlyargs, args.kw_defaults) if d is not None})
        return names + [a.arg for a in args.kwonlyargs], defaults

    # Builtins that read their arguments and change none of them.
    READS = ("len", "sorted", "list", "tuple", "set", "dict", "str", "int", "any", "all", "sum", "min", "max",
             "enumerate", "zip", "iter", "next", "json.dumps", "isinstance", "bool", "repr", "reversed", "map")

    def mutated(self, name, function):
        """Whether a function (or one nested in it) may change the value a name holds: a method call, an item or
        attribute store or delete under it, an augmented assignment, or the name passed to any call but a read."""
        def root(n):
            while isinstance(n, (ast.Subscript, ast.Attribute)):
                n = n.value
            return n.id if isinstance(n, ast.Name) else None
        for n in ast.walk(self.source.functions[function]):
            if isinstance(n, ast.Call):
                if isinstance(n.func, ast.Attribute) and root(n.func.value) == name and n.func.attr in (
                        "append", "extend", "add", "update", "insert", "pop", "remove", "clear", "setdefault",
                        "discard", "sort", "reverse", "popitem"):
                    return True
                if ast.unparse(n.func) not in self.READS and any(
                        isinstance(a, ast.Name) and a.id == name for a in [*n.args, *(k.value for k in n.keywords)]):
                    return True
            targets = n.targets if isinstance(n, (ast.Assign, ast.Delete)) else [n.target] if isinstance(
                n, ast.AugAssign) else []
            for t in targets:
                if root(t) == name and (not isinstance(t, ast.Name) or isinstance(n, ast.AugAssign)):
                    return True
        return False

    def candidates(self, name, function):
        """[(value node, function)] of every assignment that can reach name where it is used (each one before the use
        in its own function, any in an enclosing one), or its parameter's default; a value is None where a tuple
        assignment gives it no one node. [] for a name a loop binds or that has no assignment here."""
        if self.binding(name, function):
            return []
        at = (getattr(name, "lineno", 10 ** 9), getattr(name, "col_offset", 0))
        for scope in self.scopes(function):
            defs = []
            for n in self.source.nodes(scope):
                if not isinstance(n, ast.Assign) or (scope == function and (n.lineno, n.col_offset) >= at):
                    continue
                for t in n.targets:
                    if isinstance(t, ast.Name) and t.id == name.id:
                        defs.append(((n.lineno, n.col_offset), n.value))
                    elif isinstance(t, ast.Tuple) and any(isinstance(e, ast.Name) and e.id == name.id for e in t.elts):
                        value = (n.value.elts[[getattr(e, "id", None) for e in t.elts].index(name.id)]
                                 if isinstance(n.value, ast.Tuple) and len(n.value.elts) == len(t.elts) else None)
                        defs.append(((n.lineno, n.col_offset), value))
            if defs:
                return [(value, scope) for _, value in sorted(defs, key=lambda d: d[0])]
            names, defaults = self.params(scope)
            if name.id in names:
                return [(defaults.get(name.id), scope)]
        return []

    def value_of(self, name, function):
        """(value node, function) where exactly one assignment (or parameter default) reaches name; None else."""
        found = self.candidates(name, function)
        return found[0] if len(found) == 1 and found[0][0] is not None else None

    def dict_fields(self, holder, function, env):
        """{key: (node, function, env)} of the dict a holder names, where this source builds it with constant keys;
        a key the holder's function stores later maps to None. None where the dict is not known."""
        if isinstance(holder, ast.Name):
            if holder.id in env:
                return self.dict_fields(*env[holder.id])
            found = self.value_of(holder, function)
            if not found:
                return None
            fields = self.dict_fields(found[0], found[1], env if found[1] == function else {})
            if fields is None:
                return None
            for n in self.source.nodes(found[1]):
                # A key stored, deleted or changed in place (holder['k'].append(...)) has no one value here.
                if isinstance(n, ast.Subscript) and isinstance(n.value, ast.Name) and n.value.id == holder.id:
                    parent = self.source.parents.get(n)
                    if isinstance(n.ctx, (ast.Store, ast.Del)) or isinstance(parent, ast.Attribute) or (
                            isinstance(parent, ast.Subscript) and isinstance(parent.ctx, (ast.Store, ast.Del))):
                        fields[n.slice.value if isinstance(n.slice, ast.Constant) else UNKNOWN] = None
            return fields
        if isinstance(holder, ast.IfExp):
            test = self.truth(holder.test, function, env)
            branches = [b for b, take in ((holder.body, test is not False), (holder.orelse, test is not True))
                        if take and not (isinstance(b, ast.Constant) and b.value is None)]
            return self.dict_fields(branches[0], function, env) if len(branches) == 1 else None
        if isinstance(holder, ast.Call) and isinstance(holder.func, ast.Name):
            if holder.func.id == "dict" and not holder.args and all(k.arg for k in holder.keywords):
                return {k.arg: (k.value, function, env) for k in holder.keywords}
            if holder.func.id in self.source.functions:
                returns = [n.value for n in self.source.nodes(holder.func.id) if isinstance(n, ast.Return)]
                if len(returns) == 1:
                    return self.dict_fields(returns[0], holder.func.id, {})
        if isinstance(holder, ast.Dict) and all(isinstance(k, ast.Constant) for k in holder.keys):
            return {k.value: (v, function, env) for k, v in zip(holder.keys, holder.values)}
        return None

    def const(self, node, function, env):
        """The value an expression always has where this source fixes it, else UNKNOWN."""
        if isinstance(node, ast.Constant):
            return node.value
        if isinstance(node, (ast.List, ast.Tuple)) and not node.elts:
            return []
        if isinstance(node, ast.Dict) and not node.keys:
            return {}
        if isinstance(node, ast.Name):
            if node.id in env:
                return self.const(*env[node.id])
            found = self.value_of(node, function)
            if found:
                return UNKNOWN if self.mutated(node.id, found[1]) else self.const(
                    found[0], found[1], env if found[1] == function else {})
            if not self.binding(node, function) and node.id in self.values:
                return self.values[node.id]
            return UNKNOWN
        if isinstance(node, ast.Attribute) and isinstance(node.value, ast.Name) and (function, node.value.id) in NAMESPACES:
            keyword = self.namespace(function, node.value.id).get(node.attr)
            return self.const(keyword, NAMESPACES[function, node.value.id], {}) if keyword is not None else UNKNOWN
        if isinstance(node, ast.UnaryOp) and isinstance(node.op, ast.Not):
            value = self.const(node.operand, function, env)
            return UNKNOWN if value is UNKNOWN else not value
        if isinstance(node, ast.Compare) and len(node.ops) == 1 and isinstance(node.ops[0], (ast.Is, ast.IsNot)) \
                and isinstance(node.comparators[0], ast.Constant) and node.comparators[0].value is None:
            value = self.const(node.left, function, env)
            return UNKNOWN if value is UNKNOWN else (value is None) == isinstance(node.ops[0], ast.Is)
        if isinstance(node, ast.IfExp):
            test = self.const(node.test, function, env)
            return UNKNOWN if test is UNKNOWN else self.const(node.body if test else node.orelse, function, env)
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute) and node.func.attr == "join" \
                and isinstance(node.func.value, ast.Constant) and node.args and self.empty(node.args[0], function, env):
            return ""
        holder = key = None
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute) and node.func.attr == "get" \
                and node.args and isinstance(node.args[0], ast.Constant):
            holder, key, default = node.func.value, node.args[0].value, node.args[1] if len(node.args) > 1 else None
        elif isinstance(node, ast.Subscript) and isinstance(node.slice, ast.Constant):
            holder, key, default = node.value, node.slice.value, None
        if holder is not None:
            fields = self.dict_fields(holder, function, env)
            if fields is not None and UNKNOWN not in fields:
                if key in fields:
                    return UNKNOWN if fields[key] is None else self.const(*fields[key])
                if isinstance(node, ast.Call):
                    return None if default is None else self.const(default, function, env)
            value = self.const(holder, function, env) if fields is None else UNKNOWN
            if isinstance(value, dict):
                return value.get(key, UNKNOWN) if isinstance(node, ast.Subscript) else value.get(
                    key, None if default is None else self.const(default, function, env))
        return UNKNOWN

    def truth(self, node, function, env):
        value = self.const(node, function, env)
        return None if value is UNKNOWN else bool(value)

    def empty(self, node, function, env):
        """Whether an iterable is always empty here."""
        while True:
            if isinstance(node, (ast.GeneratorExp, ast.ListComp)):
                node = node.generators[0].iter
            elif isinstance(node, ast.Call) and ast.unparse(node.func) in ("sorted", "list", "enumerate") and node.args:
                node = node.args[0]
            elif isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute) and not node.args \
                    and node.func.attr in ("items", "values", "keys", "most_common"):
                node = node.func.value
            else:
                break
        value = self.const(node, function, env)
        return isinstance(value, (list, tuple, dict, str)) and not value

    def namespace(self, function, name):
        writer = NAMESPACES[function, name]
        calls = [n for n in self.source.nodes(writer) if isinstance(n, ast.Return) and isinstance(n.value, ast.Call)]
        if len(calls) != 1:
            raise ValueError("the reading's argument writer changed: " + writer)
        return {k.arg: k.value for k in calls[0].value.keywords}

    def bind(self, callee, call, function, env):
        names, _ = self.params(callee)
        bound = {names[i]: (a, function, env) for i, a in enumerate(call.args) if not isinstance(a, ast.Starred)}
        bound.update({k.arg: (k.value, function, env) for k in call.keywords if k.arg})
        return bound

    def find(self, function, text):
        for n in self.source.nodes(function):
            if isinstance(n, ast.expr) and ast.unparse(n) == text:
                return n
        raise ValueError(f"no expression {text} in {function}")

    # -- text
    def unresolved(self, node, function):
        self.untyped.append(self.key(node, function))
        return [slot("UNRESOLVED")]

    def typed(self, spec, node, function, env):
        if isinstance(spec, str):
            return [slot(spec)]
        if isinstance(spec, tuple) and spec[0] == "appended":
            return [t for v in appended(self.source, spec[1], spec[2]) if not isinstance(v, ast.Name)
                    for t in self.string(v, spec[1], {})]
        if isinstance(spec, list):
            return [t for s in spec for t in self.typed(s, node, function, env)]
        if spec[0] == "lit":
            return [literal(spec[1])]
        if spec[0] == "node":
            return self.string(self.find(spec[1], spec[2]), spec[1], {})
        if spec[0] == "elements":
            values = [n.value for n in self.source.nodes(spec[1]) if isinstance(n, ast.Assign)
                      and any(isinstance(t, ast.Name) and t.id == spec[2] for t in n.targets)]
            if len(values) != 1 or not isinstance(values[0], (ast.ListComp, ast.GeneratorExp)):
                raise ValueError(f"the elements of {spec[2]} in {spec[1]} are not one comprehension")
            return self.string(values[0].elt, spec[1], {})
        if spec[0] == "rows":
            # The row of a table this function builds, its cells joined by the separator (a row printed again).
            element = node.args[0].args[1]
            _, iterable = self.binding(element, function)
            return [join_tokens([t for i, cell in enumerate(combo) for t in (literal(spec[1]) if i else []) + cell])
                    for cells in self.rows(iterable, function, env)
                    for combo in itertools.product(*self.cells(cells, function, env))]
        raise ValueError("a rendering slot spec has no meaning: " + repr(spec))

    def textual(self, node):
        """Whether an operand of + is certainly text, so that + joins text: a string literal or f-string, a branch or
        alternative that is one, or a call this source makes to build text."""
        if isinstance(node, ast.Constant):
            return isinstance(node.value, str)
        if isinstance(node, (ast.JoinedStr, ast.ListComp, ast.List)):
            return isinstance(node, ast.JoinedStr)
        if isinstance(node, ast.IfExp):
            return self.textual(node.body) or self.textual(node.orelse)
        if isinstance(node, ast.BoolOp):
            return any(map(self.textual, node.values))
        if isinstance(node, ast.Call):
            callee = ast.unparse(node.func)
            return (callee in ("str", "json.dumps", "iso", "utc_text", "api_utc_text", *GRAMMAR_FUNCTIONS)
                    or isinstance(node.func, ast.Attribute) and node.func.attr in ("join", "format"))
        return False

    def string(self, node, function, env):
        """The alternatives of one text expression, each a token list (literal text and typed slots)."""
        key = self.key(node, function)
        if key in LINE_SLOTS:
            return self.typed(LINE_SLOTS[key], node, function, env)
        if isinstance(node, ast.Constant):
            return [literal(node.value if isinstance(node.value, str) else str(node.value))]
        if isinstance(node, ast.JoinedStr):
            result = [[]]
            for part in node.values:
                if isinstance(part, ast.Constant):
                    result = product(result, [literal(part.value)])
                elif part.format_spec is not None:
                    spec = "".join(v.value for v in part.format_spec.values)
                    if spec not in FORMAT_TYPES or part.conversion != -1:
                        raise ValueError(f"a rendering format has no type in {function}: {ast.unparse(part)}")
                    result = product(result, [slot("format:" + spec)])
                elif part.conversion != -1:
                    raise ValueError(f"a rendering conversion has no type in {function}: {ast.unparse(part)}")
                else:
                    result = product(result, self.one(part.value, function, env))
            return result
        if isinstance(node, ast.BinOp) and isinstance(node.op, ast.Add):
            operands, todo = [], [node]
            while todo:   # a + b + c, left to right; each operand is one slot or its own text
                n = todo.pop()
                if isinstance(n, ast.BinOp) and isinstance(n.op, ast.Add):
                    todo += [n.right, n.left]
                else:
                    operands.append(n)
            if not any(map(self.textual, operands)):   # a sum of numbers: its own typed slot
                return self.unresolved(node, function)
            result = [[]]
            for operand in operands:
                result = product(result, self.one(operand, function, env))
            return result
        if isinstance(node, ast.IfExp):
            test = self.truth(node.test, function, env)
            return ((self.string(node.body, function, env) if test is not False else []) +
                    (self.string(node.orelse, function, env) if test is not True else []))
        if isinstance(node, ast.BoolOp) and isinstance(node.op, ast.Or):
            out = []
            for value in node.values:
                test = self.truth(value, function, env)
                if test is False:
                    continue
                out += self.string(value, function, env)
                if test is True:
                    break
            return out
        if isinstance(node, ast.Call):
            return self.call(node, function, env)
        if isinstance(node, ast.Name):
            if node.id in env:
                return self.string(*env[node.id])
            loop = self.loop_values(node, function)
            if loop is not None:
                return [t for value in loop for t in self.string(value, function, env)]
            found = self.candidates(node, function)
            if found and all(value is not None for value, _ in found):   # each assignment that can reach it
                return [t for value, scope in found for t in self.string(value, scope, env if scope == function else {})]
        if isinstance(node, ast.Subscript) and isinstance(node.value, ast.Name) and node.value.id not in env:
            found = self.value_of(node.value, function)
            if found and isinstance(found[0], ast.Dict):   # one value of a dict literal of texts
                return [t for v in found[0].values for t in self.string(v, found[1], {})]
        value = self.const(node, function, env)
        if isinstance(value, str) or (isinstance(value, int) and not isinstance(value, bool)):
            return [literal(str(value))]
        if isinstance(node, ast.Attribute) and isinstance(node.value, ast.Name) and (function, node.value.id) in NAMESPACES:
            keyword = self.namespace(function, node.value.id).get(node.attr)
            if keyword is not None:
                return self.string(keyword, NAMESPACES[function, node.value.id], {})
        return self.unresolved(node, function)

    def call(self, node, function, env):
        callee = ast.unparse(node.func)
        attr = node.func.attr if isinstance(node.func, ast.Attribute) else None
        if attr == "join" and isinstance(node.func.value, ast.Constant):
            return self.join(node, function, env)
        if attr == "format" and isinstance(node.func.value, ast.Constant):
            out = [[]]
            import string as strings
            for text, field, spec, conversion in strings.Formatter().parse(node.func.value.value):
                out = product(out, [literal(text)])
                if field is not None:
                    if spec or conversion:
                        raise ValueError(f"a rendering format has no type in {function}: {field}")
                    holder = next(ast.unparse(k.value) for k in node.keywords if k.arg is None)
                    out = product(out, self.typed(LINE_SLOTS.get(f"{function}: {holder}['{field}']", "UNRESOLVED"),
                                                  node, function, env))
                    if f"{function}: {holder}['{field}']" not in LINE_SLOTS:
                        self.untyped.append(f"{function}: {holder}['{field}']")
            return out
        if callee in ("len", "sum"):
            return [slot("count")]
        if callee in ("iso", "utc_text", "api_utc_text"):
            return [slot("utc")]
        if callee == "str" and len(node.args) == 1:
            return self.string(node.args[0], function, env)
        if callee == "pct":
            return [slot("pct_count")]
        if callee == "next" and len(node.args) == 2 and isinstance(node.args[0], ast.GeneratorExp):
            return self.string(node.args[0].elt, function, env) + self.string(node.args[1], function, env)
        name = callee if callee in GRAMMAR_FUNCTIONS else attr if attr in GRAMMAR_FUNCTIONS else None
        if name is not None:
            self.function_grammar(GRAMMAR_FUNCTIONS[name])
            return [slot(GRAMMAR_FUNCTIONS[name])]
        if callee in ACCUMULATORS:
            return self.accumulate(callee, node, function, env)
        for scope in self.scopes(function):
            if isinstance(node.func, ast.Name) and f"{scope}.{callee}" in self.source.functions:
                nested = f"{scope}.{callee}"
                bound = self.bind(nested, node, function, env)
                return [t for n in self.source.nodes(nested) if isinstance(n, ast.Return)
                        for t in self.string(n.value, nested, bound)]
        value = self.const(node, function, env)
        if isinstance(value, str) or (isinstance(value, int) and not isinstance(value, bool)):
            return [literal(str(value))]
        return self.unresolved(node, function)

    def join(self, node, function, env):
        separator, iterable = node.func.value.value, node.args[0]
        if self.empty(iterable, function, env):
            return [[]]
        name = f"{function}: {ast.unparse(node)}"
        if isinstance(iterable, (ast.GeneratorExp, ast.ListComp)):
            items = self.string(iterable.elt, function, env)
        else:
            element = iterable.args[1] if isinstance(iterable, ast.Call) and ast.unparse(iterable.func) == "map" \
                and ast.unparse(iterable.args[0]) == "str" else iterable
            key = f"{function}: {ast.unparse(element)}[]" + self.key(element, function)[len(f"{function}: {ast.unparse(element)}"):]
            if key not in LINE_SLOTS:
                self.untyped.append(key)
                return [slot("UNRESOLVED")]
            items = self.typed(LINE_SLOTS[key], element, function, env)
        self.grammars[name + " []"] = [self.template(tokens, function, iterable) for tokens in items]
        self.types[name] = {"delimited": separator, "item": name + " []", "empty_ok": True}
        return [slot(name)]

    def accumulate(self, target, call, function, env):
        """The alternatives of a string one function builds by assigning, then appending under conditions."""
        name, bound = ACCUMULATORS[target], self.bind(target, call, function, env)
        def run(statements, alternatives):
            returned = []
            for st in statements:
                if alternatives is None:
                    break
                if isinstance(st, ast.Assign) and any(isinstance(t, ast.Name) and t.id == name for t in st.targets):
                    alternatives = self.string(st.value, target, bound)
                elif isinstance(st, ast.AugAssign) and isinstance(st.target, ast.Name) and st.target.id == name:
                    alternatives = product(alternatives, self.string(st.value, target, bound))
                elif isinstance(st, ast.If):
                    test, outs, ended = self.truth(st.test, target, bound), [], True
                    for branch, take in ((st.body, test is not False), (st.orelse, test is not True)):
                        if take:
                            after, back = run(branch, alternatives)
                            returned += back
                            if after is not None:
                                outs, ended = outs + after, False
                    alternatives = None if ended else outs
                elif isinstance(st, ast.Return):
                    if not (isinstance(st.value, ast.Name) and st.value.id == name):
                        raise ValueError("an accumulated line returns another value: " + target)
                    returned, alternatives = returned + alternatives, None
            return alternatives, returned
        after, returned = run(self.source.functions[target].body, [[]])
        return returned + (after or [])

    def function_grammar(self, function):
        if function in self.grammars:
            return
        self.grammars[function] = []
        self.grammars[function] = [self.template(tokens, function, n.value) for n in self.source.nodes(function)
                                   if isinstance(n, ast.Return) and not (n.value is None or isinstance(
                                       n.value, ast.Constant) and n.value.value is None)
                                   for tokens in self.string(n.value, function, {})]

    def template(self, tokens, function, node):
        row = template_row(tokens, function, ast.unparse(node))
        if self.with_lines:
            row["line"] = node.lineno
        return row

    # -- lines
    def lines(self, function, env=None):
        out = []
        self.block(self.source.functions[function].body, function, env or {}, out)
        return out

    def block(self, statements, function, env, out):
        """Every line of a block's line-list statements; True where the block always returns."""
        name = LINE_LISTS[function]
        for st in statements:
            if isinstance(st, ast.If):
                test, ends = self.truth(st.test, function, env), []
                if test is not False:
                    ends.append(self.block(st.body, function, env, out))
                if test is not True:
                    ends.append(self.block(st.orelse, function, env, out))
                if ends and all(ends):
                    return True
            elif isinstance(st, (ast.For, ast.While)):
                self.block(st.body, function, env, out)
                self.block(st.orelse, function, env, out)
            elif isinstance(st, ast.With):
                if self.block(st.body, function, env, out):
                    return True
            elif isinstance(st, ast.Try):
                for body in (st.body, *[h.body for h in st.handlers], st.orelse, st.finalbody):
                    self.block(body, function, env, out)
            elif isinstance(st, ast.Return):
                if st.value is not None and not isinstance(st.value, ast.Tuple):
                    self.seq(st.value, function, env, out)
                return True
            elif name and isinstance(st, ast.Assign) and any(isinstance(t, ast.Name) and t.id == name for t in st.targets):
                self.seq(st.value, function, env, out)
            elif name and isinstance(st, ast.AugAssign) and isinstance(st.target, ast.Name) and st.target.id == name:
                self.seq(st.value, function, env, out)
            elif name and isinstance(st, ast.Expr) and isinstance(st.value, ast.Call) \
                    and ast.unparse(st.value.func) in (f"{name}.append", f"{name}.extend"):
                (self.line if st.value.func.attr == "append" else self.seq)(st.value.args[0], function, env, out)
        return False

    def reaching(self, use, function):
        """[(kind, node)] building a local list where it is used: its last assignment, then each later append."""
        at, defs, adds = (use.lineno, use.col_offset), [], []
        for n in self.source.nodes(function):
            if not isinstance(n, ast.stmt) or (n.lineno, n.col_offset) >= at:
                continue
            position = (n.lineno, n.col_offset)
            if isinstance(n, ast.Assign):
                for t in n.targets:
                    if isinstance(t, ast.Name) and t.id == use.id:
                        defs.append((position, n.value))
                    elif isinstance(t, ast.Tuple) and isinstance(n.value, ast.Tuple):
                        defs += [(position, v) for e, v in zip(t.elts, n.value.elts) if isinstance(e, ast.Name) and e.id == use.id]
            elif isinstance(n, ast.AugAssign) and isinstance(n.target, ast.Name) and n.target.id == use.id:
                adds.append((position, "seq", n.value))
            elif isinstance(n, ast.Expr) and isinstance(n.value, ast.Call) and ast.unparse(n.value.func) in (
                    f"{use.id}.append", f"{use.id}.extend"):
                adds.append((position, "line" if n.value.func.attr == "append" else "seq", n.value.args[0]))
        if not defs:
            return None
        start, value = max(defs, key=lambda d: d[0])
        return [("seq", value)] + [(kind, v) for position, kind, v in adds if position > start]

    def seq(self, node, function, env, out):
        if isinstance(node, (ast.List, ast.Tuple)):
            for e in node.elts:
                if isinstance(e, ast.Starred):
                    self.seq(e.value, function, env, out)
                else:
                    self.line(e, function, env, out)
        elif isinstance(node, (ast.ListComp, ast.GeneratorExp)):
            if not self.empty(node, function, env):
                self.line(node.elt, function, env, out)
        elif isinstance(node, ast.BinOp) and isinstance(node.op, ast.Add):
            self.seq(node.left, function, env, out)
            self.seq(node.right, function, env, out)
        elif isinstance(node, ast.IfExp):
            test = self.truth(node.test, function, env)
            if test is not False:
                self.seq(node.body, function, env, out)
            if test is not True:
                self.seq(node.orelse, function, env, out)
        elif isinstance(node, ast.BoolOp) and isinstance(node.op, ast.Or):
            for value in node.values:
                self.seq(value, function, env, out)
        elif isinstance(node, ast.Call) and ast.unparse(node.func) == "table":
            self.table(node, function, env, out)
        elif isinstance(node, ast.Call) and ast.unparse(node.func) in LINE_LISTS:
            callee = ast.unparse(node.func)
            out += self.lines(callee, self.bind(callee, node, function, env))
        elif isinstance(node, ast.Name) and node.id == LINE_LISTS.get(function):
            pass   # the function's own line list: its statements are read where they build it
        elif isinstance(node, ast.Name) and node.id in env:
            self.seq(*env[node.id], out)
        elif isinstance(node, ast.Name) and self.reaching(node, function):
            for kind, value in self.reaching(node, function):
                (self.line if kind == "line" else self.seq)(value, function, env, out)
        else:
            self.unresolved(node, function)

    def line(self, node, function, env, out):
        key = self.key(node, function)
        if key in LINE_INCLUDES:
            self.includes.setdefault(LINE_INCLUDES[key], []).append((function, node))
            return
        for tokens in self.string(node, function, env):
            out.append((tokens, function, node))

    def rows(self, node, function, env):
        """The cell lists of a table's rows: [[("node", cell) or ("typed", spec)]]."""
        if isinstance(node, (ast.ListComp, ast.GeneratorExp)):
            return [] if self.empty(node, function, env) else self.row(node.elt, function)
        if isinstance(node, (ast.List, ast.Tuple)):
            return [r for e in node.elts for r in self.row(e, function)]
        if isinstance(node, ast.Call) and ast.unparse(node.func) in ("sorted", "list"):
            return self.rows(node.args[0], function, env)
        if isinstance(node, ast.IfExp):
            test = self.truth(node.test, function, env)
            return ((self.rows(node.body, function, env) if test is not False else []) +
                    (self.rows(node.orelse, function, env) if test is not True else []))
        if isinstance(node, ast.Name) and self.reaching(node, function):
            return [r for kind, value in self.reaching(node, function)
                    for r in (self.row(value, function) if kind == "line" else self.rows(value, function, env))]
        self.unresolved(node, function)
        return []

    def row(self, node, function):
        spec = LINE_SLOTS.get(self.key(node, function))
        if isinstance(spec, tuple) and spec[0] == "cells":
            return [[("typed", s) for s in spec[1]]]
        if not isinstance(node, (ast.List, ast.Tuple)):
            self.unresolved(node, function)
            return []
        cells = []
        for cell in node.elts:
            if isinstance(cell, ast.Starred):
                spec = LINE_SLOTS.get(self.key(cell, function))
                if not (isinstance(spec, tuple) and spec[0] == "cells"):
                    self.unresolved(cell, function)
                    continue
                cells += [("typed", s) for s in spec[1]]
            else:
                cells.append(("node", cell))
        return [cells]

    def one(self, node, function, env, alternatives=None):
        """The text of one expression inside a line: its own tokens where it has one form, else one slot of a
        sub-grammar named by the expression, whose rows are its forms (so a line's template stays one row)."""
        alternatives = self.string(node, function, env) if alternatives is None else alternatives
        unique = list({json.dumps(t): t for t in alternatives}.values())
        if len(unique) <= 1:
            return unique
        name = self.key(node, function) if isinstance(node, ast.AST) else f"{function}: {node}"
        rows = [self.template(t, function, node) if isinstance(node, ast.AST) else dict(
            template_row(t, function, node)) for t in unique]
        if self.grammars.get(name, rows) != rows:
            raise ValueError("one rendering expression has two typings: " + name)
        self.grammars[name] = rows
        return [slot(name)]

    def cells(self, cells, function, env):
        return [self.one(c, function, env) if kind == "node" else
                self.one(json.dumps(c), function, env, self.typed(c, None, function, env)) for kind, c in cells]

    def table(self, call, function, env, out):
        head, body = call.args
        if not isinstance(head, ast.List):
            self.unresolved(head, function)
            return
        def joined(combo):
            tokens = literal("| ")
            for i, cell in enumerate(combo):
                tokens = join_tokens(tokens + (literal(" | ") if i else []) + cell)
            return join_tokens(tokens + literal(" |"))
        for combo in itertools.product(*[self.one(h, function, env) for h in head.elts]):
            out.append((joined(combo), function, head))
        out.append((literal("| " + " | ".join("---" for _ in head.elts) + " |"), function, head))
        for cells in self.rows(body, function, env):
            alternatives = self.cells(cells, function, env)
            if math.prod(len(a) for a in alternatives) > 4096:
                raise ValueError(f"a table row has too many alternatives in {function}")
            for combo in itertools.product(*alternatives):
                out.append((joined(combo), function, body))

    def rendering(self, name):
        """({template, slots, sources} of each line of a rendering, the renderings its lines hold whole); templates of
        one text and one slot typing are one row, with every writer line that builds it."""
        rows, self.includes = {}, {}
        for function in RENDERINGS[name]["functions"]:
            for tokens, writer, node in self.lines(function):
                row = template_row(tokens, writer, ast.unparse(node))
                source = dict(writer=writer, expression=row.pop("expression"),
                              **({"line": node.lineno} if self.with_lines else {}))
                del row["writer"]
                entry = rows.setdefault(json.dumps(row, sort_keys=True), dict(row, sources=[]))
                if source not in entry["sources"]:
                    entry["sources"].append(source)
        return list(rows.values()), sorted(self.includes)



def extract_members(source, with_lines=False):
    """Take the filenames from the actual path writers, retaining the contract's artifact grouping."""
    groups = copy.deepcopy(ARTIFACTS)
    def render(function, path, root):
        if not (isinstance(path, ast.Call) and ast.unparse(path.func) == "os.path.join"
                and ast.unparse(path.args[0]) in root):
            return None
        tokens = [[]]
        for i, expr in enumerate(path.args[1:]):
            tokens = product(tokens, (source.expression(expr, function) if i == 0 else
                                     [literal("/") + part for part in source.expression(expr, function)]))
        if len(tokens) != 1:
            raise ValueError("a member path has conditional alternatives")
        return "".join(text if text is not None else "{" + kind + "}" for text, kind in tokens[0])
    def paths(function, roots):
        rows = []
        for n in source.nodes(function):
            if not isinstance(n, ast.Call):
                continue
            if function == "save_closed" and any(isinstance(a, ast.Name) and a.id == "kept" for a in n.args):
                continue   # the copied cache/log directory's members are extracted from their own writers below
            value = render(function, n, roots)
            if value is not None:
                rows.append((value, n))
        return rows
    lease = paths("actions_prepare", {"lease_dir"})
    state = paths("save_closed", {"out"})
    # The copy loop's `kept` is a directory, not a member; parts' digest filename is resolved from its assignment.
    state = [(name, n) for name, n in state if name not in ("parts", "{github}")]
    cache = paths("GitHub._file", {"self.cache_dir"})
    own_logs = paths("GitHub.own_log", {"log_dir"})
    logs = [(name, n) for name, n in own_logs if name.endswith(".log.gz")]
    if len(cache) != 1 or len(logs) != 1:
        raise ValueError("the cache or log path writer changed")
    state += [("gh-cache/" + cache[0][0], cache[0][1]), ("logs/" + logs[0][0], logs[0][1])]
    err = []
    for n in source.nodes("GitHub.own_log"):
        if isinstance(n, ast.BinOp) and isinstance(n.op, ast.Add) and isinstance(n.right, ast.Constant) \
                and n.right.value == ".err" and isinstance(n.left, ast.Subscript) and ast.unparse(n.left.value) == "f":
            end = ast.literal_eval(n.left.slice.upper)
            err.append(("logs/" + logs[0][0][:end] + n.right.value, n))
    if not err:
        raise ValueError("the gone-log member path writer changed")
    state.append(err[0])
    report = paths("actions_report", {"report_dir"})
    report = [(name, n) for name, n in report if name == "index.json"]
    window_prefix = next(name for name, _ in paths("actions_report", {"report_dir"}) if name.endswith("/{hex64}"))
    report += [(window_prefix + "/" + name, n) for name, n in paths("actions_report", {"d"})]
    exports_node = next(n.value for n in source.tree.body if isinstance(n, ast.Assign)
                        and isinstance(n.targets[0], ast.Name) and n.targets[0].id == "EXPORT_FILES")
    exports = [(source.constants["RUN_REPORT"], next(n for n in source.tree.body if isinstance(n, ast.Assign)
                and isinstance(n.targets[0], ast.Name) and n.targets[0].id == "RUN_REPORT"))]
    exports += [(name, exports_node) for name in ast.literal_eval(exports_node)]
    for group, members in zip(groups, (lease, state, report, exports)):
        unique = {}
        for name, node in members:
            unique.setdefault(name, dict(template=name, writer=next(
                (fn for fn, root in source.functions.items() if node in source.nodes(fn)), "module"),
                expression=ast.unparse(node), **({"line": node.lineno} if with_lines else {})))
        group["members"] = list(unique)
        group["member_writers"] = list(unique.values())
    return groups


def extract(source_text, with_lines=False):
    source = Source(source_text)
    groups = {f: [] for f in FIELDS}
    grammar = {}
    def add(group, function, values):
        group.extend(source.rows(function, values, with_lines))
    # Physical-request labels, then the reasons an admitted probe wraps in a label.
    labels = []
    for function in ("GitHub.rate_limit", "GitHub.probe", "GitHub.rest", "GitHub.attempt_archive", "GitHub.actions_get",
                     "GitHub.actions_download", "GitHub.own_log"):
        add(labels, function, [n.args[2] for n in call_nodes(source, function, "_request")])
    add(labels, "GitHub._graphql", source.resolve("GitHub._graphql", "label"))
    grammar["label"] = labels
    grammar["probe_reason"] = []
    for function in ("GitHub.rate_limit", "GitHub._ready"):
        add(grammar["probe_reason"], function, [n.args[0] for n in call_nodes(source, function, "probe")])
    grammar["action_label"] = []
    for function in source.functions:
        if function == "g18" or any(x in function for x in ("self_test", "World", "Fake", "replay")):
            continue
        for n in source.nodes(function):
            if isinstance(n, ast.Call) and isinstance(n.func, ast.Attribute) and n.func.attr in ("actions_get", "actions_download") \
                    and len(n.args) > 1:
                add(grammar["action_label"], function, [n.args[1]])
    # The `label` parameter of actions_get/actions_download is not a recursively wrapped physical label.
    for row in labels:
        if row["writer"] in ("GitHub.actions_get", "GitHub.actions_download"):
            row["slots"] = {k: "action_label" if v == "label" else v for k, v in row["slots"].items()}
    for field in ("own_requests[].label", "admission[].label", "waits[].label"):
        groups[field] = copy.deepcopy(labels)
    outcomes = []
    add(outcomes, "GitHub._settle", assignments(source, "GitHub._settle", "record['outcome']"))
    add(outcomes, "GitHub._request", assignments(source, "GitHub._request", "record['outcome']"))
    grammar["outcome_base"] = outcomes
    groups["admission[].outcome"] = copy.deepcopy(outcomes)
    add(groups["admission[].outcome"], "Admission.admit", keyword_values(source, "Admission.admit", "outcome"))
    add(groups["admission[].outcome"], "Admission.finish", assignments(source, "Admission.finish", "entry['outcome']"))
    grammar["pace_cause"] = []
    for n in source.nodes("RatePace.blocked"):
        if isinstance(n, ast.Return) and isinstance(n.value, ast.Tuple):
            add(grammar["pace_cause"], "RatePace.blocked", [n.value.elts[1]])
    groups["waits[].cause"] = copy.deepcopy(grammar["pace_cause"])
    add(groups["waits[].cause"], "Admission.room", keyword_values(source, "Admission.room", "cause"))
    notes = []
    for function in ("api_log_rows", "api_archive_entries", "read_attempt", "window_evidence"):
        values = appended(source, function, "notes")
        # Forwarded member notes already use the same field grammar.
        values = [v for v in values if not isinstance(v, ast.Name) or v.id != "text"]
        if function == "read_attempt":
            values += [k.elts[0].elts[1] for k in keyword_values(source, function, "notes") if isinstance(k, ast.List) and k.elts]
        add(notes, function, values)
    grammar["note"] = notes
    groups["parts[].notes[][1]"] = copy.deepcopy(notes)
    reasons = []
    for function, target in (("api_analyze", "reasons"), ("api_analyze", "jobs[i]['reasons']"),
                             ("api_analyze", "timing['reasons']"), ("api_job_timing", "reasons"),
                             ("api_clock_anchor", "problems")):
        values = appended(source, function, target)
        values = [v for v in values if not isinstance(v, ast.Name) or v.id not in ("problems", "message")]
        add(reasons, function, values)
    # An inventoried job no record joins starts its reasons as a one-element list.
    add(reasons, "api_analyze", [v.elts[0] for v in assignments(source, "api_analyze", "reasons")
                                 if isinstance(v, ast.List) and len(v.elts) == 1])
    # The non-object clock-anchor case returns its reason directly.
    for n in source.nodes("api_clock_anchor"):
        if isinstance(n, ast.Return) and isinstance(n.value, ast.Tuple) and isinstance(n.value.elts[1], ast.List):
            add(reasons, "api_clock_anchor", n.value.elts[1].elts)
    reasons += [dict(r) for r in notes]
    groups["detail.jobs[].reasons[]"] = reasons
    unknown = [copy.deepcopy(row) for row in notes if row["template"].startswith("UNKNOWN")]
    add(unknown, "render_window", appended(source, "render_window", "unknown"))
    # The list-error and forwarded no-job notes are set comprehensions, not `.add` calls.
    for n in source.nodes("render_window"):
        if isinstance(n, ast.SetComp) and isinstance(n.elt, ast.JoinedStr):
            add(unknown, "render_window", [n.elt])
    groups["coverage.unknown[]"] = unknown
    groups["recovery.unknown[].why"] = []
    for call in call_nodes(source, "recover_registry", "append"):
        if ast.unparse(call.func.value) == "registry['unknown']" and call.args and isinstance(call.args[0], ast.Call):
            add(groups["recovery.unknown[].why"], "recover_registry",
                [k.value for k in call.args[0].keywords if k.arg == "why"])
    # Recovered histories forward exactly their existing validation errors.
    report_errors = []
    for function in ("check_report", "report_chain", "check_part_item"):
        for n in source.nodes(function):
            if isinstance(n, ast.Return) and isinstance(n.value, (ast.Constant, ast.JoinedStr, ast.BinOp)) \
                    and not (isinstance(n.value, ast.Constant) and n.value.value is None):
                add(report_errors, function, [n.value])
            if isinstance(n, ast.Return) and isinstance(n.value, ast.Tuple) and isinstance(n.value.elts[0], (ast.Constant, ast.JoinedStr)) \
                    and not (isinstance(n.value.elts[0], ast.Constant) and n.value.elts[0].value is None):
                add(report_errors, function, [n.value.elts[0]])
    grammar["report_error"] = report_errors
    api_errors = []
    error_functions = (
        "GitHub._request", "GitHub.rest", "GitHub.attempt_archive", "GitHub.own_log", "GitHub._graphql",
        "listing_pages", "list_runs.walk", "list_runs_slice.page", "list_runs_slice.walk", "merged_into_main.walk",
        "ArchiveSource.lines", "recover_registry", "recover_registry.runs_page", "recover_registry.artifacts_page",
        "run_identity", "attempt_started", "attempt_started.page_of", "check_lease", "checkpoint_identity",
        "verify_artifact_state", "artifact_files", "load_closed", "get_part", "actions_report",
    )
    for function in error_functions:
        if function not in source.functions:
            continue
        for n in source.nodes(function):
            if (isinstance(n, ast.Raise) and isinstance(n.exc, ast.Call) and n.exc.args
                    and ast.unparse(n.exc.func) in ("ApiError", "ListingUnclosed", "StateInvalid")):
                if ast.unparse(n.exc.args[0]) == "'; '.join(lease_errors)":
                    continue   # composite list covered by state_errors
                add(api_errors, function, [n.exc.args[0]])
    api_errors += copy.deepcopy(report_errors)
    grammar["api_error"] = api_errors
    grammar["corrupt_archive"] = []
    for n in source.nodes("api_archive_members"):
        if isinstance(n, ast.Raise) and isinstance(n.exc, ast.Call) and n.exc.args:
            add(grammar["corrupt_archive"], "api_archive_members", [n.exc.args[0]])
    grammar["pr_error"] = [
        dict(template="GitHub returned no pull request", slots={}, writer="read_prs.batch",
             expression="'GitHub returned no pull request'"),
        dict(template="{s0}", slots={"s0": "github"}, writer="read_prs.batch", expression="errs.get(f'p{n}')"),
    ]
    grammar["merged_split_why"] = []
    add(grammar["merged_split_why"], "merged_split", source.resolve("merged_split", "why"))
    # Additional composed text fields (moved out of pending_owner_fields into fields under their artifact/member).
    groups["state.terminal_ceiling"] = [dict(
        template="{s0}", slots={"s0": "gh_error"}, writer="GitHub._request",
        expression="next(line for line in said.splitlines() if 'api-ceiling: ' in line)",
        call_binding={"outcome": "refused: api-ceiling"})]
    groups["state.windows[].list_errors[]"] = [dict(
        template="{s0}", slots={"s0": "api_error"}, writer="prepare_listing", expression="str(error)")]
    groups["state.windows[].merge_path.detail"] = [dict(
        template="", slots={}, writer="register_windows", expression="''")]
    for n in source.nodes("prepare_listing"):
        if isinstance(n, ast.Assign) and any("merge_path" in ast.unparse(t) for t in n.targets):
            add(groups["state.windows[].merge_path.detail"], "prepare_listing", [n.value])
    groups["state.windows[].merged_changes.why"] = []
    add(groups["state.windows[].merged_changes.why"], "window_census",
        [v for v in keyword_values(source, "window_census", "why") if not isinstance(v, ast.Constant) or v.value is not None])
    groups["state.windows[].merged_changes.source"] = []
    add(groups["state.windows[].merged_changes.source"], "window_census",
        [v for v in keyword_values(source, "window_census", "source") if not isinstance(v, ast.Constant) or v.value is not None])
    groups["recovery.not_run[].why"] = []
    for call in call_nodes(source, "recover_registry", "append"):
        if ast.unparse(call.func.value) == "registry['not_run']" and call.args and isinstance(call.args[0], ast.Call):
            add(groups["recovery.not_run[].why"], "recover_registry",
                [k.value for k in call.args[0].keywords if k.arg == "why"])
    groups["recovery.coverage.source"] = []
    add(groups["recovery.coverage.source"], "recover_registry", keyword_values(source, "recover_registry", "source"))
    groups["parts[].attempt_started_at_source"] = []
    add(groups["parts[].attempt_started_at_source"], "read_attempt", source.resolve("read_attempt", "source_name"))
    groups["parts[].archive.detail"] = [
        dict(template="{s0}", slots={"s0": "api_error"}, writer="ArchiveSource.attempt", expression="str(error)"),
        dict(template="{s0}", slots={"s0": "corrupt_archive"}, writer="ArchiveSource.attempt", expression="str(error)"),
    ]
    add(groups["parts[].archive.detail"], "ArchiveSource.attempt",
        [v for v in keyword_values(source, "ArchiveSource.attempt", "detail")
         if isinstance(v, ast.Constant) and isinstance(v.value, str)])
    groups["parts[].fallbacks[].error"] = [dict(
        template="{s0}", slots={"s0": "api_error"}, writer="ArchiveSource.fallback", expression="str(error)")]
    groups["parts[kind=merge_path].unknown[][1]"] = []
    for function in ("summarize", "classify_failed_checks", "read_prs", "merged_split", "reading"):
        add(groups["parts[kind=merge_path].unknown[][1]"], function, appended(source, function, "unknown"))
    groups["index.why"] = [
        dict(template="{s0}", slots={"s0": "state_errors"}, writer="actions_report", expression="handoff"),
        dict(template="no closed state was uploaded by any slice", slots={}, writer="actions_report",
             expression="'no closed state was uploaded by any slice'"),
    ]
    groups["index.windows[].unread_reason"] = []
    add(groups["index.windows[].unread_reason"], "actions_report",
        [v for v in keyword_values(source, "actions_report", "unread_reason")
         if isinstance(v, ast.Constant) and isinstance(v.value, str)])
    grammar["merge_reason"] = []
    for function in ("window_census", "render_window"):
        add(grammar["merge_reason"], function, [v for v in keyword_values(source, function, "why")
            if not isinstance(v, ast.Constant) or v.value is not None])
    groups["detail.merged_changes.why"] = copy.deepcopy(grammar["merge_reason"])
    groups["detail.merged_changes.source"] = copy.deepcopy(groups["state.windows[].merged_changes.source"])
    add(groups["detail.merged_changes.source"], "render_window",
        [v for v in keyword_values(source, "render_window", "source") if isinstance(v, ast.Constant) and isinstance(v.value, str)])
    groups["coverage.scope"] = []
    add(groups["coverage.scope"], "render_window", keyword_values(source, "render_window", "scope"))
    groups["bindings.jobs[].coverage"] = [
        dict(template="complete", slots={}, writer="api_replay_binding", expression="'complete'"),
        dict(template="{s0}", slots={"s0": "job_reasons"}, writer="api_replay_binding", expression="'; '.join(job['reasons'])"),
    ]
    timing_reasons = []
    for function, target in (("api_job_timing", "reasons"), ("api_clock_anchor", "problems"),
                             ("api_analyze", "timing['reasons']")):
        values = [v for v in appended(source, function, target) if not isinstance(v, ast.Name) or v.id != "problems"]
        add(timing_reasons, function, values)
    for n in source.nodes("api_clock_anchor"):
        if isinstance(n, ast.Return) and isinstance(n.value, ast.Tuple) and isinstance(n.value.elts[1], ast.List):
            add(timing_reasons, "api_clock_anchor", n.value.elts[1].elts)
    groups["bindings.jobs[].timing.reasons[]"] = timing_reasons
    groups["reference.scope.inventory_capture"] = []
    add(groups["reference.scope.inventory_capture"], "api_replay_source", source.resolve("api_replay_source", "capture"))
    grammar["attempt_label"] = []
    add(grammar["attempt_label"], "read_attempt", source.resolve("read_attempt", "label"))
    # Each blocked job's matching instance, " and "-joined: "<instance> (<n> verified request[s])".
    grammar["held_instance"] = []
    add(grammar["held_instance"], "api_analyze", [v.args[0].elt for v in assignments(source, "api_analyze", "held")])
    grammar["log_place"] = []
    add(grammar["log_place"], "api_log_rows", [source.resolve("api_log_rows", "place")[0].values[1]])
    for n in source.nodes("api_archive_members"):
        if isinstance(n, ast.FunctionDef):
            continue
        if isinstance(n, ast.Assign) and any(isinstance(t, ast.Name) and t.id == "place" for t in n.targets):
            add(grammar["log_place"], "api_archive_members", [n.value])
    grammar["log_location"] = []
    add(grammar["log_location"], "api_log_rows", source.resolve("api_log_rows", "where"))
    grammar["listing_subject"], grammar["listing_label"] = [], []
    grammar["request_path"] = []
    for function in source.functions:
        if function == "g18" or any(x in function for x in ("self_test", "World", "Fake", "replay")):
            continue
        for n in source.nodes(function):
            if isinstance(n, ast.Call) and isinstance(n.func, ast.Name) and n.func.id == "listing_pages" and len(n.args) >= 3:
                add(grammar["listing_subject"], function, [n.args[2]])
            if (isinstance(n, ast.Call) and isinstance(n.func, ast.Name) and n.func.id == "list_runs_slice"
                    and len(n.args) >= 5):
                add(grammar["listing_label"], function, [n.args[4]])
            if isinstance(n, ast.Call) and isinstance(n.func, ast.Attribute) and n.func.attr in (
                    "rest", "actions_get", "actions_download") and n.args and not function.startswith("GitHub."):
                add(grammar["request_path"], function, [n.args[0]])
    for function in ("GitHub.rate_limit", "GitHub.probe", "GitHub.attempt_archive", "GitHub.own_log"):
        for n in call_nodes(source, function, "_request"):
            if isinstance(n.args[3], ast.Constant):
                add(grammar["request_path"], function, [n.args[3]])
            else:
                add(grammar["request_path"], function, source.resolve(function, ast.unparse(n.args[3])))
    grammar["route"] = [dict(row, template=("/" if row["template"].startswith("repos/") else "") + row["template"].split("?", 1)[0],
                             slots={k: v for k, v in row["slots"].items()
                                    if "{" + k + "}" in row["template"].split("?", 1)[0]})
                        for row in grammar["request_path"]]
    grammar["route"].append(dict(template="/graphql", slots={}, writer="GitHub._graphql", expression="'/graphql'"))
    grammar["expected_time"] = [dict(template="{s0}", slots={"s0": "utc"}, writer="api_job_timing",
                                      expression="api_utc_text(instant // 1000)"),
        dict(template="{s0} epoch microseconds (outside timestamp range)", slots={"s0": "integer"},
             writer="api_job_timing", expression="f'{instant // 1000} epoch microseconds (outside timestamp range)'")]
    types = copy.deepcopy(BASE_TYPES)
    types.update(digest={"regex": r"sha256:[0-9a-f]{64}", "example": "sha256:" + "a" * 64},
                 workflow_path={"regex": r"\.github/workflows/[A-Za-z0-9._-]+\.ya?ml", "example": ".github/workflows/ci.yaml"},
                 report_state={"enum": ["complete", "partial", "not_started"], "example": "complete"},
                 python_type={"enum": ["dict", "list", "str", "int", "float", "bool", "NoneType"], "example": "list"})
    types.update(
        hex12={"regex": r"[0-9a-f]{12}", "example": "a" * 12},
        job_filter={"enum": ["latest", "all"], "example": "all"},
        listing_key={"enum": ["jobs", "workflow_runs", "artifacts"], "example": "jobs"},
        github_json={"retained_github": "json.dumps(value, ensure_ascii=False) of one retained GitHub value",
                     "example": '"public-value"'})
    shapes = []
    for n in source.nodes("api_graphql_bound"):
        if isinstance(n, ast.Assign) and isinstance(n.value, ast.Tuple) and n.value.elts:
            first = n.value.elts[0]
            if isinstance(first, ast.Constant) and isinstance(first.value, str):
                shapes.append(first.value)
    types["graphql_shape"] = {"enum": sorted(set(shapes)), "example": shapes[0]}
    types["list_slice_key"] = {"regex": r"(?:item|check):[0-9TZ:.-]+\.\.[0-9TZ:.-]+",
                              "example": "item:2026-12-01T00:00:00Z..2026-12-01T01:00:00Z"}
    types.update(
        archive_exception={"enum": ["BadZipFile", "LargeZipFile", "error", "EOFError", "OSError", "ValueError",
                                    "NotImplementedError", "RuntimeError"], "example": "BadZipFile"},
        zip_error={"enum": [
            "Bad magic number for central directory", "Bad magic number for file header",
            "Bad offset for central directory", "Corrupt unicode path extra field (0x7075)",
            "Corrupt unicode path extra field (0x7075): invalid utf-8 bytes",
            "Corrupt zip64 end of central directory locator", "Corrupt zip64 end of central directory record",
            "File is not a zip file", "Filesize would require ZIP64 extensions",
            "Truncated central directory", "Truncated file header",
            "Zip64 end of central directory record not found", "zipfiles that span multiple disks are not supported",
            "Compressed file ended before the end-of-stream marker was reached",
        ], "example": "File is not a zip file"},
        offline_reason={"enum": ["offline"], "example": "offline"},
        state_errors={"delimited": "; ", "item": "api_error", "example": "state.json does not match its manifest's sha256"},
        job_reasons={"delimited": "; ", "item": "detail.jobs[].reasons[]", "example": "missing job_open"},
        held_instances={"delimited": " and ", "item": "held_instance",
                        "example": "00000000-0000-4000-8000-000000000001 (1 verified request)"},
    )
    for row in grammar["api_error"]:
        if "gh_error" not in row["slots"].values():
            continue
        writer = row["writer"]
        if writer == "GitHub.rest":
            path_slot = next(k for k, t in row["slots"].items() if t == "request_path")
            row["call_binding"] = {"route_from_path_slot": path_slot, "label_prefix": "GET ", "label_suffix": " (try 4)"}
        elif writer == "GitHub.attempt_archive":
            row["call_binding"] = {"route": "/repos/cybermonklabs/legion/actions/runs/{s0}/attempts/{s1}/logs",
                                   "label_prefix": "GET ", "label_suffix": ""}
        elif writer == "GitHub.own_log":
            row["call_binding"] = {"route": "/repos/cybermonklabs/legion/actions/jobs/{s0}/logs",
                                   "label_prefix": "GET ", "label_suffix": ""}
        elif writer == "GitHub._graphql":
            row["call_binding"] = {"route": "/graphql", "label_grammar": "graphql_retry4"}
        else:
            raise ValueError("gh slot has no exact call-identity binding: " + writer)
    grammar["graphql_retry4"] = [dict(template="POST /graphql {s0} (try 4)", slots={"s0": "graphql_shape"},
                                       writer="GitHub._graphql", expression="label for the final retry")]
    rendering = Rendering(source, with_lines)
    lines = rendering.grammars   # the renderings' own sub-grammars, delivered apart as line_grammars
    # The keys of the merge reading's UNKNOWN pairs, and the notes an analysis prints (its parts' notes, its
    # unattributed records' issues and its interrupted attempts).
    lines["merge_unknown_key"] = []
    for function in ("summarize", "classify_failed_checks", "read_prs", "merged_split", "reading"):
        add(lines["merge_unknown_key"], function, [n.args[0].elts[0] for n in source.nodes(function)
                                                   if isinstance(n, ast.Call) and ast.unparse(n.func) == "unknown.append"
                                                   and isinstance(n.args[0], ast.Tuple)])
    lines["analysis_note"] = [dict(template="{s0}", slots={"s0": "note"}, writer="window_evidence",
                                   expression="(n[0], n[1]) for n in part['notes']")]
    for function, target in (("api_analyze", "issues"), ("window_evidence", "notes")):
        add(lines["analysis_note"], function, [v for v in appended(source, function, target) if not isinstance(v, ast.Name)])
    # The merge reading's failed_checks causes, evidence and time limits (classify_failed_checks, and the two rules
    # whose returns it keeps), and the parts and times of its merge split (merged_split).
    lines["fc_cause"] = []
    causes = assignments(source, "classify_failed_checks", "r['cause']") + [
        n.value.elts[0] for n in source.nodes("classify_failed_checks") if isinstance(n, ast.Assign)
        and isinstance(n.targets[0], ast.Tuple) and ast.unparse(n.targets[0].elts[0]) == "r['cause']"]
    add(lines["fc_cause"], "classify_failed_checks", causes)
    for function in ("follows_head_decision", "time_limit_hit"):
        rendering.function_grammar(function)
    for name, target in (("split_part", "parts"), ("time_to_merge", "times")):
        literal_keys = [n.value.generators[0].iter for n in source.nodes("merged_split") if isinstance(n, ast.Assign)
                        and ast.unparse(n.targets[0]) == target and isinstance(n.value, ast.DictComp)]
        types[name] = {"enum": list(ast.literal_eval(literal_keys[0])), "example": ast.literal_eval(literal_keys[0])[0]}
    kinds = [k for k, _ in rendering.values["API_CALL_KINDS"]]
    fallback = [n.args[1].value for n in source.nodes("api_call_kind") if isinstance(n, ast.Call)
                and ast.unparse(n.func) == "next"]
    types["call_kind"] = {"enum": kinds + fallback, "example": kinds[0]}
    # api_render prints one inventory-filled row's times as json.dumps(..., sort_keys=True); api_analyze fills each
    # time from the inventory and names its source: the job's own start, or its attempt's start source.
    if "f'actions/jobs/{match[2]}:started_at'" not in {ast.unparse(n) for n in source.nodes("api_analyze")}:
        raise ValueError("an inventory-filled time's source changed")
    lines["filled_times"] = [dict(
        template='{{"job_started_at": {s0}, "run_attempt_started_at": {s1}, "sources": {s2}}}',
        slots={"s0": "stored_utc_json", "s1": "stored_utc_json", "s2": "filled_sources"}, writer="api_render",
        expression="json.dumps(dict(run_attempt_started_at=..., job_started_at=..., sources=...), sort_keys=True)")]
    lines["filled_sources"] = [
        dict(template='{{"job_started_at": "actions/jobs/{s0}:started_at"}}', slots={"s0": "job_id"},
             writer="api_analyze", expression="sources['job_started_at'] = f'actions/jobs/{match[2]}:started_at'"),
        dict(template='{{"job_started_at": "actions/jobs/{s0}:started_at", "run_attempt_started_at": "{s1}"}}',
             slots={"s0": "job_id", "s1": "parts[].attempt_started_at_source"}, writer="api_analyze",
             expression="sources[field] = source for both fields"),
        dict(template='{{"run_attempt_started_at": "{s0}"}}', slots={"s0": "parts[].attempt_started_at_source"},
             writer="api_analyze", expression="sources['run_attempt_started_at'] = inv.get('run_attempt_started_at_source')"),
    ]
    # A rate window's completeness gaps: the reason of each interval api_incomplete_intervals adds.
    gaps = []
    for n in source.nodes("api_incomplete_intervals"):
        if isinstance(n, ast.Call) and ast.unparse(n.func) == "add" and len(n.args) >= 3:
            gaps.append(n.args[2])
        elif isinstance(n, ast.Call) and ast.unparse(n.func) == "intervals.append" and isinstance(n.args[0], ast.Tuple):
            gaps.append(n.args[0].elts[2])
        elif isinstance(n, ast.Call) and ast.unparse(n.func) == "intervals.extend" \
                and isinstance(n.args[0], ast.GeneratorExp) and isinstance(n.args[0].elt, ast.Tuple):
            gaps.append(n.args[0].elt.elts[2])
    lines["rate_gap"] = [rendering.template(tokens, "api_incomplete_intervals", g) for g in gaps
                         for tokens in rendering.string(g, "api_incomplete_intervals", {})]
    line_templates = {}
    for name, spec in RENDERINGS.items():
        rows, includes = rendering.rendering(name)
        line_templates[name] = dict(spec, embeds=includes, rows=rows)
    if rendering.untyped:
        raise ValueError("untyped rendering slots:\n" + "\n".join(sorted(set(rendering.untyped))))
    types.update(copy.deepcopy(LINE_TYPES))
    types.update({"format:" + spec: {"regex": regex, "example": example} for spec, (regex, example) in FORMAT_TYPES.items()})
    types.update(rendering.types)
    for values in [*groups.values(), *grammar.values(), *lines.values(), *[t["rows"] for t in line_templates.values()]]:
        for row in values:
            for kind in row["slots"].values():
                if kind.startswith("repr_"):
                    base = kind.removeprefix("repr_")
                    types[kind] = {"repr": base, "example": repr(types[base]["example"])}
    # Keep identical templates only once; writer and expression still bind every entry to source syntax.
    def unique(rows):
        return list({json.dumps(row, sort_keys=True): row for row in rows}.values())
    table = dict(schema_version=SCHEMA_VERSION, table_version=TABLE_VERSION, slot_types=types,
                 fields={k: unique(v) for k, v in groups.items()}, sub_grammars={k: unique(v) for k, v in grammar.items()},
                 line_templates=line_templates, line_grammars={k: unique(v) for k, v in lines.items()},
                 artifacts=extract_members(source, with_lines), pending_owner_fields=[])
    if source.untyped:
        raise ValueError("untyped diagnostic slots:\n" + "\n".join(sorted(set(source.untyped))))
    used = {t for values in [*table["fields"].values(), *table["sub_grammars"].values(), *table["line_grammars"].values(),
                             *[t["rows"] for t in line_templates.values()]] for row in values for t in row["slots"].values()}
    used |= {t["item"] for t in types.values() if "delimited" in t}
    unknown_types = used - set(types) - set(grammar) - set(groups) - set(lines)
    if unknown_types:
        raise ValueError("missing slot grammars: " + ", ".join(sorted(unknown_types)))
    table["unbound_slots"] = unbound_slots(table)
    add_g26_marks(table)
    return table


def unbound_slots(table):
    """Each rendering slot type no source of its artifact can bind, with every writer line that holds it: an unbound
    type such as a changed-file path, a retained type none of whose document kinds the artifact (or, where allowed, its
    run attempt's verified states) holds, a state-identity slot of a rendering no state binds, or a validated field
    the artifact does not validate. These are owner faults: the validator refuses every line that holds one, and no
    fallback accepts it. An embedded rendering's lines are its own."""
    grammars = {**table["sub_grammars"], **table["fields"], **table["line_grammars"]}
    parts = ("part-run", "part-inventory", "part-entry", "part-ceiling")
    faults = {}
    for name, spec in table["line_templates"].items():
        kinds = set(spec["documents"]) | (set(parts) | {"state-identity"} if spec["bound_states"] else set())
        rows = spec["rows"]
        for row in rows:
            seen, todo = set(), list(row["slots"].values())
            while todo:
                kind = todo.pop()
                if kind in seen:
                    continue
                seen.add(kind)
                if kind in grammars:
                    todo += [t for r in grammars[kind] for t in r["slots"].values()]
                    continue
                t, why = table["slot_types"][kind], None
                if "delimited" in t:
                    todo.append(t["item"])
                elif "unbound" in t:
                    why = t["unbound"]
                elif "state_identity" in t and "state-identity" not in kinds:
                    why = "no closed state of this artifact's run attempt names its identity"
                elif "sources" in t and not {s[0] for s in t["sources"]} & kinds:
                    why = "no source of this artifact holds it: " + t["retained_github"]
                elif "validated_field" in t and t["validated_field"] not in spec["validated"]:
                    why = "the artifact does not validate the field " + t["validated_field"]
                elif t.get("retained_github") and "sources" not in t and not set(parts) & kinds:
                    why = "no part field of this artifact holds it: " + t["retained_github"]
                if why:
                    fault = faults.setdefault((name, kind), dict(rendering=name, slot_type=kind, why=why, writers=[]))
                    for s in row["sources"]:
                        writer = s["writer"] + ": " + s["expression"]
                        if writer not in fault["writers"]:
                            fault["writers"].append(writer)
    return list(faults.values())


def load_table(path=None):
    return json.loads(Path(path or Path(__file__).with_name("diagnostic-templates.json")).read_bytes())


def add_g26_marks(table):
    """Comparison marks are separate from slot grammars: matching a type never exempts its value from equality.
    Literals and slots without an explicit exception remain record-derived, including every read-time slot."""
    for rows in [*table["fields"].values(), *table["sub_grammars"].values(),
                 *table["line_grammars"].values(), *[s["rows"] for s in table["line_templates"].values()]]:
        for row in rows:
            row["g26_slots"] = {name: {"kind": "record-derived"} for name in row["slots"]}
            writers = {s["writer"] for s in row.get("sources", [])} | {row.get("writer")}
            if "reading.head" in writers and row["template"].startswith("- API calls and budget (at read time):"):
                for name, source in (("s0", "merge.journal.rest"), ("s3", "merge.journal.graphql"),
                                     ("s4", "merge.journal.graphql_points")):
                    row["g26_slots"][name] = {"kind": "own-activity", "source": source,
                                               "format": "comma-integer"}
                row["g26_slots"]["s2"] = {"kind": "own-rate-state",
                                           "source": "merge.answers.last_core_remaining", "format": "text"}
            if "render_window" in writers and row["template"] == "# Reading of window {s0}":
                row["g26_slots"]["s0"] = {"kind": "identity", "source": "window_id"}
            if row.get("writer") == "prepare_listing" and row["template"] == "runs of window {s0}":
                row["g26_slots"]["s0"] = {"kind": "identity", "source": "acquisition_window_id_prefix"}
            if "api_render" in writers and row["template"].startswith("Identity: "):
                for number, field in ((4, "rest"), (5, "graphql"), (6, "points"), (7, "inventory"),
                                      (8, "log_reads"), (9, "archives"), (10, "logs"), (11, "archives_cached"),
                                      (12, "logs_cached"), (13, "rate")):
                    row["g26_slots"][f"s{number}"] = {"kind": "own-activity", "source": "own.journal." + field}
            expressions = [s["expression"] for s in row.get("sources", [])]
            if "api_render" in writers and any("b.get(k)" in e for e in expressions):
                row["g26_slots"] = {name: {"kind": "own-rate-state", "source": "rates.headers", "slot": name}
                                    for name in row["slots"]}
                row["g26_keys"] = ["s0"]
            if "api_pace_render" in writers and row["template"].startswith("| {s0}"):
                rate = any("iso(reset)" in e for e in expressions)
                row["g26_slots"] = {name: {
                    "kind": "own-rate-state" if rate else "own-activity",
                    "source": "pace.rate_headers" if rate else "pace.journal", "slot": name}
                    for name in row["slots"]}
                row["g26_keys"] = ["s0", "s1"] if rate or any("len(rs)" in e for e in expressions) else ["s0"]
                if any("CAPS.get(" in e for e in expressions):
                    row["g26_slots"]["s3"] = {"kind": "record-derived"}
            if "api_pace_render" in writers and row["template"].startswith("Pace verdict: kept."):
                row["g26_slots"]["s0"] = {"kind": "own-activity", "source": "own.journal.admitted"}
    report = next(g for g in table["artifacts"] if g["template"] == "ci-reading-report")
    report["g26_members"] = {
        name: {"class": "own-diagnostic-lines" if name.endswith("/own-requests.jsonl") else "report-content",
               "default_kind": "record-derived"} for name in report["members"]}
    # These paths name only the reading's identities, never its item, bounds, selection or execution input.
    report["g26_paths"] = {
        "index.json": {path: {"kind": "identity", "source": source} for path, source in (
            ("run_id", "inputs.run_id"), ("run_attempt", "inputs.run_attempt"),
            ("windows[].window_id", "window_id"), ("windows[].source.run_id", "inputs.run_id"),
            ("windows[].source.run_attempt", "inputs.run_attempt"))},
        "windows/{hex64}/detail.json": {"window_id": {"kind": "identity", "source": "window_id"}},
        "windows/{hex64}/coverage.json": {"window_id": {"kind": "identity", "source": "window_id"}},
    }
    for path, source in (("generation", "generation"), ("windows[].generation", "generation"),
                         ("state_digests", "part_digests")):
        report["g26_paths"]["index.json"][path] = {"kind": "identity", "source": source}
    for member in ("reading.md", "detail.json", "coverage.json", "execution-part.json", "own-requests.jsonl"):
        report["g26_paths"]["index.json"]["windows[].paths." + member] = {
            "kind": "identity", "source": "member_path", "member": member}
    for path in ("source_revision", "windows[].source_revision"):
        report["g26_paths"]["index.json"][path] = {"kind": "identity", "source": "inputs.source_revision"}
    report["g26_paths"]["windows/{hex64}/detail.json"]["attempts[].part"] = {
        "kind": "identity", "source": "attempt_part_digest"}
    report["g26_part_paths"] = {"window_id": {"kind": "identity", "source": "window_id"}}
    report["g26_journal_fields"] = {
        **{field: {"kind": "own-activity", "source": "own_requests[]." + field}
           for field in ("n", "admission_id", "admitted_at", "answered_at")},
        "basis": {"kind": "own-rate-state", "source": "RatePace.basis of preceding recorded answer rate headers"},
        "label": {"kind": "record-derived", "grammar": "own_requests[].label"},
    }
    table["g26"] = {
        "default_kind": "record-derived", "literal_kind": "record-derived",
        "kinds": ["record-derived", "own-rate-state", "own-activity", "identity"],
        "member_classes": ["report-content", "retained-answer", "own-diagnostic-lines"],
        "read_time": "record-derived",
        "identity_coverage": "A digest is identity only when all bytes it covers are compared or are own inputs.",
        "production_replay": {
            "state": "pending",
            "missing": ["full request URL including query", "GraphQL request body",
                        "occurrence-addressed response bodies", "response headers at every occurrence",
                        "recorded cache write/read times"],
            "surface": "gh-cache keeps successful bodies by internal SHA-1 key; own-requests strips queries and "
                       "keeps no body or headers; actions_get has no cache; logs and .err belong to closed states",
        },
    }


def part_documents(parts):
    """The GitHub-text documents of verified closed-state parts, by kind: each part's run, each inventoried job, each
    record and each api-ceiling line (a rendering's retained slot names the kind and path it takes a value from)."""
    out = []
    for part in parts:
        out += [("part-run", part["run"])] if isinstance(part.get("run"), dict) else []
        out += [("part-inventory", j) for j in part.get("inventory") or [] if isinstance(j, dict)]
        out += [("part-entry", e[0]) for e in part.get("entries") or [] if isinstance(e[0], dict)]
        out += [("part-ceiling", c) for c in part.get("ceilings") or [] if isinstance(c, dict)]
    return out


def source_context(calls=(), sources=(), runtime_paths=(), call_identity=None, documents=(), validated=None,
                   state_jobs=()):
    """Only retained GitHub sources go into sources and documents, never the diagnostic or rendering being checked.
    documents are (kind, document) pairs a retained slot names by kind and path; validated holds the values of each
    field the validator already checked; state_jobs the job of the identity of the state a rendering names."""
    context = dict(calls=list(calls), github=set(), github_repr=set(), github_json=set(), github_keys=set(),
                   runtime_paths=set(map(str, runtime_paths)), call_identity=call_identity, documents=list(documents),
                   paths={}, validated={k: set(v) for k, v in (validated or {}).items()}, state_jobs=set(state_jobs))
    def visit(value):
        if isinstance(value, dict):
            keys = sorted(value)
            context["github_keys"].add(", ".join(keys))
            known = set(BASE_TYPES["anchor_field"]["enum"])
            context["github_keys"].add(", ".join(k for k in keys if k not in known))
            for child in value.values():
                visit(child)
        elif isinstance(value, list):
            for child in value:
                visit(child)
        else:
            context["github_repr"].add(repr(value))
            context["github_json"].add(json.dumps(value, ensure_ascii=False))
            if isinstance(value, str):
                context["github"].add(value)
    for source in sources:
        visit(source)
    def index(kind, value, path):
        if isinstance(value, dict):
            for k, child in value.items():
                index(kind, child, path + (str(k),))
        elif isinstance(value, list):
            for child in value:
                index(kind, child, path + ("[]",))
        else:   # as the writer prints it: the text itself, str() of any other value, and its JSON beside it
            context["paths"].setdefault((kind, path), set()).add(value if isinstance(value, str) else str(value))
            context["paths"].setdefault((kind, path + ("json",)), set()).add(json.dumps(value, ensure_ascii=False))
    for kind, document in context["documents"]:
        index(kind, document, ())
    return context


class Matcher:
    def __init__(self, table):
        self.table = table
        self.types = table["slot_types"]
        self.grammars = {**table["sub_grammars"], **table["fields"], **table.get("line_grammars", {})}
        self.renderings = {}

    def retained(self, kind, spec, context):
        """The values at a retained slot's named document paths ("*" any key) in this context's documents, each
        through the slot's derivation where it names one."""
        cache = context.setdefault("retained", {})
        if kind not in cache:
            cache[kind] = set()
            for (document, path), values in context.get("paths", {}).items():
                for source in spec["sources"]:
                    if source[0] == document and len(source) == len(path) + 1 and all(
                            want in ("*", got) for want, got in zip(source[1:], path)):
                        cache[kind] |= values
            if spec.get("derive"):
                cache[kind] = {DERIVATIONS[spec["derive"]](value) for value in cache[kind]}
        return cache[kind]

    @staticmethod
    def tokens(row):
        import string
        return list(string.Formatter().parse(row["template"]))

    def matches(self, kind, text, context=None, active=frozenset()):
        if not isinstance(text, str) or (kind, text) in active:
            return False
        context = context or source_context()
        active = active | {(kind, text)}
        if kind in self.grammars:
            return any(self.match_row(row, text, context, active) for row in self.grammars[kind])
        spec = self.types[kind]
        if "state_identity" in spec:   # the same state's own identity, in its closed grammar
            return re.fullmatch(spec["regex"], text) is not None and text in context.get("state_jobs", ())
        if "regex" in spec:
            return re.fullmatch(spec["regex"], text) is not None
        if "enum" in spec:
            return text in spec["enum"]
        if "repr" in spec:
            try:
                value = ast.literal_eval(text)
            except (ValueError, SyntaxError):
                return False
            return repr(value) == text and isinstance(value, str) and self.matches(spec["repr"], value, context, active)
        if "sources" in spec:
            return text in self.retained(kind, spec, context)
        if "validated_field" in spec:
            return text in context.get("validated", {}).get(spec["validated_field"], ())
        if "computed" in spec:
            bind = context.get("changed_files")
            line = context.get("line")
            if bind is None or line is None:
                return False
            cache = context.setdefault("changed_file_lines", {})
            if line not in cache:
                cache[line] = bool(bind(line))
            return cache[line]
        if "unbound" in spec:
            return False   # an owner fault: no source of its artifact holds it
        if "retained_github" in spec:
            if kind == "github_uuids":
                return all(self.matches("uuid", value, context, active) and value in context["github"]
                           for value in text.split(", "))
            return text in context[kind]
        if "runtime_path" in spec:
            return text in context["runtime_paths"]
        if "retained_stderr" in spec:
            # The enclosing ApiError row checks exact identity and value after the slots have been parsed.
            return any(call.get("error") == text for call in context["calls"])
        if "delimited" in spec:
            sep, item = spec["delimited"], spec["item"]
            def split_match(pos):
                if self.matches(item, text[pos:], context, active):
                    return True
                at = text.find(sep, pos)
                while at >= 0:
                    if self.matches(item, text[pos:at], context, active) and split_match(at + len(sep)):
                        return True
                    at = text.find(sep, at + 1)
                return False
            return split_match(0) if text else bool(spec.get("empty_ok"))
        raise ValueError("a slot type has no grammar")

    def match_row(self, row, text, context=None, active=frozenset()):
        context = context or source_context()
        pieces = self.tokens(row)
        def parse(index, position, values):
            if index == len(pieces):
                if position != len(text):
                    return False
                return self.bind_call(row, values, context)
            literal, field, _, _ = pieces[index]
            if not text.startswith(literal, position):
                return False
            position += len(literal)
            if field is None:
                return parse(index + 1, position, values)
            next_literal = pieces[index + 1][0] if index + 1 < len(pieces) else ""
            if next_literal:
                ends, at = [], text.find(next_literal, position)
                while at >= 0:
                    ends.append(at)
                    at = text.find(next_literal, at + 1)
            elif index + 1 == len(pieces):
                ends = (len(text),)
            else:
                ends = range(position, len(text) + 1)
            for end in ends:
                value = text[position:end]
                if self.matches(row["slots"][field], value, context, active) and parse(
                        index + 1, end, dict(values, **{field: value})):
                    return True
            return False
        return parse(0, 0, {})

    def bind_call(self, row, values, context):
        binding = row.get("call_binding")
        if not binding:
            return True
        calls = []
        if "outcome" in binding:
            for call in context["calls"]:
                if call.get("outcome") != binding["outcome"]:
                    continue
                supplied = context.get("call_identity")
                if supplied and any(call.get(k) != value for k, value in supplied.items()):
                    continue
                calls.append(call)
        else:
            route = (values[binding["route_from_path_slot"]].split("?", 1)[0] if "route_from_path_slot" in binding
                     else binding["route"].format(**values))
            route = route if route.startswith("/") else "/" + route
            for call in context["calls"]:
                if call.get("route") != route:
                    continue
                if "label_grammar" in binding:
                    if not self.matches(binding["label_grammar"], call.get("label"), context):
                        continue
                elif call.get("label") != binding["label_prefix"] + route + binding["label_suffix"]:
                    continue
                supplied = context.get("call_identity")
                if supplied and any(call.get(k) != value for k, value in supplied.items()):
                    continue
                calls.append(call)
        identities = {(c.get("admission_id"), c.get("n"), c.get("label"), c.get("route")) for c in calls}
        if len(identities) != 1:
            return False
        errors = {c.get("error") for c in calls}
        error_slots = [values[k] for k, kind in row["slots"].items() if kind == "gh_error"]
        return len(errors) == 1 and len(error_slots) == 1 and error_slots[0] in errors

    def require(self, kind, text, context=None):
        if not self.matches(kind, text, context):
            raise ValueError("artifact diagnostic is outside its delivered template table: " + kind)

    def check_names(self, artifact, members):
        for group in self.table["artifacts"]:
            kinds = {name: name for name in ("attempt", "slice")}
            row = dict(template=group["template"], slots={k: k for k in kinds if "{" + k + "}" in group["template"]})
            if not self.match_row(row, artifact):
                continue
            for name in members:
                good = False
                for template in group["members"]:
                    slots = {k: k for k in self.types if "{" + k + "}" in template}
                    if self.match_row(dict(template=template, slots=slots), name):
                        good = True
                        break
                if not good:
                    raise ValueError("artifact member name is outside its delivered template table")
            return
        raise ValueError("artifact name is outside its delivered template table")

    def check_document(self, kind, document, context=None):
        context = context or source_context()
        if kind == "state":
            for row in document.get("own_requests", []):
                self.require("own_requests[].label", row["label"], context)
            for row in document.get("admission", []):
                self.require("admission[].label", row["label"], context)
                self.require("admission[].outcome", row["outcome"], context)
            for row in document.get("waits", []):
                self.require("waits[].label", row["label"], context)
                self.require("waits[].cause", row["cause"], context)
            if document.get("terminal_ceiling") is not None:
                self.require("state.terminal_ceiling", document["terminal_ceiling"], context)
            for w in document.get("windows", []):
                for msg in (w.get("list_errors") or {}).values():
                    self.require("state.windows[].list_errors[]", msg, context)
                mp = w.get("merge_path") or {}
                if mp.get("detail") is not None:
                    self.require("state.windows[].merge_path.detail", mp["detail"], context)
                mc = w.get("merged_changes") or {}
                if mc.get("why") is not None:
                    self.require("state.windows[].merged_changes.why", mc["why"], context)
                if mc.get("source") is not None:
                    self.require("state.windows[].merged_changes.source", mc["source"], context)
            if document.get("recovery") is not None:
                self.check_document("recovery", document["recovery"], context)
        elif kind == "lease":
            for row in document.get("admission", []):
                self.require("admission[].label", row["label"], context)
                self.require("admission[].outcome", row["outcome"], context)
            if isinstance(document.get("checkpoint"), dict):
                self.check_document("state", document["checkpoint"], context)
        elif kind == "part":
            for row in document.get("notes", []):
                self.require("parts[].notes[][1]", row[1], context)
            if document.get("attempt_started_at_source") is not None:
                self.require("parts[].attempt_started_at_source", document["attempt_started_at_source"], context)
            arc = document.get("archive") or {}
            if arc.get("detail") is not None:
                self.require("parts[].archive.detail", arc["detail"], context)
            for fb in document.get("fallbacks", []):
                if fb.get("error") is not None:
                    self.require("parts[].fallbacks[].error", fb["error"], context)
            if document.get("kind") == "merge_path":
                for row in document.get("unknown", []):
                    self.require("parts[kind=merge_path].unknown[][1]", row[1], context)
        elif kind == "detail":
            for row in document.get("jobs", []):
                for reason in row["reasons"]:
                    self.require("detail.jobs[].reasons[]", reason, context)
            mc = document.get("merged_changes") or {}
            if mc.get("why") is not None:
                self.require("detail.merged_changes.why", mc["why"], context)
            if mc.get("source") is not None:
                self.require("detail.merged_changes.source", mc["source"], context)
        elif kind == "coverage":
            for reason in document.get("unknown", []):
                self.require("coverage.unknown[]", reason, context)
            if document.get("scope") is not None:
                self.require("coverage.scope", document["scope"], context)
        elif kind == "index":
            if document.get("why") is not None:
                self.require("index.why", document["why"], context)
            for w in document.get("windows", []):
                if w.get("unread_reason") is not None:
                    self.require("index.windows[].unread_reason", w["unread_reason"], context)
            for row in document.get("waits", []):
                self.require("waits[].label", row["label"], context)
                self.require("waits[].cause", row["cause"], context)
            if document.get("recovery") is not None:
                self.check_document("recovery", document["recovery"], context)
        elif kind == "recovery":
            for row in document.get("unknown", []):
                self.require("recovery.unknown[].why", row["why"], context)
            for row in document.get("not_run", []):
                if row.get("why") is not None:
                    self.require("recovery.not_run[].why", row["why"], context)
            cov = document.get("coverage") or {}
            if cov.get("source") is not None:
                self.require("recovery.coverage.source", cov["source"], context)
        elif kind == "bindings":
            for row in document.get("jobs", []):
                if row.get("coverage") is not None:
                    self.require("bindings.jobs[].coverage", row["coverage"], context)
                for reason in (row.get("timing") or {}).get("reasons", []):
                    self.require("bindings.jobs[].timing.reasons[]", reason, context)
        elif kind == "reference":
            cap = (document.get("scope") or {}).get("inventory_capture")
            if cap is not None:
                self.require("reference.scope.inventory_capture", cap, context)
        else:
            raise ValueError("unknown diagnostic document kind")

    def example(self, row, kinds=None, validated=None):
        """A valid typed example and its independent retained-source/call context, for the table's positive controls.
        kinds and validated name the document kinds and fields a rendering's artifact holds; a slot none of them can
        bind has no example (ValueError), which is an owner fault of that rendering."""
        placed = []
        def value(kind, active=()):
            if kind in self.types:
                spec = self.types[kind]
                if "delimited" in spec:
                    return value(spec["item"], active)
                if "unbound" in spec:
                    raise ValueError("an unbound slot has no example: " + kind)
                if "state_identity" in spec:
                    if kinds is not None and "state-identity" not in kinds:
                        raise ValueError("no closed state of this artifact names " + kind)
                    placed.append(("state", None, spec["example"]))
                elif "computed" in spec:
                    placed.append(("computed", None, spec["example"]))
                elif "sources" in spec:
                    source = next((s for s in spec["sources"] if kinds is None or s[0] in kinds), None)
                    if source is None:
                        raise ValueError("no source of this artifact holds " + kind)
                    placed.append(("document", source, spec.get("source_example") or spec["example"]))
                elif "validated_field" in spec:
                    if validated is not None and spec["validated_field"] not in validated:
                        raise ValueError("this artifact does not validate " + spec["validated_field"])
                    placed.append(("validated", spec["validated_field"], spec["example"]))
                return spec["example"]
            if kind in active:
                raise ValueError("recursive example")
            # A choice that needs no call of its own comes first: its example holds without one.
            for choice in sorted(self.grammars[kind], key=lambda c: "call_binding" in c):
                mark = len(placed)
                try:
                    return choice["template"].format(**{k: value(t, active + (kind,)) for k, t in choice["slots"].items()})
                except ValueError:
                    del placed[mark:]
                    continue
            raise ValueError("the grammar has no finite example: " + kind)
        values = {k: value(t) for k, t in row["slots"].items()}
        text = row["template"].format(**values)
        documents, fields, jobs, computed = [], {}, set(), False
        for where, source, example in placed:
            if where == "validated":
                fields.setdefault(source, set()).add(example)
                continue
            if where == "state":
                jobs.add(example)
                continue
            if where == "computed":
                computed = True
                continue
            path, data = source[1:], example
            if path and path[-1] == "json":
                path, data = path[:-1], json.loads(example)
            for key in reversed(path):
                data = [data] if key == "[]" else {"p1" if key == "*" else key: data}
            documents.append((source[0], data))
        context = source_context(sources=[{"public-value": "public-value"}, {"job_instance_id": BASE_TYPES["uuid"]["example"]}],
                                 runtime_paths=[BASE_TYPES["runtime_path"]["example"]], documents=documents,
                                 validated=fields, state_jobs=jobs)
        if computed:
            context["changed_files"] = lambda line: line == text
        binding = row.get("call_binding")
        if binding:
            if "outcome" in binding:
                context["calls"] = [dict(n=1, admission_id="example-s1-1", label="GET /rate_limit",
                                        route="/rate_limit", outcome=binding["outcome"],
                                        error=BASE_TYPES["gh_error"]["example"])]
            else:
                route = (values[binding["route_from_path_slot"]].split("?", 1)[0] if "route_from_path_slot" in binding else
                         binding["route"].format(**values))
                route = route if route.startswith("/") else "/" + route
                label = (value(binding["label_grammar"]) if "label_grammar" in binding else
                         binding["label_prefix"] + route + binding["label_suffix"])
                context["calls"] = [dict(n=1, admission_id="example-s1-1", label=label, route=route,
                                        error=BASE_TYPES["gh_error"]["example"])]
        return text, context

    def line_rows(self, name):
        """The rows a rendering's own lines may match, each once by template and slot typing, with the literal text it
        starts and ends with and the writer lines that build it. An embedded rendering's lines are not among them."""
        if name not in self.renderings:
            spec, rows = self.table["line_templates"][name], {}
            for row in spec["rows"]:
                entry = rows.setdefault(json.dumps([row["template"], row["slots"]], sort_keys=True), [row, set()])
                entry[1] |= {(s["writer"], s["expression"]) for s in row["sources"]}
            out = []
            for row, sources in rows.values():
                pieces = self.tokens(row)
                prefix = pieces[0][0] if pieces else ""
                suffix = pieces[-1][0] if pieces and pieces[-1][1] is None and len(pieces) > 1 else ""
                out.append((row, prefix, suffix, sources))
            self.renderings[name] = out
        return self.renderings[name]

    def check_line(self, name, line, context=None, number=1):
        """One line of a rendering matches a line template, and every template that matches it is a typing of one
        writer line: templates of two writer lines that both accept a line make it ambiguous, and it fails. No line
        text is printed, since a refused line may hold a value of private origin."""
        context = context or source_context()
        context = dict(context, line=line)
        matched = [sources for row, prefix, suffix, sources in self.line_rows(name)
                   if line.startswith(prefix) and line.endswith(suffix) and len(line) >= len(prefix) + len(suffix)
                   and self.match_row(row, line, context)]
        if not matched:
            raise ValueError(f"{name} line {number} matches no line template")
        if not set.intersection(*matched):
            raise ValueError(f"{name} line {number} matches the templates of more than one writer line")

    def check_lines(self, name, text, context=None):
        """A whole rendering: each of its lines (check_line), and its end as its writer joins it, with one final
        newline (reading.md) or none (a merge part's markdown), and no blank line before it. A rendering that embeds
        another holds each block of context["embedded"] (the renderings of parts its caller verified first) byte for
        byte at line boundaries, once; those lines are not matched again, and any other line must be its own."""
        spec = self.table["line_templates"][name]
        context = context or source_context()
        if not isinstance(text, str):
            raise ValueError(f"{name} is not text")
        if spec["final_newline"]:
            if not text.endswith("\n"):
                raise ValueError(f"{name} does not end with its newline")
            text = text[:-1]
        if not text or text.endswith("\n"):
            raise ValueError(f"{name} is empty or ends with a blank line")
        lines, embedded = text.split("\n"), set()
        for block in context.get("embedded", ()) if spec["embeds"] else ():
            want = block.split("\n") if isinstance(block, str) and block else []
            at = next((i for i in range(len(lines) - len(want) + 1) if want and lines[i:i + len(want)] == want
                       and not embedded & set(range(i, i + len(want)))), None)
            if at is None:
                raise ValueError(f"{name} does not hold its embedded part's rendering byte for byte")
            embedded |= set(range(at, at + len(want)))
        for number, line in enumerate(lines, 1):
            if number - 1 not in embedded:
                self.check_line(name, line, context, number)

    def check_member_group(self, artifact_template, members):
        """A local placement such as `prev/` has no artifact name; its caller already selected this artifact type."""
        group = next((g for g in self.table["artifacts"] if g["template"] == artifact_template), None)
        if group is None:
            raise ValueError("artifact type is outside its delivered template table")
        values = {name: self.types[name]["example"] for name in ("attempt", "slice")}
        self.check_names(artifact_template.format(**values), members)


# ---------------------------------------------------------------------------------------------- closed-state binding
# A ci-reading-report's GitHub-text slots may bind to the closed states of its own run attempt (the owner's option 1).
# The producer acquires them from the read job's fixed download paths, an independent validator from its own listing
# of the report's run; both bind through bind_closed_states and check through check_bound_reading.
STATE_ARTIFACT = "ci-reading-state-a{attempt}-s{slice}"
COMPLETED_SLICE = ("success", "failure")   # a slice job that ran to an end: it closed a state of its own
_MATCHER = None


def default_matcher():
    """A Matcher of the delivered table beside this module, built once."""
    global _MATCHER
    if _MATCHER is None:
        _MATCHER = Matcher(load_table())
    return _MATCHER


def expected_slices(outcomes):
    """The slices a report binds: those whose job slice-<k> ended success or failure (the slice jobs' toJSON(needs)
    in the read job, the run's jobs in a validator's listing). A cancelled or skipped slice supplies no source, even
    where a state of it was uploaded; a state missing for an expected slice leaves it unbound."""
    return sorted(int(name.split("-")[1]) for name, value in (outcomes or {}).items()
                  if re.fullmatch(r"slice-[1-8]", name) and isinstance(value, dict)
                  and value.get("result") in COMPLETED_SLICE)


def github_sources(part):
    """The GitHub-text values a part retains: its run, its inventory, its records and its archive's file names."""
    return [part.get("run"), part.get("inventory"), *[entry[0] for entry in part.get("entries", [])],
            *[{"name": file.get("name")} for file in (part.get("archive") or {}).get("files", [])]]


def artifact_context(state, parts, answers=(), paths=(), call_identity=None, files=None):
    """The retained-source context of one closed-state artifact: its windows' runs, its parts' GitHub-text fields and
    its gh-cache answers, which are the documents its merge part's rendering binds to; never a diagnostic or rendering
    being checked. paths are its files, where its caller has them on disk."""
    sources = []
    answers = tuple(answers)
    for window in state.get("windows", []):
        sources += list(window.get("runs", {}).values())
    for part in parts.values():
        sources += github_sources(part)
    documents = part_documents(parts.values())
    for answer in answers:
        sources.append(answer)
        documents.append(("gh-cache", answer))
    context = source_context(state.get("own_requests", []), sources, paths, call_identity, documents=documents)
    context["changed_file_source"] = (state, answers, files or {})
    return context


def check_part(matcher, part, context, call_identity=None):
    """A part's own field rules: a merge part's against its artifact's GitHub text and its own, any other part's
    against its own retained values alone."""
    sources = github_sources(part)
    if part.get("kind") == "merge_path":
        sources = list(context["github"]) + sources
    matcher.check_document("part", part, source_context(context["calls"], sources, context["runtime_paths"], call_identity))


def check_merge_renderings(matcher, parts, context, changed_files=None):
    """Each merge part's markdown against its line templates, bound to its own state artifact (artifact_context),
    once every part of that artifact passed its own field rules."""
    for part in parts.values():
        if part.get("kind") == "merge_path":
            bound = dict(context)
            if changed_files is not None:
                state, answers, files = context["changed_file_source"]
                bound["changed_files"] = lambda line: changed_files(state, part, answers, files, line)
            matcher.check_lines("parts[kind=merge_path].markdown", part.get("markdown"), bound)


def verify_state(files, expected, matcher=None, changed_files=None):
    """One closed-state artifact's members {name: bytes} against expected, its caller's trusted metadata of the
    report's own run (repository, workflow, format, run_id, run_attempt, source_revision): the manifest and state name
    that run attempt and source revision, state.json and each part match their recorded sha256 digests, and the state
    and each part pass their own field rules, then each merge part its line templates. (state, parts), else
    ValueError. Nothing in the artifact is executed.
    changed_files(state, merge_part, retained_answers, members, line) returns whether the complete changed-file
    rendering binds; it is called only after those checks, and an absent hook leaves that slot unbound."""
    matcher = matcher or default_matcher()
    sha = lambda data: "sha256:" + hashlib.sha256(data).hexdigest()
    manifest, data = json.loads(files["manifest.json"]), files["state.json"]
    run = (str(expected["run_id"]), int(expected["run_attempt"]))
    if (manifest.get("schema_version") != 1 or manifest.get("format") != expected["format"]
            or (manifest.get("run_id"), manifest.get("run_attempt")) != run or sha(data) != manifest.get("state_sha256")):
        raise ValueError("the manifest names another schema, format or run attempt, or another state.json")
    state = json.loads(data)
    if (state.get("schema_version"), state.get("format"), state.get("repository"), state.get("workflow"),
            (state.get("run_id"), state.get("run_attempt")), state.get("source_revision")) != (
            1, expected["format"], expected["repository"], expected["workflow"], run, expected["source_revision"]):
        raise ValueError("the state names another repository, workflow, run attempt or source revision")
    if set(manifest.get("parts") or {}) != set(state.get("parts") or {}):
        raise ValueError("the manifest and the state name different parts")
    parts = {}
    for digest, member in manifest["parts"].items():
        if member != "parts/" + digest.removeprefix("sha256:") + ".json" or member not in files or sha(files[member]) != digest:
            raise ValueError("a part is missing or does not match its recorded digest")
        parts[digest] = json.loads(files[member])
    answers = [json.loads(files[name]) for name in sorted(files) if name.startswith("gh-cache/") and name.endswith(".json")]
    context = artifact_context(state, parts, answers, files=files)
    matcher.check_document("state", state, context)
    for part in parts.values():
        check_part(matcher, part, context)
    check_merge_renderings(matcher, parts, context, changed_files)
    return state, parts


def bind_closed_states(expected, slices, states, matcher=None, changed_files=None):
    """The parts a ci-reading-report's GitHub-text slots may take a value from. expected is the report's own run
    (verify_state); slices the expected slices (expected_slices), never what is on disk; states maps a slice to (the
    artifact name read, where it was read, its members or None where it is missing or expired). Each state must be
    named ci-reading-state-a<attempt>-s<slice> and verify. Returns (the union of the verified parts, one record per
    expected slice: slice, artifact, path, bound, why, state). A slice that is not bound leaves every slot it alone
    could hold unbound, and check_bound_reading fails."""
    parts, record = {}, []
    for k in sorted(slices):
        want = STATE_ARTIFACT.format(attempt=int(expected["run_attempt"]), slice=k)
        name, where, files = states.get(k, (want, None, None))
        why, state = None, None
        if name != want:
            why = "another artifact name"
        elif files is None:
            why = "missing or expired"
        else:
            try:
                state, found = verify_state(files, expected, matcher, changed_files)
            except (ValueError, KeyError, TypeError, AttributeError):
                why = "it does not verify against the report's run, attempt and source revision"
            else:
                parts.update(found)
        record.append(dict(slice=k, artifact=name, path=where, bound=why is None, why=why, state=state))
    return parts, record


def listed_states(expected, slices, listing, fetch):
    """A listing-based validator's acquisition, as bind_closed_states takes it: of the report's own run's artifacts
    (listing: every page of GitHub's artifact listing of that run), the one named ci-reading-state-a<attempt>-s<slice>
    for each expected slice, unexpired and of that run and head; fetch(artifact) returns its members {name: bytes}.
    Two such artifacts leave the slice unread, and every other listed artifact is ignored. The caller makes both
    GitHub calls."""
    states = {}
    for k in slices:
        name = STATE_ARTIFACT.format(attempt=int(expected["run_attempt"]), slice=k)
        found = [a for a in listing if a.get("name") == name and not a.get("expired")
                 and (a.get("workflow_run") or {}).get("id") == int(expected["run_id"])
                 and (a.get("workflow_run") or {}).get("head_sha") == expected["source_revision"]]
        files = None
        if len(found) == 1:
            try:
                files = fetch(found[0])
            except (OSError, ValueError):
                files = None
        states[k] = (name, f"artifact {found[0].get('id')}" if len(found) == 1 else None, files)
    return states


def binding_lines(record):
    """The binding's record as plain log lines: for each expected slice, the artifact name and path read and whether
    it was bound (no credential, no rendered or private-origin value)."""
    return [f"reading.md binding: slice {r['slice']} read {r['artifact']} at {r['path']}: "
            + ("bound" if r["bound"] else f"not bound ({r['why']})") for r in record]


def check_reading(md, detail, coverage, own_requests, bound_parts=(), state_jobs=(), embedded=(), matcher=None):
    """A window's reading.md against its line templates. Its slots bind to its own ci-reading-report members (the
    calls of own-requests.jsonl, the fields of detail.json and coverage.json beside it, each checked here first), for
    GitHub text to the GitHub-text fields of bound_parts (bind_closed_states), for its slice_job slots to state_jobs,
    and its embedded merge block must be one of embedded, byte for byte."""
    matcher = matcher or default_matcher()
    bound_parts = list(bound_parts)
    context = source_context(own_requests, [s for p in bound_parts for s in github_sources(p)],
                             documents=part_documents(bound_parts), state_jobs=state_jobs)
    matcher.check_document("detail", detail, context)
    matcher.check_document("coverage", coverage, context)
    merged = detail.get("merged_changes") or {}
    context["validated"] = {
        "coverage.unknown[]": set(coverage.get("unknown") or []),
        "detail.jobs[].reasons[]": {reason for job in detail.get("jobs") or [] for reason in job["reasons"]},
        "detail.merged_changes.why": {merged.get("why")} - {None},
        "detail.merged_changes.source": {merged.get("source")} - {None}}
    context["embedded"] = list(embedded)
    matcher.check_lines("windows/{hex64}/reading.md", md, context)


def check_bound_reading(md, detail, coverage, own_requests, bound, matcher=None):
    """check_reading with a binding (bind_closed_states' result). A slice that is not bound fails the check. The
    newest bound state is the one the report renders: its identity's job is the only value its slice_job slots may
    hold, and where its window (coverage.json's window_id) has a complete merge path, the markdown of that merge part,
    digest-bound in that state and verified with it, is the block reading.md must hold byte for byte."""
    parts, record = bound
    if any(not r["bound"] for r in record):
        raise ValueError("a completed slice's closed state is not bound: " + ", ".join(
            f"slice {r['slice']} ({r['why']})" for r in record if not r["bound"]))
    newest = max(record, key=lambda r: r["slice"], default=None)
    state = newest["state"] if newest else {}
    jobs = {(state.get("identity") or {}).get("job")} - {None}
    embedded = []
    for window in state.get("windows") or []:
        merge = window.get("merge_path") or {}
        if window.get("window_id") == coverage.get("window_id") and merge.get("state") == "complete":
            part = parts.get(merge.get("part"))
            if part is None or part.get("kind") != "merge_path" or merge.get("part") not in state.get("parts", {}):
                raise ValueError("the window's merge part is not a verified part of its bound state")
            embedded.append(part["markdown"])
    check_reading(md, detail, coverage, own_requests, parts.values(), jobs, embedded, matcher)
