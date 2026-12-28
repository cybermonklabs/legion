"""c-server-production's read of Dispatch's request log.

Usage: LOGGING_PROJECT=<project of the container logs> python3 c-server-production-route-p90.py START END
       (RFC 3339, END exclusive; a full UTC day is the check's unit)

For each of the six routes it reads the production request log in Cloud Logging, as the pod
(gcloud logging read, the project LOGGING_PROJECT names, namespace dispatch, every container),
and prints the count, the 50th, 90th and 99th percentile of the handler's server time
(elapsed_ms), and the database time, connection wait and calls at the 90th percentile.

  web app       a request whose log line carries web_build (the page's own build), the check's cohort
  all callers   every caller, for the sixth route, the ask read for all callers

It reads each access line by its members' names: a JSON object in jsonPayload, a flat JSON object
encoded in textPayload, or slog's historical key=value text in textPayload. A JSON object's
top-level message, or the text line's msg, must be exactly dispatch: request. A route's lines are
those whose method and route are the route's, and for the web app those that carry web_build.
A route with fewer than 20 lines that carry a number in elapsed_ms is pending and names its count.
Each percentile is the value at rank ceil(p n) of the n values in ascending order, counting from 1.
A route whose read reaches the 200000-entry limit may be cut short: it is incomplete and prints no
percentiles. A route whose gcloud read fails, or prints no JSON list of entries, is not read and
prints why on its line. The script prints every route, then exits 2 if it could not measure one of
them, and 0 otherwise. A line without a value for a database column is left out of that column,
which names how many lines it left out; a column with no values prints n/a. A run without exactly
two arguments, or with an unset or empty LOGGING_PROJECT, is refused with exit 2 before any read.
"""
import json
import os
import re
import subprocess
import sys

ROUTES = [
    ("open an ask", "GET", "/api/v1/asks/{id}", True),
    ("answer an ask", "POST", "/api/v1/asks/{id}/answer", True),
    ("read comments", "GET", "/api/v1/issues/{key}/comments", True),
    ("post a comment", "POST", "/api/v1/issues/{key}/comments", True),
    ("Send", "POST", "/api/v1/agents/{session_id}/messages", True),
    ("open an ask, all callers", "GET", "/api/v1/asks/{id}", False),
]
READ_LIMIT = 200000
MESSAGE = "dispatch: request"
TEXT_FIELD = re.compile(r'(?:^| )([^ =]+)=("(?:[^"\\]|\\.)*"|[^ ]*)')


def encoded_term(member, value=None):
    """The filter term for a flat JSON object's MEMBER in textPayload, optionally equal to VALUE."""
    space = r"[ \t\r\n]*"
    text = r'"(?:[^"\\\x00-\x1f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"'
    scalar = rf"(?:{text}|true|false|null|-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?)"
    field = text + space + ":" + space + scalar
    selected = re.escape(json.dumps(member)) + space + ":" + space
    selected += scalar if value is None else re.escape(json.dumps(value)).replace(r"\ ", " ")
    pattern = (r"^" + space + r"\{" + space + "(?:" + field + space + "," + space + ")*" +
               selected + "(?:" + space + "," + space + field + ")*" + space + r"\}" + space + "$")
    return "textPayload=~" + json.dumps(pattern)


def term(member, value):
    """The filter term for MEMBER equal to VALUE in historical text or either JSON payload form."""
    return (f'(textPayload:" {member}={value} " OR jsonPayload.{member}="{value}" '
            f'OR {encoded_term(member, value)})')


def read(project, start, end, method, route, web):
    """Every entry gcloud printed for the route in the window, before any filter, and None; or, where
    the read failed, None and why on one line."""
    query = ('resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" '
             f'AND timestamp>="{start}" AND timestamp<"{end}" '
             f'AND (textPayload:"msg=\\"{MESSAGE}\\"" OR jsonPayload.message="{MESSAGE}" '
             f'OR {encoded_term("message", MESSAGE)}) '
             f'AND {term("method", method)} AND {term("route", route)}')
    if web:
        query += f' AND (textPayload:" web_build=" OR jsonPayload.web_build:* OR {encoded_term("web_build")})'
    try:
        ran = subprocess.run(["gcloud", "logging", "read", query, f"--project={project}", f"--limit={READ_LIMIT}",
                              "--format=json"], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    except OSError as error:
        return None, f"gcloud could not start: {error}"
    if ran.returncode != 0:
        return None, f"gcloud exited {ran.returncode}: {' '.join(ran.stderr.split()) or 'no error output'}"
    sys.stderr.write(ran.stderr)
    try:
        entries = json.loads(ran.stdout)
    except ValueError as error:
        return None, f"gcloud printed no JSON: {error}"
    if not isinstance(entries, list):
        return None, "gcloud printed no list of entries"
    return entries, None


def members(entry):
    """The access line's own members from either JSON payload form or historical text; None for an
    entry without the exact request message."""
    if not isinstance(entry, dict):
        return None
    payload = entry.get("jsonPayload")
    if isinstance(payload, dict):
        return payload if payload.get("message") == MESSAGE else None
    text = entry.get("textPayload")
    if not isinstance(text, str):
        return None
    if text.lstrip().startswith("{"):
        try:
            payload = json.loads(text)
        except ValueError:
            return None
        if not isinstance(payload, dict) or any(isinstance(value, (dict, list)) for value in payload.values()):
            return None
        return payload if payload.get("message") == MESSAGE else None
    line = {}
    for key, value in TEXT_FIELD.findall(text):
        if value.startswith('"'):
            try:
                value = json.loads(value)
            except ValueError:
                pass
        line[key] = value
    return line if line.get("msg") == MESSAGE else None


def num(line, key):
    """KEY of LINE (members) as a whole number: the JSON line's number or the text line's digits; None
    for a line that carries no such value."""
    value = line.get(key)
    if isinstance(value, int) and not isinstance(value, bool):
        return value
    if isinstance(value, str) and re.fullmatch(r"[0-9]+", value):
        return int(value)
    return None


def q(values, percent):
    """The value at rank ceil(percent/100 × n) of the n values in ascending order, counting from 1: the
    nearest rank that the press record and p90_rank in packages/dispatch/e2e/acceptance/lib.sh use."""
    values = sorted(values)
    return values[(percent * len(values) + 99) // 100 - 1]


def column(lines, key):
    """KEY p90=VALUE over the lines that carry the key (n/a if none does), and how many lines it left out."""
    values = [value for value in (num(line, key) for line in lines) if value is not None]
    text = f"{key} p90={q(values, 90) if values else 'n/a'}"
    if len(values) < len(lines):
        text += f" ({len(lines) - len(values)} left out)"
    return text


def main(argv) -> int:
    if len(argv) != 2:
        print("usage: LOGGING_PROJECT=<project of the container logs> python3 c-server-production-route-p90.py START END",
              file=sys.stderr)
        return 2
    project = os.environ.get("LOGGING_PROJECT", "")
    if not project:
        print("required environment variable LOGGING_PROJECT is unset or empty", file=sys.stderr)
        return 2
    start, end = argv
    print(f"window {start} to {end} (end exclusive)")
    unmeasured = False
    for label, method, route, web in ROUTES:
        entries, error = read(project, start, end, method, route, web)
        cohort = "web app" if web else "all callers"
        head = f"{label:<26} {cohort:<11} {method} {route}:"
        if error is not None:
            print(f"{head} not read, {error}")
            unmeasured = True
            continue
        if len(entries) >= READ_LIMIT:
            print(f"{head} incomplete, the read reached the {READ_LIMIT}-entry limit")
            unmeasured = True
            continue
        lines, el = [], []
        for entry in entries:
            line = members(entry)
            if line is None or line.get("method") != method or line.get("route") != route:
                continue
            if web and "web_build" not in line:
                continue
            elapsed = num(line, "elapsed_ms")
            if elapsed is not None:
                lines.append(line)
                el.append(elapsed)
        if len(lines) < 20:
            print(f"{head} n={len(lines)}, fewer than 20: pending")
            continue
        print(f"{head} n={len(lines)} p50={q(el, 50)} p90={q(el, 90)} p99={q(el, 99)} | "
              f"{column(lines, 'db_ms')} {column(lines, 'db_wait_ms')} {column(lines, 'db_calls')} | "
              f"over 100 ms: {sum(1 for e in el if e > 100)}")
    return 2 if unmeasured else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
