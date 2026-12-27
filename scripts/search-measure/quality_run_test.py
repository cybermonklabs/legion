"""Exercise the search runner against a local HTTP server."""

import gzip
import json
import re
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
from quality_run import (AUTHOR_MAX_UNITS, ISSUE_STATUSES, RunRefused, SEARCH_KINDS, read_saved_run,
                        run_set)
from quality_score import score_runs
from quality_set import Query, QuerySet

SERVER_FILES = ("packages/envoy/internal/dispatch/api/search_request.go",
                "packages/envoy/internal/dispatch/api/search.go",
                "packages/envoy/internal/dispatch/model/model.go")


def server_source(name):
    """The server file this check reads, from the tool tree or the test's runfiles."""
    here = Path(__file__).resolve()
    found = next((root / name for root in here.parents if (root / name).exists()), None)
    if found is None:
        raise AssertionError(f"{name} is not beside this test: it is data of this target, so a "
                             f"missing file is a fault, not a silent pass")
    return found.read_text(encoding="utf-8")


class ServerRulesTest(unittest.TestCase):
    """The runner refuses what /api/v1/search/results refuses, so no run stops part way."""

    def test_the_status_vocabulary_is_the_servers(self):
        model = server_source(SERVER_FILES[2])
        block = model[model.index("IssueStatuses = []string{"):]
        statuses = re.findall(r'"([a-z_]+)"', block[:block.index("}")])
        triage = re.search(r'IssueStatusTriage = "([a-z_]+)"', model)
        self.assertIsNotNone(triage, "the server no longer names IssueStatusTriage")
        self.assertGreater(len(statuses) + 1, 5, "the status list read almost nothing")
        self.assertEqual(sorted(ISSUE_STATUSES), sorted({triage[1], *statuses}))

    def test_the_author_limit_is_the_servers(self):
        limit = re.search(r"searchAuthorMax\s+=\s+(\d+)", server_source(SERVER_FILES[1]))
        self.assertIsNotNone(limit, "the server no longer names searchAuthorMax")
        self.assertEqual(AUTHOR_MAX_UNITS, int(limit[1]))

    def test_the_author_pattern_is_one_run_of_non_space(self):
        pattern = re.search(r"searchAuthorPattern\s+=\s+regexp\.MustCompile\(`([^`]+)`\)",
                            server_source(SERVER_FILES[0]))
        self.assertIsNotNone(pattern, "the server no longer names searchAuthorPattern")
        self.assertEqual(pattern[1], r"^\S+$")

    def test_the_kind_vocabulary_is_the_servers(self):
        kinds = re.search(r"searchIndexedKinds = \[\.\.\.\]string\{([^}]*)\}", server_source(SERVER_FILES[1]))
        self.assertIsNotNone(kinds, "the server no longer declares searchIndexedKinds as an array literal")
        self.assertEqual(sorted(SEARCH_KINDS), sorted(re.findall(r':\s*"(\w+)"', kinds[1])))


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
        clock = FakeClock()
        origin = datetime.fromisoformat("2026-01-01T00:00:00+00:00")

        def now():
            return (origin + timedelta(seconds=clock.now)).isoformat().replace("+00:00", "Z")

        with patch("quality_run.time", clock), patch("quality_run._now", now):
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

    def test_a_redirect_is_recorded_and_not_followed(self):
        write_rows(self.set_path, self.meta, self.a)
        self.server.answers = [(302, {}), (200, {"results": []})]
        run = run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual([route for _, route, *_ in self.server.requests], ["/api/v1/search/results"] * 2)
        self.assertEqual([row["status"] for row in run.lines[0]["requests"]], [302, 200])

    def assert_utc(self, text):
        self.assertTrue(text.endswith("Z"), text)
        self.assertEqual(datetime.fromisoformat(text[:-1] + "+00:00").utcoffset(), timedelta())

    def test_a_recorded_searchs_status_author_and_since_reach_the_route(self):
        # A frozen set copies a person's search record's filters as recorded (quality_candidates.py),
        # so a query can narrow by status, author or since. /api/v1/search/results takes each, since
        # as updated_since (parseSearchFilters), the one window bound /api/v1 names.
        filters = {"project": "ACME", "status": "done", "author": "sami@theorem.dev",
                   "since": "2026-12-17T08:00:00Z"}
        write_rows(self.set_path, self.meta, {**self.a, "filters": filters})
        self.server.answers = [(200, {"results": []})]
        run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
        self.assertEqual(self.server.requests[0][2], {
            "q": ["find a parcel"], "limit": ["50"], "project": ["ACME"], "status": ["done"],
            "author": ["sami@theorem.dev"], "updated_since": ["2026-12-17T08:00:00Z"]})

    def test_the_route_s_boundary_values_pass(self):
        # The last value of each rule the route still takes: an author of 320 UTF-16 units, a status
        # at each end of the lifecycle, and the widest offsets.
        for filters in ({"author": "a" * 320}, {"author": "\U0001F600" * 160}, {"status": "triage"},
                        {"status": "done"}, {"since": "2024-02-29T23:59:59.999999999+23:59"},
                        {"since": "2026-12-17T00:00:00-23:59"}):
            with self.subTest(filters=filters):
                self.server.requests.clear()
                write_rows(self.set_path, self.meta, {**self.a, "filters": filters})
                self.server.answers = [(200, {"results": []})]
                run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
                self.assertEqual(len(self.server.requests), 1)

    def test_a_null_filter_names_nothing_and_sends_no_parameter(self):
        # Set v3 on INFRA-4896 holds 244 queries whose project is null: the search named no project.
        write_rows(self.set_path, self.meta,
                   {**self.a, "filters": {"project": None, "status": None, "author": None, "since": None}})
        self.server.answers = [(200, {"results": []})]
        run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
        self.assertEqual(self.server.requests[0][2], {"q": ["find a parcel"], "limit": ["50"]})

    def test_a_recorded_searchs_number_project_kinds_and_as_of_reach_the_route(self):
        # /api/v1/search/results also takes number_project, a repeated kind (parseSearchKinds) and
        # as_of (asOfGate), and a record keeps them as the route parsed them: the kinds it ranked in
        # the route's order (searchKinds.ranked) and the cut in RFC 3339 UTC.
        filters = {"number_project": "ACME", "kinds": ["issue", "document"], "as_of": "2026-12-17T08:00:00.123456Z"}
        write_rows(self.set_path, self.meta, {**self.b, "filters": filters})
        self.server.answers = [(200, {"results": []})]
        run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
        self.assertEqual(self.server.requests[0][2], {
            "q": ["a box"], "limit": ["50"], "number_project": ["ACME"], "kind": ["issue", "document"],
            "as_of": ["2026-12-17T08:00:00.123456Z"]})

    def test_a_filter_the_v1_route_cannot_replay_is_refused_before_any_request(self):
        # A record's until and several projects (projects, project_count) have no /api/v1 form:
        # the route takes one project and no window end, so a run that dropped one would answer a
        # different search than the person made.
        for name, value in (("until", "2026-12-18T00:00:00Z"), ("projects", ["ACME", "BETA"]),
                            ("project_count", 2)):
            with self.subTest(filter=name):
                write_rows(self.set_path, self.meta, {**self.a, "filters": {name: value}})
                with self.assertRaisesRegex(RunRefused, rf"Q1: unknown filter {name}"):
                    run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
                self.assertEqual(self.server.requests, [])

    def test_a_filter_value_the_route_would_refuse_is_refused_before_any_request(self):
        # Each is a value the route answers 400, which would stop the run part way.
        cases = (({"author": ["sami@theorem.dev"]}, "author"), ({"status": 3}, "status"),
                 ({"since": "last week"}, "since"), ({"since": "2026-12-17T08:00Z"}, "since"),
                 ({"since": "20261217T080000Z"}, "since"), ({"since": "2026-12-17T08:00:00+0530"}, "since"),
                 ({"since": "2026-12-17t08:00:00z"}, "since"), ({"since": "2026-12-17T25:00:00Z"}, "since"),
                 ({"as_of": "2026-12-17"}, "as_of"), ({"number_project": "acme"}, "number_project"),
                 ({"kinds": "issue"}, "kinds"), ({"kinds": []}, "kinds"), ({"kinds": ["issue", "party"]}, "kinds"),
                 ({"status": "bogus"}, "status"), ({"status": " done"}, "status"),
                 ({"author": "two words"}, "author"), ({"author": ""}, "author"), ({"author": "a" * 321}, "author"),
                 ({"author": "\U0001F600" * 161}, "author"), ({"author": "sami@theorem.dev\v"}, "author"),
                 ({"since": "2026-12-17T08:00:00+00:99"}, "since"), ({"since": "2026-13-17T08:00:00Z"}, "since"),
                 ({"since": "2026-02-29T08:00:00Z"}, "since"), ({"since": "2026-12-17T08:00:00,5Z"}, "since"),
                 ({"as_of": "0001-01-01T00:30:00+01:00"}, "as_of"))
        for filters, word in cases:
            with self.subTest(filters=filters):
                write_rows(self.set_path, self.meta, {**self.a, "filters": filters})
                with self.assertRaisesRegex(RunRefused, rf"Q1: .*{word}"):
                    run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
                self.assertEqual(self.server.requests, [])


    def test_rfc_3339_forms_the_route_takes_pass(self):
        for since in ("2026-12-17T08:00:00Z", "2026-12-17T08:00:00.123456789Z", "2026-12-17T08:00:00+05:30",
                      "2026-12-17T08:00:00.5-08:00"):
            with self.subTest(since=since):
                self.server.requests.clear()
                write_rows(self.set_path, self.meta, {**self.a, "filters": {"since": since}})
                self.server.answers = [(200, {"results": []})]
                run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
                self.assertEqual(self.server.requests[0][2]["updated_since"], [since])
