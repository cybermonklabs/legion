"""Writes each fixture's .spans.json: the records each span holds, read by this parser and not by
longtx.Read, and each judged span's expectation, written here by hand.

Run from this directory: python3 expected_spans.py
"""
import json
import re
from datetime import datetime, timedelta, timezone

MESSAGES = {
    "dispatch: transaction open longer than 5s": "open",
    "dispatch: long transaction ended": "end",
    "dispatch: transaction ended within 5s": "short",
    "dispatch: transaction observation incomplete": "coverage",
    "dispatch: transaction observer started": "started",
    "dispatch: transaction observer covered": "covered",
    "dispatch: transaction observer stopped": "stopped",
}
STRINGS = {"process": "Process", "tx": "Tx", "path": "Path", "application": "Application",
           "backend_start": "BackendStart", "vxid": "VXID", "xact_start": "XactStart", "end": "End",
           "seen": "Seen", "reason": "Reason", "error": "Error", "state_change": "StateChange",
           "incomplete_candidates": "Candidates"}
NUMBERS = {"pid": "PID", "age_ms": "AgeMs", "length_ms": "LengthMs", "length_min_ms": "LengthMinMs",
           "observations": "Observations", "failures": "Failures", "unresolved": "Unresolved",
           "interval_ms": "IntervalMs", "incomplete": "Incomplete", "bound_ms": "BoundMs"}
PAIR = re.compile(r'([^\s=]+)=("(?:[^"\\]|\\.)*"|\S*)')


def instant(text):
    """An RFC 3339 time, to the nanosecond, as an aware datetime and its nanoseconds."""
    match = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)", text)
    base = datetime.strptime(match.group(1), "%Y-%m-%dT%H:%M:%S")
    zone = timezone.utc if match.group(3) == "Z" else timezone(
        timedelta(hours=int(match.group(3)[1:3]), minutes=int(match.group(3)[4:6])) * (1 if match.group(3)[0] == "+" else -1))
    nanos = int((match.group(2) or "0").ljust(9, "0")[:9])
    return base.replace(tzinfo=zone).astimezone(timezone.utc), nanos


def rfc3339(text):
    """text as Go's time.Time marshals a UTC time to JSON."""
    when, nanos = instant(text)
    fraction = ("." + str(nanos).rjust(9, "0").rstrip("0")) if nanos else ""
    return when.strftime("%Y-%m-%dT%H:%M:%S") + fraction + "Z"


def key(text):
    when, nanos = instant(text)
    return (int(when.timestamp()), nanos)


def record(payload, stamp, source):
    attributes = {}
    for name, value in PAIR.findall(payload):
        attributes[name] = json.loads(value) if value.startswith('"') else value
    kind = MESSAGES.get(attributes.get("msg"))
    if kind is None:
        return None
    written = attributes.get("time", stamp)
    line = {"Time": rfc3339(written), "Source": source, "Kind": kind}
    for name, field in STRINGS.items():
        if attributes.get(name):
            line[field] = attributes[name]
    for name, field in NUMBERS.items():
        if name in attributes:
            line[field] = int(attributes[name])
    if attributes.get("closed") == "true":
        line["Closed"] = True
    if "from" in attributes:
        line["From"] = rfc3339(attributes["from"])
    if "earliest_start" in attributes:
        line["EarliestStart"] = rfc3339(attributes["earliest_start"])
    return key(written), line


def local(name):
    records = []
    for text in open(name):
        found = record(text.rstrip("\n"), None, name)
        if found:
            records.append(found)
    return records


def export(name):
    records = []
    for entry in json.load(open(name)):
        found = record(entry["textPayload"], entry["timestamp"], entry["resource"]["labels"]["pod_name"])
        if found:
            records.append(found)
    return records


def spans(records, chosen):
    out = []
    for span in chosen:
        low, high = key(span["From"]), key(span["To"])
        lines = [line for at, line in records if low <= at <= high]
        written = {"From": span["From"], "To": span["To"], "Lines": lines or None}
        if "Judged" in span:
            written["Judged"] = span["Judged"]
        out.append(written)
    return out


LOCAL = [
    # The 5.1 s commit case's open and end records, both edges included.
    {"From": "2026-12-09T02:23:29.364Z", "To": "2026-12-09T02:23:29.447Z",
     "Judged": {"Pass": False, "Transactions": 1, "Coverage": 0, "Gaps": 1}},
    # Just inside both edges: nothing.
    {"From": "2026-12-09T02:23:29.365Z", "To": "2026-12-09T02:23:29.446Z"},
    # The 7 s case's open record, whose end record was taken out: a transaction with no end.
    {"From": "2026-12-09T02:23:50Z", "To": "2026-12-09T02:23:53Z"},
    # The middle of the 16.2 s case: its repeat at about 10 s alone.
    {"From": "2026-12-09T02:24:07Z", "To": "2026-12-09T02:24:12.5Z"},
    # The coverage records: unresolved, failed, and the second transaction of one message.
    {"From": "2026-12-09T02:24:36.261Z", "To": "2026-12-09T02:25:05.055Z"},
    # A process's lifecycle from its first covered record to its stop: no record of its own, but
    # the 7 s transaction with no end record may still be open, so it does not pass.
    {"From": "2026-12-09T02:25:10.784Z", "To": "2026-12-09T02:25:14.228Z",
     "Judged": {"Pass": False, "Transactions": 1, "Coverage": 0, "Gaps": 0}},
    # Fresh capture: the failed episode stays incomplete across three acknowledgements.
    {"From": "2026-12-09T03:42:54.525Z", "To": "2026-12-09T03:42:55.026Z"},
    # Fresh capture: the second transaction's open and end carry the same client-clock bound.
    {"From": "2026-12-09T03:43:18.094Z", "To": "2026-12-09T03:43:20.374Z"},
]

EXPORT = [
    # The long transaction's records, a coverage record, its end and a transaction with no end,
    # with both edges included.
    {"From": "2026-12-06T12:00:05Z", "To": "2026-12-06T12:00:16.200Z",
     "Judged": {"Pass": False, "Transactions": 2, "Coverage": 1, "Gaps": 0}},
    # Just inside both edges.
    {"From": "2026-12-06T12:00:05.001Z", "To": "2026-12-06T12:00:16.199Z"},
    # The middle: starts after the first record and ends before the third.
    {"From": "2026-12-06T12:00:09Z", "To": "2026-12-06T12:00:14.500Z"},
    # The captured entries alone: no record, two pods that wrote with no observer, and no process
    # covering the span.
    {"From": "2026-12-06T11:49:00Z", "To": "2026-12-06T11:49:03Z",
     "Judged": {"Pass": False, "Transactions": 0, "Coverage": 0, "Gaps": 3}},
    # The quiet process, whole from its start to its stop with only short work: it passes.
    {"From": "2026-12-06T11:58:01Z", "To": "2026-12-06T11:58:13Z",
     "Judged": {"Pass": True, "Transactions": 0, "Coverage": 0, "Gaps": 0}},
    # The same span with a serving process the export does not hold: missing.
    {"From": "2026-12-06T11:58:01Z", "To": "2026-12-06T11:58:13Z",
     "Judged": {"Pass": False, "Transactions": 0, "Coverage": 0, "Gaps": 1, "Expected": ["dispatch-quiet-pod", "dispatch-missing-pod"]}},
    # Hand-added delayed evidence and acknowledgements that still count an incomplete episode.
    {"From": "2026-12-06T12:01:00Z", "To": "2026-12-06T12:01:12Z"},
]


def write(name, records, chosen):
    with open(name + ".spans.json", "w") as out:
        json.dump(spans(records, chosen), out, indent=1)
        out.write("\n")


write("local-dispatch.slog", local("local-dispatch.slog"), LOCAL)
write("cloud-logging-export.json", export("cloud-logging-export.json"), EXPORT)
