"""The shared kernel of the offline API42 reference oracle.

Every operation module of this package builds on the API below. The kernel
uses the Python 3 standard library only, reads nothing outside the catalogue
directory, and imports no other repository code.

Phases
------
The catalogue README ("Concrete case and comparison") fixes the order:

1. ``Bundle(catalogue_path)`` parses catalogue.json, then verifies the digest
   of every ``schemas[]``, ``cases[]`` and ``source_files[]`` member against
   its exact bytes before it parses any member.
2. ``Bundle.load_case(row)`` verifies the case wrapper and every document
   descriptor's digest before it parses a document.
3. Execution: ``run_case`` selects one handler from ``REGISTRY`` with the
   case inputs only and calls it once per listed component. A handler never
   receives ``expected``, the description, the case ID, a member path or a
   document whose role is an answer (``expected_receipt``).
4. Comparison: only after execution, ``compare`` checks the outcome, the full
   reason list, the item states and every observation that ``expected`` lists,
   each by exact equality.

Strict JSON and canonical bytes
-------------------------------
``strict_loads(data) -> value`` decodes UTF-8 and parses RFC 8259 JSON. It
raises ``JSONDefect`` whose ``kind`` is ``invalid_utf8``, ``syntax``,
``duplicate_key``, ``non_finite_number`` (the NaN and Infinity tokens) or
``limit`` (an integer literal beyond Python's digit limit, an exponent beyond
Decimal's range, or nesting beyond the recursion limit). Integers parse as exact
``int``; a number with a fraction or exponent parses as an exact
``decimal.Decimal``, never a binary float.

``canonical_json(value) -> bytes`` writes RFC 8785 bytes: UTF-16 key order,
ECMAScript string escapes, no whitespace. A number (``int``, ``Decimal`` or
``float``) becomes the nearest IEEE 754 binary64 value, ties to even, as
ECMAScript's JSON.parse rounds it, and is written as ECMA-262's
Number::toString writes it (RFC 8785, section 3.2.2.3): the shortest digits
that round-trip, -0 as ``0``, plain notation from 1e-6 up to below 1e21, and
otherwise one digit, an optional fraction, ``e``, the exponent's sign and its
digits (``1e+21``, ``1.5e-7``). So ``9007199254740993`` is written
``9007199254740992`` and ``1e-400`` is written ``0``; a decimal-string ID stays
a string, byte for byte. It raises ``CanonicalizationError`` for a NaN, an
infinity, a number that rounds beyond binary64's range (``Decimal("1e309")``,
``2**1024``), a lone surrogate and a non-string key, and for every non-zero
number where Python's float repr is not the shortest round trip
(``sys.float_repr_style``).
``sha256_digest(data)`` returns ``"sha256:<hex>"``; ``canonical_digest(value)``
is the digest of ``canonical_json(value)``. ``json_equal(a, b)`` is JSON
equality: a boolean never equals a number, and numbers compare by value.
``resolve_pointer(value, pointer)`` resolves an RFC 6901 pointer with
canonical array indices and raises ``PointerError``.

Schemas
-------
``SchemaRegistry(documents, format_assertion=True)`` holds schemas by ``$id``
and by filename (the last segment of the ``$id``). It checks every schema when
it is built and raises ``SchemaError`` for a keyword it does not implement, a
format other than date, date-time and uuid, a pattern outside the supported
ECMA-262 subset, or a ``$ref`` that does not resolve inside the registry.
The validator implements draft 2020-12 exactly for the keywords the catalogue
uses: type, $ref (with JSON-pointer fragments and $defs), properties,
required, additionalProperties, const, enum, items, prefixItems, minItems,
maxItems, contains, minContains, maxContains, uniqueItems, minLength,
pattern, minimum, maximum, anyOf, allOf, oneOf, not, if/then/else and format.
A boolean is never an integer or a number. ``pattern`` uses ECMA-262
semantics: ``$`` matches only at the end, ``.`` excludes line terminators and
``\\s``, ``\\d`` and ``\\w`` keep their ECMA-262 classes.

Formats assert: ``date`` and ``date-time`` follow RFC 3339 (calendar days,
hours 00-23, a leap second only at 23:59:60 UTC) and ``uuid`` the RFC 4122
string form. Draft 2020-12 makes format an annotation by default. Asserting
changes no expectation of the catalogue: its field_schema documents reach
6592 date-time and 24 uuid checks and no date check, every value is valid,
and all 124 cases give the same outcome in both readings. So the stricter
reading is kept; ``format_assertion=False`` gives the annotation-only one.

Methods: ``first_error(instance, reference) -> ValidationError | None``,
``is_valid(instance, reference)``, ``errors(instance, reference)`` (an
iterator), ``resolve(reference)`` (the schema node), and ``check_schema``,
``inline_first_error`` for a schema held outside the registry (an
observation's ``value_schema``). A reference is an absolute schema URI or a
catalogue filename, each with an optional ``#/json/pointer`` fragment.

Bundle
------
``Bundle(catalogue_path, format_assertion=True)`` raises ``BundleError`` when
catalogue.json cannot be parsed, a schema member fails its digest, a schema
or registry is malformed, or catalogue.json fails its schema. A digest
failure of a case or source file does not stop the bundle: it is listed in
``digest_failures`` (``DigestFailure(listing, member, bound, actual,
problem)``), that member is never parsed, and each case that binds it fails.
Members resolve relative to the catalogue directory; an absolute name, a
backslash, a NUL, an empty, ``.`` or ``..`` segment, or a path that leaves
the directory raises ``MemberError``.

Attributes: ``cases`` (``CaseRow(case_id, components, operation, member,
digest, expected)`` in catalogue order), ``schemas`` (the registry),
``rules`` (``OperationRules`` per operation from observations/components.json),
``observations`` (``ObservationSpec`` per registered name from the
observations/*.json registries) and ``fixtures`` (the ``FixtureResolver``,
built on first use). Methods: ``case(case_id)``, ``load_case(row) ->
LoadedCase``, ``bound_bytes(member)`` (bytes of a catalogue-bound member,
digest checked again), ``read_member(member, digest)`` (bytes whose digest
must equal ``digest``, else ``DigestMismatch``) and ``parse_bound(member)``.

Case inputs
-----------
A handler receives ``CaseInputs``: ``operation``, ``components`` and
``documents`` in wrapper order, ``schemas``, ``document(document_id)``,
``with_role(role)``, ``resolve_evidence(reference, referrer=None,
artifact_prefix=None)`` and ``read_bound(member, digest)``. A ``Document`` has
``document_id``, ``role``, ``schema_uri``, ``raw`` (the verified bytes),
``json()`` (the strict-parsed value, or the ``JSONDefect`` raised again) and
``defect`` (the defect or None). Parsed values are shared between components:
a handler never mutates them.

``held-credentials`` is a reserved document ID and must use ``proof_input``.
``Bundle.load_case`` checks that role before withholding answer documents.
The index handler reads only that document as a synthetic credential declaration.
Its absence declares no credentials.
Other inputs and the process environment never supply declarations.

``schema_checks()`` validates every descriptor that names a schema URI, in
wrapper order and whatever its role, the withheld ``expected_receipt``
documents included, and returns one ``SchemaCheck(document_id, role,
schema_uri, valid)`` each; a strict-parse defect is ``valid=False``. It reports
validity only, never a value, so a semantic handler learns nothing of an
answer document from it. field_schema decides on these checks alone.

Fixture resolution
------------------
``FixtureResolver`` maps virtual EvidenceRefs of fixture-resolution.json to
retained bytes, only inside this isolated executor (README "Evidence
references in derived fixtures"). ``resolve(reference, referrer=None,
artifact_prefix=None)`` validates the EvidenceRef against common.schema.json,
recomputes its digest as the RFC 8785 digest of its ordered ``files``, and
returns one ``ResolvedFile(artifact, version, digest, raw)`` per file, in
order. ``resolve_file(artifact, version, digest, referrer=None)`` resolves one
file. Each raises ``ResolutionError`` whose ``code`` is ``evidence_ref_shape``,
``evidence_ref_digest``, ``conflicting_identity``, ``unknown_reference``,
``file_digest``, ``self_reference`` (a file is the referring document itself
or has its digest) or ``member``. Selectors inside a resolved file (JSON
pointers, lines, archive members) follow the appendix that defines them.

Results
-------
``Result(outcome, reasons=(), item_states=(), observations=None,
receipt=None)``. ``reasons`` takes ``Reason(code, item_id)`` values, pairs or
``{"code","item_id"}`` objects and is normalized by ``normalize_reasons``:
sorted by code bytes, then a null item first, then item bytes, with exact
duplicates dropped. ``item_states`` keeps the order the operation's
projection defines. ``observations`` maps each computed name to its JSON
value; a handler computes every registered observation whose prerequisites
hold, not only the listed ones. ``receipt`` is the computed private receipt of
a receipt operation. Before comparison the kernel checks the result: it must
validate as an ``expected`` object of conformance-case.schema.json, each
observation must be registered for the operation and match its
``value_schema``, a reject has no item state, and an operation whose
components.json projection is ``empty`` returns none.

Comparison
----------
``compare(result, expected, mandatory_observations=()) -> list[str]`` returns
one line per difference; an empty list is a match. It first checks the case
itself: ``expected.observations`` sorted by name bytes with unique names,
``expected.reasons`` in normalized order, and every mandatory observation of
components.json listed in a non-reject case. With a result, it compares the
outcome, the reasons as a whole list (never by containment), the item states
and each listed observation; a listed name that was not computed is a
difference, never a default. ``result=None`` checks the case only.

A case of a private receipt operation (``RECEIPT_OPERATIONS``:
sole_health_receipt and check_proof_receipt) binds exactly one
``expected_receipt`` document and compares the computed ``receipt`` with it in
the comparison phase: by the function an operation module registers with
``register_receipt_comparison(operation, function)``, where
``function(computed, expected) -> list[str]``, or else by exact JSON equality.
In every other operation an ``expected_receipt`` document is still withheld
from handlers and compared with nothing; field_schema validates it like any
other schema-bound document (``schema_checks()``).

Operation registry and dispatch
-------------------------------
Each operation module is one file of this package and registers its handlers
when it is imported; ``load_operation_modules()`` imports every module of the
package. An operation can have several handlers, one per input variant::

    @kernel.register("population_binding", "opening", selector=is_opening)
    def opening(inputs, component): ...

``selector(inputs) -> bool`` reads the case inputs only: document roles,
document IDs and schema URIs (including the $defs target of an
operation_input), never an expected value, a description, a case ID or a
member path. A handler without a selector selects every case of its
operation, so it must be the operation's only handler. ``run_case`` runs every
selector of the case's operation: exactly one match runs; no match gives
``NOT_IMPLEMENTED`` naming the operation (a failure for the exit status);
more than one fails the case naming every matching handler. The handler runs
once per listed component, as ``handler(inputs, component)``; the results of
all components must be equal.

``run_case(bundle, row, registry=REGISTRY) -> CaseRun(case_id, operation,
status, detail)`` with status ``PASS``, ``FAIL`` or ``NOT_IMPLEMENTED``.

Self-tests
----------
``@self_test(name)`` registers a function that raises on failure;
``run_self_tests()`` returns ``[(name, error or None)]`` in registration
order. The kernel registers its own vectors below; an operation module
registers vectors of its slice the same way.
"""

import dataclasses
import decimal
import hashlib
import importlib
import json
import math
import os
import pkgutil
import re
import stat
import struct
import sys
from typing import NamedTuple
from urllib.parse import unquote, urldefrag, urljoin, urlsplit


OPERATIONS = (
    "field_schema",
    "demand_shape",
    "population_binding",
    "invocation_multiset",
    "private_selector_assignment",
    "report_history",
    "not_released_evidence",
    "canonical_connections",
    "family_arithmetic",
    "weekly_completion",
    "operational_derivation",
    "journal_progress",
    "sole_health_receipt",
    "check_proof_receipt",
)
COMPONENTS = ("producer", "pod", "replay", "runtime")
OUTCOMES = ("accept", "reject", "incomplete", "fail", "unserved", "terminal_unknown")
ANSWER_ROLES = ("expected_receipt",)
RECEIPT_OPERATIONS = ("sole_health_receipt", "check_proof_receipt")

SCHEMA_BASE = "https://schemas.example.invalid/legion/api42/integration/v1/"
DRAFT_2020_12 = "https://json-schema.org/draft/2020-12/schema"
CATALOGUE_SCHEMA_ID = SCHEMA_BASE + "conformance-catalogue.schema.json"
CASE_SCHEMA_ID = SCHEMA_BASE + "conformance-case.schema.json"
EXPECTED_SCHEMA = CASE_SCHEMA_ID + "#/properties/expected"
OBSERVATION_NAMES_SCHEMA = EXPECTED_SCHEMA + "/properties/observations/items/properties/name"
OPERATION_SCHEMA = CASE_SCHEMA_ID + "#/properties/operation"
FIXTURE_SCHEMA_ID = SCHEMA_BASE + "fixture-resolution.schema.json"
EVIDENCE_REF_SCHEMA = SCHEMA_BASE + "common.schema.json#/$defs/EvidenceRef"
COMPONENTS_MEMBER = "observations/components.json"
OBSERVATIONS_PREFIX = "observations/"
FIXTURE_MEMBER = "fixture-resolution.json"


# Strict JSON ----------------------------------------------------------------

class JSONDefect(ValueError):
    """A byte string that is not strict JSON; ``kind`` classifies it."""

    KINDS = ("invalid_utf8", "syntax", "duplicate_key", "non_finite_number", "limit")

    def __init__(self, kind, detail):
        super().__init__(f"{kind}: {detail}")
        self.kind = kind
        self.detail = detail


def _object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise JSONDefect("duplicate_key", key)
        result[key] = value
    return result


def _constant(token):
    raise JSONDefect("non_finite_number", token)


def _integer(token):
    try:
        return int(token)
    except ValueError as exc:
        raise JSONDefect("limit", f"integer literal of {len(token)} characters") from exc


def _fractional(token):
    try:
        return decimal.Decimal(token)
    except decimal.InvalidOperation as exc:
        raise JSONDefect("limit", "number exponent beyond Decimal's range") from exc


def strict_loads(data):
    """Parse UTF-8 JSON bytes, refusing every defect the README names."""
    if not isinstance(data, (bytes, bytearray)):
        raise TypeError("strict_loads parses bytes")
    try:
        text = bytes(data).decode("utf-8")
    except UnicodeDecodeError as exc:
        raise JSONDefect("invalid_utf8", f"byte {exc.start}: {exc.reason}") from exc
    try:
        return json.loads(text, object_pairs_hook=_object, parse_constant=_constant,
                          parse_int=_integer, parse_float=_fractional)
    except JSONDefect:
        raise
    except json.JSONDecodeError as exc:
        raise JSONDefect("syntax", f"{exc.msg} at line {exc.lineno} column {exc.colno}") from exc
    except RecursionError as exc:
        raise JSONDefect("limit", "nesting deeper than the parser's recursion limit") from exc


# RFC 8785 ---------------------------------------------------------------------

class CanonicalizationError(ValueError):
    """A value that has no RFC 8785 form."""


_SURROGATE = re.compile("[\ud800-\udfff]")
_STRING_ESCAPE = re.compile('[\x00-\x1f"\\\\]')
_SHORT_ESCAPES = {'"': '\\"', "\\": "\\\\", "\b": "\\b", "\f": "\\f", "\n": "\\n", "\r": "\\r", "\t": "\\t"}


def _escape(match):
    char = match.group()
    return _SHORT_ESCAPES.get(char) or "\\u%04x" % ord(char)


def _canonical_string(value):
    if _SURROGATE.search(value):
        raise CanonicalizationError("a lone surrogate has no RFC 8785 form")
    return '"' + _STRING_ESCAPE.sub(_escape, value) + '"'


_SHORTEST_REPR = sys.float_repr_style == "short"


def _canonical_number(value):
    """ECMA-262 Number::toString of value rounded to binary64 (RFC 8785, section 3.2.2.3)."""
    if isinstance(value, decimal.Decimal) and not value.is_finite():
        raise CanonicalizationError(f"{value} has no RFC 8785 form")
    try:
        number = float(value)  # Correctly rounded; a Decimal beyond the range becomes an infinity.
    except OverflowError as exc:
        raise CanonicalizationError(f"an integer of {value.bit_length()} bits is beyond binary64's range") from exc
    if not math.isfinite(number):
        raise CanonicalizationError(f"{value!r} is not a finite binary64 number; RFC 8785 has no form for it")
    if number == 0:
        return "0"
    if not _SHORTEST_REPR:
        raise CanonicalizationError("this Python's float repr is not the shortest round trip")
    # repr writes the shortest digits that round-trip, the nearest of them with
    # ties to even: ECMA-262's k and s, with its Note 2.
    _, digits, exponent = decimal.Decimal(repr(abs(number))).as_tuple()
    point = exponent + len(digits)  # ECMA-262's n: the value is 0.<digits> * 10**point.
    digits = "".join(map(str, digits)).rstrip("0")
    if len(digits) <= point <= 21:
        text = digits + "0" * (point - len(digits))
    elif 0 < point <= 21:
        text = digits[:point] + "." + digits[point:]
    elif -6 < point <= 0:
        text = "0." + "0" * -point + digits
    else:
        power = point - 1
        fraction = "." + digits[1:] if len(digits) > 1 else ""
        text = f"{digits[0]}{fraction}e{'+' if power > 0 else '-'}{abs(power)}"
    return "-" + text if number < 0 else text


def _canonical(value, out):
    if value is None:
        out.append("null")
    elif value is True:
        out.append("true")
    elif value is False:
        out.append("false")
    elif isinstance(value, (int, float, decimal.Decimal)):
        out.append(_canonical_number(value))
    elif isinstance(value, str):
        out.append(_canonical_string(value))
    elif isinstance(value, (list, tuple)):
        out.append("[")
        for index, item in enumerate(value):
            if index:
                out.append(",")
            _canonical(item, out)
        out.append("]")
    elif isinstance(value, dict):
        for key in value:
            if not isinstance(key, str):
                raise CanonicalizationError(f"object key {key!r} is not a string")
            if _SURROGATE.search(key):
                raise CanonicalizationError("a lone surrogate has no RFC 8785 form")
        out.append("{")
        for index, key in enumerate(sorted(value, key=lambda name: name.encode("utf-16-be"))):
            if index:
                out.append(",")
            out.append(_canonical_string(key))
            out.append(":")
            _canonical(value[key], out)
        out.append("}")
    else:
        raise CanonicalizationError(f"{type(value).__name__} is not a JSON value")


def canonical_json(value):
    """RFC 8785 bytes of a JSON value; each number is rounded to binary64."""
    out = []
    _canonical(value, out)
    return "".join(out).encode("utf-8")


def sha256_digest(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def canonical_digest(value):
    return sha256_digest(canonical_json(value))


# JSON values --------------------------------------------------------------------

def _is_number(value):
    if isinstance(value, decimal.Decimal):
        return value.is_finite()
    if isinstance(value, float):
        return math.isfinite(value)
    return isinstance(value, int) and not isinstance(value, bool)


def _is_integer(value):
    if isinstance(value, bool):
        return False
    if isinstance(value, int):
        return True
    if isinstance(value, decimal.Decimal):
        return value.is_finite() and value == value.to_integral_value()
    if isinstance(value, float):
        return value.is_integer()
    return False


def json_equal(left, right):
    """JSON equality: booleans are not numbers; numbers compare by value."""
    if isinstance(left, bool) or isinstance(right, bool):
        return isinstance(left, bool) and isinstance(right, bool) and left == right
    if left is None or right is None:
        return left is None and right is None
    if _is_number(left) or _is_number(right):
        return _is_number(left) and _is_number(right) and left == right
    if isinstance(left, str) or isinstance(right, str):
        return isinstance(left, str) and isinstance(right, str) and left == right
    if isinstance(left, (list, tuple)) and isinstance(right, (list, tuple)):
        return len(left) == len(right) and all(json_equal(a, b) for a, b in zip(left, right))
    if isinstance(left, dict) and isinstance(right, dict):
        return left.keys() == right.keys() and all(json_equal(left[key], right[key]) for key in left)
    return False


def _json_type(value):
    if value is None:
        return "null"
    if isinstance(value, bool):
        return "boolean"
    if _is_number(value):
        return "integer" if _is_integer(value) else "number"
    if isinstance(value, str):
        return "string"
    if isinstance(value, (list, tuple)):
        return "array"
    if isinstance(value, dict):
        return "object"
    return type(value).__name__


def _has_type(value, name):
    if name == "null":
        return value is None
    if name == "boolean":
        return isinstance(value, bool)
    if name == "integer":
        return _is_integer(value)
    if name == "number":
        return _is_number(value)
    if name == "string":
        return isinstance(value, str)
    if name == "array":
        return isinstance(value, list)
    if name == "object":
        return isinstance(value, dict)
    return False


def _show(value, limit=400):
    text = json.dumps(value, ensure_ascii=False, separators=(",", ":"), default=str)
    return text if len(text) <= limit else text[:limit] + "..."


class PointerError(ValueError):
    """A JSON pointer that is malformed or names no value."""


_POINTER_TOKEN = re.compile(r"(?:[^~]|~[01])*")
_ARRAY_INDEX = re.compile(r"0|[1-9][0-9]*")


def _pointer_token(name):
    return str(name).replace("~", "~0").replace("/", "~1")


def resolve_pointer(value, pointer):
    """Resolve an RFC 6901 pointer without coercion."""
    if pointer == "":
        return value
    if not pointer.startswith("/"):
        raise PointerError(f"pointer {pointer!r} does not start with '/'")
    for token in pointer[1:].split("/"):
        if not _POINTER_TOKEN.fullmatch(token):
            raise PointerError(f"pointer {pointer!r}: '~' must be followed by 0 or 1")
        token = token.replace("~1", "/").replace("~0", "~")
        if isinstance(value, dict):
            if token not in value:
                raise PointerError(f"pointer {pointer!r}: no member {token!r}")
            value = value[token]
        elif isinstance(value, list):
            if not _ARRAY_INDEX.fullmatch(token) or int(token) >= len(value):
                raise PointerError(f"pointer {pointer!r}: {token!r} is not an index of an array of {len(value)}")
            value = value[int(token)]
        else:
            raise PointerError(f"pointer {pointer!r}: {token!r} descends into a {_json_type(value)}")
    return value


# ECMA-262 patterns and formats ----------------------------------------------------

_ECMA_SPACE = r"\t\n\x0b\x0c\r \xa0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"
_CLASS_ESCAPES = {"d": "0-9", "w": "A-Za-z0-9_", "s": _ECMA_SPACE}
_ECMA_DOT = r"[^\n\r\u2028\u2029]"


def ecma_regex(pattern):
    """Compile an ECMA-262 pattern (the subset the catalogue uses) for re.search."""
    out, index, in_class = [], 0, False
    while index < len(pattern):
        char = pattern[index]
        if char == "\\":
            if index + 1 >= len(pattern):
                raise SchemaError(f"pattern {pattern!r} ends with a backslash")
            escaped = pattern[index + 1]
            if escaped in "dws":
                body = _CLASS_ESCAPES[escaped]
                out.append(body if in_class else "[" + body + "]")
            elif escaped in "DWS":
                if in_class:
                    raise SchemaError(f"pattern {pattern!r}: \\{escaped} inside a class is not supported")
                out.append("[^" + _CLASS_ESCAPES[escaped.lower()] + "]")
            elif escaped in "pPckbBu" and not (escaped == "b" and in_class) and not (
                    escaped == "u" and re.fullmatch(r"[0-9A-Fa-f]{4}", pattern[index + 2:index + 6])):
                raise SchemaError(f"pattern {pattern!r}: escape \\{escaped} is not supported")
            else:
                out.append(pattern[index:index + 2])
            index += 2
            continue
        if in_class:
            if char == "]":
                in_class = False
            out.append(char)
        elif char == "[":
            if pattern.startswith(("[]", "[^]"), index):
                raise SchemaError(f"pattern {pattern!r}: an empty class is not supported")
            in_class = True
            out.append(char)
            if pattern.startswith("[^", index):
                out.append("^")
                index += 1
        elif char == ".":
            out.append(_ECMA_DOT)
        elif char == "$":
            out.append(r"\Z")
        elif char == "(" and pattern.startswith("(?<", index) and not pattern.startswith(("(?<=", "(?<!"), index):
            raise SchemaError(f"pattern {pattern!r}: a named group is not supported")
        else:
            out.append(char)
        index += 1
    if in_class:
        raise SchemaError(f"pattern {pattern!r} has an unclosed class")
    try:
        return re.compile("".join(out))
    except re.error as exc:
        raise SchemaError(f"pattern {pattern!r}: {exc}") from exc


_FULL_DATE = re.compile(r"([0-9]{4})-([0-9]{2})-([0-9]{2})")
_DATE_TIME = re.compile(
    r"([0-9]{4})-([0-9]{2})-([0-9]{2})[Tt]([0-9]{2}):([0-9]{2}):([0-9]{2})(?:\.[0-9]+)?"
    r"(?:[Zz]|([+-])([0-9]{2}):([0-9]{2}))")
_UUID = re.compile(r"[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}")


def _valid_day(year, month, day):
    if not 1 <= month <= 12:
        return False
    leap = year % 4 == 0 and (year % 100 != 0 or year % 400 == 0)
    days = (31, 29 if leap else 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31)[month - 1]
    return 1 <= day <= days


def is_rfc3339_date(value):
    match = _FULL_DATE.fullmatch(value)
    return bool(match) and _valid_day(*(int(part) for part in match.groups()))


def is_rfc3339_date_time(value):
    match = _DATE_TIME.fullmatch(value)
    if not match:
        return False
    year, month, day, hour, minute, second = (int(part) for part in match.groups()[:6])
    sign, offset_hour, offset_minute = match.group(7), match.group(8), match.group(9)
    offset = 0
    if sign is not None:
        if int(offset_hour) > 23 or int(offset_minute) > 59:
            return False
        offset = (int(offset_hour) * 60 + int(offset_minute)) * (1 if sign == "+" else -1)
    if not _valid_day(year, month, day) or hour > 23 or minute > 59 or second > 60:
        return False
    # A leap second exists only at 23:59:60 UTC.
    return second < 60 or (hour * 60 + minute - offset) % 1440 == 1439


def is_uuid(value):
    return bool(_UUID.fullmatch(value))


FORMATS = {"date": is_rfc3339_date, "date-time": is_rfc3339_date_time, "uuid": is_uuid}


# Draft 2020-12 validator -------------------------------------------------------------

class SchemaError(Exception):
    """A schema this validator refuses to evaluate, or a reference outside the registry."""


@dataclasses.dataclass(frozen=True)
class ValidationError:
    pointer: str
    keyword: str
    message: str

    def __str__(self):
        return f"{self.pointer or '(root)'} ({self.keyword}): {self.message}"


_ANNOTATIONS = frozenset(("$schema", "$id", "$comment", "$defs", "title", "description"))
_SCHEMA_MAPS = frozenset(("properties", "$defs"))
_SCHEMA_VALUES = frozenset(("additionalProperties", "items", "contains", "not", "if", "then", "else"))
_SCHEMA_LISTS = frozenset(("prefixItems", "anyOf", "allOf", "oneOf"))
_COUNTS = frozenset(("minItems", "maxItems", "minContains", "maxContains", "minLength"))
_KEYWORDS = _ANNOTATIONS | _SCHEMA_MAPS | _SCHEMA_VALUES | _SCHEMA_LISTS | _COUNTS | frozenset((
    "type", "$ref", "required", "const", "enum", "uniqueItems", "pattern", "minimum", "maximum", "format",
))
_TYPES = frozenset(("null", "boolean", "integer", "number", "string", "array", "object"))


class SchemaRegistry:
    """Local draft 2020-12 schemas by $id and by filename; no network."""

    def __init__(self, documents, *, format_assertion=True):
        self.format_assertion = bool(format_assertion)
        self._documents = {}
        self._names = {}
        self._patterns = {}
        self._resolved = {}
        self._inline = {}
        for schema_id, document in documents.items():
            if not isinstance(document, dict):
                raise SchemaError(f"schema {schema_id}: a schema document is an object")
            if document.get("$id") != schema_id:
                raise SchemaError(f"schema {schema_id}: its $id is {document.get('$id')!r}")
            if document.get("$schema") != DRAFT_2020_12:
                raise SchemaError(f"schema {schema_id}: $schema is not draft 2020-12")
            if urldefrag(schema_id)[1] or not urlsplit(schema_id).scheme:
                raise SchemaError(f"schema {schema_id}: an $id is an absolute URI without a fragment")
            name = schema_id.rsplit("/", 1)[-1]
            if name in self._names:
                raise SchemaError(f"schema {schema_id}: filename {name} is already registered")
            self._documents[schema_id] = document
            self._names[name] = schema_id
        for schema_id, document in self._documents.items():
            self._check(document, schema_id, schema_id + "#", root=True)

    # Loading and references.

    def _check(self, schema, base, where, root=False):
        if isinstance(schema, bool):
            return
        if not isinstance(schema, dict):
            raise SchemaError(f"{where}: a schema is an object or a boolean")
        for keyword in schema:
            if keyword not in _KEYWORDS:
                raise SchemaError(f"{where}: keyword {keyword!r} is not implemented by this validator")
        if not root and ("$id" in schema or "$schema" in schema):
            raise SchemaError(f"{where}: an embedded schema resource is not supported")
        for keyword, value in schema.items():
            at = f"{where}/{_pointer_token(keyword)}"
            if keyword in _SCHEMA_MAPS:
                if not isinstance(value, dict):
                    raise SchemaError(f"{at}: expected an object of schemas")
                for name, child in value.items():
                    self._check(child, base, f"{at}/{_pointer_token(name)}")
            elif keyword in _SCHEMA_VALUES:
                self._check(value, base, at)
            elif keyword in _SCHEMA_LISTS:
                if not isinstance(value, list) or not value:
                    raise SchemaError(f"{at}: expected a non-empty array of schemas")
                for index, child in enumerate(value):
                    self._check(child, base, f"{at}/{index}")
            elif keyword in _COUNTS:
                if not isinstance(value, int) or isinstance(value, bool) or value < 0:
                    raise SchemaError(f"{at}: expected a non-negative integer")
            elif keyword == "type":
                names = [value] if isinstance(value, str) else value
                if not isinstance(names, list) or not names or len(set(names)) != len(names) or any(
                        name not in _TYPES for name in names):
                    raise SchemaError(f"{at}: unknown type {value!r}")
            elif keyword == "$ref":
                if not isinstance(value, str):
                    raise SchemaError(f"{at}: $ref is a string")
                self._resolve(value, base)
            elif keyword == "required":
                if not isinstance(value, list) or any(not isinstance(name, str) for name in value):
                    raise SchemaError(f"{at}: expected an array of strings")
            elif keyword == "enum":
                if not isinstance(value, list):
                    raise SchemaError(f"{at}: expected an array")
            elif keyword == "uniqueItems":
                if not isinstance(value, bool):
                    raise SchemaError(f"{at}: expected a boolean")
            elif keyword == "pattern":
                if not isinstance(value, str):
                    raise SchemaError(f"{at}: expected a string")
                self._pattern(value)
            elif keyword in ("minimum", "maximum"):
                if not _is_number(value):
                    raise SchemaError(f"{at}: expected a number")
            elif keyword == "format":
                if value not in FORMATS:
                    raise SchemaError(f"{at}: format {value!r} is not implemented by this validator")

    def _pattern(self, pattern):
        compiled = self._patterns.get(pattern)
        if compiled is None:
            compiled = self._patterns[pattern] = ecma_regex(pattern)
        return compiled

    def _resolve(self, reference, base):
        key = (reference, base)
        found = self._resolved.get(key)
        if found is not None:
            return found
        target = urljoin(base, reference) if base else reference
        document_uri, fragment = urldefrag(target)
        if base is None and not urlsplit(document_uri).scheme:
            schema_id = self._names.get(document_uri)
        else:
            schema_id = document_uri if document_uri in self._documents else None
        if schema_id is None:
            raise SchemaError(f"reference {reference!r}: schema {document_uri!r} is not in this catalogue")
        node = self._documents[schema_id]
        if fragment:
            if not fragment.startswith("/"):
                raise SchemaError(f"reference {reference!r}: only JSON-pointer fragments are supported")
            try:
                node = resolve_pointer(node, unquote(fragment))
            except PointerError as exc:
                raise SchemaError(f"reference {reference!r}: {exc}") from exc
        if not isinstance(node, (dict, bool)):
            raise SchemaError(f"reference {reference!r} does not name a schema")
        found = self._resolved[key] = (node, schema_id)
        return found

    def resolve(self, reference):
        """Return the schema node that a URI or filename reference names."""
        return self._resolve(reference, None)[0]

    def check_schema(self, schema, base):
        """Check a schema held outside the registry; its $ref values resolve against base."""
        self._check(schema, base, "(inline)")

    # Validation.

    def errors(self, instance, reference):
        schema, base = self._resolve(reference, None)
        return self._errors(instance, schema, base, "")

    def first_error(self, instance, reference):
        return next(self.errors(instance, reference), None)

    def is_valid(self, instance, reference):
        return self.first_error(instance, reference) is None

    def inline_first_error(self, instance, schema, base):
        held = self._inline.get(id(schema))
        if held is not schema:
            self.check_schema(schema, base)
            self._inline[id(schema)] = schema
        return next(self._errors(instance, schema, base, ""), None)

    def _valid(self, instance, schema, base):
        return next(self._errors(instance, schema, base, ""), None) is None

    def _errors(self, instance, schema, base, path):
        if schema is True:
            return
        if schema is False:
            yield ValidationError(path, "false", "the schema false accepts no value")
            return
        if "$ref" in schema:
            target, target_base = self._resolve(schema["$ref"], base)
            yield from self._errors(instance, target, target_base, path)
        if "type" in schema:
            names = schema["type"]
            names = [names] if isinstance(names, str) else names
            if not any(_has_type(instance, name) for name in names):
                yield ValidationError(path, "type", f"expected {'/'.join(names)}, found {_json_type(instance)}")
        if "const" in schema and not json_equal(instance, schema["const"]):
            yield ValidationError(path, "const", f"expected {_show(schema['const'], 120)}")
        if "enum" in schema and not any(json_equal(instance, option) for option in schema["enum"]):
            yield ValidationError(path, "enum", f"{_show(instance, 120)} is not one of {_show(schema['enum'], 200)}")
        if "allOf" in schema:
            for child in schema["allOf"]:
                yield from self._errors(instance, child, base, path)
        if "anyOf" in schema and not any(self._valid(instance, child, base) for child in schema["anyOf"]):
            yield ValidationError(path, "anyOf", "no alternative matches")
        if "oneOf" in schema:
            matches = sum(1 for child in schema["oneOf"] if self._valid(instance, child, base))
            if matches != 1:
                yield ValidationError(path, "oneOf", f"{matches} alternatives match, not exactly one")
        if "not" in schema and self._valid(instance, schema["not"], base):
            yield ValidationError(path, "not", "the negated schema matches")
        if "if" in schema:
            if self._valid(instance, schema["if"], base):
                if "then" in schema:
                    yield from self._errors(instance, schema["then"], base, path)
            elif "else" in schema:
                yield from self._errors(instance, schema["else"], base, path)
        if isinstance(instance, dict):
            yield from self._object_errors(instance, schema, base, path)
        elif isinstance(instance, list):
            yield from self._array_errors(instance, schema, base, path)
        elif isinstance(instance, str):
            yield from self._string_errors(instance, schema, path)
        elif _is_number(instance):
            if "minimum" in schema and instance < schema["minimum"]:
                yield ValidationError(path, "minimum", f"{instance} is below {schema['minimum']}")
            if "maximum" in schema and instance > schema["maximum"]:
                yield ValidationError(path, "maximum", f"{instance} is above {schema['maximum']}")

    def _object_errors(self, instance, schema, base, path):
        for name in schema.get("required", ()):
            if name not in instance:
                yield ValidationError(path, "required", f"member {name!r} is missing")
        properties = schema.get("properties", {})
        for name, child in properties.items():
            if name in instance:
                yield from self._errors(instance[name], child, base, f"{path}/{_pointer_token(name)}")
        additional = schema.get("additionalProperties")
        if additional is not None:
            for name, value in instance.items():
                if name in properties:
                    continue
                if additional is False:
                    yield ValidationError(path, "additionalProperties", f"member {name!r} is not allowed")
                else:
                    yield from self._errors(value, additional, base, f"{path}/{_pointer_token(name)}")

    def _array_errors(self, instance, schema, base, path):
        prefix = schema.get("prefixItems", ())
        for index, child in enumerate(prefix[:len(instance)]):
            yield from self._errors(instance[index], child, base, f"{path}/{index}")
        if "items" in schema:
            for index in range(len(prefix), len(instance)):
                yield from self._errors(instance[index], schema["items"], base, f"{path}/{index}")
        if "minItems" in schema and len(instance) < schema["minItems"]:
            yield ValidationError(path, "minItems", f"{len(instance)} items, fewer than {schema['minItems']}")
        if "maxItems" in schema and len(instance) > schema["maxItems"]:
            yield ValidationError(path, "maxItems", f"{len(instance)} items, more than {schema['maxItems']}")
        if schema.get("uniqueItems") is True:
            for later in range(1, len(instance)):
                if any(json_equal(instance[earlier], instance[later]) for earlier in range(later)):
                    yield ValidationError(f"{path}/{later}", "uniqueItems", "repeats an earlier item")
                    break
        if "contains" in schema:
            count = sum(1 for item in instance if self._valid(item, schema["contains"], base))
            least = schema.get("minContains", 1)
            if count < least:
                yield ValidationError(path, "contains", f"{count} items match, fewer than {least}")
            if "maxContains" in schema and count > schema["maxContains"]:
                yield ValidationError(path, "maxContains", f"{count} items match, more than {schema['maxContains']}")

    def _string_errors(self, instance, schema, path):
        if "minLength" in schema and len(instance) < schema["minLength"]:
            yield ValidationError(path, "minLength", f"{len(instance)} characters, fewer than {schema['minLength']}")
        if "pattern" in schema and not self._pattern(schema["pattern"]).search(instance):
            yield ValidationError(path, "pattern", f"{_show(instance, 120)} does not match {schema['pattern']!r}")
        if self.format_assertion and "format" in schema and not FORMATS[schema["format"]](instance):
            yield ValidationError(path, "format", f"{_show(instance, 120)} is not a valid {schema['format']}")


# Results and comparison ---------------------------------------------------------

class Reason(NamedTuple):
    code: str
    item_id: object = None


def _reason(value):
    if isinstance(value, dict):
        if set(value) != {"code", "item_id"}:
            raise ValueError(f"a reason object has exactly code and item_id: {value!r}")
        value = Reason(value["code"], value["item_id"])
    elif not isinstance(value, Reason):
        value = Reason(*value)
    if not isinstance(value.code, str) or not (value.item_id is None or isinstance(value.item_id, str)):
        raise ValueError(f"a reason is a string code and a string or null item: {value!r}")
    return value


def _reason_key(reason):
    return (reason.code.encode("utf-8"), reason.item_id is not None, (reason.item_id or "").encode("utf-8"))


def normalize_reasons(reasons):
    """Sort by code bytes, then a null item first, then item bytes; drop exact duplicates."""
    return tuple(sorted({_reason(reason) for reason in reasons}, key=_reason_key))


class Result:
    """What one execution of an operation computes."""

    __slots__ = ("outcome", "reasons", "item_states", "observations", "receipt")

    def __init__(self, outcome, reasons=(), item_states=(), observations=None, receipt=None):
        if outcome not in OUTCOMES:
            raise ValueError(f"outcome {outcome!r} is not one of {', '.join(OUTCOMES)}")
        self.outcome = outcome
        self.reasons = normalize_reasons(reasons)
        self.item_states = tuple(dict(row) for row in item_states)
        computed = {}
        pairs = () if observations is None else (
            observations.items() if isinstance(observations, dict) else observations)
        for name, value in pairs:
            if name in computed:
                raise ValueError(f"observation {name!r} is computed twice")
            computed[name] = value
        self.observations = computed
        self.receipt = receipt

    def to_expected_form(self):
        return {
            "outcome": self.outcome,
            "reasons": [{"code": reason.code, "item_id": reason.item_id} for reason in self.reasons],
            "item_states": [dict(row) for row in self.item_states],
            "observations": [{"name": name, "value": self.observations[name]}
                             for name in sorted(self.observations, key=lambda name: name.encode("utf-8"))],
        }

    def same_as(self, other):
        return json_equal(self.to_expected_form(), other.to_expected_form()) and json_equal(
            self.receipt, other.receipt)

    def __repr__(self):
        return f"Result({_show(self.to_expected_form(), 300)})"


def compare(result, expected, mandatory_observations=()):
    """Compare a computed result with an expected object; return the differences."""
    differences = []
    listed = [row["name"] for row in expected["observations"]]
    if listed != sorted(set(listed), key=lambda name: name.encode("utf-8")):
        differences.append("invalid case: expected.observations is not sorted by name bytes with unique names")
    if expected["outcome"] != "reject":
        for name in mandatory_observations:
            if name not in listed:
                differences.append(f"invalid case: a non-reject case must list mandatory observation {name}")
    stated = [_reason(row) for row in expected["reasons"]]
    if tuple(stated) != normalize_reasons(stated):
        differences.append("invalid case: expected.reasons is not sorted by code bytes, null item first, "
                           "then item bytes, without duplicates")
    if result is None:
        return differences
    computed = result.to_expected_form()
    if computed["outcome"] != expected["outcome"]:
        differences.append(f"outcome: expected {expected['outcome']}, computed {computed['outcome']}")
    if not json_equal(computed["reasons"], expected["reasons"]):
        differences.append(f"reasons: expected {_show(expected['reasons'])}, computed {_show(computed['reasons'])}")
    if not json_equal(computed["item_states"], expected["item_states"]):
        differences.append(f"item_states: expected {_show(expected['item_states'])}, "
                           f"computed {_show(computed['item_states'])}")
    for row in expected["observations"]:
        name = row["name"]
        if name not in result.observations:
            differences.append(f"observation {name}: listed in expected but not computed")
        elif not json_equal(result.observations[name], row["value"]):
            differences.append(f"observation {name}: expected {_show(row['value'])}, "
                               f"computed {_show(result.observations[name])}")
    return differences


# Bundle, members and cases ----------------------------------------------------------

class BundleError(Exception):
    """The catalogue bundle cannot be used at all."""


class MemberError(ValueError):
    """A member name that is unsafe, missing or not a regular file."""


class DigestMismatch(ValueError):
    def __init__(self, member, bound, actual):
        super().__init__(f"{member}: digest mismatch: bound {bound}, bytes hash {actual}")
        self.member = member
        self.bound = bound
        self.actual = actual


class CaseError(Exception):
    """A case that cannot be executed; the message names the case."""

    def __init__(self, case_id, message):
        super().__init__(f"case {case_id}: {message}")
        self.case_id = case_id


def check_member_name(name):
    """Refuse an absolute or traversing member name; members are relative POSIX paths."""
    if not isinstance(name, str) or not name:
        raise MemberError("a member name is a non-empty string")
    if name.startswith("/") or "\\" in name or "\x00" in name:
        raise MemberError(f"member {name!r}: absolute, backslash or NUL")
    if any(segment in ("", ".", "..") for segment in name.split("/")):
        raise MemberError(f"member {name!r}: empty, '.' or '..' segment")


@dataclasses.dataclass(frozen=True)
class DigestFailure:
    listing: str
    member: str
    bound: str
    actual: object
    problem: object = None

    def __str__(self):
        if self.problem:
            return f"{self.listing} member {self.member}: digest unverifiable: {self.problem}"
        return f"{self.listing} member {self.member}: digest mismatch: catalogue binds {self.bound}, bytes hash {self.actual}"


@dataclasses.dataclass(frozen=True)
class CaseRow:
    case_id: str
    components: tuple
    operation: str
    member: str
    digest: str
    expected: dict


@dataclasses.dataclass(frozen=True)
class ObservationSpec:
    name: str
    value_schema: object
    operations: tuple
    unit: str
    registry: str


@dataclasses.dataclass(frozen=True)
class OperationRules:
    """One operation's row of observations/components.json."""

    operation: str
    rule: str
    components: tuple
    by_schema: dict
    item_states: str
    mandatory_observations: tuple

    def component_problems(self, components, schema_uris):
        problems = []
        if list(components) != sorted(components, key=COMPONENTS.index):
            problems.append(f"components {list(components)} are not in the order {', '.join(COMPONENTS)}")
        if self.rule == "exact" and tuple(components) != self.components:
            problems.append(f"{self.operation} requires exactly the components {list(self.components)}")
        elif self.rule == "subset":
            extra = [name for name in components if name not in self.components]
            if extra:
                problems.append(f"{self.operation} does not assign components {extra}")
        elif self.rule == "subset_by_schema":
            for uri in schema_uris:
                name = urldefrag(uri)[0].rsplit("/", 1)[-1]
                allowed = self.by_schema.get(name)
                if allowed is None:
                    problems.append(f"{self.operation} assigns no component to schema {name}")
                    continue
                extra = [component for component in components if component not in allowed]
                if extra:
                    problems.append(f"{self.operation} does not assign components {extra} to schema {name}")
        return problems


class Document:
    """One verified document of a case; it parses on first use."""

    __slots__ = ("document_id", "role", "schema_uri", "raw", "_member", "_parsed", "_value", "_defect")

    def __init__(self, document_id, role, schema_uri, raw, member):
        self.document_id = document_id
        self.role = role
        self.schema_uri = schema_uri
        self.raw = raw
        self._member = member
        self._parsed = False
        self._value = None
        self._defect = None

    def _parse(self):
        if not self._parsed:
            try:
                self._value = strict_loads(self.raw)
            except JSONDefect as defect:
                self._defect = defect
            self._parsed = True

    def json(self):
        self._parse()
        if self._defect is not None:
            raise self._defect
        return self._value

    @property
    def defect(self):
        self._parse()
        return self._defect

    def __repr__(self):
        return f"Document({self.document_id!r}, role={self.role!r}, schema_uri={self.schema_uri!r})"


class CaseInputs:
    """Everything a handler may read: the case's inputs, never its expected answer."""

    __slots__ = ("operation", "components", "documents", "_bundle", "_schema_documents", "_schema_checks")

    def __init__(self, operation, components, documents, bundle, *, schema_documents=None):
        self.operation = operation
        self.components = tuple(components)
        self.documents = tuple(documents)
        self._bundle = bundle
        self._schema_documents = self.documents if schema_documents is None else tuple(schema_documents)
        self._schema_checks = None

    @property
    def schemas(self):
        return self._bundle.schemas

    def with_role(self, role):
        return tuple(document for document in self.documents if document.role == role)

    def document(self, document_id):
        for document in self.documents:
            if document.document_id == document_id:
                return document
        raise KeyError(document_id)

    def resolve_evidence(self, reference, *, referrer=None, artifact_prefix=None):
        return self._bundle.fixtures.resolve(reference, referrer=referrer, artifact_prefix=artifact_prefix)

    def read_bound(self, member, digest):
        return self._bundle.read_member(member, digest)

    def schema_checks(self):
        """Validity of every schema-bound descriptor, answers included; no values."""
        if self._schema_checks is None:
            checks = []
            for document in self._schema_documents:
                if document.schema_uri is None:
                    continue
                valid = document.defect is None and self.schemas.is_valid(document.json(), document.schema_uri)
                checks.append(SchemaCheck(document.document_id, document.role, document.schema_uri, valid))
            self._schema_checks = tuple(checks)
        return self._schema_checks


class SchemaCheck(NamedTuple):
    document_id: str
    role: str
    schema_uri: str
    valid: bool


@dataclasses.dataclass(frozen=True)
class LoadedCase:
    row: CaseRow
    inputs: CaseInputs
    answers: tuple


class ResolutionError(ValueError):
    def __init__(self, code, detail):
        super().__init__(f"{code}: {detail}")
        self.code = code
        self.detail = detail


class ResolvedFile(NamedTuple):
    artifact: str
    version: str
    digest: str
    raw: bytes


class FixtureResolver:
    """fixture-resolution.json: virtual EvidenceRef files to exact retained bytes."""

    def __init__(self, bundle):
        self._bundle = bundle
        document = bundle.parse_bound(FIXTURE_MEMBER)
        error = bundle.schemas.first_error(document, FIXTURE_SCHEMA_ID)
        if error is not None:
            raise BundleError(f"{FIXTURE_MEMBER} does not validate: {error}")
        entries = {}
        for entry in document["entries"]:
            key = (entry["artifact"], entry["version"])
            if key in entries:
                raise BundleError(f"{FIXTURE_MEMBER}: {key[0]} version {key[1]} is listed twice")
            try:
                check_member_name(entry["member"])
            except MemberError as exc:
                raise BundleError(f"{FIXTURE_MEMBER}: {exc}") from exc
            entries[key] = entry
        self._entries = entries

    def resolve_file(self, artifact, version, digest, *, referrer=None):
        entry = self._entries.get((artifact, version))
        if entry is None:
            raise ResolutionError("unknown_reference", f"{artifact} version {version} has no fixture entry")
        if entry["digest"] != digest:
            raise ResolutionError("file_digest", f"{artifact} version {version}: the reference binds {digest}, "
                                                 f"the fixture map binds {entry['digest']}")
        if referrer is not None and (entry["member"] == referrer._member or digest == sha256_digest(referrer.raw)):
            raise ResolutionError("self_reference", f"{artifact} version {version} is the referring document itself")
        try:
            return self._bundle.read_member(entry["member"], digest)
        except DigestMismatch as exc:
            raise ResolutionError("file_digest", str(exc)) from exc
        except MemberError as exc:
            raise ResolutionError("member", str(exc)) from exc

    def resolve(self, reference, *, referrer=None, artifact_prefix=None):
        error = self._bundle.schemas.first_error(reference, EVIDENCE_REF_SCHEMA)
        if error is not None:
            raise ResolutionError("evidence_ref_shape", str(error))
        files = reference["files"]
        if canonical_digest(files) != reference["digest"]:
            raise ResolutionError("evidence_ref_digest",
                                  f"digest {reference['digest']} is not the RFC 8785 digest of its files")
        seen = {}
        for row in files:
            key = (row["artifact"], row["version"])
            if seen.setdefault(key, row["digest"]) != row["digest"]:
                raise ResolutionError("conflicting_identity", f"{key[0]} version {key[1]} has two digests")
        resolved = []
        for row in files:
            if artifact_prefix is not None and not row["artifact"].startswith(artifact_prefix):
                raise ResolutionError("unknown_reference", f"{row['artifact']} is outside {artifact_prefix}")
            raw = self.resolve_file(row["artifact"], row["version"], row["digest"], referrer=referrer)
            resolved.append(ResolvedFile(row["artifact"], row["version"], row["digest"], raw))
        return tuple(resolved)


def _catalogue_rows(catalogue):
    if not isinstance(catalogue, dict):
        raise BundleError("catalogue.json is not an object")
    rows = []
    for listing in ("schemas", "cases", "source_files"):
        value = catalogue.get(listing)
        if not isinstance(value, list):
            raise BundleError(f"catalogue.json: {listing} is not an array")
        for index, row in enumerate(value):
            if not (isinstance(row, dict) and isinstance(row.get("member"), str)
                    and isinstance(row.get("digest"), str)):
                raise BundleError(f"catalogue.json: {listing}[{index}] has no string member and digest")
            rows.append((listing, row["member"], row["digest"]))
    return rows


class Bundle:
    """A verified catalogue bundle: catalogue.json and the members it binds."""

    def __init__(self, catalogue_path, *, format_assertion=True):
        self.catalogue_path = os.path.abspath(os.fspath(catalogue_path))
        self.root = os.path.dirname(self.catalogue_path)
        self._real_root = os.path.realpath(self.root)
        try:
            with open(self.catalogue_path, "rb") as handle:
                raw = handle.read()
        except OSError as exc:
            raise BundleError(f"cannot read {self.catalogue_path}: {exc}") from exc
        try:
            catalogue = strict_loads(raw)
        except JSONDefect as exc:
            raise BundleError(f"catalogue.json: {exc}") from exc

        # Verify every bound member's exact bytes before any member is parsed.
        hashes, failures, bound, failed = {}, [], {}, set()
        for listing, member, digest in _catalogue_rows(catalogue):
            if member not in hashes:
                try:
                    hashes[member] = (sha256_digest(self._read(member)), None)
                except MemberError as exc:
                    hashes[member] = (None, str(exc))
            actual, problem = hashes[member]
            if problem is not None or actual != digest:
                failures.append(DigestFailure(listing, member, digest, actual, problem))
                failed.add(member)
            else:
                bound[member] = digest
        self.digest_failures = tuple(failures)
        self._failed = frozenset(failed)
        self._bound = {member: digest for member, digest in bound.items() if member not in failed}
        schema_failures = [str(failure) for failure in failures if failure.listing == "schemas"]
        if schema_failures:
            raise BundleError("schema digest verification failed: " + "; ".join(schema_failures))

        documents = {}
        for row in catalogue["schemas"]:
            member = row["member"]
            if "/" in member or row.get("schema_id") != SCHEMA_BASE + member:
                raise BundleError(f"schemas member {member}: its schema_id must be {SCHEMA_BASE}{member}")
            if row["schema_id"] in documents:
                raise BundleError(f"schemas member {member} is listed twice")
            documents[row["schema_id"]] = self.parse_bound(member)
        try:
            self.schemas = SchemaRegistry(documents, format_assertion=format_assertion)
            if catalogue.get("schema_id") != CATALOGUE_SCHEMA_ID:
                raise BundleError(f"catalogue.json: schema_id is not {CATALOGUE_SCHEMA_ID}")
            error = self.schemas.first_error(catalogue, CATALOGUE_SCHEMA_ID)
            operations = self.schemas.resolve(OPERATION_SCHEMA).get("enum")
            names = self.schemas.resolve(OBSERVATION_NAMES_SCHEMA).get("enum")
        except SchemaError as exc:
            raise BundleError(f"schemas: {exc}") from exc
        if error is not None:
            raise BundleError(f"catalogue.json does not validate against its schema: {error}")
        if sorted(operations or ()) != sorted(OPERATIONS):
            raise BundleError("conformance-case.schema.json names other operations than this oracle")

        self.cases = tuple(CaseRow(row["case_id"], tuple(row["components"]), row["operation"], row["member"],
                                   row["digest"], row["expected"]) for row in catalogue["cases"])
        self._case_index = {}
        for row in self.cases:
            if self._case_index.setdefault(row.case_id, row) is not row:
                raise BundleError(f"catalogue.json lists case {row.case_id} twice")
        self.observations = self._load_observations(set(names or ()))
        self.rules = self._load_rules()
        self._fixtures = None

    # Members.

    def _read(self, member):
        check_member_name(member)
        path = os.path.join(self.root, *member.split("/"))
        real = os.path.realpath(path)
        if os.path.commonpath([real, self._real_root]) != self._real_root:
            raise MemberError(f"member {member!r} resolves outside the catalogue directory")
        try:
            with open(real, "rb") as handle:
                if not stat.S_ISREG(os.fstat(handle.fileno()).st_mode):
                    raise MemberError(f"member {member!r} is not a regular file")
                return handle.read()
        except OSError as exc:
            raise MemberError(f"member {member!r}: {exc.strerror or exc}") from exc

    def bound_bytes(self, member):
        """Bytes of a member the catalogue binds, checked again against its digest."""
        if member in self._failed:
            failure = next(failure for failure in self.digest_failures if failure.member == member)
            if failure.problem:
                raise MemberError(str(failure))
            raise DigestMismatch(member, failure.bound, failure.actual)
        digest = self._bound.get(member)
        if digest is None:
            raise MemberError(f"member {member!r} is not bound by catalogue.json")
        return self.read_member(member, digest)

    def read_member(self, member, digest):
        """Bytes of a member whose SHA-256 must equal digest."""
        data = self._read(member)
        actual = sha256_digest(data)
        if actual != digest:
            raise DigestMismatch(member, digest, actual)
        return data

    def parse_bound(self, member):
        try:
            return strict_loads(self.bound_bytes(member))
        except (MemberError, DigestMismatch, JSONDefect) as exc:
            raise BundleError(f"{member}: {exc}") from exc

    @property
    def fixtures(self):
        if self._fixtures is None:
            self._fixtures = FixtureResolver(self)
        return self._fixtures

    # Registries.

    def _load_observations(self, schema_names):
        specs = {}
        members = sorted(member for member in set(self._bound) | self._failed
                         if member.startswith(OBSERVATIONS_PREFIX) and member.endswith(".json")
                         and member != COMPONENTS_MEMBER)
        for member in members:
            registry = self.parse_bound(member)
            if not (isinstance(registry, dict) and isinstance(registry.get("slice"), str)
                    and isinstance(registry.get("observations"), list)):
                raise BundleError(f"{member}: an observation registry has a slice and an observations array")
            for entry in registry["observations"]:
                if not (isinstance(entry, dict) and isinstance(entry.get("name"), str)
                        and "value_schema" in entry and isinstance(entry.get("operations"), list)):
                    raise BundleError(f"{member}: an observation has a name, a value_schema and operations")
                name = entry["name"]
                if name in specs:
                    raise BundleError(f"{member}: observation {name} is also defined in {specs[name].registry}")
                unknown = [operation for operation in entry["operations"] if operation not in OPERATIONS]
                if unknown:
                    raise BundleError(f"{member}: observation {name} names unknown operations {unknown}")
                try:
                    self.schemas.check_schema(entry["value_schema"], SCHEMA_BASE)
                except SchemaError as exc:
                    raise BundleError(f"{member}: observation {name}: {exc}") from exc
                specs[name] = ObservationSpec(name, entry["value_schema"], tuple(entry["operations"]),
                                              entry.get("unit"), member)
        if set(specs) != schema_names:
            raise BundleError("the observation registries and conformance-case.schema.json name different observations")
        return specs

    def _load_rules(self):
        document = self.parse_bound(COMPONENTS_MEMBER)
        if not isinstance(document, dict) or sorted(document) != sorted(OPERATIONS):
            raise BundleError(f"{COMPONENTS_MEMBER}: it has one row per operation")
        rules = {}
        for operation in OPERATIONS:
            row = document[operation]
            rule = row.get("rule") if isinstance(row, dict) else None
            mandatory = row.get("mandatory_observations") if isinstance(row, dict) else None
            if rule not in ("exact", "subset", "subset_by_schema") or not isinstance(mandatory, list) or not isinstance(
                    row.get("item_states"), str):
                raise BundleError(f"{COMPONENTS_MEMBER}: {operation} has no valid rule, item_states and "
                                  "mandatory_observations")
            for name in mandatory:
                if operation not in getattr(self.observations.get(name), "operations", ()):
                    raise BundleError(f"{COMPONENTS_MEMBER}: {operation} requires {name}, "
                                      "which no registry defines for it")
            components, by_schema = (), {}
            if rule == "subset_by_schema":
                by_schema = row.get("by_schema")
                if not isinstance(by_schema, dict) or any(
                        not isinstance(value, list) or not set(value) <= set(COMPONENTS) for value in by_schema.values()):
                    raise BundleError(f"{COMPONENTS_MEMBER}: {operation} has no valid by_schema")
                by_schema = {name: tuple(value) for name, value in by_schema.items()}
            else:
                components = row.get("components")
                if not isinstance(components, list) or not set(components) <= set(COMPONENTS):
                    raise BundleError(f"{COMPONENTS_MEMBER}: {operation} has no valid components")
                components = tuple(components)
            rules[operation] = OperationRules(operation, rule, components, by_schema, row["item_states"],
                                              tuple(mandatory))
        return rules

    # Cases.

    def case(self, case_id):
        return self._case_index[case_id]

    def load_case(self, row):
        case_id = row.case_id
        try:
            raw = self.bound_bytes(row.member)
        except (MemberError, DigestMismatch) as exc:
            raise CaseError(case_id, f"wrapper {row.member}: {exc}") from exc
        try:
            wrapper = strict_loads(raw)
        except JSONDefect as exc:
            raise CaseError(case_id, f"wrapper {row.member}: {exc}") from exc
        error = self.schemas.first_error(wrapper, CASE_SCHEMA_ID)
        if error is not None:
            raise CaseError(case_id, f"wrapper does not validate against conformance-case.schema.json: {error}")
        for key, value in (("case_id", row.case_id), ("components", list(row.components)),
                           ("operation", row.operation), ("expected", row.expected)):
            if not json_equal(wrapper[key], value):
                raise CaseError(case_id, f"wrapper {key} differs from its catalogue row")
        descriptors = wrapper["documents"]
        identifiers = [descriptor["document_id"] for descriptor in descriptors]
        if len(set(identifiers)) != len(identifiers):
            raise CaseError(case_id, "document IDs are not unique")
        documents = []
        for descriptor in descriptors:
            # Check reserved input metadata before answer-role withholding.
            if descriptor["document_id"] == "held-credentials" and descriptor["role"] != "proof_input":
                raise CaseError(case_id, "held-credentials descriptor must use role proof_input")
            label = f"document {descriptor['document_id']} ({descriptor['member']})"
            try:
                data = self.read_member(descriptor["member"], descriptor["digest"])
            except DigestMismatch as exc:
                raise CaseError(case_id, f"{label}: digest mismatch: the descriptor binds {exc.bound}, "
                                         f"the bytes hash {exc.actual}") from exc
            except MemberError as exc:
                raise CaseError(case_id, f"{label}: {exc}") from exc
            documents.append(Document(descriptor["document_id"], descriptor["role"], descriptor["schema_uri"],
                                      data, descriptor["member"]))
        inputs = CaseInputs(row.operation, row.components,
                            [document for document in documents if document.role not in ANSWER_ROLES], self,
                            schema_documents=documents)
        answers = tuple(document for document in documents if document.role in ANSWER_ROLES)
        return LoadedCase(row, inputs, answers)


# Operation registry and the runner -----------------------------------------------------

class NotImplementedOperation(LookupError):
    def __init__(self, operation, handlers):
        if handlers:
            names = ", ".join(handler.name for handler in handlers)
            message = f"no handler of {operation} ({names}) selects this case"
        else:
            message = f"no handler is registered for {operation}"
        super().__init__(message)
        self.operation = operation


class AmbiguousDispatch(LookupError):
    def __init__(self, operation, handlers):
        names = ", ".join(handler.name for handler in handlers)
        super().__init__(f"ambiguous dispatch: handlers {names} of {operation} all select this case")
        self.operation = operation


@dataclasses.dataclass(frozen=True)
class Handler:
    operation: str
    name: str
    function: object
    selector: object


class OperationRegistry:
    """Handlers per operation; each input variant has its own selector."""

    def __init__(self):
        self._handlers = {operation: [] for operation in OPERATIONS}
        self._receipt_comparisons = {}

    def register(self, operation, name, *, selector=None):
        if operation not in self._handlers:
            raise ValueError(f"unknown operation {operation!r}")
        if not isinstance(name, str) or not name:
            raise ValueError("a handler has a non-empty name")

        def decorator(function):
            handlers = self._handlers[operation]
            if any(handler.name == name for handler in handlers):
                raise ValueError(f"{operation} already has a handler named {name}")
            if handlers and (selector is None or any(handler.selector is None for handler in handlers)):
                raise ValueError(f"{operation} has several handlers, so each needs a selector")
            handlers.append(Handler(operation, name, function, selector))
            return function
        return decorator

    def register_receipt_comparison(self, operation, function):
        if operation not in self._handlers:
            raise ValueError(f"unknown operation {operation!r}")
        if operation in self._receipt_comparisons:
            raise ValueError(f"{operation} already has a receipt comparison")
        self._receipt_comparisons[operation] = function
        return function

    def handlers(self, operation):
        return tuple(self._handlers[operation])

    def receipt_comparison(self, operation):
        return self._receipt_comparisons.get(operation)

    def select(self, inputs):
        handlers = self._handlers[inputs.operation]
        matches = []
        for handler in handlers:
            if handler.selector is None:
                matches.append(handler)
                continue
            chosen = handler.selector(inputs)
            if not isinstance(chosen, bool):
                raise TypeError(f"selector of {inputs.operation}/{handler.name} returned {chosen!r}, not a bool")
            if chosen:
                matches.append(handler)
        if not matches:
            raise NotImplementedOperation(inputs.operation, handlers)
        if len(matches) > 1:
            raise AmbiguousDispatch(inputs.operation, matches)
        return matches[0]


REGISTRY = OperationRegistry()
register = REGISTRY.register
register_receipt_comparison = REGISTRY.register_receipt_comparison


def load_operation_modules():
    """Import every module of this package, so each registers its handlers."""
    package = importlib.import_module(__package__)
    names = sorted(info.name for info in pkgutil.iter_modules(package.__path__) if info.name != "kernel")
    for name in names:
        importlib.import_module(f"{__package__}.{name}")
    return tuple(names)


@dataclasses.dataclass(frozen=True)
class CaseRun:
    case_id: str
    operation: str
    status: str
    detail: str = ""


def _result_defects(bundle, operation, result):
    defects = []
    error = bundle.schemas.first_error(result.to_expected_form(), EXPECTED_SCHEMA)
    if error is not None:
        defects.append(f"the result is not a valid expected object: {error}")
    for name, value in result.observations.items():
        spec = bundle.observations.get(name)
        if spec is None or operation not in spec.operations:
            defects.append(f"observation {name} is not registered for {operation}")
            continue
        error = bundle.schemas.inline_first_error(value, spec.value_schema, SCHEMA_BASE)
        if error is not None:
            defects.append(f"observation {name} fails its registry value_schema: {error}")
    if result.outcome == "reject" and result.item_states:
        defects.append("a reject outcome returns no item state")
    if bundle.rules[operation].item_states == "empty" and result.item_states:
        defects.append(f"{operation} projects no item state")
    return defects


def _receipt_differences(registry, operation, result, answers):
    if operation not in RECEIPT_OPERATIONS:
        return []
    if len(answers) != 1:
        return [f"invalid case: {len(answers)} expected_receipt documents, not one"]
    if result.receipt is None:
        return ["the case binds an expected_receipt; the computation produced no receipt"]
    try:
        expected = answers[0].json()
    except JSONDefect as exc:
        return [f"invalid case: expected_receipt is not strict JSON: {exc}"]
    comparison = registry.receipt_comparison(operation)
    if comparison is not None:
        return list(comparison(result.receipt, expected))
    if json_equal(result.receipt, expected):
        return []
    return [f"receipt: expected {_show(expected)}, computed {_show(result.receipt)}"]


def run_case(bundle, row, registry=REGISTRY):
    """Load, execute, then compare one case; never raises for a case defect."""
    def finish(status, detail=""):
        return CaseRun(row.case_id, row.operation, status, " ".join(detail.split()))

    try:
        loaded = bundle.load_case(row)
    except CaseError as exc:
        return finish("FAIL", str(exc))
    inputs = loaded.inputs
    rules = bundle.rules[row.operation]
    schema_uris = [document.schema_uri for document in inputs.documents + loaded.answers if document.schema_uri]
    problems = [f"invalid case: {problem}" for problem in rules.component_problems(inputs.components, schema_uris)]

    # Execution: the handler sees the inputs only.
    result, missing = None, None
    try:
        handler = registry.select(inputs)
    except NotImplementedOperation as exc:
        handler, missing = None, str(exc)
    except AmbiguousDispatch as exc:
        return finish("FAIL", str(exc))
    except Exception as exc:  # A selector defect fails this case, not the run.
        return finish("FAIL", f"selector error: {type(exc).__name__}: {exc}")
    if handler is not None:
        label = f"{handler.operation}/{handler.name}"
        computed = []
        for component in inputs.components:
            try:
                value = handler.function(inputs, component)
            except Exception as exc:  # A handler defect fails this case, not the run.
                return finish("FAIL", f"handler {label} raised for {component}: {type(exc).__name__}: {exc}")
            if not isinstance(value, Result):
                return finish("FAIL", f"handler {label} returned {type(value).__name__}, not a Result")
            computed.append((component, value))
        result = computed[0][1]
        for component, value in computed[1:]:
            if not value.same_as(result):
                return finish("FAIL", f"components disagree: {computed[0][0]} computes {result!r}, "
                                      f"{component} computes {value!r}")
        defects = _result_defects(bundle, row.operation, result)
        if defects:
            return finish("FAIL", f"handler {label} result is ill-typed: " + "; ".join(defects))

    # Comparison: only now is the expected object read.
    differences = problems + compare(result, row.expected, rules.mandatory_observations)
    if result is not None:
        differences += _receipt_differences(registry, row.operation, result, loaded.answers)
    if differences:
        return finish("FAIL", "; ".join(differences))
    if result is None:
        return finish("NOT_IMPLEMENTED", missing)
    return finish("PASS")


# Self-tests ---------------------------------------------------------------------------

SELF_TESTS = {}


def self_test(name):
    def decorator(function):
        if name in SELF_TESTS:
            raise ValueError(f"self-test {name} is registered twice")
        SELF_TESTS[name] = function
        return function
    return decorator


def run_self_tests():
    results = []
    for name, function in SELF_TESTS.items():
        try:
            function()
        except Exception as exc:  # Each failure is reported by name.
            results.append((name, f"{type(exc).__name__}: {exc}"))
        else:
            results.append((name, None))
    return results


def _require(condition, message):
    if not condition:
        raise AssertionError(message)


@self_test("kernel.rfc8785-utf16-key-order")
def _rfc8785_key_order():
    # RFC 8785, section 3.2.3: U+1F600 (D83D DE00) sorts before U+FB33 by UTF-16 code units.
    value = {"\u20ac": 1, "\r": 2, "\ufb33": 3, "1": 4, "\U0001f600": 5, "\u0080": 6, "\u00f6": 7}
    expected = '{"\\r":2,"1":4,"\u0080":6,"\u00f6":7,"\u20ac":1,"\U0001f600":5,"\ufb33":3}'.encode("utf-8")
    _require(canonical_json(value) == expected, f"got {canonical_json(value)!r}")


@self_test("kernel.rfc8785-string-escapes")
def _rfc8785_escapes():
    got = canonical_json("\"\\\b\f\n\r\t\x00\x1f\x7f\u2028")
    _require(got == b'"\\"\\\\\\b\\f\\n\\r\\t\\u0000\\u001f\x7f\xe2\x80\xa8"', f"got {got!r}")


@self_test("kernel.big-int-decimal-string-ids")
def _big_int_ids():
    # A decimal-string ID keeps its bytes; the same digits as a JSON number round to binary64.
    value = strict_loads(b'{"run_id":"9007199254741001","run_attempt":2,"exact":9007199254741001}')
    _require(value["run_id"] == "9007199254741001" and value["exact"] == 9007199254741001,
             "an ID was coerced")
    got = canonical_json(value)
    _require(got == b'{"exact":9007199254741000,"run_attempt":2,"run_id":"9007199254741001"}', f"got {got!r}")


@self_test("kernel.rfc8785-number-vectors")
def _rfc8785_numbers():
    # RFC 8785, Appendix B: binary64 bit patterns and their JSON forms; the NaN
    # and Infinity rows have none. Each form parses back to the same bytes.
    for bits, text in (
        ("0000000000000000", "0"), ("8000000000000000", "0"), ("0000000000000001", "5e-324"),
        ("8000000000000001", "-5e-324"), ("7fefffffffffffff", "1.7976931348623157e+308"),
        ("ffefffffffffffff", "-1.7976931348623157e+308"), ("4340000000000000", "9007199254740992"),
        ("c340000000000000", "-9007199254740992"), ("4430000000000000", "295147905179352830000"),
        ("7fffffffffffffff", None), ("7ff0000000000000", None),
        ("44b52d02c7e14af5", "9.999999999999997e+22"), ("44b52d02c7e14af6", "1e+23"),
        ("44b52d02c7e14af7", "1.0000000000000001e+23"), ("444b1ae4d6e2ef4e", "999999999999999700000"),
        ("444b1ae4d6e2ef4f", "999999999999999900000"), ("444b1ae4d6e2ef50", "1e+21"),
        ("3eb0c6f7a0b5ed8c", "9.999999999999997e-7"), ("3eb0c6f7a0b5ed8d", "0.000001"),
        ("41b3de4355555553", "333333333.3333332"), ("41b3de4355555554", "333333333.33333325"),
        ("41b3de4355555555", "333333333.3333333"), ("41b3de4355555556", "333333333.3333334"),
        ("41b3de4355555557", "333333333.33333343"), ("becbf647612f3696", "-0.0000033333333333333333"),
        ("43143ff3c1cb0959", "1424953923781206.2"),
    ):
        number = struct.unpack(">d", bytes.fromhex(bits))[0]
        if text is None:
            try:
                canonical_json(number)
            except CanonicalizationError:
                continue
            raise AssertionError(f"{bits} was serialized, not refused")
        got = canonical_json(number)
        _require(got == text.encode("ascii"), f"{bits}: got {got!r}, not {text}")
        again = canonical_json(strict_loads(got))
        _require(again == got, f"{text} parses back to {again!r}")


@self_test("kernel.reason-order")
def _reason_order():
    got = normalize_reasons([("source_coverage", None), ("cost_unknown", "item-2"), ("cost_unknown", None),
                             ("cost_unknown", "item-10"), ("cost_unknown", "item-2")])
    want = (Reason("cost_unknown", None), Reason("cost_unknown", "item-10"), Reason("cost_unknown", "item-2"),
            Reason("source_coverage", None))
    _require(got == want, f"got {got!r}")


@self_test("kernel.strict-json-defects")
def _strict_json_defects():
    for data, kind in ((b'{"a":1,"a":1}', "duplicate_key"), (b"[NaN]", "non_finite_number"),
                       (b'"\xff"', "invalid_utf8"), (b"[1,]", "syntax")):
        try:
            strict_loads(data)
        except JSONDefect as defect:
            _require(defect.kind == kind, f"{data!r}: {defect.kind}, not {kind}")
        else:
            raise AssertionError(f"{data!r} parsed")


@self_test("kernel.ecma-pattern-anchors")
def _ecma_pattern_anchors():
    _require(ecma_regex("^ab$").search("ab") is not None, "^ab$ refuses ab")
    _require(ecma_regex("^ab$").search("ab\n") is None, "^ab$ accepts a trailing line feed")
    _require(ecma_regex("^a.b$").search("a\u2028b") is None, ". matches a line terminator")
