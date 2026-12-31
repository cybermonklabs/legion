"""Exercise the search runner against a local HTTP server."""

import gzip
import hashlib
import json
import tempfile
import threading
import time
import unittest
from datetime import datetime, timedelta
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit
from unittest.mock import patch

from dispatch_read import SEARCH_QUALITY_VERSION, SEARCH_USER_AGENT
from measure_test import FakeClock
from quality_run import RunRefused, read_saved_run, run_set
from quality_score import score_runs
from quality_set import Query, QuerySet
from stand_in_dispatch import problem, refusal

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
        status, body = refusal(self.path) or self.server.answers.pop(0)
        if status == 200 and isinstance(body, dict) and isinstance(body.get("items"), list):
            body = {"total": len(body["items"])} | body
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
            (500, {"error": "find a parcel", "items": [{"id": "ACME-9", "kind": "issue"}]}),
            (200, {"items": [{"id": "ACME-1", "kind": "issue", "owner": {"key": "ACME-1"},
                                "rank": 2.25, "snippet": "private result text"},
                               {"id": DOC, "kind": "document", "owner": {"project": "ACME"},
                                "rank": 0.75, "block_id": "b-parcel"}], "took_ms": 15, "degraded": "no vectors",
                    "rerank_fallback": "timed_out"}),
            (200, {"items": [], "took_ms": 9}),
        ]
        clock = FakeClock()
        origin = datetime.fromisoformat("2026-01-01T00:00:00+00:00")

        def now():
            return (origin + timedelta(seconds=clock.now)).isoformat().replace("+00:00", "Z")

        with patch("quality_run.time", clock), patch("quality_run._now", now):
            live = run_set(self.set_path, self.url, self.bearer, "full", 0.04, "trial", self.out,
                           commit="a" * 40, settings={"rerank": False}, limit=12, retry_wait_s=0.07)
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
            "limit": 12, "pace_s": 0.04, "commit": "a" * 40, "settings": {"rerank": False},
        }})
        self.assertEqual([first["id"], second["id"]], ["Q1", "Q2"])
        self.assertEqual(set(first), {"id", "results", "requests"})
        self.assertEqual(first["results"], [
            {"kind": "issue", "id": "ACME-1", "owner": "ACME-1", "rank": 1, "score": 2.25, "block_id": None},
            {"kind": "document", "id": DOC, "owner": "ACME", "rank": 2, "score": 0.75, "block_id": "b-parcel"},
        ])
        for request, status, took, degraded, fallback, error in zip(
            first["requests"] + second["requests"], (500, 200, 200), (None, 15, 9),
            (None, "no vectors", None), (None, "timed_out", None), ("HTTPError 500", None, None), strict=True,
        ):
            self.assertEqual(request, {"at": request["at"], "wall_ms": request["wall_ms"], "status": status,
                                       "took_ms": took, "degraded": degraded, "rerank_fallback": fallback,
                                       "error": error})
            self.assertIs(type(request["wall_ms"]), float)
            self.assertGreaterEqual(request["wall_ms"], 0)
            self.assert_utc(request["at"])
        self.assert_utc(live.header["started_at"])
        self.assert_utc(live.header["ended_at"])
        self.assertEqual(len(self.server.requests), 3)
        for _, path, query, agent, bearer in self.server.requests:
            self.assertEqual(path, "/api/v2/search-results")
            self.assertEqual(query["limit"], ["12"])
            self.assertNotIn("keywords_only", query)
            self.assertEqual(agent, SEARCH_USER_AGENT)
            self.assertEqual(bearer, "Bearer stand-in-token")
        first_start, retry_start, second_start = (
            datetime.fromisoformat(request["at"]) for request in first["requests"] + second["requests"]
        )
        self.assertGreaterEqual(retry_start - first_start, timedelta(seconds=0.07))
        self.assertGreaterEqual(second_start - retry_start, timedelta(seconds=0.04))
        self.assertLess(datetime.fromisoformat(live.header["started_at"]),
                        datetime.fromisoformat(live.header["ended_at"]))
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

        self.assertEqual(after.per_query["Q1"]["nDCG@10"], 1.0)
        self.assertEqual((after.degraded, after.rerank_fallback), (1, 1))

    def test_v3_run_saves_supported_query_ids_and_only_a_checked_block_reference(self):
        ids = ["A001", "P003", "0123456789abcdef0123456789abcdef",
               "01234567-89ab-4def-89ab-0123456789ab", "record_2026.12-26"]
        wording = "synthetic query wording mistaken for a block ID"
        write_rows(self.set_path, {"meta": {"version": 3}}, *(self.a | {"id": qid} for qid in ids))
        results = [{"kind": "document", "id": DOC, "owner": {"project": "ACME"}, "block_id": wording}]
        self.server.answers = [(200, {"items": results}) for _ in ids]
        run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
        raw = gzip.decompress(self.out.read_bytes())
        answers = [json.loads(row) for row in raw.splitlines()[1:]]
        self.assertEqual([row["id"] for row in answers], ids)
        self.assertNotIn(wording.encode(), raw)
        self.assertEqual([row["results"][0]["block_sha256"] for row in answers],
                         [hashlib.sha256(wording.encode()).hexdigest()] * len(ids))

    def test_v3_capture_keeps_only_checked_headers_and_request_values(self):
        write_rows(self.set_path, {"meta": {"version": 3}}, self.a)
        marker = "synthetic private capture wording"
        for field in ("label", "settings", "degraded", "rerank_fallback", "took_ms"):
            with self.subTest(field=field):
                body = {"items": [{"id": "ACME-1", "kind": "issue"}],
                        "degraded": "meaning_timeout", "rerank_fallback": "timed_out", "took_ms": 12}
                if field in body:
                    body[field] = marker
                self.server.answers = [(200, body)]
                path = self.directory / f"{field}.gz"
                run_set(self.set_path, self.url, self.bearer, "full", 0, marker if field == "label" else "trial",
                        path, settings={"title": marker} if field == "settings" else None)
                raw = gzip.decompress(path.read_bytes())
                self.assertNotIn(marker.encode(), raw)
                saved = read_saved_run(path)
                self.assertEqual(saved.lines[0]["results"][0]["id"], "ACME-1")
                receipt = saved.lines[0]["requests"][0]
                self.assertEqual(receipt["took_ms"], None if field == "took_ms" else 12)
                self.assertEqual(receipt["degraded"], True if field == "degraded" else "meaning_timeout")
                self.assertEqual(receipt["rerank_fallback"], True if field == "rerank_fallback" else "timed_out")

    def test_a_redirect_is_recorded_and_not_followed(self):
        write_rows(self.set_path, self.meta, self.a)
        self.server.answers = [(302, {}), (200, {"items": []})]
        run = run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual([route for _, route, *_ in self.server.requests], ["/api/v2/search-results"] * 2)
        self.assertEqual([row["status"] for row in run.lines[0]["requests"]], [302, 200])

    def test_a_search_that_says_the_program_is_wrong_ends_the_run_at_its_first_answer(self):
        write_rows(self.set_path, self.meta, self.a)
        malformed = "without a list of items and their total"
        for status, body, named in ((404, problem(404, "NO_ROUTE"), "NO_ROUTE"),
                                    (400, problem(400, "QUERY_KEY_UNKNOWN"), "QUERY_KEY_UNKNOWN"),
                                    (200, {"items": None, "total": 0}, malformed),
                                    (200, {"items": [], "total": None}, malformed), (200, [], malformed)):
            with self.subTest(status=status, body=body):
                self.server.requests.clear()
                self.server.answers = [(status, body)]
                with self.assertRaisesRegex(RunRefused, named):
                    run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
                self.assertEqual(len(self.server.requests), 1)
                self.assertFalse(self.out.exists())

    def test_a_blank_project_filter_is_left_out_of_the_search(self):
        blanks = ("", "  ", None)
        write_rows(self.set_path, self.meta,
                   *(self.b | {"id": f"Q{row}", "filters": {"project": blank}} for row, blank in enumerate(blanks)))
        self.server.answers = [(200, {"items": []}) for _ in blanks]
        run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual([query for _, _, query, *_ in self.server.requests],
                         [{"q": ["a box"], "limit": ["50"]}] * len(blanks))

    def assert_utc(self, text):
        self.assertTrue(text.endswith("Z"), text)
        self.assertEqual(datetime.fromisoformat(text[:-1] + "+00:00").utcoffset(), timedelta())
