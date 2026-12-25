"""Read one schema-validated JSON answer without trusting its surrounding prose."""

import json
import math
import re
from collections.abc import Callable
from typing import Literal

FramingValidator = Callable[[dict], bool]
FramingStatus = Literal['direct', 'framing_recovered', 'invalid_framing', 'invalid_json', 'invalid_output_schema']
_BOUNDARY = re.compile(r'[\[\]{}]|`{3,}|~{3,}')
_OPEN_FENCE = re.compile(r'(`{3,}|~{3,})[ \t]*(?:json[ \t]*)?\r?\n\s*', re.IGNORECASE)


def _unique_fields(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError('duplicate JSON key')
    return result


def _finite_float(value):
    number = float(value)
    if not math.isfinite(number):
        raise ValueError('nonfinite JSON number')
    return number


_DECODER = json.JSONDecoder(object_pairs_hook=_unique_fields, parse_float=_finite_float, parse_constant=_finite_float)


def _validated(value, validator, status):
    if not isinstance(value, dict) or validator(value) is not True:
        return None, 'invalid_output_schema'
    return value, status


def parse_trailing_object(text: str, validator: FramingValidator) -> tuple[dict | None, FramingStatus]:
    """Read a bare object, or one after prose and/or inside a matching Markdown fence.

    An earlier object, array delimiter or fence is not prose. Do not search
    past a malformed candidate or accept content after the answer. A validator
    returns True for a permitted object; it is not called on unread text.
    """
    text = text.strip()
    try:
        value, end = _DECODER.raw_decode(text)
    except (ValueError, RecursionError):
        pass
    else:
        if text[end:].strip():
            return None, 'invalid_framing'
        return _validated(value, validator, 'direct')

    # A broken JSON container or string is not a prefix to recover past.
    boundary = _BOUNDARY.search(text)
    if boundary is None or text.startswith(('{', '[', '"')):
        return None, 'invalid_json'
    start = boundary.start()
    fence = None
    if boundary[0] != '{':
        opening = _OPEN_FENCE.match(text, start)
        if opening is None or text[text.rfind('\n', 0, start) + 1:start].strip():
            return None, 'invalid_framing'
        fence, start = opening[1], opening.end()
        if text.startswith(('```', '~~~'), start):
            return None, 'invalid_framing'

    try:
        value, end = _DECODER.raw_decode(text, start)
    except (ValueError, RecursionError):
        return None, 'invalid_json'
    tail = text[end:]
    if fence is not None:
        if tail.strip() != fence or not tail.lstrip(' \t').startswith(('\n', '\r\n')):
            return None, 'invalid_framing'
    elif tail.strip():
        return None, 'invalid_framing'
    return _validated(value, validator, 'framing_recovered')
