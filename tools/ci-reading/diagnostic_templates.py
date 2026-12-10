"""Extract and check the reader's closed diagnostic and artifact-name templates (stdlib only).

The table is data, not code evaluated from an artifact. Extraction reads Python syntax and has no network or
subprocess side effects. An interpolation not assigned a type here is an extraction error, not a wildcard.
"""
import ast
import copy
import itertools
import json
import re
from pathlib import Path

SCHEMA_VERSION = 1
TABLE_VERSION = 1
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
     "whole_renderings": []},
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
     "whole_renderings": [{"member": "parts/{hex64}.json", "field": "markdown", "when": {"kind": "merge_path"},
                           "render_functions": ["run_merge_path", "reading"],
                           "status": "blocked_missing_artifact_inputs"}]},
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
     "whole_renderings": [{"member": "windows/{hex64}/reading.md", "field": None,
                           "render_functions": ["render_window", "api_render"],
                           "status": "blocked_missing_artifact_inputs"}]},
    {"template": "reading-run-report", "members": ["reading-run-report.json", "api-replay/traces.json",
        "api-replay/bindings.json", "api-replay/reference.jsonl"],
     "member_fields": {
         "api-replay/bindings.json": {
             "jobs[].coverage": "bindings.jobs[].coverage",
             "jobs[].timing.reasons[]": "bindings.jobs[].timing.reasons[]"},
         "api-replay/reference.jsonl": {
             "scope.inventory_capture": "reference.scope.inventory_capture"}},
     "whole_renderings": []},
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
    for values in [*groups.values(), *grammar.values()]:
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
                 artifacts=extract_members(source, with_lines), pending_owner_fields=[])
    if source.untyped:
        raise ValueError("untyped diagnostic slots:\n" + "\n".join(sorted(set(source.untyped))))
    used = {t for values in [*table["fields"].values(), *table["sub_grammars"].values()] for row in values for t in row["slots"].values()}
    unknown_types = used - set(types) - set(grammar)
    if unknown_types:
        raise ValueError("missing slot grammars: " + ", ".join(sorted(unknown_types)))
    return table


def load_table(path=None):
    return json.loads(Path(path or Path(__file__).with_name("diagnostic-templates.json")).read_bytes())


def source_context(calls=(), sources=(), runtime_paths=(), call_identity=None):
    """Only retained GitHub sources go into sources, never the diagnostic being checked."""
    context = dict(calls=list(calls), github=set(), github_repr=set(), github_json=set(), github_keys=set(),
                   runtime_paths=set(map(str, runtime_paths)), call_identity=call_identity)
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
    return context


class Matcher:
    def __init__(self, table):
        self.table = table
        self.types = table["slot_types"]
        self.grammars = {**table["sub_grammars"], **table["fields"]}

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
            return bool(text) and split_match(0)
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

    def example(self, row):
        """A valid typed example and its independent retained-source/call context, for the table's positive controls."""
        def value(kind, active=()):
            if kind in self.types:
                return self.types[kind]["example"]
            if kind in active:
                raise ValueError("recursive example")
            for choice in self.grammars[kind]:
                try:
                    return choice["template"].format(**{k: value(t, active + (kind,)) for k, t in choice["slots"].items()})
                except ValueError:
                    continue
            raise ValueError("the grammar has no finite example: " + kind)
        values = {k: value(t) for k, t in row["slots"].items()}
        text = row["template"].format(**values)
        context = source_context(sources=[{"public-value": "public-value"}, {"job_instance_id": BASE_TYPES["uuid"]["example"]}],
                                 runtime_paths=[BASE_TYPES["runtime_path"]["example"]])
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

    def check_member_group(self, artifact_template, members):
        """A local placement such as `prev/` has no artifact name; its caller already selected this artifact type."""
        group = next((g for g in self.table["artifacts"] if g["template"] == artifact_template), None)
        if group is None:
            raise ValueError("artifact type is outside its delivered template table")
        values = {name: self.types[name]["example"] for name in ("attempt", "slice")}
        self.check_names(artifact_template.format(**values), members)
