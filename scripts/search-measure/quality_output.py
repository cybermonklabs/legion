"""Output boundary for search comparison reports, diagnostics, and receipts."""

import hashlib
import json
import math
import re
from typing import LiteralString


class OutputRefused(ValueError):
    """The report would contain a value that has not been validated for output."""


class _Text(str):
    """Constructed here from fixed text or from a deliberately checked value."""


KNOWN_JUDGES = frozenset(("claude-opus-5-5", "openai/gpt-6.2-sol", "kimi-k3.1-pro"))
TUNING_JUDGMENT_PREFIX = _Text("Tuning judgment: ")
_ROLES = frozenset(("build", "run", "step", "source", "cases file", "item", "row"))
_UUID = r"[a-fA-F0-9]{8}(?:-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}"
_ISSUE = r"[A-Z][A-Z0-9]*-[0-9]+"
_TOKEN_SHAPES = {
    "commit": (r"[a-fA-F0-9]{40}", "expected a 40-hex SHA"),
    "prompt_hash": (r"[a-f0-9]{12}", "expected a 12-hex prompt hash"),
    "sha256": (r"[a-f0-9]{64}", "expected a 64-hex digest"),
    "run_id": (r"[a-f0-9]{32}", "expected a 32-hex run ID"),
    "uuid": (_UUID, "expected a UUID"),
    "issue": (_ISSUE, "expected an issue key"),
    "owner": (rf"{_ISSUE}|[A-Z][A-Z0-9]*", "expected an issue or project key"),
    "date": (r"[0-9]{4}-[0-9]{2}-[0-9]{2}", "expected a date"),
    "timestamp": (r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,6})?(?:Z|[+-][0-9]{2}:[0-9]{2})",
                  "expected a timestamp"),
    "build": (r"build [1-9][0-9]*", "expected a positional build label"),
    "step": (r"step-[1-9][0-9]*", "expected a positional step label"),
    "item": (rf"issue:{_ISSUE}|(?:doc|document|comment|message|ask):{_UUID}", "expected a canonical item key"),
    "version": (r"[0-9]+\.[0-9]+(?:\.[0-9]+)?(?:[-+][a-f0-9]{7,40})?", "expected a version number"),
    "query_id": (r"[A-Za-z0-9._-]{1,64}", "expected a validated query ID"),
    "answer_label": (r"(?:[0-9a-f]{32}-)?build-[1-9][0-9]*(?:-full|-keywords_only)?",
                     "expected a positional answer label"),
    "argument": (r"(?:--[a-z][a-z0-9-]*(?:/--[a-z][a-z0-9-]*)*|[a-z][a-z0-9_-]*)",
                 "expected a registered argument name"),
    "artifact": (r"(?:copy-run-[a-f0-9]{32}\.json|answers-[a-f0-9]{32}-build-[1-9][0-9]*-(?:full|keywords_only)\.jsonl\.gz)",
                 "expected a generated artifact name"),
    "raw_log": (r"(?:dispatch-copy-run-|copy-run-)[A-Za-z0-9_]{8}\.log", "expected a generated log name"),
}


def phrase(value: LiteralString):
    """Use only for program literals. Dynamic values need a shape constructor."""
    if not isinstance(value, str):
        raise OutputRefused("expected a fixed output phrase")
    return _Text(value)


def choice(value, allowed, field="value"):
    if not isinstance(value, str) or value not in allowed:
        raise OutputRefused(f"{field}: expected a recognized value")
    return _Text(value)


def position(role, index, separator=" "):
    if role not in _ROLES or type(index) is not int or index < 1 or separator not in (" ", "-"):
        raise OutputRefused("expected a positive position with a recognized role")
    return _Text(f"{role}{separator}{index}")


def token(value, field, shape):
    pattern = _TOKEN_SHAPES.get(shape)
    if pattern is None:
        raise OutputRefused("unrecognized output field shape")
    expression, reason = pattern
    if not isinstance(value, str) or re.fullmatch(expression, value) is None:
        raise OutputRefused(f"{field}: {reason}")
    return _Text(value)


def commit(value, field="--commit"):
    return token(value, field, "commit")


def model(value, field="--judge-model"):
    if not isinstance(value, str) or value not in KNOWN_JUDGES:
        raise OutputRefused(f"{field}: expected a known judge model")
    return _Text(value)


def prompt_hash(value, field="judge_prompt_hash"):
    return token(value, field, "prompt_hash")


def fingerprint(value, field="value"):
    if not isinstance(value, str):
        try:
            value = json.dumps(value, sort_keys=True, ensure_ascii=True, allow_nan=False)
        except (TypeError, ValueError, RecursionError):
            raise OutputRefused(f"{field}: cannot fingerprint the value") from None
    return _Text("sha256:" + hashlib.sha256(value.encode("utf-8", "surrogatepass")).hexdigest()[:12])


def _scalar(value):
    if isinstance(value, _Text) or value is None or type(value) in (int, bool):
        return value
    if type(value) is float and math.isfinite(value):
        return value
    raise OutputRefused("report contains an unchecked string or unsupported value")


def message(template: LiteralString, *values, **named):
    """Format a fixed template using only values accepted by the writer."""
    positional = tuple(_scalar(value) for value in values)
    keywords = {key: _scalar(value) for key, value in named.items()}
    return _Text(template.format(*positional, **keywords))


def join(values, sep: LiteralString = ", "):
    return _Text(sep.join(str(_scalar(value)) for value in values))


def fields(**values):
    """Construct record fields from fixed keyword names, never from a parsed mapping."""
    return {_Text(key): value for key, value in values.items()}


def field_map(values, allowed):
    """Accept map keys only from the caller's closed record schema."""
    return {choice(key, allowed, "record field"): value for key, value in values.items()}


class PublicOutput:
    """Refuse unchecked values before emitting a line or serializing a record."""

    def __init__(self, sink=None):
        self.sink = sink

    def json(self, value):
        return _Text(json.dumps(self.record(value), allow_nan=False))

    def text(self, value):
        return str(_scalar(value))

    def line(self, value):
        self.sink(self.text(value))

    def record(self, value):
        return self._record(value)

    @classmethod
    def _record(cls, value):
        if isinstance(value, dict):
            checked = {}
            for key, child in value.items():
                if not isinstance(key, _Text):
                    raise OutputRefused("report contains an unchecked field name")
                checked[key] = cls._record(child)
            return checked
        if isinstance(value, (list, tuple)):
            return [cls._record(child) for child in value]
        return _scalar(value)


def tuning_judgment_line(*, result, judge, query_id, item_key):
    """Encode a tuning failure using a closed schema and checked coordinates."""
    row = fields(result=choice(result, ("unjudged", "refused"), "judgment result"), judge=model(judge),
                 query_id=token(query_id, "query ID", "query_id"), item_key=token(item_key, "item key", "item"))
    return message("{}{}", TUNING_JUDGMENT_PREFIX, PublicOutput().json(row))
