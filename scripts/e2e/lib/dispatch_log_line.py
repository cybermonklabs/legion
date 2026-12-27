"""The one reader of the lines a Dispatch server writes that this repository's Python programs
share: packages/envoy/scripts/card_questions.py, which reads a server's stderr,
scripts/e2e/dispatch-compose-credential-live.py, which reads a container's log, and
scripts/e2e/c-server-production-route-p90.py, which reads the entries Cloud Logging stores of it.

A line takes one of three forms: slog's text line (time=... level=... msg="..." key=value, a value
with a space quoted as Go quotes it), slog's JSON object (time, level, msg, then each attribute)
and the JSON object of packages/envoy/internal/logging's NewCloudHandler (time, severity, message,
then each attribute). The server's default logger writes slog's text and its writers with handlers
of their own write slog's JSON; a build that logs through NewCloudHandler writes the Cloud form.
Each reader takes every form. It takes and refuses the lines that
packages/dispatch/scripts/dispatch-log-line.ts's logFields takes and refuses, and gives a line's
fields in that shape: a line of slog's forms has its msg as message and its level as severity,
named as Cloud Logging names it (slog's WARN is WARNING), and a text line's values are strings.
"""

import json
import re

# Validate the whole line before collecting fields so a malformed quoted value cannot become a
# valid prefix and leave the rest unread.
TEXT_VALUE = r'(?:"(?:[^"\\]|\\.)*"|[^" ][^ ]*)?'
TEXT_LINE = re.compile(rf'time={TEXT_VALUE} level={TEXT_VALUE} msg={TEXT_VALUE}(?: [^ "=]+={TEXT_VALUE})* ?')
TEXT_FIELD = re.compile(rf'(?:^| )([^ "=]+)=({TEXT_VALUE})')


def json_line_fields(line):
    """The fields of one line of this tree's own server, as line_fields reads them: the server
    writes slog's text and its writers with handlers of their own slog's JSON, so this reader
    takes every form."""
    return line_fields(line)


def line_fields(line):
    """The fields of one line of a server's stderr, without its newline, in any form: a JSON object
    with a string severity and message as it is, or a line of slog's forms, a JSON object with a
    string level and msg or a text line that opens with time=, level= and msg=. None for a line of
    no form, another program's line that holds a key=value, a text line with a field slog does not
    write, a text line that writes a key twice, a JSON value that is no object and a line still
    being written among them."""
    if line.startswith("{"):
        try:
            fields = json.loads(line)
        except ValueError:
            return None
        if not isinstance(fields, dict):
            return None
        if isinstance(fields.get("severity"), str) and isinstance(fields.get("message"), str):
            return fields
        return slog_fields(fields)
    if not TEXT_LINE.fullmatch(line):
        return None
    # Go's dispatchlog.TextLine refuses a key written twice, so an attribute named msg cannot stand
    # in for the message.
    fields = {}
    for key, value in TEXT_FIELD.findall(line):
        if key in fields:
            return None
        fields[key] = go_quoted(value) if value.startswith('"') else value
    return slog_fields(fields)


def slog_fields(fields):
    """The fields of a line of slog's forms, its msg as message and its level as severity; None
    for one without a string level or msg."""
    level, message = fields.pop("level", None), fields.pop("msg", None)
    if not isinstance(level, str) or not isinstance(message, str):
        return None
    fields["message"] = message
    fields["severity"] = "WARNING" if level == "WARN" else level
    return fields


def entry_fields(entry):
    """The fields of the line a Cloud Logging entry stores: a jsonPayload of slog's JSON form (a
    string level and msg) read as line_fields reads that line, by its own level; a jsonPayload of
    the Cloud form (a string message) with the entry's own severity, which Logging moves out of the
    line; or its textPayload read as line_fields reads a text line. None for an entry that holds
    neither, a jsonPayload of neither form, and a Cloud payload's entry without a string severity."""
    if not isinstance(entry, dict):
        return None
    payload = entry.get("jsonPayload")
    if isinstance(payload, dict):
        if isinstance(payload.get("level"), str) and isinstance(payload.get("msg"), str):
            return slog_fields(dict(payload))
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
