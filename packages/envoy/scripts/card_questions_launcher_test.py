import http.server
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tempfile
import threading
from types import SimpleNamespace
import unittest


SCRIPT = Path(__file__).with_name("card-questions.sh")
TAGGED_BUILD = "go build -tags testhooks"
RUNTIME_SWITCH = "DISPATCH_TEST_HOOKS"
EMBEDDER_OFF = "DISPATCH_TEST_EMBEDDER_OFF"
FROZEN_SEARCH = "DISPATCH_TEST_GOING_FROZEN_SEARCH"
FROZEN_SEARCH_FILE = "DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE"
FIXTURE_DATABASE = "postgres://127.0.0.1/card_questions_fixture"
FACTS = "/packages/envoy/internal/dispatch/store/storetest/facts/hand_written_rows.sql"
ACCESSOR_READ = (
    "select (to_regprocedure('public.artifact_version_text(uuid, integer)') "
    "is not null)::text"
)
TEXT_STORE_READ = (
    "select (to_regclass('public.document_block_text_store') is not null)::text"
)
ONE_SOURCE_READ = (
    "select t.name from unnest(array['refs_one_source_owed', "
    "'refs_one_source_seed_owed', 'refs_one_source_seed_cursor']) as t(name)\n"
    "       where to_regclass('public.' || t.name) is not null"
)
UNKNOWN_SETTINGS = (
    'envoy-dispatch: unknown subcommand "settings"; the subcommands are census, migrate, '
    "and envoy-dispatch with no argument serves\n"
)

STAND_IN = f"""\
#!{sys.executable}
import http.server
import json
import os
from pathlib import Path
import socket
import sys


class Healthy(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.end_headers()


root = Path(__file__).parent
if sys.argv[1:2] == ["load-card-corpus"]:
    sys.exit("the corpus names an issue twice")
probing = sys.argv[1:] == ["settings"]
(root / ("probed" if probing else "served")).write_text(json.dumps(dict(os.environ)), encoding="utf-8")
if probing:
    answer = json.loads((root / "answer").read_text(encoding="utf-8"))
    sys.stdout.write(answer["stdout"])
    sys.stderr.write(answer["stderr"])
    sys.exit(answer["exit"])
server = http.server.HTTPServer(("127.0.0.1", 0), Healthy, bind_and_activate=False)
server.socket.close()
server.socket = socket.socket(fileno=int(os.environ["DISPATCH_LISTEN_FD"]))
server.serve_forever()
"""

PSQL = """\
#!/bin/sh
: >"${0%/*}/queried"
[ -e "${0%/*}/accessor" ] || exit 1
printf '%s\\037' "$@" >>"${0%/*}/statements"
printf '\\036' >>"${0%/*}/statements"
case "$*" in *to_regprocedure* | *document_block_text_store*) echo true ;; esac
"""


def answer(code=0, stdout="", stderr=""):
    return {"exit": code, "stdout": stdout, "stderr": stderr}


def listing(*names):
    mention = (
        f'Read beside "{EMBEDDER_OFF}", "{FROZEN_SEARCH}" and "{FROZEN_SEARCH_FILE}".'
    )
    rows = [
        {
            "name": name,
            "file": None,
            "default": None,
            "required": "no",
            "description": mention,
        }
        for name in ("DATABASE_URL", *names)
    ]
    return json.dumps({"settings": rows}, indent=2) + "\n"


class SuppliedBinaryTest(unittest.TestCase):
    def launch(self, operation, settings_answer, *options, accessor=False, environment=None):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        scratch = Path(directory.name)
        binary = scratch / "envoy-dispatch"
        for program, text in ((binary, STAND_IN), (scratch / "psql", PSQL)):
            program.write_text(text, encoding="utf-8")
            program.chmod(0o755)
        (scratch / "answer").write_text(json.dumps(settings_answer), encoding="utf-8")
        (scratch / "items.jsonl").touch()
        if accessor:
            (scratch / "accessor").touch()
        questions = scratch / "questions.tsv"
        questions.write_text(
            "kind\tproject\twords\twhere\nfact\tACME\twhich build is live\tdispatch://ACME-1\n",
            encoding="utf-8",
        )
        frozen = scratch / "frozen-search.jsonl"
        frozen.write_text(
            json.dumps(
                {
                    "project": "ACME",
                    "words": "which build is live",
                    "reads": [{"answer": {"took_ms": 0, "results": []}}],
                }
            )
            + "\n",
            encoding="utf-8",
        )
        inputs = {
            "load": ["--corpus", str(scratch)],
            "ask": [
                "--questions",
                str(questions),
                "--frozen-hits",
                str(frozen),
                "--tries",
                "1",
                "--out",
                str(scratch / "out"),
            ],
        }
        done = subprocess.run(
            [
                "timeout",
                "--kill-after=2s",
                "30s",
                "bash",
                str(SCRIPT),
                operation,
                "--binary",
                str(binary),
                *inputs[operation],
                *options,
            ],
            env={
                "PATH": os.pathsep.join([str(scratch), os.environ["PATH"]]),
                "HOME": str(scratch),
                "TMPDIR": str(scratch),
                "DATABASE_URL": FIXTURE_DATABASE,
                **(environment or {}),
            },
            cwd=scratch,
            stdin=subprocess.DEVNULL,
            text=True,
            capture_output=True,
            check=False,
        )

        def environment(marker):
            path = scratch / marker
            return (
                json.loads(path.read_text(encoding="utf-8")) if path.exists() else None
            )

        return SimpleNamespace(
            binary=str(binary),
            code=done.returncode,
            frozen=str(frozen),
            output=done.stdout + done.stderr,
            probed=environment("probed"),
            queried=(scratch / "queried").exists(),
            served=environment("served"),
            statements=[
                call.split("\x1f")[:-1]
                for call in (scratch / "statements")
                .read_bytes()
                .decode("utf-8")
                .split("\x1e")[:-1]
            ]
            if accessor
            else [],
            stdout=done.stdout,
        )

    def assert_started(self, operation, launched):
        self.assertIsNotNone(launched.served, launched.output)
        expected = {RUNTIME_SWITCH: "1", EMBEDDER_OFF: "1"}
        if operation == "ask":
            expected |= {
                FROZEN_SEARCH: launched.frozen,
                FROZEN_SEARCH_FILE: launched.frozen,
            }
        given = {
            name: value
            for name, value in launched.served.items()
            if name.startswith("DISPATCH_TEST_")
        }
        self.assertEqual(given, expected)
        self.assertEqual(launched.queried, operation == "load", launched.output)

    def assert_refused(self, launched, reason):
        self.assertIsNone(launched.served, launched.output)
        self.assertFalse(launched.queried, launched.output)
        self.assertNotIn("DATABASE_URL", launched.probed)
        self.assertEqual(launched.code, 2, launched.output)
        self.assertTrue(launched.stdout.startswith("UNKNOWN: "), launched.output)
        for named in (launched.binary, TAGGED_BUILD, reason):
            self.assertIn(named, launched.stdout)

    def test_a_binary_that_lists_what_the_operation_needs_starts(self):
        for operation, names in (
            ("load", (EMBEDDER_OFF,)),
            ("ask", (EMBEDDER_OFF, FROZEN_SEARCH_FILE)),
            ("ask", (RUNTIME_SWITCH, EMBEDDER_OFF, FROZEN_SEARCH)),
        ):
            with self.subTest(operation=operation, names=names):
                self.assert_started(
                    operation, self.launch(operation, answer(stdout=listing(*names)))
                )

    def test_ask_gives_the_server_the_models_it_answers_with_and_no_other_setting(self):
        models = {
            "DISPATCH_COMMAND_BAR_MODEL_KIND": "anthropic",
            "DISPATCH_DECISION_MODEL": "a-decision-model",
            "DISPATCH_DECISION_MODEL_ENDPOINT": "https://decisions.example.test",
            "DISPATCH_DECISION_MODEL_TOKEN_FILE": "/keys/decision",
        }
        launched = self.launch(
            "ask",
            answer(stdout=listing(EMBEDDER_OFF, FROZEN_SEARCH_FILE)),
            environment=models | {"UNRELATED_SETTING": "kept out"},
        )
        self.assert_started("ask", launched)
        self.assertEqual({name: launched.served.get(name) for name in models}, models)
        self.assertNotIn("UNRELATED_SETTING", launched.served)

    def test_a_binary_from_before_the_settings_command_starts(self):
        for operation in ("load", "ask"):
            with self.subTest(operation=operation):
                self.assert_started(
                    operation,
                    self.launch(operation, answer(2, stderr=UNKNOWN_SETTINGS)),
                )

    def test_a_binary_that_lacks_a_needed_setting_is_refused_before_it_starts(self):
        for operation, names, lacking in (
            ("load", (), EMBEDDER_OFF),
            ("load", (FROZEN_SEARCH, FROZEN_SEARCH_FILE), EMBEDDER_OFF),
            ("ask", (), EMBEDDER_OFF),
            ("ask", (FROZEN_SEARCH, FROZEN_SEARCH_FILE), EMBEDDER_OFF),
            ("ask", (EMBEDDER_OFF,), FROZEN_SEARCH_FILE),
        ):
            with self.subTest(operation=operation, names=names):
                self.assert_refused(
                    self.launch(operation, answer(stdout=listing(*names))), lacking
                )

    def test_a_failed_settings_command_is_refused_with_its_diagnostic(self):
        whole = listing(EMBEDDER_OFF, FROZEN_SEARCH, FROZEN_SEARCH_FILE)
        for failed in (
            answer(1, stdout=whole, stderr="settings: short write\n"),
            answer(1, stderr=UNKNOWN_SETTINGS),
            answer(2, stderr=UNKNOWN_SETTINGS.replace('"settings"', '"census"')),
            answer(
                127, stderr="envoy-dispatch: error while loading shared libraries\n"
            ),
        ):
            for operation in ("load", "ask"):
                with self.subTest(
                    operation=operation,
                    code=failed["exit"],
                    diagnostic=failed["stderr"],
                ):
                    self.assert_refused(
                        self.launch(operation, failed), failed["stderr"].strip()
                    )

    def test_a_load_that_fails_takes_its_own_schema_out_of_the_database(self):
        launched = self.launch(
            "load", answer(stdout=listing(EMBEDDER_OFF)), accessor=True
        )
        self.assertEqual(launched.code, 2, launched.output)
        self.assertIn("the corpus could not be loaded", launched.stdout)
        text_store, one_source, accessor, prepared, removed = launched.statements
        self.assertEqual({call[0] for call in launched.statements}, {FIXTURE_DATABASE})
        self.assertEqual(text_store[-2:], ["-c", TEXT_STORE_READ])
        self.assertEqual(one_source[-2:], ["-c", ONE_SOURCE_READ])
        self.assertEqual(accessor[-2:], ["-c", ACCESSOR_READ])
        self.assertEqual(prepared[-2], "-f")
        self.assertTrue(prepared[-1].endswith(FACTS), prepared)
        self.assertEqual(removed[-2:], ["-c", "drop schema by_hand cascade"])

    def test_a_running_server_is_asked_without_a_look_at_the_binary(self):
        asked = []

        class Running(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                asked.append(self.path)
                self.rfile.read(int(self.headers["Content-Length"]))
                self.send_error(503)

            def log_message(self, *_):
                pass

        server = http.server.HTTPServer(("127.0.0.1", 0), Running)
        self.addCleanup(server.server_close)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.shutdown)
        launched = self.launch(
            "ask",
            answer(stdout=listing()),
            "--server",
            f"http://127.0.0.1:{server.server_port}",
            "--server-log",
            os.devnull,
        )
        self.assertEqual(asked, ["/api/v2/going-requests"], launched.output)
        self.assertIsNone(launched.probed, launched.output)
        self.assertIsNone(launched.served, launched.output)


API_STAND_IN = """\
import json
import sys

path = sys.argv[1]
if path.startswith("/api/v2/search-results"):
    hits = [] if "keywords_only=true" in path else [{"kind": "issue", "id": "DEMO-1", "href": "/issues/DEMO-1"}]
    answer = {"items": hits}
elif path == "/api/v1/issues/DEMO-1":
    answer = {"key": "DEMO-1", "project": "DEMO", "children": [{"key": "OPS-2", "title": "A child in another project"}]}
elif path == "/api/v1/projects":
    answer = [{"key": "DEMO", "name": "Demo"}, {"key": "OPS", "name": "Ops"}]
else:
    sys.exit("no answer for " + path)
print(json.dumps(answer))
"""


class CorpusReadTest(unittest.TestCase):
    def test_a_child_in_another_project_brings_its_project_into_the_corpus(self):
        with tempfile.TemporaryDirectory() as work:
            work = Path(work)
            (work / "api.py").write_text(API_STAND_IN, encoding="utf-8")
            (work / "questions.tsv").write_text(
                "kind\tproject\twords\twhere\nwhat-is\tDEMO\twhat is the board\tdispatch://DEMO-1\n", encoding="utf-8"
            )
            done = subprocess.run(
                [
                    sys.executable,
                    str(Path(__file__).with_name("card_questions.py")),
                    "read",
                    "--questions",
                    str(work / "questions.tsv"),
                    "--meaning-query",
                    "the board",
                    "--meaning-hit",
                    "/issues/DEMO-1",
                    "--reads",
                    "1",
                    "--out",
                    str(work / "corpus"),
                ],
                env={**os.environ, "CARD_QUESTIONS_API": shlex.join([sys.executable, str(work / "api.py")])},
                capture_output=True,
                text=True,
                timeout=60,
                check=False,
            )
            self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
            items = [json.loads(line) for line in (work / "corpus" / "items.jsonl").read_text().splitlines()]
            projects = sorted(item["id"] for item in items if item["kind"] == "project")
            self.assertEqual(projects, ["DEMO", "OPS"], "the load writes OPS-2 into project OPS, so the corpus needs its row")


DISPATCH = f"""\
#!{sys.executable}
import json
import sys
from urllib.parse import parse_qs, urlsplit

asked = urlsplit(sys.argv[1])
query = parse_qs(asked.query)
project = query.get("project")
hits = [] if query.get("keywords_only") == ["true"] else [
    {{"kind": "issue", "id": "ACME-1", "href": "/issues/ACME-1", "title": "The live build"}}
]
answers = {{
    "/api/v2/search-results": {{
        "items": hits,
        "total": len(hits),
        "limit": 20,
        "offset": 0,
        "took_ms": 4,
        "query": {{"text": "which build is live"}},
        "filters": {{"project": project}} if project else {{}},
    }},
    "/api/v1/issues/ACME-1": {{"key": "ACME-1", "project": "ACME"}},
    "/api/v1/projects": [{{"key": "ACME", "name": "Acme"}}],
}}
json.dump(answers[asked.path], sys.stdout)
"""


class ReadCorpusTest(unittest.TestCase):
    def test_a_read_saves_each_search_in_the_form_the_server_loads(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        scratch = Path(directory.name)
        dispatch = scratch / "dispatch"
        dispatch.write_text(DISPATCH, encoding="utf-8")
        dispatch.chmod(0o755)
        questions = scratch / "questions.tsv"
        questions.write_text(
            "kind\tproject\twords\twhere\n"
            "fact\tACME\twhich build is live\tdispatch://ACME-1\n"
            "fact\t\twhich build is live\tdispatch://ACME-1\n",
            encoding="utf-8",
        )
        done = subprocess.run(
            [
                "bash",
                str(SCRIPT),
                "read",
                "--questions",
                str(questions),
                "--meaning-query",
                "the running version",
                "--meaning-project",
                "ACME",
                "--meaning-hit",
                "/issues/ACME-1",
                "--reads",
                "1",
                "--out",
                str(scratch / "corpus"),
            ],
            env={
                "PATH": os.environ["PATH"],
                "HOME": str(scratch),
                "TMPDIR": str(scratch),
                "CARD_QUESTIONS_API": str(dispatch),
            },
            cwd=scratch,
            stdin=subprocess.DEVNULL,
            text=True,
            capture_output=True,
            check=False,
        )
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        frozen = (scratch / "corpus" / "frozen-search.jsonl").read_text(encoding="utf-8")
        saved = {
            line["project"]: [read["answer"] for read in line["reads"]]
            for line in map(json.loads, frozen.splitlines())
        }
        hit = {
            "kind": "issue",
            "id": "ACME-1",
            "href": "/issues/ACME-1",
            "title": "The live build",
        }
        answered = {
            "results": [hit],
            "total": 1,
            "limit": 20,
            "offset": 0,
            "took_ms": 4,
            "query": {"text": "which build is live"},
        }
        self.assertEqual(
            saved,
            {
                "ACME": [{**answered, "filters": {"project": "ACME"}}],
                "": [{**answered, "filters": {}}],
            },
        )


if __name__ == "__main__":
    unittest.main()
