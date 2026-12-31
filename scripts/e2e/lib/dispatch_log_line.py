"""The reader of the lines a Dispatch server writes to stderr, for this repository's Python programs:
packages/envoy/scripts/card_questions.py reads a server's log with it.

A line takes one of three forms: slog's text line (time=... level=... msg="..." key=value, a value
with a space quoted as Go quotes it), slog's JSON object (time, level, msg, then each attribute)
and the JSON object of packages/envoy/internal/logging's NewCloudHandler (time, severity, message,
then each attribute). This tree's server writes the last alone, which json_line_fields reads; an
older build can write any of them, which line_fields reads. The two take and refuse the lines that
packages/dispatch/scripts/dispatch-log-line.ts's jsonLogFields and logFields take and refuse, and
give a line's fields in that shape: a line of slog's forms has its msg as message and its level as
severity, named as Cloud Logging names it (slog's WARN is WARNING), and a text line's values are
strings.
"""

import json
import re

# Validate the whole line before collecting fields so a malformed quoted value cannot become a
# valid prefix and leave the rest unread.
TEXT_VALUE = r'(?:"(?:[^"\\]|\\.)*"|[^" ][^ ]*)?'
TEXT_LINE = re.compile(rf'time={TEXT_VALUE} level={TEXT_VALUE} msg={TEXT_VALUE}(?: [^ "=]+={TEXT_VALUE})* ?')
TEXT_FIELD = re.compile(rf'(?:^| )([^ "=]+)=({TEXT_VALUE})')


def json_line_fields(line):
    """The fields of one line of this tree's own server: a JSON object with a string severity and
    message, as it is. None for any other line, one of slog's forms among them."""
    fields = json_object(line)
    if fields is None or not isinstance(fields.get("severity"), str) or not isinstance(fields.get("message"), str):
        return None
    return fields


def line_fields(line):
    """The fields of one line of a server's stderr, without its newline, in any form: a JSON object
    with a string severity and message as it is, or a line of slog's forms, a JSON object with a
    string level and msg or a text line that opens with time=, level= and msg=. None for a line of
    no form, another program's line that holds a key=value, a text line with a field slog does not
    write, a text line that writes a key twice, a JSON value that is no object and a line still
    being written among them."""
    if line.startswith("{"):
        return json_line_fields(line) or slog_fields(json_object(line) or {})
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


def json_object(line):
    """The JSON object that a whole line is, or None."""
    if not line.startswith("{"):
        return None
    try:
        return json.loads(line)
    except ValueError:
        return None


def slog_fields(fields):
    """The fields of a line of slog's forms, its msg as message and its level as severity; None
    for one without a string level or msg."""
    level, message = fields.pop("level", None), fields.pop("msg", None)
    if not isinstance(level, str) or not isinstance(message, str):
        return None
    fields["message"] = message
    fields["severity"] = "WARNING" if level == "WARN" else level
    return fields


def go_quoted(value):
    """A value slog quoted as Go quotes it, unquoted; one with an escape JSON lacks keeps its text."""
    try:
        return json.loads(value)
    except ValueError:
        return value[1:-1]
