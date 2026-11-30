"""Exercise the search runner and its answer files against a local HTTP server."""

import gzip
import json
import os
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from datetime import datetime, timedelta
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

from dispatch_read import SEARCH_QUALITY_VERSION, SEARCH_USER_AGENT
from quality_run import RunRefused, read_baseline_answers, read_saved_run, run_set
from quality_score import score_runs
from quality_set import Query, QuerySet

DOC = "00000000-0000-0000-0000-000000000001"


def write_rows(path, *rows):
    with gzip.open(path, "wt", encoding="utf-8") as stream:
        for row in rows:
            stream.write(json.dumps(row) + "\n")


class SearchHandler(BaseHTTPRequestHandler):
    def do_GET(self):
        url = urlsplit(self.path)
        self.server.requests.append((time.monotonic(), url.path, parse_qs(url.query),
                                     self.headers.get("User-Agent"), self.headers.get("Authorization")))
        status, body = self.server.answers.pop(0)
        if status is None:
            # Close the connection without an HTTP response.
            return
        self.send_response(status)
        if status == 302:
            self.send_header("Location", "/unexpected")
        self.end_headers()
        self.wfile.write(json.dumps(body).encode())

    def log_message(self, *_args):
        pass


class RunnerTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.server = HTTPServer(("127.0.0.1", 0), SearchHandler)
        self.addCleanup(self.server.server_close)
        self.server.requests = []
        self.server.answers = []
        thread = threading.Thread(target=self.server.serve_forever, kwargs={"poll_interval": 0.02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(self.server.shutdown)
        self.url = f"http://127.0.0.1:{self.server.server_port}"
        self.set_path, self.out = self.directory / "set.gz", self.directory / "run.gz"
        self.bearer = self.directory / "bearer"
        self.bearer.write_text("stand-in-token\n", encoding="utf-8")
        self.meta = {"meta": {"version": 2}}
        self.a = {"id": "Q1", "text": "find a parcel", "filters": {"project": "ACME"}}
        self.b = {"id": "Q2", "text": "a box", "filters": {}}

    def test_retry_pace_saved_shape_and_scores(self):
        write_rows(self.set_path, self.meta, self.a, self.b)
        self.server.answers = [
            (500, {"error": "find a parcel", "results": [{"id": "ACME-9", "kind": "issue"}]}),
            (200, {"results": [{"id": "ACME-1", "kind": "issue", "owner": {"key": "ACME-1"},
                                "rank": 2.25, "snippet": "private result text"},
                               {"id": DOC, "kind": "document", "owner": {"project": "ACME"},
                                "rank": 0.75, "block_id": "b-parcel"}], "took_ms": 15, "degraded": "no vectors"}),
            (200, {"results": [], "took_ms": 9}),
        ]
        live = run_set(self.set_path, self.url, self.bearer, "full", 0.04, "trial", self.out,
                       commit="example", settings={"rerank": False}, limit=12, retry_wait_s=0.07)
        self.assertEqual(read_saved_run(self.out), live)
        with gzip.open(self.out, "rt", encoding="utf-8") as stream:
            raw = stream.read()
        self.assertNotIn("find a parcel", raw)
        self.assertNotIn("private result text", raw)
        self.assertNotIn("ACME-9", raw)
        header, first, second = map(json.loads, raw.splitlines())
        self.assertEqual(header, {"saved_run": {
            "label": "trial", "set_version": 2, "mode": "full", "program_version": SEARCH_QUALITY_VERSION,
            "started_at": live.header["started_at"], "ended_at": live.header["ended_at"],
            "limit": 12, "pace_s": 0.04, "commit": "example", "settings": {"rerank": False},
        }})
        self.assertEqual([first["id"], second["id"]], ["Q1", "Q2"])
        self.assertEqual(set(first), {"id", "results", "requests"})
        self.assertEqual(first["results"], [
            {"kind": "issue", "id": "ACME-1", "owner": "ACME-1", "rank": 1, "score": 2.25, "block_id": None},
            {"kind": "document", "id": DOC, "owner": "ACME", "rank": 2, "score": 0.75, "block_id": "b-parcel"},
        ])
        for request, status, took, degraded, error in zip(
            first["requests"] + second["requests"], (500, 200, 200), (None, 15, 9),
            (None, "no vectors", None), ("HTTPError 500", None, None), strict=True,
        ):
            self.assertEqual(request, {"at": request["at"], "wall_ms": request["wall_ms"], "status": status,
                                       "took_ms": took, "degraded": degraded, "error": error})
            self.assertIs(type(request["wall_ms"]), float)
            self.assertGreaterEqual(request["wall_ms"], 0)
            self.assert_utc(request["at"])
        self.assert_utc(live.header["started_at"])
        self.assert_utc(live.header["ended_at"])
        self.assertLess(live.header["started_at"], live.header["ended_at"])
        self.assertEqual(len(self.server.requests), 3)
        for _, path, query, agent, bearer in self.server.requests:
            self.assertEqual(path, "/api/v1/search/results")
            self.assertEqual(query["limit"], ["12"])
            self.assertNotIn("keywords_only", query)
            self.assertEqual(agent, SEARCH_USER_AGENT)
            self.assertEqual(bearer, "Bearer stand-in-token")
        first_start, retry_start, second_start = [row[0] for row in self.server.requests]
        self.assertGreaterEqual(retry_start - first_start, 0.065)
        self.assertGreaterEqual(second_start - retry_start, 0.035)
        self.assertEqual([row[2] for row in self.server.requests], [
            {"limit": ["12"], "q": ["find a parcel"], "project": ["ACME"]},
            {"limit": ["12"], "q": ["find a parcel"], "project": ["ACME"]},
            {"limit": ["12"], "q": ["a box"]},
        ])
        query_set = QuerySet({"version": 2}, [
            Query("Q1", "a", "find a parcel", False, "short", {}, "agent", True, [], {"issue:ACME-1": 2}),
            Query("Q2", "a", "a box", False, "short", {}, "agent", False, [], {}),
        ])
        grades = {("Q1", "issue:ACME-1"): 2, ("Q1", f"doc:{DOC}"): 0}
        before = score_runs(query_set, {"trial": live}, "judge", grades)["trial"]
        after = score_runs(query_set, {"trial": read_saved_run(self.out)}, "judge", grades)["trial"]
        self.assertEqual(after, before)
        # One relevant item first against an ideal order of that one item gives 3 / 3.
        self.assertEqual(after.per_query["Q1"]["nDCG@10"], 1.0)

    def test_a_redirect_is_recorded_and_not_followed(self):
        write_rows(self.set_path, self.meta, self.a)
        self.server.answers = [(302, {}), (200, {"results": []})]
        run = run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual([route for _, route, *_ in self.server.requests], ["/api/v1/search/results"] * 2)
        self.assertEqual([row["status"] for row in run.lines[0]["requests"]], [302, 200])

    def assert_utc(self, text):
        self.assertTrue(text.endswith("Z"), text)
        self.assertEqual(datetime.fromisoformat(text[:-1] + "+00:00").utcoffset(), timedelta())

    def test_unknown_filter_refused_before_any_request(self):
        write_rows(self.set_path, self.meta, self.a, {**self.b, "filters": {"kind": "issue"}})
        with self.assertRaisesRegex(RunRefused, r"Q2.*kind"):
            run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
        self.assertEqual(self.server.requests, [])
        self.assertFalse(self.out.exists())

    def test_transport_then_http_error_stops_the_run(self):
        write_rows(self.set_path, self.meta, self.a)
        self.server.answers = [(None, None), (429, {"error": "find a parcel"})]
        with self.assertRaisesRegex(RunRefused, r"^query Q1: last try HTTPError 429$"):
            run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual(len(self.server.requests), 2)
        self.assertFalse(self.out.exists())

    def test_a_last_try_that_is_not_a_5xx_stops_the_run_and_names_the_query(self):
        # SC2 of INFRA-6680's spec v11: only a 5xx answer counts as a failed search. A 4xx answer,
        # a redirect or a transport error on the last try is a fault of the run, such as an expired
        # token: the run stops there and names the query by its id, never by its text.
        third = {"id": "Q3", "text": "a crate", "filters": {}}
        for last in (401, 404, 429, 302, None):
            with self.subTest(last=last):
                self.server.requests.clear()
                write_rows(self.set_path, self.meta, self.a, self.b, third)
                self.server.answers = [(200, {"results": []}), (503, {}), (last, {}),
                                       (200, {"results": []}), (200, {"results": []})]
                with self.assertRaisesRegex(Exception, r"\bQ2\b") as stopped:
                    run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
                self.assertNotIn("a box", str(stopped.exception))
                self.assertEqual([row[2]["q"] for row in self.server.requests],
                                 [["find a parcel"], ["a box"], ["a box"]], "the run went on past the stop")

    def test_last_try_transport_error_names_the_query_and_leaves_no_run(self):
        write_rows(self.set_path, self.meta, self.a, self.b)
        self.server.answers = [(200, {"results": []}), (503, {}), (None, None)]
        with self.assertRaisesRegex(RunRefused, r"^query Q2: last try RemoteDisconnected$"):
            run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual(len(self.server.requests), 3)
        self.assertFalse(self.out.exists())

    def test_a_query_that_answered_5xx_on_both_tries_is_kept_and_the_run_goes_on(self):
        # The boundary of the rule above: a 5xx on both tries is a failed search, scored as an empty
        # answer, and the next query is still sent.
        write_rows(self.set_path, self.meta, self.a, self.b)
        self.server.answers = [(503, {}), (500, {}), (200, {"results": [{"id": "ACME-1", "kind": "issue"}]})]
        run = run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual([row["status"] for row in run.lines[0]["requests"]], [503, 500])
        self.assertEqual(run.lines[0]["results"], [])
        self.assertEqual([row["id"] for row in run.lines[1]["results"]], ["ACME-1"])

    def test_cli_keyword_mode(self):
        write_rows(self.set_path, self.meta, self.a)
        self.server.answers = [(200, {"results": []})]
        result = subprocess.run([
            sys.executable, "-B", str(Path(__file__).with_name("score_set.py")), "run", "--set", str(self.set_path),
            "--url", self.url, "--bearer-file", str(self.bearer), "--mode", "keywords_only", "--pace", "0",
            "--label", "trial", "--out", str(self.out), "--settings", '{"rerank":false}',
        ], env={**os.environ, "no_proxy": "127.0.0.1"}, capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.server.requests[0][2], {"q": ["find a parcel"], "limit": ["50"],
                                                       "project": ["ACME"], "keywords_only": ["true"]})
        saved = read_saved_run(self.out)
        self.assertEqual(saved.mode, "keywords_only")
        self.assertEqual(saved.header["settings"], {"rerank": False})
        self.assertNotIn("commit", saved.header)

    def test_baseline_rerun_replaces_only_failed_full_answer(self):
        def row(qid, mode, status, results):
            return {"id": qid, "mode": mode, "status": status, "results": results, "took_ms": 4,
                    "degraded": None, "ts": "2026-01-01T00:00:00Z"}

        write_rows(self.out, row("Q1", "full", 500, []), row("Q1", "keywords_only", 200, []),
                   row("Q2", "full", 200, [["issue:ACME-2", "ACME-2"]]),
                   row("Q2", "full_rerun", 200, [["issue:ACME-3", "ACME-3"]]),
                   row("Q1", "full_rerun", 200, [[f"doc:{DOC}", "ACME-1"]]))
        runs = read_baseline_answers(self.out)
        first, second = runs["full"].lines
        self.assertEqual([first["id"], second["id"]], ["Q1", "Q2"])
        self.assertEqual([request["status"] for request in first["requests"]], [500, 200])
        self.assertEqual(first["results"], [{"id": DOC, "kind": "document", "owner": "ACME-1",
                                             "rank": 1, "score": None, "block_id": None}])
        self.assertEqual(second["results"][0]["id"], "ACME-2")
        self.assertEqual(runs["keywords_only"].lines[0]["results"], [])
