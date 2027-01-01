r"""Tests of the corpus `harvest.py` writes and `load_fixture.py` loads, each a row at a time.

Run from this directory with `python3 -m unittest stream_test`.
The harvest check holds chunked reads to the same corpus bytes, including the removal of the
coverage response's private model-service identity.

What the load hands psql is read back here as PostgreSQL reads COPY's text format, so a text holding
a line that is only `\.`, which psql reads as the end of a COPY's data, is held to loading whole
without a server. The tests of CopyIntoPostgresTest do need a server: one runs `load_fixture.copy()`
through the real psql into a database of its own, which it drops after, and reads each value back, and
one reads which database a URL of `load_fixture.replace_database()` selects. The server is
SEARCH_MEASURE_TEST_PG_DSN, else LEGION_TEST_PG_DSN. With neither set they skip, and under GITHUB_ACTIONS
they fail: the CI target //scripts/search-measure:unittest_measure_test starts its own Postgres.
"""

import sys

sys.dont_write_bytecode = True

import contextlib  # noqa: E402
import io  # noqa: E402
import json  # noqa: E402
import os  # noqa: E402
import pathlib  # noqa: E402
import re  # noqa: E402
import tempfile  # noqa: E402
import unittest  # noqa: E402
import uuid  # noqa: E402
from unittest import mock  # noqa: E402
from urllib.parse import urlsplit  # noqa: E402

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import dispatch_read  # noqa: E402
import harvest  # noqa: E402
import load_fixture  # noqa: E402
import pg  # noqa: E402
from stand_in_dispatch import V2Reads, problem  # noqa: E402

WHOLE = 1000
CHUNKED = ("text_of", "issue_items", "document_items")
PROGRESS = re.compile(r"  [a-z ]+: \d+/\d+$")


def issue(key, parent=None, primary=None, labels=("search",)):
    return {"key": key, "title": f"The title of {key}", "status": "open", "labels": list(labels),
            "rank": "A", "assignee": "someone@example.invalid", "parent": parent,
            "updated_at": "2026-11-02T09:00:00Z", "primary_artifact_id": primary}


def artifact(artifact_id, project, slug, issue_key=None, kind="doc", primary=False, versions=2):
    return {"id": artifact_id, "kind": kind, "project": project, "slug": slug, "name": f"The {slug}",
            "issue_key": issue_key, "primary": primary, "created_at": "2026-11-01T09:00:00Z",
            "latest_version": versions or None, "version_count": versions}


def versions_of(count):
    return [{"number": number, "created_at": f"2026-11-0{number + 1}T09:00:00Z",
             "named": number == 2, "summary": "named" if number == 2 else None}
            for number in range(1, count + 1)]


def comment(comment_id, **extra):
    return {"id": comment_id, "body": f"The body of {comment_id}", "created_at": "2026-11-03T09:00:00Z",
            **extra}


def ask(ask_id, **extra):
    return {"id": ask_id, "question": f"The question of {ask_id}?", "created_at": "2026-11-03T09:00:00Z",
            **extra}


def message(message_id, in_reply_to=None, **extra):
    return {"id": message_id, "body": f"The body of {message_id}", "created_at": "2026-11-03T10:00:00Z",
            "in_reply_to": in_reply_to, "target": None, **extra}


MARKDOWN = '# A heading\n\nA café\'s "quoted", comma-laden line,\twith a tab.\n\nAnd a second paragraph.\n'


def harvest_routes():
    notes = artifact("notes", "ALPHA", "notes", issue_key="ALPHA-2", versions=1)
    issues = {
        "ALPHA": [issue("ALPHA-1", primary="spec-a1", labels=("search", "a,b")),
                  issue("ALPHA-2", parent="ALPHA-1"), issue("ALPHA-3", primary="spec-a3")],
        "BETA": [issue("BETA-1", primary="spec-b1")],
        "GAMMA": [],
    }
    routes = {"/api/v2/projects": [{"key": key, "name": key.title(), "default_assignee": "someone"}
                                   for key in issues]}
    for key, rows in issues.items():
        routes[f"/api/v2/issues?project={key}"] = rows
    routes.update({
        "/api/v2/projects/ALPHA/artifacts": [
            artifact("plan", "ALPHA", "plan"), notes, artifact("stray", "ALPHA", "stray", issue_key="ALPHA-9"),
            artifact("diagram", "ALPHA", "diagram", kind="image"), artifact("draft", "ALPHA", "draft", versions=0),
            artifact("broken", "ALPHA", "broken"), artifact("design", "ALPHA", "design"),
        ],
        "/api/v2/projects/BETA/artifacts": [artifact("review", "BETA", "review", issue_key="BETA-1")],
        "/api/v2/issues/ALPHA-1/artifacts": [artifact("spec-a1", "ALPHA", "spec", issue_key="ALPHA-1", primary=True),
                                             artifact("sketch", "ALPHA", "sketch", issue_key="ALPHA-1")],
        "/api/v2/issues/BETA-1/artifacts": [artifact("spec-b1", "BETA", "spec", issue_key="BETA-1", primary=True, versions=1),
                                            artifact("review", "BETA", "review", issue_key="BETA-1")],
        "/api/v2/artifacts/plan": {"version": 1, "markdown": MARKDOWN},
        "/api/v2/artifacts/notes": {"version": None, "markdown": "The notes of ALPHA-2."},
        "/api/v2/artifacts/design": {"version": 2, "markdown": ""},
        "/api/v2/artifacts/review": {"version": 2, "markdown": "A review."},
        "/api/v2/artifacts/spec-a1": {"version": 2, "markdown": "The spec of ALPHA-1."},
        "/api/v2/artifacts/spec-b1": {"version": 1, "markdown": "The spec of BETA-1."},
        "/api/v2/issues/ALPHA-1/comments": [comment("c-a1-1"), comment("c-a1-2", reply_to="c-a1-1", resolved=True)],
        "/api/v2/issues/ALPHA-1/asks": [ask("ask-a1")],
        "/api/v2/issues/ALPHA-1/messages": [
            message("m-1", replies=[message("m-2", "m-1"), message("m-3", "m-2")]),
            message("m-4", target="role:reviewer", replies=[]),
        ],
        "/api/v2/issues/ALPHA-2/comments": [],
        "/api/v2/issues/ALPHA-2/asks": [],
        "/api/v2/issues/ALPHA-2/messages": [],
        "/api/v2/issues/BETA-1/comments": [comment("c-b1")],
        "/api/v2/issues/BETA-1/asks": [ask("ask-b1", options=["yes", "no"], answer={"choice": "yes"}, state="answered")],
        "/api/v2/issues/BETA-1/messages": [message("m-5", replies=[message("m-6", "m-5")])],
        "/api/v2/artifacts/plan/comments": [comment("c-plan")],
        "/api/v2/artifacts/plan/asks": [ask("ask-plan")],
        "/api/v2/search-coverage": {"identity": {"embedder": "model.example.invalid"}, "total": {"items": 19},
                                    "kinds": {"issue": {"items": 4, "with_search": 4},
                                              "document": {"items": 6, "with_search": 6}}},
    })
    for artifact_id, count in (("plan", 2), ("notes", 1), ("design", 2), ("review", 2), ("spec-a1", 2), ("spec-b1", 1)):
        routes[f"/api/v2/artifacts/{artifact_id}/versions"] = versions_of(count)
    return routes


HARVEST_SAID = [
    "3 projects",
    "4 issues",
    f"  project GAMMA artifacts unread: {dispatch_read.DispatchRefused(404, json.dumps(problem(404, 'PROJECT_NOT_FOUND')))!r}",
    "5 documents from the project lists",
    "7 documents, 1 issues' primary unread",
    "6 documents with text, 1 unread",
    "4 comments, 3 asks, 6 messages, 1 issues unread, 1 project documents' comments and asks unread",
]
HARVESTED_ASKS = [
    {"id": "ask-a1", "issue_key": "ALPHA-1", "artifact_id": None, "question": "The question of ask-a1?",
     "options": [], "answer": None, "state": "open", "created_at": "2026-11-03T09:00:00Z"},
    {"id": "ask-b1", "issue_key": "BETA-1", "artifact_id": None, "question": "The question of ask-b1?",
     "options": ["yes", "no"], "answer": {"choice": "yes"}, "state": "answered", "created_at": "2026-11-03T09:00:00Z"},
    {"id": "ask-plan", "issue_key": None, "artifact_id": "plan", "question": "The question of ask-plan?",
     "options": [], "answer": None, "state": "open", "created_at": "2026-11-03T09:00:00Z"},
]
HARVESTED_MESSAGES = [
    {"id": "m-1", "issue_key": "ALPHA-1", "body": "The body of m-1", "created_at": "2026-11-03T10:00:00Z",
     "in_reply_to": None, "target": None},
    {"id": "m-2", "issue_key": "ALPHA-1", "body": "The body of m-2", "created_at": "2026-11-03T10:00:00Z",
     "in_reply_to": "m-1", "target": None},
    {"id": "m-3", "issue_key": "ALPHA-1", "body": "The body of m-3", "created_at": "2026-11-03T10:00:00Z",
     "in_reply_to": "m-2", "target": None},
    {"id": "m-4", "issue_key": "ALPHA-1", "body": "The body of m-4", "created_at": "2026-11-03T10:00:00Z",
     "in_reply_to": None, "target": "role:reviewer"},
    {"id": "m-5", "issue_key": "BETA-1", "body": "The body of m-5", "created_at": "2026-11-03T10:00:00Z",
     "in_reply_to": None, "target": None},
    {"id": "m-6", "issue_key": "BETA-1", "body": "The body of m-6", "created_at": "2026-11-03T10:00:00Z",
     "in_reply_to": "m-5", "target": None},
]


def ids(text, key):
    return [json.loads(line)[key] for line in text.decode().splitlines()]


class RefusingReads(V2Reads):
    """A server that refuses every read of one path."""

    def __init__(self, refused, status, code):
        super().__init__(harvest_routes())
        self.refused, self.refusal = refused, dispatch_read.DispatchRefused(status, "refused", code)

    def _read(self, target):
        if urlsplit(target).path == self.refused:
            raise self.refusal
        return super()._read(target)


class HarvestTest(unittest.TestCase):
    def setUp(self):
        self.root = pathlib.Path(private_tmpdir(self))

    def harvest(self, chunk, routes=None, dispatch=None):
        out = self.root / f"chunk-{chunk}"
        dispatch = dispatch or V2Reads(routes or harvest_routes())
        mapped = []

        def recorded_pmap(function, items, *rest, **options):
            if function.__name__ in CHUNKED:
                mapped.append((function.__name__, len(items)))
            return dispatch_read.pmap(function, items, *rest, **options)

        said = io.StringIO()
        with mock.patch.object(harvest, "ReadOnlyDispatch", lambda: dispatch), \
                mock.patch.object(harvest, "pmap", recorded_pmap), \
                mock.patch.object(sys, "argv", ["harvest.py", "--out", str(out), "--workers", "3", "--chunk", str(chunk)]), \
                contextlib.redirect_stderr(said):
            harvest.main()
        files = {path.name: path.read_bytes() for path in sorted(out.iterdir())}
        return files, said.getvalue().splitlines(), sorted(dispatch.reads), mapped

    def test_a_chunked_harvest_writes_the_bytes_a_harvest_holding_every_answer_wrote(self):
        whole, whole_said, whole_asked, whole_mapped = self.harvest(WHOLE)
        self.assertEqual({urlsplit(route).path for route in harvest_routes()} - set(whole_asked), set())
        self.assertEqual(sorted(whole), ["asks.jsonl", "comments.jsonl", "coverage.json", "documents.jsonl",
                                         "issues.jsonl", "messages.jsonl", "projects.json"])
        self.assertEqual(ids(whole["issues.jsonl"], "key"), ["ALPHA-1", "ALPHA-2", "ALPHA-3", "BETA-1"])
        documents = [json.loads(line) for line in whole["documents.jsonl"].decode().splitlines()]
        self.assertEqual([(document["artifact_id"], document["issue_key"]) for document in documents],
                         [("plan", None), ("notes", "ALPHA-2"), ("design", None), ("review", "BETA-1"),
                          ("spec-a1", "ALPHA-1"), ("spec-b1", "BETA-1")])
        self.assertEqual(documents[0]["markdown"], MARKDOWN)
        self.assertEqual([[document[key] for key in ("version", "version_created_at", "version_named", "version_summary")]
                          for document in documents],
                         [[1, "2026-11-02T09:00:00Z", False, None], [1, "2026-11-02T09:00:00Z", False, None],
                          [2, "2026-11-03T09:00:00Z", True, "named"], [2, "2026-11-03T09:00:00Z", True, "named"],
                          [2, "2026-11-03T09:00:00Z", True, "named"], [1, "2026-11-02T09:00:00Z", False, None]])
        self.assertEqual([[line[key] for key in ("id", "issue_key", "artifact_id")]
                          for line in map(json.loads, whole["comments.jsonl"].decode().splitlines())],
                         [["c-a1-1", "ALPHA-1", None], ["c-a1-2", "ALPHA-1", None], ["c-b1", "BETA-1", None],
                          ["c-plan", None, "plan"]])
        self.assertEqual([json.loads(line) for line in whole["asks.jsonl"].decode().splitlines()], HARVESTED_ASKS)
        self.assertEqual([json.loads(line) for line in whole["messages.jsonl"].decode().splitlines()],
                         HARVESTED_MESSAGES)
        self.assertEqual(json.loads(whole["coverage.json"]), {"total_items": 19, "kinds": {"issue": 4, "document": 6}})
        self.assertEqual([line for line in whole_said if not PROGRESS.match(line)], HARVEST_SAID)
        self.assertEqual(whole_mapped, [("text_of", 7), ("issue_items", 4), ("document_items", 2)])

        for chunk in (1, 2):
            with self.subTest(chunk=chunk):
                files, said, asked, mapped = self.harvest(chunk)
                self.assertEqual(files, whole)
                self.assertEqual(asked, whole_asked)
                self.assertEqual([line for line in said if not PROGRESS.match(line)], HARVEST_SAID)
                self.assertTrue(all(size <= chunk for _, size in mapped), mapped)
                for name, total in (("text_of", 7), ("issue_items", 4), ("document_items", 2)):
                    self.assertEqual(sum(size for mapped_name, size in mapped if mapped_name == name), total)
                self.assertEqual([line for line in said if line.startswith("  document text: ")],
                                 [f"  document text: {min(done, 7)}/7" for done in range(chunk, 7 + chunk, chunk)])
                self.assertEqual([line for line in said if line.startswith("  issue items: ")],
                                 [f"  issue items: {min(done, 4)}/4" for done in range(chunk, 4 + chunk, chunk)])

    def test_a_project_whose_pages_end_before_its_total_is_refused(self):
        listed = [{"key": f"ALPHA-{number}"} for number in range(1, harvest.ISSUE_LIMIT + 2)]
        client = V2Reads({"/api/v2/issues?project=ALPHA": listed})
        self.assertEqual(harvest.project_issues(client, "ALPHA"), listed)
        with mock.patch.object(client, "get_page", lambda path: (client.get(path), None)):
            with self.assertRaisesRegex(RuntimeError, "ALPHA lists 251 issues, and its pages held 250"):
                harvest.project_issues(client, "ALPHA")

    def test_a_read_that_says_the_program_is_wrong_ends_the_harvest(self):
        paths = ("/api/v2/projects/ALPHA/artifacts", "/api/v2/issues/ALPHA-1/artifacts", "/api/v2/artifacts/plan",
                 "/api/v2/issues/ALPHA-1/comments", "/api/v2/artifacts/plan/comments", "/api/v2/search-coverage")
        for path in paths:
            for status, code in ((404, "NO_ROUTE"), (400, "QUERY_KEY_UNKNOWN")):
                with self.subTest(path=path, code=code):
                    with self.assertRaises(dispatch_read.DispatchRefused) as refused:
                        self.harvest(WHOLE, dispatch=RefusingReads(path, status, code))
                    self.assertEqual(refused.exception.code, code)
        with self.assertRaises(dispatch_read.AnswerMalformed):
            self.harvest(WHOLE, harvest_routes() | {"/api/v2/artifacts/plan/comments": {"total": 1}})

    def test_a_document_whose_version_list_lacks_its_version_is_refused(self):
        routes = harvest_routes() | {"/api/v2/artifacts/plan/versions": versions_of(2)[1:]}
        with self.assertRaisesRegex(RuntimeError, "document plan is at version 1"):
            self.harvest(WHOLE, routes)

    def test_a_harvest_reads_every_page_of_each_list(self):
        issues = [issue(f"ALPHA-{number}") for number in range(1, 252)]
        plans = [artifact(f"plan-{number}", "ALPHA", f"plan-{number}", versions=1) for number in range(1, 202)]
        comments = [comment(f"c-{number}") for number in range(1, 402)]
        routes = {"/api/v2/projects": [{"key": "ALPHA", "name": "Alpha"}],
                  "/api/v2/issues?project=ALPHA": issues,
                  "/api/v2/projects/ALPHA/artifacts": plans,
                  "/api/v2/search-coverage": {"total": {"items": 0}, "kinds": {}}}
        for row in issues:
            for name in ("comments", "asks", "messages"):
                routes[f"/api/v2/issues/{row['key']}/{name}"] = []
        routes["/api/v2/issues/ALPHA-7/comments"] = comments
        for row in plans:
            path = f"/api/v2/artifacts/{row['id']}"
            routes.update({path: {"version": 1, "markdown": "A plan."}, f"{path}/versions": versions_of(1),
                           f"{path}/comments": [], f"{path}/asks": []})
        files, said, _, _ = self.harvest(WHOLE, routes)
        self.assertEqual(ids(files["issues.jsonl"], "key"), [row["key"] for row in issues])
        self.assertEqual(ids(files["documents.jsonl"], "artifact_id"), [row["id"] for row in plans])
        self.assertEqual(ids(files["comments.jsonl"], "id"), [row["id"] for row in comments])
        self.assertIn("201 documents with text, 0 unread", said)


DSN = "postgres://tester@127.0.0.1:5999/postgres"


COPY = re.compile(r"^copy (\w+) \([^)]*\) from stdin with \(format text\);\n", re.M)



ESCAPE = re.compile(rb"\\(?:([0-7]{1,3})|x([0-9A-Fa-f]{1,2})|(.))", re.S)

CONTROLS = {b"b": b"\b", b"f": b"\f", b"n": b"\n", b"r": b"\r", b"t": b"\t", b"v": b"\v"}
FIELD = re.compile(rb"((?:\\.|[^\\\t\n\r])*)([\t\n]|\Z)", re.S)


def copy_data(script):
    r"""The table a psql script COPYs into and the lines psql sends it as the COPY's data: every line
    after the COPY statement up to the first that is only `\.`, where psql ends the data."""
    statement = COPY.search(script)
    lines = script[statement.end():].split("\n")
    return statement[1], lines[:lines.index("\\.")]


def copy_text_rows(lines):
    r"""The rows of the lines psql sends as a COPY's data, each field as FIELD reads it, a field that is
    `\N` NULL, and every backslash escape of the others decoded, an octal or hex byte included. A CR
    no backslash takes is no character of a row: PostgreSQL ends the row at it or refuses it."""
    data, row, at = "".join(line + "\n" for line in lines).encode(), [], 0
    while at < len(data) and (field := FIELD.match(data, at)):
        row.append(None if field[1] == b"\\N" else ESCAPE.sub(unescape, field[1]).decode())
        at = field.end()
        if field[2] != b"\t":
            yield row
            row = []
    if at < len(data):
        raise AssertionError(f"a raw CR, or a backslash with no character after it: {data[at:]!r}")


def unescape(escape):
    octal, hexadecimal, character = escape.groups()
    if octal:
        return bytes([int(octal, 8) & 0o377])
    if hexadecimal:
        return bytes([int(hexadecimal, 16)])


    if character == b".":
        raise AssertionError("an end-of-copy marker inside a row")
    return CONTROLS.get(character, character)


AWKWARD = [
    ("a line that is only \\. inside a text", "before\n\\.\nafter"),
    ("a value that is exactly \\.", "\\."),
    ("a newline, a CR, a CRLF and a tab inside", "one\ntwo\rthree\r\nfour\tfive"),
    ("an empty string", ""),
    ("a None", None),
    ("a trailing backslash", "C:\\temp\\"),
    ("a value that is exactly \\N", "\\N"),
    ("a backslash before each letter COPY escapes with", "\\b\\f\\n\\r\\t\\v\\x41\\101\\N\\."),
    ("non-ASCII", "café, naïve, 東京, 🙂"),
]


def private_tmpdir(test):
    """Point TMPDIR at a directory of the test's own until the test ends, remove the directory then, and return
    its path."""
    directory = test.enterContext(tempfile.TemporaryDirectory())
    test.enterContext(mock.patch.dict(os.environ, {"TMPDIR": directory}))
    return directory


def scratch_database(test, prefix):
    """Create a database named prefix and a fresh suffix on the test's Postgres server, drop it when the test ends,
    and return its name and the URL that selects it.

    The server is SEARCH_MEASURE_TEST_PG_DSN, else LEGION_TEST_PG_DSN. With neither set the test skips, and under
    GITHUB_ACTIONS it fails."""
    server = os.environ.get("SEARCH_MEASURE_TEST_PG_DSN") or os.environ.get("LEGION_TEST_PG_DSN")
    if not server:
        missing = "no Postgres server: set SEARCH_MEASURE_TEST_PG_DSN or LEGION_TEST_PG_DSN"
        if os.environ.get("GITHUB_ACTIONS") == "true":
            test.fail(missing + "; under GITHUB_ACTIONS a test this run cannot serve fails, never skips")
        test.skipTest(missing)
    database = f"{prefix}_{uuid.uuid4().hex}"
    load_fixture.psql(server, f'create database "{database}"')
    test.addCleanup(load_fixture.psql, server, f'drop database if exists "{database}"')
    return database, load_fixture.replace_database(server, database)


class CopyTextFormatTest(unittest.TestCase):
    r"""The data load_fixture.copy writes for a row holding each awkward value, read as psql and
    PostgreSQL read it: psql ends the data at the first line that is only `\.`, and PostgreSQL reads a
    character at a time, each backslash taking the one after it. copy's psql call is replaced with one
    that keeps the script, so no server is needed."""

    def setUp(self):
        private_tmpdir(self)

    def written(self, row):
        scripts = []

        def kept(dsn, *arguments, **options):

            with open(arguments[arguments.index("-f") + 1], newline="") as handle:
                scripts.append(handle.read())

        with mock.patch.object(load_fixture.pg, "run", kept), contextlib.redirect_stderr(io.StringIO()):
            load_fixture.copy(DSN, "awkward", [f"c{index}" for index in range(len(row))], [row])
        [script] = scripts
        return script

    def test_each_awkward_value_is_one_field_of_one_line_and_reads_back_exact(self):
        for what, value in AWKWARD:


            for row in ([value], ["", value, None]):
                with self.subTest(what=what, row=row):
                    script = self.written(row)
                    self.assertEqual([line for line in script.split("\n") if line == "\\."], ["\\."],
                                     "a line that is only \\. before the end of the data")
                    self.assertRegex(script, COPY, "a COPY of any format but the text format alone")
                    table, data = copy_data(script)
                    self.assertEqual(table, "awkward")
                    self.assertEqual(len(data), 1, f"a newline inside the row: {data!r}")
                    self.assertEqual(data[0].count("\t"), len(row) - 1, f"a tab that separates no columns: {data[0]!r}")
                    self.assertEqual(list(copy_text_rows(data)), [row])


class ReplaceDatabaseTest(unittest.TestCase):
    def test_the_url_names_the_new_database_alone_and_keeps_every_other_byte(self):
        for dsn, want in (
            ("postgres://tester:not-a-secret%40x@127.0.0.1:5999/shared?dbname=shared&sslmode=verify-full&application_name=a%26b",
             "postgres://tester:not-a-secret%40x@127.0.0.1:5999/scratch?sslmode=verify-full&application_name=a%26b"),
            ("postgres://[::1]:5999,db.test:5998?db%6Eame=shared", "postgres://[::1]:5999,db.test:5998/scratch"),
            ("postgresql:///shared?host=%2Ftmp& dbname =shared", "postgresql:///scratch?host=%2Ftmp"),
            ("postgres://127.0.0.1/shared?dbname=first&sslmode=disable&dbname=last",
             "postgres://127.0.0.1/scratch?sslmode=disable"),
            ("postgres://127.0.0.1/shared?database=shared", "postgres://127.0.0.1/scratch"),
            ("postgres://127.0.0.1/shared?application_name=a#&dbname=shared",
             "postgres://127.0.0.1/scratch?application_name=a#"),
        ):
            with self.subTest(dsn=dsn):
                self.assertEqual(load_fixture.replace_database(dsn, "scratch"), want)

    def test_a_database_name_is_encoded_so_that_none_of_it_reads_as_a_query(self):
        self.assertEqual(load_fixture.replace_database("postgres://127.0.0.1/shared", "a?dbname=shared"),
                         "postgres://127.0.0.1/a%3Fdbname%3Dshared")

    def test_a_key_value_dsn_is_refused(self):
        with self.assertRaises(SystemExit):
            load_fixture.replace_database("host=127.0.0.1 dbname=shared application_name=a", "scratch")


class CopyIntoPostgresTest(unittest.TestCase):
    """load_fixture.copy run by the real psql against a real server, and every value read back.

    The server is SEARCH_MEASURE_TEST_PG_DSN, else LEGION_TEST_PG_DSN. With neither set the test skips, and
    under GITHUB_ACTIONS it fails, since the CI target starts a Postgres and sets LEGION_TEST_PG_DSN: a skip
    there would be a pass that tested nothing. It copies into a database of its own, named afresh for each
    run, and drops it after."""

    def setUp(self):
        self.database, self.dsn = scratch_database(self, "search_measure_copy")
        private_tmpdir(self)

    def test_a_dbname_in_the_query_string_selects_no_other_database(self):
        joint = "&" if "?" in self.dsn else "?"
        for option in ("dbname=postgres", "db%6Eame=postgres"):
            with self.subTest(option=option):
                dsn = load_fixture.replace_database(f"{self.dsn}{joint}{option}", self.database)
                self.assertEqual(pg.rows(dsn, "select current_database() as name"), [{"name": self.database}])

    def test_each_awkward_value_reads_back_exact(self):
        load_fixture.psql(self.dsn, "create table awkward (id integer primary key, value text, flag boolean, "
                                    "labels text[], options jsonb, beside text)")
        sources = [{"id": number, "value": value, "flag": (True, False, None)[number % 3],
                    "labels": ['a "quoted" label', "a back\\slash", "a,b {c}"] + ([] if value is None else [value]),
                    "options": {"value": value, "path": "C:\\temp"}, "beside": None if number % 2 else ""}
                   for number, (_, value) in enumerate(AWKWARD)]
        with contextlib.redirect_stderr(io.StringIO()):
            load_fixture.copy(self.dsn, "awkward", ("id", "value", "flag", "labels", "options", "beside"),
                              ([source["id"], source["value"], source["flag"], load_fixture.pg_array(source["labels"]),
                                json.dumps(source["options"]), source["beside"]] for source in sources))
        read = pg.rows(self.dsn, "select id, value, flag, labels, options, beside from awkward order by id")
        self.assertEqual(len(read), len(sources))
        for (what, _), source, row in zip(AWKWARD, sources, read):
            with self.subTest(what=what):
                self.assertEqual(row, source)


if __name__ == "__main__":
    unittest.main()
