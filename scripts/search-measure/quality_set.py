"""Read and validate the frozen search-quality query sets."""

import argparse
import gzip
import hashlib
import io
import json
import re
import sys
import zlib
from dataclasses import dataclass, field, replace
from datetime import datetime

from quality_output import OutputRefused, PublicOutput, choice, fields, fingerprint, join, message, phrase, token


REFERENCE_SET_ISSUE = "INFRA-4896"
CLASSES = ("key", "exact", "question", "long", "short")
HALF_CHOICES = ("all", "tuning")

_HELD_OUT_SALT = "infra-4896-set-v1:"
_HELD_OUT_RULE = f"sha256('{_HELD_OUT_SALT}'+id) even"
_KEY_RULE = (
    r"python re.search(r'\b(' + '|'.join(projects) + r')-\d{1,9}\b', text, re.I), "
    "projects = the project keys that `dispatch projects` lists when the set is frozen"
)
_EXACT_RULE = r"""'"' in text or re.search(r'PATTERN', text)"""
_QUESTION_RULE = '''text.endswith('?') or re.match(r"PATTERN", text, re.I)'''
_ISSUE = r"[A-Z][A-Z0-9]*-[0-9]+"
_UUID = r"[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}"
_ITEM_KEY = re.compile(rf"issue:{_ISSUE}|(?:doc|comment|message|ask):{_UUID}", re.I)

_DOC_SLUG = re.compile(rf"docslug:(?:{_ISSUE}|[A-Z][A-Z0-9]*)/[^/\s]+", re.I)
_HEADER_FIELDS = ("version", "judge_model", "judge_prompt", "grades", "held_out_rule", "pool", "class_rule")
_QUERY_FIELDS = {
    "id": str, "part": str, "text": str, "cut": bool, "class": str, "filters": dict,
    "caller": str, "held_out": bool, "unreadable": list, "pool": dict,
}
_PART_FIELDS = {"a": {"host": str, "opened": list}, "b": {"named": list}, "c": {"opened": list}}



_ASKED_AT = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,6})?Z")
_PROMPT_HASH = re.compile(r"[0-9a-f]{12}")
_GZIP_ERRORS = (OSError, EOFError, zlib.error)


class SetRefused(ValueError):
    """One line per fault in a set."""


@dataclass(frozen=True)
class ClassRule:
    key: re.Pattern
    exact: re.Pattern
    question: re.Pattern
    long_words: int

    @classmethod
    def parse(cls, class_rule):
        """Parse the written rule without executing its expressions."""
        if not isinstance(class_rule, dict):
            raise SetRefused("header class_rule: expected an object")
        faults = []
        if class_rule.get("order") != list(CLASSES):
            faults.append("header class_rule.order: expected key, exact, question, long, short")
        desc, colon, projects = _string(class_rule.get("key")).rpartition(":")
        keys = projects.split()
        if not colon or desc != _KEY_RULE or not keys or not all(
            re.fullmatch(r"[A-Z][A-Z0-9]*", key) for key in keys
        ):
            faults.append("header class_rule.key: expected the key rule and a list of project keys")
        exact = _pattern(class_rule, "exact", _EXACT_RULE, "'", 0, faults)
        question = _pattern(class_rule, "question", _QUESTION_RULE, '"', re.I, faults)
        long = re.fullmatch(r"len\(text\.split\(\)\) >= ([0-9]+)", _string(class_rule.get("long")))
        try:
            long_words = int(long[1]) if long else 0
        except ValueError:
            long_words = 0
        if long_words < 1:
            faults.append("header class_rule.long: expected a positive word count")
        if class_rule.get("short") != "otherwise":
            faults.append("header class_rule.short: expected otherwise")
        if faults:
            raise SetRefused("\n".join(faults))
        key = re.compile(r"\b(" + "|".join(keys) + r")-\d{1,9}\b", re.I)
        return cls(key, exact, question, long_words)


def _string(value):
    return value if isinstance(value, str) else ""


def _pattern(rule, name, template, quote, flags, faults):
    prefix, suffix = template.split("PATTERN")
    pattern = _string(rule.get(name))
    if pattern.startswith(prefix) and pattern.endswith(suffix):
        literal = pattern[len(prefix):-len(suffix)]
        if literal and re.fullmatch(rf"(?:\\[^\r\n]|[^{quote}\\\r\n])+", literal):
            try:
                return re.compile(literal, flags)
            except (re.error, OverflowError, RecursionError):
                pass
    faults.append(f"header class_rule.{name}: expected the {name} rule with a valid regex literal")
    return None


def classify(text, rule):
    """Return the first class that matches the stripped query."""
    text = text.strip()
    if rule.key.search(text):
        return "key"
    if '"' in text or rule.exact.search(text):
        return "exact"
    if text.endswith("?") or rule.question.match(text):
        return "question"
    return "long" if len(text.split()) >= rule.long_words else "short"


def held_out(query_id):
    """Whether the set's fixed hash of a query's id holds the query out of tuning, as every version keeps it."""
    return hashlib.sha256((_HELD_OUT_SALT + query_id).encode()).digest()[-1] % 2 == 0


def diagnostic_id(query_id, *, blind_gate, query_ids=()):
    """Legacy callers can display raw IDs. Blind rendering needs set membership."""
    return _visible_query_id(query_id, query_ids=query_ids) if blind_gate else query_id


_DIAGNOSTIC_SOURCES = frozenset((
    "aim", "comparison", "comparison.change", "comparison.main", "comparison.steps", "copy comparison",
    "copy job", "dry_run.steps", "frozen set", "gate", "gate-check", "gate history", "gate history aimed_classes",
    "gate step", "gate.steps", "judge preflight", "judgments", "local set", "models", "outcome", "production",
    "read-set", "run", "sample", "saved run", "score", "search", "search quality", "set", "set artifacts",
    "judge_prompt", "set judge", "stored second judge",
    "--bearer-file", "--commit", "--file", "--gateway-token-file", "--judge-model", "--judge-prompt",
    "--leave-out-cases", "--model-under-test", "--second-judge", "--show-prompt", "--spec",
    "DISPATCH_TOKEN_FILE", "INFRA-8556/ruling-search-cases.json@1",
))
_DIAGNOSTIC_SOURCE_SHAPE = re.compile(
    r"(?:whole change|step [1-9][0-9]*) (?:main|change)|build [1-9][0-9]* (?:full|keywords_only) search|"
    r"whole change (?:full|keywords_only)|"
    r"leave-out cases file [1-9][0-9]*|set-v[1-9][0-9]*\.jsonl\.gz"
)
_DIAGNOSTIC_PROBLEMS = frozenset("""
answer not in the set
a gate run requires the newest frozen set on INFRA-4896
a set requires at least one build
bearer file is empty
baseline build must serve the explicit baseline commit
baseline build must serve the main commit
cannot read bearer file
cannot read local set
cannot read run specification
cannot read saved run
cannot show a held-out prompt
cannot validate judge settings
could not list artifacts
could not read frozen set
do not combine --model-under-test none with a model name
duplicate judgment
duplicate sample pair
duplicate step
expected a 12-hex prompt hash
expected a 40-hex SHA
expected a JSON object
expected a frozen set
expected a Markdown document basename
expected a known judge model
expected a query id and item key in pair
expected a saved run header with mode and set_version
expected a unique nonempty case ID and at least one wording
expected a unique query id
expected an integer score from 0 to 3
expected an object with a cases list
expected ISSUE/FILE@VERSION
expected one or two requests with statuses
expected results in rank order
expected the same second judge model for every pair
gate and dry_run require a set
gate refused
header version must be an integer
id and a queries list required
invalid control, expected positive or negative
invalid first search-gate-record.json
invalid frozen set
invalid gzipped JSON Lines
invalid header
invalid bearer file contents
invalid HTTP status
invalid JSON
invalid judgment
invalid or reserved step name
invalid query row
invalid response
invalid saved run
judge model or prompt hash does not match
judge shares a family with a model under test
main, change and steps must name distinct builds
missing answer
missing saved run
name at least one aimed class with --aim
operation failed
production requires DISPATCH_URL and DISPATCH_TOKEN_FILE
placement reverse control must fail
placement reverse control requires the baseline to pass against itself
placement reverse control requires a counted gate
placement reverse control requires matching baseline commits
placement reverse control requires the frozen gate record from this run
production --pace must be at least 1 second and finite
query ID not in the set
query not in the set
request failed
required cases file
required frozen set
reserved step name
results without a 200 answer
saved change commit must match --commit
specify --model-under-test at least once. Use --model-under-test none if testing no model.
step name is not filename-safe
supply a saved run for each required mode
the runner only accepts a project filter
transport error
unknown aimed class
unknown build
unknown model or route
--manager-kubeconfig is required to start a Job
--manager-kubeconfig must name a readable file
""".splitlines()) - {""}
_DIAGNOSTIC_PROBLEM_SHAPE = re.compile(
    r"expected [0-9]+ scored wordings, found [0-9]+|"
    r"wording [1-9][0-9]* field q must be (?:text|nonempty after folding)|"
    r"(?:required cases file|required frozen set) \((?:missing or invalid|no response)\)|"
    r"header declares set version -?[0-9]+|expected mode (?:full|keywords_only)|HTTP status [1-5][0-9]{2}|"
    r"part \(a\) requires 300 queries, found [0-9]+|Ungraded items \([0-9]+\)|"
    r"the leave-out list leaves no held-out query of set version [0-9]+ to score|"
    r"set version [0-9]+ requires a held-out query from people to score|"
    r"gate or dry run requires the newest frozen set \(version [0-9]+\)|"
    r"set version [0-9]+ requires explicit judge_model=(?:claude-opus-5-5|openai/gpt-6\.2-sol) "
    r"and second_judge=kimi-k3\.1-pro|"
    r"see raw log copy-run-[A-Za-z0-9_]{8}\.log"
)


def _diagnostic_text(value, names, pattern, *, field):
    if not isinstance(value, str) or (value not in names and pattern.fullmatch(value) is None):
        raise OutputRefused(f"unrecognized diagnostic {field}")
    return choice(value, (value,), field)


@dataclass(frozen=True)
class Diagnostic:
    """Render program-supplied source names and descriptions, with typed locations.

    Parsed wording and free-form values belong in the legacy exception only.
    Only a validated set's query IDs can be rendered as tuning IDs.
    """

    source: str
    problem: str
    row: int | None = None
    query_id: str | None = None
    http_status: int | None = None

    def render(self, *, query_ids=()):
        location = _diagnostic_text(self.source, _DIAGNOSTIC_SOURCES, _DIAGNOSTIC_SOURCE_SHAPE, field="source")
        problem = _diagnostic_text(self.problem, _DIAGNOSTIC_PROBLEMS, _DIAGNOSTIC_PROBLEM_SHAPE, field="description")
        if self.row is not None:
            if type(self.row) is not int or self.row < 1:
                raise OutputRefused("invalid diagnostic row")
            location = message("{} row {}", location, self.row)
        if self.query_id is not None:
            location = message("{} query {}", location, _visible_query_id(self.query_id, query_ids=query_ids))
        if self.http_status is not None:
            if type(self.http_status) is not int or not 100 <= self.http_status <= 599:
                raise OutputRefused("invalid diagnostic HTTP status")
            problem = message("{} (HTTP {})", problem, self.http_status)
        return message("{}: {}", location, problem)


def _visible_query_id(query_id, *, query_ids=()):
    markers = ("<held-out>", "<tuning>", "<unknown query ID>", "<invalid query ID>")
    if query_id in markers:
        return choice(query_id, markers, "query marker")
    if not isinstance(query_id, str) or query_id not in query_ids:
        return phrase("<unknown query ID>")
    if not re.fullmatch(r"[A-Za-z0-9._-]{1,64}", query_id):
        return phrase("<invalid query ID>")
    return phrase("<held-out>") if held_out(query_id) else token(query_id, "query ID", "query_id")


def worker_query_marker(query_id):
    """For a row the search worker is executing, carry its split without its ID."""
    marker = _visible_query_id(query_id, query_ids={query_id})
    return phrase("<tuning>") if marker == query_id else marker


def with_diagnostics(error, *details, blind=False, query_ids=()):
    """Attach trusted fields without changing the exception seen by older callers."""
    error.safe_diagnostics = details
    error.blind_diagnostic = blind
    error.diagnostic_query_ids = query_ids
    return error


def format_diagnostic(error, *, blind=False, source="search quality", query_ids=None):
    """At a blind sink, render only diagnostic fields supplied by the producing code."""
    if not blind and not getattr(error, "blind_diagnostic", False):
        return str(error)
    details = getattr(error, "safe_diagnostics", ())
    if query_ids is None:
        query_ids = getattr(error, "diagnostic_query_ids", ())
    if details:
        try:
            return join((detail.render(query_ids=query_ids) for detail in details), sep="\n")
        except OutputRefused:
            pass
    try:
        label = _diagnostic_text(source, _DIAGNOSTIC_SOURCES, _DIAGNOSTIC_SOURCE_SHAPE, field="source")
    except OutputRefused:
        label = phrase("search quality")
    return message("{}: operation failed", label)


class PrivateArgumentParser(argparse.ArgumentParser):
    """Discard caller-controlled values in usage errors before inputs load."""

    def __init__(self, *args, private_errors=False, **kwargs):
        self.private_errors = private_errors
        super().__init__(*args, exit_on_error=not private_errors, **kwargs)

    def error(self, text):
        if not self.private_errors:
            super().error(text)
        output = PublicOutput(lambda line: print(line, file=sys.stderr))
        required = re.fullmatch(r"the following arguments are required: (--[a-z0-9-]+(?:, --[a-z0-9-]+)*)", text)
        if required is None:
            output.line(phrase("invalid or missing arguments"))
        else:
            names = join(token(name, "argument", "argument") for name in required[1].split(", "))
            output.line(message("required arguments: {}", names))
        self.exit(2)

    def parse_args(self, args=None, namespace=None):
        try:
            return super().parse_args(args, namespace)
        except argparse.ArgumentError as error:
            # The name comes from the parser's registered action, not its value.
            if error.argument_name is None:
                self.error(error.message)
            name = token(error.argument_name, "argument", "argument")
            PublicOutput(lambda line: print(line, file=sys.stderr)).line(
                message("{}: invalid or missing argument value", name))
            self.exit(2)


def worker_failure_fields(detail):
    if detail is None or detail.row is None or detail.query_id is None:
        return None
    return [detail.row, _visible_query_id(detail.query_id), detail.http_status]


def worker_error_record(error):
    """Send only the typed search refusal across the worker's stderr pipe."""
    details = getattr(error, "safe_diagnostics", ())
    detail = details[0] if len(details) == 1 and details[0].source == "search" else None
    return PublicOutput().json(fields(search_failure=worker_failure_fields(detail)))


def decode_worker_diagnostic(line):
    """Decode the private worker record without retaining any other stderr text."""
    try:
        record = json.loads(line)
    except (ValueError, RecursionError):
        return None
    if not isinstance(record, dict) or record.keys() != {"search_failure"}:
        return None
    detail = record["search_failure"]
    if detail is None:
        return Diagnostic("search", "operation failed")
    return decode_worker_failure(detail, source="search")


def decode_worker_failure(detail, *, source):
    """Validate a typed refusal at each process boundary."""
    if not isinstance(detail, list) or len(detail) != 3:
        return None
    row, query_id, status = detail
    if (type(row) is not int or row < 1 or not isinstance(query_id, str)
            or (status is not None and (type(status) is not int or not 100 <= status <= 599))):
        return None
    return Diagnostic(source, "request failed", row=row, query_id=query_id, http_status=status)


def item_key(kind, item_id):
    """Return the pool key for a search result's kind and id."""
    prefix = "doc" if kind == "document" else kind
    return f"{prefix}:{item_id}"


def checked_item_key(key):
    if not _ITEM_KEY.fullmatch(key):
        raise OutputRefused("expected an item key")
    kind, identifier = key.split(":", 1)
    normalized = identifier.upper() if kind.lower() == "issue" else identifier.lower()
    return token(f"{kind.lower()}:{normalized}", "item", "item")


def diagnostic_item_key(key):
    """Name canonical item keys. Refer to an unrecognizable key by fingerprint."""
    try:
        return checked_item_key(key)
    except OutputRefused:
        return message("item-{}", fingerprint(key, "item key"))


def item_owner(key, lookup):
    """An issue owns itself. Resolve every other item's owner through lookup."""
    kind, _, identifier = key.partition(":")
    return identifier if kind == "issue" else lookup(key)


@dataclass
class Query:
    id: str
    part: str
    text: str
    cut: bool
    query_class: str
    filters: dict
    caller: str
    held_out: bool
    unreadable: list[str]
    pool: dict[str, int]
    host: str | None = None
    opened: list[str] = field(default_factory=list)
    named: list[str] = field(default_factory=list)
    context: dict | None = None
    asked_at: str | None = None
    source: str | None = None

    def context_text(self):
        return self.context["text"] if self.context and self.context["found"] else ""


@dataclass
class QuerySet:
    meta: dict
    queries: list[Query]

    half: str = "all"
    excluded_query_ids: frozenset[str] = field(default_factory=frozenset, repr=False)

    @property
    def version(self):
        return self.meta["version"]

    def keeps_query(self, query_id):
        """Whether an answer, grade or sample pair of this query ID belongs to the selection.

        Only the set's own queries of the other half are left out: an ID the set does not hold is
        kept, so the check that refuses an unknown query still sees it.
        """
        return query_id not in self.excluded_query_ids

    def attach_context(self, other):
        """Copy the later set's context to matching version-1 queries."""
        if self.version != 1 or other.version < 2:
            return
        contexts = {query.id: query.context for query in other.queries}
        for query in self.queries:
            if query.id in contexts:
                query.context = contexts[query.id]


def select_half(query_set, half="all"):
    """Select one half of a set read_set validated whole, in memory.

    The header, each query's stored fields and its split mark stay as read, so the selection is a
    working view to score and is never written as a set.
    """
    if half not in HALF_CHOICES:
        raise SetRefused(f"half: expected one of {', '.join(HALF_CHOICES)}, got {half!r}")
    if query_set.half == half:
        return query_set
    if half == "all":
        raise SetRefused("half all: cannot restore all queries from a selected half")
    queries = [query for query in query_set.queries if not query.held_out]
    if not queries:
        raise SetRefused("half tuning: the set has no tuning queries")
    excluded = frozenset(query.id for query in query_set.queries if query.held_out)
    return replace(query_set, queries=queries, half=half, excluded_query_ids=excluded)


def _json_object(line, label, refused):
    try:
        row = json.loads(line)
    except (ValueError, RecursionError):
        raise refused(f"{label}: invalid JSON") from None
    if not isinstance(row, dict):
        raise refused(f"{label}: expected an object")
    return row


def jsonl_object_lines(lines, label, refused, *, source=None):
    for number, line in enumerate(lines, 1):
        try:
            row = _json_object(line, f"{label} line {number}", refused)
        except refused as error:
            if source is None:
                raise
            raise with_diagnostics(error, Diagnostic(source, "expected a JSON object", row=number)) from None
        yield number, row


def _object(line, label, faults):
    try:
        return _json_object(line, label, SetRefused)
    except SetRefused as error:
        faults.append(str(error))
        return None


def _meta(line, faults):
    obj = _object(line, "header", faults)
    if obj is None:
        return {}
    if not isinstance(obj.get("meta"), dict):
        faults.append("header: expected a meta object")
        return {}
    return obj["meta"]


def read_set_header(data: bytes) -> dict:
    """Read the header alone to select a frozen artifact before validating its rows."""
    try:
        with gzip.GzipFile(fileobj=io.BytesIO(data)) as stream:
            line = stream.readline()
    except _GZIP_ERRORS as error:
        raise SetRefused("set: invalid gzip") from error
    faults = []
    meta = _meta(line, faults)
    if faults:
        raise SetRefused("\n".join(faults))
    return meta


def read_set(data: bytes, issue: str) -> QuerySet:
    """Read gzipped JSON Lines or report every fault that can be checked."""
    try:
        lines = iter(gzip.decompress(data).splitlines())
    except _GZIP_ERRORS as error:
        raise SetRefused("set: invalid gzip") from error
    faults = []
    meta = _meta(next(lines, b""), faults)
    for name in _HEADER_FIELDS:
        if name not in meta:
            faults.append(f"header: missing {name}")
    version = meta.get("version")
    if "version" in meta and (type(version) is not int or version < 1):
        faults.append("header version: expected a positive integer")
    has_context = type(version) is int and version >= 2
    sourced = type(version) is int and version >= 3
    if sourced:
        hash_ = meta.get("judge_prompt_hash")
        if "judge_prompt_hash" not in meta:
            faults.append("header: missing judge_prompt_hash")
        elif not isinstance(hash_, str) or not _PROMPT_HASH.fullmatch(hash_):
            faults.append("header judge_prompt_hash: expected the judge prompt's 12 lowercase hex digits, "
                          "as its judgments carry them")
    if has_context:
        based_on = meta.get("based_on")
        if not isinstance(based_on, dict) or type(based_on.get("version")) is not int:
            faults.append("header based_on.version: expected an integer")
        if not isinstance(meta.get("note"), str):
            faults.append("header note: expected a string")
    rule = None
    if "class_rule" in meta:
        try:
            rule = ClassRule.parse(meta["class_rule"])
        except SetRefused as error:
            faults.extend(str(error).splitlines())
    if "held_out_rule" in meta and meta["held_out_rule"] != _HELD_OUT_RULE:
        faults.append(f"header held_out_rule: expected {_HELD_OUT_RULE}")

    diagnostics = [Diagnostic("set", "invalid header", row=1)] if faults else []
    rows = []
    seen = set()
    part_a = 0
    for line_number, line in enumerate(lines, 2):
        before = len(faults)
        row = _object(line, f"line {line_number}", faults)
        if row is None:
            diagnostics.append(Diagnostic("set", "expected a JSON object", row=line_number))
            continue
        qid = row.get("id")
        label = repr(qid) if isinstance(qid, str) else f"line {line_number}"
        if isinstance(qid, str):
            if qid in seen:
                faults.append(f"{label}: duplicate id")
            seen.add(qid)
        part = row.get("part")
        if part == "a":
            part_a += 1
        _check_row(row, label, rule, has_context, sourced, faults)
        if len(faults) != before:
            diagnostics.append(Diagnostic("set", "invalid query row", row=line_number))
        rows.append(row)
    if issue == REFERENCE_SET_ISSUE and "frozen_at" in meta and part_a < 300:
        faults.append(f"part (a): {part_a} queries, fewer than the required 300 for a frozen reference set")
        diagnostics.append(Diagnostic("set", f"part (a) requires 300 queries, found {part_a}"))
    if faults:
        raise with_diagnostics(SetRefused("\n".join(faults)), *diagnostics)
    queries = [Query(
        id=row["id"], part=row["part"], text=row["text"], cut=row["cut"], query_class=row["class"],
        filters=row["filters"], caller=row["caller"], held_out=row["held_out"], unreadable=row["unreadable"],
        pool=row["pool"], host=row.get("host") if row["part"] == "a" else None,
        opened=row["opened"] if row["part"] in ("a", "c") else [],
        named=row["named"] if row["part"] == "b" else [],
        context=row.get("context") if has_context else None,
        asked_at=row["asked_at"] if sourced else None, source=row["source"] if sourced else None,
    ) for row in rows]
    return QuerySet(meta, queries)


def _check_row(row, label, rule, has_context, sourced, faults):
    part = _string(row.get("part"))
    _check_fields(row, label, _QUERY_FIELDS | _PART_FIELDS.get(part, {}), faults)
    if isinstance(row.get("part"), str) and part not in _PART_FIELDS:
        faults.append(f"{label}: part must be a, b or c")
    pool = row.get("pool")
    if isinstance(pool, dict):
        for key, grade in pool.items():
            if not _ITEM_KEY.fullmatch(key):
                faults.append(f"{label}: pool item {key!r} is not an item key")
            if type(grade) is not int or not 0 <= grade <= 3:
                faults.append(f"{label}: pool item {key!r} must have an integer grade from 0 to 3")
    unreadable = row.get("unreadable")
    for name in ("unreadable", *[key for key in _PART_FIELDS.get(part, {}) if key != "host"]):
        items = row.get(name)
        if isinstance(items, list):
            for index, key in enumerate(items):
                if not isinstance(key, str) or not (_ITEM_KEY.fullmatch(key) or _DOC_SLUG.fullmatch(key)):
                    faults.append(f"{label}: {name}[{index}] is not an item key")
                elif (name != "unreadable" and isinstance(pool, dict) and isinstance(unreadable, list)
                      and key not in pool and key not in unreadable):
                    faults.append(f"{label}: {name} item {key!r} is in neither pool nor unreadable")
    if rule is not None and isinstance(row.get("text"), str) and isinstance(row.get("class"), str):
        expected = classify(row["text"], rule)
        if row["class"] != expected:
            faults.append(f"{label}: stored class differs from the rule (expected {expected})")
    if isinstance(row.get("id"), str) and type(row.get("held_out")) is bool:
        try:
            expected = held_out(row["id"])
        except UnicodeEncodeError:
            faults.append(f"{label}: cannot encode this id and held-out salt as UTF-8")
        else:
            if row["held_out"] != expected:
                faults.append(f"{label}: stored held_out differs from the hash")
    if has_context:
        context = row.get("context")
        if not isinstance(context, dict):
            faults.append(f"{label}: expected a context object")
        else:
            _check_fields(context, label, {"text": str, "found": bool}, faults, prefix="context.")
            if part == "a":
                for name in ("session_id", "call_id", "called_at", "matches"):
                    if name not in context:
                        faults.append(f"{label}: missing context.{name}")
    if sourced:
        _check_fields(row, label, {"asked_at": str, "source": str}, faults)
        if isinstance(row.get("asked_at"), str) and not _utc_time(row["asked_at"]):
            faults.append(f"{label}: asked_at must be a UTC time such as 2026-12-01T10:00:00Z")
        if isinstance(row.get("source"), str) and not row["source"].strip():
            faults.append(f"{label}: source must not be empty")


def _utc_time(text):
    """Whether text is a real UTC time written as YYYY-MM-DDTHH:MM:SS[.ffffff]Z."""
    if not _ASKED_AT.fullmatch(text):
        return False
    try:
        datetime.fromisoformat(text)
    except ValueError:
        return False
    return True


def _check_fields(obj, label, fields, faults, prefix=""):
    for name, expected_type in fields.items():
        if name not in obj:
            faults.append(f"{label}: missing {prefix}{name}")
        elif not isinstance(obj[name], expected_type):
            faults.append(f"{label}: {prefix}{name} must be {expected_type.__name__}")
