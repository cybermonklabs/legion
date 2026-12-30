"""Exercise the search runner against a local HTTP server."""

import gzip
import hashlib
import json
import re
import tempfile
import threading
import time
import unittest
import uuid
from datetime import datetime, timedelta
from http.server import BaseHTTPRequestHandler, HTTPServer
from itertools import pairwise
from pathlib import Path
from urllib.parse import parse_qs, urlsplit
from unittest.mock import patch

from dispatch_read import SEARCH_QUALITY_VERSION, SEARCH_USER_AGENT
from measure_test import FakeClock
from quality_run import PairedHeader, RunRefused, read_saved_run, run_paired_set, run_set
from quality_score import score_runs
from quality_set import Query, QuerySet

DOC = "00000000-0000-0000-0000-000000000001"
ARMS = "Dispatch-Meaning-Vector-Arms"


def write_rows(path, *rows):
    with gzip.open(path, "wt", encoding="utf-8") as stream:
        for row in rows:
            stream.write(json.dumps(row) + "\n")


def production_run(header, lines, *, pipeline, shape="meaning-every", steps=(), url="https://example.invalid"):
    """Give a hand-written saved run what a run of production for a gate saves: its server, --pace
    1, its /healthz reads, the search coverage and a search record with this pipeline_version for
    each answered search, holding these steps besides the common two."""
    commit = header.get("commit") or "a" * 40
    searches = [request for line in lines for request in line["requests"]]
    for request in searches:
        request["search_id"] = str(uuid.uuid4())
        request["record"] = {"shape": shape, "fallback_reason": None,
                             "steps": [{"name": "bm25_read", "outcome": "ok"}, {"name": "statement", "outcome": "ok"},
                                       *steps],
                             "embedder": "azure:text-embedding-3-large", "pipeline_version": pipeline}
    return {"started_at": "2026-12-01T00:00:00Z", "pace_s": 1.0, "url": url, "commit": commit, **header,
            "healthz": {"before": {"commit": commit}, "after": {"commit": commit}},
            "coverage": {"identity": "azure:text-embedding-3-large", "failed": 0, "lacking": 0,
                         "oldest_lacking_seconds": None, "read_at": "2026-12-01T01:00:00Z"},
            "search_records": {"searches": len(searches), "found": len(searches)}}, lines


class SearchHandler(BaseHTTPRequestHandler):
    def do_GET(self):
        url = urlsplit(self.path)
        self.server.requests.append((time.monotonic(), url.path, parse_qs(url.query),
                                     self.headers.get("User-Agent"), self.headers.get("Authorization")))
        status, body = self.server.answers.pop(0)
        self.send_response(status)
        if status == 302:
            self.send_header("Location", "/unexpected")
        self.end_headers()
        self.wfile.write(json.dumps(body).encode())

    def log_message(self, *_args):
        pass


class HeaderHandler(SearchHandler):
    def do_GET(self):
        self.server.arms.append(self.headers.get(ARMS))
        super().do_GET()


class RunnerTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.server = HTTPServer(("127.0.0.1", 0), HeaderHandler)
        self.server.arms = []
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
                                "rank": 0.75, "block_id": "b-parcel"}], "took_ms": 15, "degraded": "no vectors",
                    "rerank_fallback": "timed_out"}),
            (200, {"results": [], "took_ms": 9}),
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
            self.assertEqual(path, "/api/v1/search/results")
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

    def test_the_author_and_since_filters_go_to_the_search_and_another_filter_is_refused(self):
        since = "2026-11-01T00:00:00Z"
        filtered = {"id": "Q3", "text": "a label", "filters": {"author": "someone@example.invalid", "since": since}}
        write_rows(self.set_path, self.meta, self.a, filtered)
        self.server.answers = [(200, {"results": []}), (200, {"results": []})]
        run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
        self.assertEqual([row[2] for row in self.server.requests], [
            {"limit": ["50"], "q": ["find a parcel"], "project": ["ACME"]},
            {"limit": ["50"], "q": ["a label"], "author": ["someone@example.invalid"], "updated_since": [since]},
        ])
        for filters, problem in (({"status": "todo"}, "query Q3: unknown filter status"),
                                 ({"author": 7}, "query Q3: expected a string for the author filter"),
                                 ({"since": ["x"]}, "query Q3: expected a string for the since filter")):
            with self.subTest(filters=filters):
                write_rows(self.set_path, self.meta, self.a, filtered | {"filters": filters})
                with self.assertRaisesRegex(RunRefused, re.escape(problem)):
                    run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.directory / "refused.gz")
        self.assertEqual(len(self.server.requests), 2)

    def test_v3_run_saves_supported_query_ids_and_only_a_checked_block_reference(self):
        ids = ["A001", "P003", "0123456789abcdef0123456789abcdef",
               "01234567-89ab-4def-89ab-0123456789ab", "record_2026.12-26"]
        wording = "synthetic query wording mistaken for a block ID"
        write_rows(self.set_path, {"meta": {"version": 3}}, *(self.a | {"id": qid} for qid in ids))
        results = [{"kind": "document", "id": DOC, "owner": {"project": "ACME"}, "block_id": wording}]
        self.server.answers = [(200, {"results": results}) for _ in ids]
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
                body = {"results": [{"id": "ACME-1", "kind": "issue"}],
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
        self.server.answers = [(302, {}), (200, {"results": []})]
        run = run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual([route for _, route, *_ in self.server.requests], ["/api/v1/search/results"] * 2)
        self.assertEqual([row["status"] for row in run.lines[0]["requests"]], [302, 200])

    def assert_utc(self, text):
        self.assertTrue(text.endswith("Z"), text)
        self.assertEqual(datetime.fromisoformat(text[:-1] + "+00:00").utcoffset(), timedelta())

    def paired(self):
        return PairedHeader(ARMS, "on", "with-arms", self.directory / "with.gz")

    def fake_time(self):
        clock = FakeClock()
        origin = datetime.fromisoformat("2026-01-01T00:00:00+00:00")

        def now():
            return (origin + timedelta(seconds=clock.now)).isoformat().replace("+00:00", "Z")

        self.enterContext(patch("quality_run.time", clock))
        self.enterContext(patch("quality_run._now", now))

    @staticmethod
    def started(request):
        return datetime.fromisoformat(request["at"].replace("Z", "+00:00"))

    def test_a_paired_run_asks_each_query_on_both_sides_in_turn_and_saves_two_runs(self):
        write_rows(self.set_path, self.meta, self.a, self.b, {"id": "Q3", "text": "a crate", "filters": {}})
        self.server.answers = [(200, {"results": [{"id": f"ACME-{n}", "kind": "issue"}]}) for n in range(6)]
        without, arms = run_paired_set(self.set_path, self.url, self.bearer, "full", 0, "plain", self.out,
                                       self.paired(), commit="a" * 40)
        self.assertEqual([row[2]["q"] for row in self.server.requests],
                         [["find a parcel"]] * 2 + [["a box"]] * 2 + [["a crate"]] * 2)
        self.assertEqual(self.server.arms, [None, "on", "on", None, None, "on"])
        self.assertEqual([line["results"][0]["id"] for line in without.lines], ["ACME-0", "ACME-3", "ACME-4"])
        self.assertEqual([line["results"][0]["id"] for line in arms.lines], ["ACME-1", "ACME-2", "ACME-5"])
        for run, path, label, sent in ((without, self.out, "plain", False),
                                       (arms, self.directory / "with.gz", "with-arms", True)):
            self.assertEqual(read_saved_run(path), run)
            self.assertEqual(run.header["label"], label)
            self.assertEqual(run.header["commit"], "a" * 40)
            self.assertEqual(run.header["paired_header"], {"name": ARMS, "value": "on", "sent": sent})
            self.assertEqual([line["id"] for line in run.lines], ["Q1", "Q2", "Q3"])

    def test_a_paired_run_keeps_the_pace_between_any_two_searches(self):
        write_rows(self.set_path, self.meta, self.a, self.b)
        self.server.answers = [(200, {"results": []})] * 4
        self.fake_time()
        without, arms = run_paired_set(self.set_path, self.url, self.bearer, "full", 0.5, "plain", self.out,
                                       self.paired())
        starts = sorted(self.started(request) for run in (without, arms)
                        for line in run.lines for request in line["requests"])
        self.assertEqual(len(starts), 4)
        self.assertEqual([b - a for a, b in pairwise(starts)], [timedelta(seconds=0.5)] * 3)

    def test_a_failed_search_is_tried_again_and_saved_on_its_own_side_alone(self):
        write_rows(self.set_path, self.meta, self.a, self.b)
        hit = [{"id": "ACME-1", "kind": "issue"}]
        self.server.answers = [(200, {"results": hit}), (500, {}), (500, {}),
                               (503, {}), (200, {"results": hit}), (200, {"results": hit})]
        self.fake_time()
        without, arms = run_paired_set(self.set_path, self.url, self.bearer, "full", 0.1, "plain", self.out,
                                       self.paired(), retry_wait_s=2)
        self.assertEqual(self.server.arms, [None, "on", "on", "on", "on", None])
        self.assertEqual([[row["status"] for row in line["requests"]] for line in without.lines], [[200], [200]])
        self.assertEqual([[row["status"] for row in line["requests"]] for line in arms.lines], [[500, 500], [503, 200]])
        self.assertEqual(arms.lines[0]["results"], [])
        self.assertEqual([line["results"][0]["id"] for line in without.lines], ["ACME-1", "ACME-1"])
        for line in arms.lines:
            first, retry = map(self.started, line["requests"])
            self.assertGreaterEqual(retry - first, timedelta(seconds=2))
        before, after = self.started(arms.lines[1]["requests"][-1]), self.started(without.lines[1]["requests"][0])
        self.assertEqual(after - before, timedelta(seconds=0.1))
        self.assertEqual(read_saved_run(self.out), without)
        self.assertEqual(read_saved_run(self.directory / "with.gz"), arms)

    def test_a_paired_header_is_refused_unless_it_is_plain_and_not_the_programs_own(self):
        write_rows(self.set_path, self.meta, self.a)
        for name, value in (("User-Agent", "on"), ("authorization", "on"), (ARMS, "on\r\nX: y"), ("A B", "on"),
                            (ARMS, "")):
            with self.subTest(name=name, value=value), self.assertRaises(ValueError):
                run_paired_set(self.set_path, self.url, self.bearer, "full", 0, "plain", self.out,
                               PairedHeader(name, value, "with-arms", self.directory / "with.gz"))
        with self.assertRaises(ValueError):
            run_paired_set(self.set_path, self.url, self.bearer, "full", 0, "plain", self.out,
                           PairedHeader(ARMS, "on", "with-arms", self.out))
        self.assertEqual(self.server.requests, [])
