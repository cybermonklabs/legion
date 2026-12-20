"""The one reader of the lines a Dispatch server writes that this repository's Python programs
share: packages/envoy/scripts/card_questions.py, which reads a server's stderr, and
scripts/e2e/c-server-production-route-p90.py, which reads the entries Cloud Logging stores of it.

This tree's server writes each line as one JSON object of packages/envoy/internal/logging's
NewCloudHandler (time, severity, message, then each attribute); an earlier build wrote slog's text
line (time=... level=... msg="..." key=value, a value with a space quoted as Go quotes it). Each
reader can read either build, so it reads both forms. It takes and refuses the lines that
packages/dispatch/scripts/dispatch-log-line.ts's logFields takes and refuses, and gives a line's
fields in that shape: a text line's values are strings, with its msg as message and its level as
severity, named as Cloud Logging names it (slog's WARN is WARNING).
"""

import json
import re

TEXT_FIELD = re.compile(r'(?:^| )([A-Za-z_][A-Za-z0-9_.]*)=("(?:[^"\\]|\\.)*"|\S*)')


def json_line_fields(line):
    """The members of line, one JSON object with a string severity and message; None for any other
    line: a text line, a JSON value that is no object or lacks either string, and a line still
    being written."""
    if not line.startswith("{"):
        return None
    try:
        fields = json.loads(line)
    except ValueError:
        return None
    if not isinstance(fields, dict):
        return None
    if isinstance(fields.get("severity"), str) and isinstance(fields.get("message"), str):
        return fields
    return None


def line_fields(line):
    """The fields of one line of a server's stderr, without its newline, in either form; None for a
    line of neither, a text line without a level or a message among them."""
    if line.startswith("{"):
        return json_line_fields(line)
    fields = {key: go_quoted(value) if value.startswith('"') else value for key, value in TEXT_FIELD.findall(line)}
    level, message = fields.pop("level", None), fields.pop("msg", None)
    if level is None or message is None:
        return None
    fields["message"] = message
    fields["severity"] = "WARNING" if level == "WARN" else level
    return fields


def entry_fields(entry):
    """The fields of the line a Cloud Logging entry stores: its jsonPayload with the entry's own
    severity, which Logging moves out of the line, or its textPayload read as line_fields reads a
    text line. None for an entry that holds neither, a jsonPayload without a string message, and an
    entry without a string severity."""
    if not isinstance(entry, dict):
        return None
    payload = entry.get("jsonPayload")
    if isinstance(payload, dict):
        if not isinstance(payload.get("message"), str) or not isinstance(entry.get("severity"), str):
            return None
        return {**payload, "severity": entry["severity"]}
    text = entry.get("textPayload")
    if isinstance(text, str) and not text.startswith("{"):
        return line_fields(text.rstrip("\n"))
    return None


def go_quoted(value):
    """A value slog quoted as Go quotes it, unquoted; one with an escape JSON lacks keeps its text."""
    try:
        return json.loads(value)
    except ValueError:
        return value[1:-1]
