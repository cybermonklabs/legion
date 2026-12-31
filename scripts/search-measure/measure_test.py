"""Guard search measurement output and authenticated redirects; share its test clock."""

import hashlib
import json
import os
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlsplit
from unittest.mock import patch

from dispatch_read import DispatchRefused, ReadOnlyDispatch
from stand_in_dispatch import problem, refusal


SCRIPTS = Path(__file__).resolve().parent
ARTIFACT = "00000000-0000-0000-0000-000000000001"
ASK = "00000000-0000-0000-0000-000000000002"
DOCUMENT_PATH = f"/api/v2/artifacts/{ARTIFACT}/versions/1"
ASK_PATH = f"/api/v2/asks/{ASK}"
SEARCH_PATH = "/api/v2/search-results"
MARKDOWN = "# Shipping\n\n- Check the `parcel` label.\n"
DOCUMENT_QUERY = "Check the parcel label."
QUESTION = "Which parcel label is checked?"


class FakeClock:
    def __init__(self):
        self.now = 0.0

    def monotonic(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


class StandInDispatch(BaseHTTPRequestHandler):
    def do_GET(self):
        url = urlsplit(self.path)
        self.server.requests.append(url.path)
        if self.headers.get("Authorization") != "Bearer stand-in-token":
            status, answer = 401, {"error": "missing bearer"}
        elif url.path.startswith("/api/") and (refused := refusal(self.path)):
            status, answer = refused
        else:
            status, answer = self.server.routes.get(url.path, (404, problem(404, "NO_ROUTE")))
        body = json.dumps(answer).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        if status == 302:
            self.send_header("Location", answer["location"])
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_args):
        pass


def ask_case(case_id):
    return {"case_id": case_id, "source": {"kind": "ask", "ask_id": ASK, "offset": 0, "length": len(QUESTION)},
            "kind": 2, "issue": "ACME-1", "answer_kind": "ask", "answer_id": ASK,
            "sha256": hashlib.sha256(QUESTION.encode()).hexdigest()}


def case(case_id):
    text = MARKDOWN
    source = {"kind": "document", "artifact_id": ARTIFACT, "version": 1}
    kind, answer_kind, answer_id = 1, "issue", "ACME-1"
    source.update(offset=0, length=len(text))
    return {"case_id": case_id, "source": source, "kind": kind, "issue": "ACME-1",
            "answer_kind": answer_kind, "answer_id": answer_id,
            "sha256": hashlib.sha256(DOCUMENT_QUERY.encode()).hexdigest()}


class MeasureTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.server = self.start_server({
            DOCUMENT_PATH: (200, {"markdown": MARKDOWN}),
            ASK_PATH: (200, {"id": ASK, "question": QUESTION}),
            SEARCH_PATH: (200, {"items": [{"kind": "issue", "id": "ACME-1"},
                                          {"kind": "ask", "id": ASK}],
                                "total": 2, "took_ms": 120}),
        })

    def start_server(self, routes):
        server = ThreadingHTTPServer(("127.0.0.1", 0), StandInDispatch)
        self.addCleanup(server.server_close)
        server.requests, server.routes = [], routes
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        return server

    def command(self, cases, *arguments):
        inputs, output = self.directory / "cases.json", self.directory / "run.jsonl"
        inputs.write_text(json.dumps(cases))
        output.unlink(missing_ok=True)
        env = {**os.environ, "DISPATCH_TOKEN": "stand-in-token", "no_proxy": "127.0.0.1"}
        for name in ("FIXTURE_DATABASE_URL", "DISPATCH_TOKEN_FILE"):
            env.pop(name, None)
        args = ["--cases", str(inputs), "--url", f"http://127.0.0.1:{self.server.server_port}",
                "--out", str(output), *arguments]
        return args, env

    def run_search(self, cases, *arguments):
        args, env = self.command(cases, *arguments)
        return subprocess.run([sys.executable, "-B", str(SCRIPTS / "run_search.py"), *args],
                              env=env, capture_output=True, text=True, timeout=15)

    def measure(self, cases, *arguments):
        result = self.run_search(cases, *arguments)
        self.assertEqual(result.returncode, 0, result.stderr)
        return self.rows()

    def rows(self):
        return {row["case_id"]: row for row in map(json.loads, (self.directory / "run.jsonl").read_text().splitlines())}

    def test_a_document_case_and_an_ask_case_each_find_their_answers_rank(self):
        rows = self.measure([case("document"), ask_case("ask")])
        self.assertEqual({name: (row["rank"], row["total"], row["took_ms"]) for name, row in rows.items()},
                         {"document": (1, 2, 120), "ask": (2, 2, 120)})

    def test_a_version_dispatch_does_not_hold_is_refused_and_a_read_it_does_not_serve_ends_the_run(self):
        self.server.routes[DOCUMENT_PATH] = (404, problem(404, "VERSION_NOT_FOUND"))
        self.assertEqual(self.measure([case("document")])["document"]["refused"],
                         "the deployment holds no such document version")
        (self.directory / "run.jsonl").unlink()
        for status, code in ((404, "NO_ROUTE"), (400, "QUERY_KEY_UNKNOWN")):
            with self.subTest(code=code):
                self.server.routes[DOCUMENT_PATH] = (status, problem(status, code))
                result = self.run_search([case("document")])
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(code, result.stderr)
                self.assertFalse((self.directory / "run.jsonl").exists())

    def test_a_search_that_says_the_program_is_wrong_ends_the_run_with_no_row(self):
        malformed = "answered 200 without a list of items"
        for status, answer, named in ((404, problem(404, "NO_ROUTE"), "NO_ROUTE"),
                                      (400, problem(400, "QUERY_KEY_UNKNOWN"), "QUERY_KEY_UNKNOWN"),
                                      (200, {"total": 0}, malformed), (200, {"items": None, "total": 0}, malformed),
                                      (200, {"items": {}, "total": 0}, malformed), (200, [], malformed)):
            with self.subTest(status=status, answer=answer):
                self.server.routes[SEARCH_PATH] = (status, answer)
                result = self.run_search([case("document")])
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(named, result.stderr)
                self.assertNotIn("parcel", result.stderr)
                self.assertEqual(self.rows(), {})

    def test_a_search_error_row_has_its_mode_and_its_status_alone(self):
        for status, label, searches in ((429, "DispatchRefused 429", 1), (503, "DispatchUnanswered 503", 2)):
            with self.subTest(status=status):
                self.server.requests.clear()
                self.server.routes[SEARCH_PATH] = (status, {"error": "no answer"})
                row = self.measure([case("document")], "--mode", "full")["document"]
                self.assertEqual(row["error"], label)
                self.assertEqual(row["mode"], "full")
                self.assertNotIn("rank", row)

                self.assertNotIn(DOCUMENT_QUERY.split()[0], json.dumps(row))
                self.assertEqual(self.server.requests.count(SEARCH_PATH), searches)

    def test_a_full_search_row_says_when_the_server_kept_the_fused_order(self):
        for fallback in (None, "timed_out", "failed"):
            with self.subTest(fallback=fallback):
                answer = {"items": [{"kind": "issue", "id": "ACME-1"}], "total": 1, "took_ms": 120}
                if fallback:
                    answer["rerank_fallback"] = fallback
                self.server.routes[SEARCH_PATH] = (200, answer)
                row = self.measure([case("document")], "--mode", "full")["document"]
                self.assertEqual(row["rank"], 1)
                self.assertEqual(row["rerank_fallback"], fallback)

    def test_authenticated_reads_follow_only_same_origin_redirects(self):
        other = self.start_server({})
        self.server.routes["/same"] = (302, {"location": DOCUMENT_PATH})
        self.server.routes["/other"] = (302, {"location": f"http://127.0.0.1:{other.server_port}/parcel"})
        with patch.dict(os.environ, no_proxy="127.0.0.1"):
            client = ReadOnlyDispatch(f"http://127.0.0.1:{self.server.server_port}", token="stand-in-token")
            self.assertEqual(client.get("/same"), {"markdown": MARKDOWN})
            self.assertEqual(json.loads(client.get_bytes("/same")), {"markdown": MARKDOWN})
            for read in (client.get, client.get_bytes):
                with self.assertRaisesRegex(DispatchRefused, "^302: redirect to another origin$") as refusal:
                    read("/other")
                self.assertEqual(refusal.exception.status, 302)
        self.assertEqual(other.requests, [])


