"""Exercise the search runner and analyzer as programs, with a stand-in Dispatch for the runner."""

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
from types import SimpleNamespace
from urllib.parse import parse_qs, urlsplit
from unittest.mock import Mock, patch

import run_search
from dispatch_read import DispatchRefused, ReadOnlyDispatch


SCRIPTS = Path(__file__).resolve().parent
ARTIFACT = "00000000-0000-0000-0000-000000000001"
ASK = "00000000-0000-0000-0000-000000000002"
DOCUMENT_PATH = f"/api/v1/artifacts/{ARTIFACT}/versions/1"
ASK_PATH = f"/api/v1/asks/{ASK}"
SEARCH_PATH = "/api/v1/search/results"
MARKDOWN = "# Shipping\n\n- Check the `parcel` label.\n"
DOCUMENT_QUERY = "Check the parcel label."
QUESTION = "When is the parcel from ACME-1 due?"
ASK_QUERY = "When is the parcel from due?"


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
        self.server.requests.append((url.path, parse_qs(url.query, keep_blank_values=True),
                                     self.headers.get("User-Agent")))
        if self.headers.get("Authorization") != "Bearer stand-in-token":
            status, answer = 401, {"error": "missing bearer"}
        elif url.path == SEARCH_PATH and self.server.search_answers:
            status, answer = self.server.search_answers.pop(0)
        else:
            status, answer = self.server.routes.get(url.path, (404, {"error": "not found"}))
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


def case(case_id, *, question=False, query=None, **source_changes):
    if question:
        text, expected = QUESTION, ASK_QUERY
        source = {"kind": "ask", "ask_id": ASK}
        kind, answer_kind, answer_id = 3, "ask", ASK
    else:
        text, expected = MARKDOWN, DOCUMENT_QUERY
        source = {"kind": "document", "artifact_id": ARTIFACT, "version": 1}
        kind, answer_kind, answer_id = 1, "issue", "ACME-1"
    source.update(offset=0, length=len(text))
    source.update(source_changes)
    return {"case_id": case_id, "source": source, "kind": kind, "issue": "ACME-1",
            "answer_kind": answer_kind, "answer_id": answer_id,
            "sha256": hashlib.sha256((expected if query is None else query).encode()).hexdigest()}


class MeasureTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.server = self.start_server({
            DOCUMENT_PATH: (200, {"markdown": MARKDOWN}),
            ASK_PATH: (200, {"ask": {"question": QUESTION}}),
            SEARCH_PATH: (200, {"results": [{"kind": "issue", "id": "ACME-1"},
                                            {"kind": "ask", "id": ASK}],
                                "total": 2, "took_ms": 120}),
        })

    def start_server(self, routes):
        server = ThreadingHTTPServer(("127.0.0.1", 0), StandInDispatch)
        self.addCleanup(server.server_close)
        server.requests, server.search_answers, server.routes = [], [], routes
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

    def paced_measure(self, cases, *arguments):
        args, env = self.command(cases, *arguments, "--pace", "0.3")
        starts = []
        measure = run_search.measure

        def record(dispatch, case, query, limit, mode, start_search):
            def start():
                recorded = start_search()
                starts.append(recorded)
                return recorded

            return measure(dispatch, case, query, limit, mode, start)

        with (patch.dict(os.environ, env, clear=True), patch.object(sys, "argv", ["run_search.py", *args]),
              patch("run_search.time", FakeClock()), patch("run_search.measure", side_effect=record)):
            run_search.main()
        return self.rows(), sorted(starts)

    def test_full_omits_keywords_only_and_the_default_sends_true(self):
        for mode, arguments, extra_query in (
            ("full", ("--mode", "full"), {}),
            ("keywords_only", (), {"keywords_only": ["true"]}),
        ):
            with self.subTest(mode=mode):
                self.server.requests.clear()
                row = self.measure([case("document")], *arguments, "--limit", "17")["document"]
                self.assertEqual(row["mode"], mode)
                self.assertEqual(row["rank"], 1)
                searches = [query for path, query, _ in self.server.requests if path == SEARCH_PATH]
                self.assertEqual(searches, [{"q": [DOCUMENT_QUERY], "limit": ["17"], **extra_query}])

    def test_reads_case_texts_once_checks_hashes_and_identifies_every_request(self):
        second_path = f"/api/v1/artifacts/{ARTIFACT}/versions/2"
        self.server.routes[second_path] = (200, {"markdown": "Print a shipping label."})
        rows = self.measure([
            case("document"), case("moved", query="The old label."),
            case("second-version", version=2, query="Print a shipping label."),
            case("ask", question=True), case("ask-again", question=True),
        ], "--mode", "full")
        self.assertEqual(rows["moved"], {"case_id": "moved", "mode": "full",
                                         "refused": "the text has moved since the descriptor was built"})
        self.assertEqual(rows["document"]["rank"], 1)
        self.assertEqual(rows["ask"]["rank"], 2)
        reads, searches = [], []
        for path, query, user_agent in self.server.requests:
            self.assertEqual(user_agent, "dispatch-search-quality/1", path)
            if path == SEARCH_PATH:
                searches.append(query["q"][0])
            else:
                reads.append(path)
        self.assertCountEqual(reads, [DOCUMENT_PATH, second_path, ASK_PATH])
        self.assertCountEqual(searches, [DOCUMENT_QUERY, "Print a shipping label.", ASK_QUERY, ASK_QUERY])

    def test_a_missing_or_forbidden_read_refuses_the_case_without_searching(self):
        del self.server.routes[DOCUMENT_PATH], self.server.routes[ASK_PATH]
        forbidden_ask = "00000000-0000-0000-0000-000000000003"
        forbidden_path = f"/api/v1/asks/{forbidden_ask}"
        self.server.routes[forbidden_path] = (403, {"error": "forbidden"})
        rows = self.measure([case("document"), case("ask", question=True),
                             case("forbidden", question=True, ask_id=forbidden_ask),
                             case("forbidden-again", question=True, ask_id=forbidden_ask)])
        self.assertEqual(rows["document"]["refused"], "the deployment holds no such document version")
        self.assertEqual(rows["ask"]["refused"], "the deployment holds no such ask")
        for case_id in ("forbidden", "forbidden-again"):
            self.assertIn("403", rows[case_id]["refused"])
        self.assertTrue(all(row["mode"] == "keywords_only" for row in rows.values()))
        self.assertCountEqual([path for path, *_ in self.server.requests],
                              [DOCUMENT_PATH, ASK_PATH, forbidden_path])

    def test_invalid_ids_never_reach_a_read_path(self):
        for descriptor in (case("document", artifact_id="deadbeef"),
                           case("ask", question=True, ask_id="../recent")):
            with self.subTest(source=descriptor["source"]):
                result = self.run_search([descriptor])
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("not a uuid", result.stderr)
                self.assertEqual(self.server.requests, [])

    def test_a_search_error_row_has_its_mode_and_its_status_alone(self):
        for status, label, searches in ((429, "DispatchRefused 429", 1), (503, "DispatchUnanswered 503", 2)):
            with self.subTest(status=status):
                self.server.requests.clear()
                self.server.routes[SEARCH_PATH] = (status, {"error": "no answer"})
                row = self.measure([case("document")], "--mode", "full")["document"]
                self.assertEqual(row["error"], label)
                self.assertEqual(row["mode"], "full")
                self.assertNotIn("rank", row)
                # The error's message names the request, which quotes the query.
                self.assertNotIn(DOCUMENT_QUERY.split()[0], json.dumps(row))
                self.assertEqual([path for path, *_ in self.server.requests].count(SEARCH_PATH), searches)

    def test_pace_spaces_search_starts_across_workers_and_warmup(self):
        rows, starts = self.paced_measure([case("document"), case("ask", question=True)],
                                          "--workers", "2", "--warmup")
        self.assertEqual(len(rows), 2)
        self.assertEqual(len(starts), 4)
        for before, after in zip(starts, starts[1:]):
            self.assertAlmostEqual(after - before, 0.3)

    def test_pace_spaces_retry_and_next_search(self):
        self.server.search_answers = [(500, {"error": "try again"})]
        rows, starts = self.paced_measure([case("document"), case("ask", question=True)], "--workers", "1")
        self.assertEqual([rows[key]["rank"] for key in ("document", "ask")], [1, 2])
        searches = [query["q"][0] for path, query, _ in self.server.requests if path == SEARCH_PATH]
        self.assertEqual(searches, [DOCUMENT_QUERY, DOCUMENT_QUERY, ASK_QUERY])
        first, retry, next_search = starts
        self.assertAlmostEqual(retry - first, 0.3)
        self.assertAlmostEqual(next_search - retry, 0.3)

    def test_retry_wall_time_excludes_the_first_try_and_wait(self):
        dispatch = Mock()
        dispatch.get.side_effect = [RuntimeError("unanswered"), {"results": [], "took_ms": 8}]
        start_search = Mock(side_effect=[1, 5])
        with patch("run_search.time", SimpleNamespace(monotonic=lambda: 5.025)):
            row = run_search.measure(dispatch, case("document"), DOCUMENT_QUERY, 50, "full", start_search)
        self.assertEqual(row["wall_ms"], 25.0)
        self.assertEqual(row["took_ms"], 8)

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


class AnalyzeTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))

    def analyze(self, rows, serial=None):
        def write(filename, run):
            path = self.directory / filename
            path.write_text("".join(json.dumps(row) + "\n" for row in run))
            return str(path)

        arguments = [write("main.jsonl", rows)]
        if serial is not None:
            arguments += ["--serial", write("serial.jsonl", serial)]
        return subprocess.run([sys.executable, "-B", str(SCRIPTS / "analyze.py"), *arguments],
                              capture_output=True, text=True, timeout=15)

    def passing_floors(self, **fields):
        # Enough rows of each kind to clear the minimum, with every answer first.
        return [{"kind": kind, "rank": 1, "took_ms": 120, **fields}
                for kind, count in ((1, 278), (3, 435)) for _ in range(count)]

    def test_percentile_uses_nearest_rank_for_decimal_fractions(self):
        from analyze import percentile

        cases = [
            (list(range(1, 21)), .95, 19),
            ([1, 2], .50, 1),
            ([10, 20, 30], .50, 20),
            ([42], .95, 42),
            (list(range(1, 101)), .07, 7),
            ([10, 20], 0, 10),
            ([10, 20], 1, 20),
            ([10, 20], -.1, 10),
            ([10, 20], 1.1, 20),
        ]
        for values, fraction, expected in cases:
            with self.subTest(values=values, fraction=fraction):
                self.assertEqual(percentile(values, fraction), expected)

    def test_serial_latency_uses_nearest_rank_for_even_samples(self):
        for values, p50, p95 in (([100, 101], 100, 101), (list(range(1, 21)), 10, 19)):
            with self.subTest(values=values):
                serial = [{"kind": 1, "rank": 1, "took_ms": value} for value in values]
                result = self.analyze(self.passing_floors(), serial)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertRegex(result.stdout,
                                 rf"took_ms\s+every case\s+n={len(values)}\s+p50=\s*{p50}\.0 ms"
                                 rf"\s+p95=\s*{p95}\.0 ms\s+p99=\s*{values[-1]}\.0 ms")
                for name, expected in (("p50", p50), ("p95", p95)):
                    self.assertRegex(result.stdout,
                                     rf"keyword path\s+took_ms {name}\s+{expected}\.0 ms"
                                     rf" \(n={len(values)}\)")

    def test_keyword_serial_over_budget_fails_including_legacy_rows_without_mode(self):
        for fields in ({}, {"mode": "keywords_only"}):
            with self.subTest(fields=fields):
                rows = self.passing_floors(**fields)
                result = self.analyze(rows, rows)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn("mode: keywords_only", result.stdout.splitlines()[0])
                self.assertIn("keyword path took_ms p50 is 120.0 ms (n=713), above its ceiling of 100.0 ms",
                              result.stdout)

    def test_full_search_reports_serial_latency_without_asserting_the_keyword_budget(self):
        rows = self.passing_floors(mode="full")
        result = self.analyze(rows, rows)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("mode: full", result.stdout.splitlines()[0])
        section = result.stdout.split("== full-search latency:", 1)[1]
        self.assertRegex(section, r"took_ms\s+full search\s+n=713\s+p50=\s*120\.0 ms"
                                  r"\s+p95=\s*120\.0 ms\s+p99=\s*120\.0 ms")
        self.assertIn("the budget is the keyword path's and is not asserted for a full-search run", section)
        self.assertNotIn("keyword path  took_ms", result.stdout)
        self.assertEqual(result.stdout.splitlines()[-1].strip(), "every floor held.")

    def test_full_search_still_requires_the_quality_floors(self):
        rows = self.passing_floors(mode="full", rank=None)
        result = self.analyze(rows, rows)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("kind 1  R@1 is 0.0%", result.stdout)
        self.assertIn("kind 3  R@1 is 0.0%", result.stdout)

    def test_rejects_mixed_modes_in_either_file_even_on_refused_rows(self):
        rows = self.passing_floors(mode="full")
        mixed = rows + [{"case_id": "missing", "refused": "not found"}]
        for main, serial in ((mixed, None), (rows, mixed)):
            result = self.analyze(main, serial)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("mixed modes: full, keywords_only", result.stderr)

    def test_rejects_a_serial_run_in_a_different_mode(self):
        result = self.analyze(self.passing_floors(), self.passing_floors(mode="full"))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("main run mode keywords_only differs from --serial run mode full", result.stderr)
