"""Exercise the search runner and its answer files against a local HTTP server."""

import gzip
import json
import os
import socketserver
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
from unittest.mock import patch

from dispatch_read import SEARCH_QUALITY_VERSION, SEARCH_USER_AGENT
from measure_test import FakeClock
from quality_dispatch import read_seeded_items
from quality_run import RunRefused, read_baseline_answers, read_saved_run, run_set
from quality_score import score_runs
from quality_set import Query, QuerySet, SetRefused, read_set, select_half
from quality_set_test import ISSUE, agent, data, header, held_out
from score_set import main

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
        self.wfile.write(body if isinstance(body, bytes) else json.dumps(body).encode())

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
                 ({"kinds": "issue"}, "kinds"), ({"kinds": []}, "kinds"), ({"kinds": ["issue", "party"]}, "kinds"))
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

    def test_transport_then_http_error_stops_the_run(self):
        write_rows(self.set_path, self.meta, self.a)
        self.server.answers = [(None, None), (429, {"error": "find a parcel"})]
        with self.assertRaisesRegex(RunRefused, r"^query Q1: last try HTTPError 429$"):
            run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual(len(self.server.requests), 2)
        self.assertFalse(self.out.exists())

    def test_a_last_try_that_is_not_a_5xx_stops_the_run_and_names_the_query(self):
        # A 4xx, redirect or transport error on the last try stops the run.
        # The error names the query by ID, not by text.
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

    def test_bad_200_names_the_query_and_leaves_no_run(self):
        for body, reason in ((b"{", "with invalid JSON"), ([], "without an object")):
            with self.subTest(body=body):
                write_rows(self.set_path, self.meta, self.a, self.b)
                self.server.answers = [(200, {"results": []}), (200, body)]
                with self.assertRaisesRegex(RunRefused, rf"^query Q2: search answered 200 {reason}$"):
                    run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
                self.assertFalse(self.out.exists())
                self.assertEqual(self.server.answers, [])

    def test_saved_run_and_seeded_items_share_json_lines_diagnostics(self):
        items = self.directory / "items.jsonl"
        seed = {"item": "issue:ACME-1", "kind": "issue", "id": "ACME-1", "owner": "ACME-1", "text": "parcel"}
        header = {"saved_run": {"mode": "full", "set_version": 2}}
        for bad_line, reason in (("{", "invalid JSON"), ("[]", "expected an object")):
            with self.subTest(bad_line=bad_line):
                items.write_text(json.dumps(seed) + "\n" + bad_line + "\n", encoding="utf-8")
                with gzip.open(self.out, "wt", encoding="utf-8") as stream:
                    stream.write(json.dumps(header) + "\n" + bad_line + "\n")
                with self.assertRaisesRegex(SetRefused, rf"^items line 2: {reason}$"):
                    read_seeded_items(items)
                with self.assertRaisesRegex(RunRefused, rf"^saved run line 2: {reason}$"):
                    read_saved_run(self.out)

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

    def test_tuning_requires_canonical_selection_and_validates_held_out_rows(self):
        tuning_id = next(qid for n in range(1, 20) if not held_out(qid := f"A{n:03d}"))
        held_id = next(qid for n in range(1, 20) if held_out(qid := f"A{n:03d}"))
        invalid = agent(held_id, pool={"issue:ACME-99": 4}, opened=[])
        cases = (
            (None, "canonical"),
            (data(agent(tuning_id), invalid, meta=header(frozen=False)), "grade"),
            (data(agent(held_id), meta=header(frozen=False)), "no tuning queries"),
        )
        for payload, reason in cases:
            with self.subTest(reason=reason):
                if payload is None:
                    write_rows(self.set_path, self.meta, self.a)
                else:
                    self.set_path.write_bytes(payload)
                with self.assertRaisesRegex((RunRefused, SetRefused), reason):
                    run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out,
                            half="tuning", set_issue=ISSUE)
                self.assertEqual(self.server.requests, [])
                self.assertFalse(self.out.exists())

    def test_a_tuning_read_refuses_a_duplicated_held_out_query_id(self):
        # The same file read whole refuses the repeated id, and a read of the tuning half skips the
        # held-out line only after it has counted its id, so the half read refuses it too.
        tuning_id = next(qid for n in range(1, 20) if not held_out(qid := f"A{n:03d}"))
        held_id = next(qid for n in range(1, 20) if held_out(qid := f"A{n:03d}"))
        tuning = select_half(read_set(data(agent(tuning_id), agent(held_id)), ISSUE), "tuning")
        line = {"requests": [{"status": 200}], "results": []}
        write_rows(self.out, {"saved_run": {"mode": "full", "set_version": 1}},
                   {"id": held_id, **line}, {"id": held_id, **line}, {"id": tuning_id, **line})
        for query_set in (None, tuning):
            with self.subTest(half="all" if query_set is None else "tuning"):
                with self.assertRaisesRegex(RunRefused, r"^saved run line 3: expected a unique query id$"):
                    read_saved_run(self.out, query_set=query_set)

    def test_canonical_all_validates_held_out_data_and_tuning_skips_unrunnable_held_out_filters(self):
        tuning_id = next(qid for n in range(1, 20) if not held_out(qid := f"A{n:03d}"))
        held_id = next(qid for n in range(1, 20) if held_out(qid := f"A{n:03d}"))
        self.set_path.write_bytes(data(agent(tuning_id), agent(held_id, **{"class": "long"}),
                                       meta=header(frozen=False)))
        with self.assertRaisesRegex(SetRefused, "stored class"):
            run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, set_issue=ISSUE)
        self.assertEqual(self.server.requests, [])
        self.set_path.write_bytes(data(agent(tuning_id), agent(held_id, filters={"unknown": True}),
                                       meta=header(frozen=False)))
        self.server.answers = [(200, {"results": []})]
        saved = run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out,
                        half="tuning", set_issue=ISSUE)
        self.assertEqual([line["id"] for line in saved.lines], [tuning_id])
        self.assertEqual(len(self.server.requests), 1)

    def test_cli_limit_refuses_outside_existing_bounds_before_requests(self):
        write_rows(self.set_path, self.meta, self.a)
        for limit in ("0", "51"):
            with self.subTest(limit=limit), patch("sys.stderr"):
                self.assertEqual(main([
                    "run", "--set", str(self.set_path), "--url", self.url, "--bearer-file", str(self.bearer),
                    "--mode", "full", "--pace", "0", "--label", "trial", "--out", str(self.out), "--limit", limit,
                ]), 1)
        self.assertEqual(self.server.requests, [])
        self.assertFalse(self.out.exists())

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


class ProxyRunnerTest(unittest.TestCase):
    """The runner's route through a stand-in `dispatch proxy` socket: a session that holds a broker
    token, as INFRA's controller does, has no bearer file, so it reads DISPATCH_URL through the
    proxy, which adds the session's token (dispatch_read.py)."""

    DISPATCH_URL = "https://dispatch.example.invalid"

    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.socket = str(self.directory / "socket")
        self.proxy = self.serve(socketserver.ThreadingUnixStreamServer(self.socket, SearchHandler))
        self.set_path, self.out = self.directory / "set.gz", self.directory / "run.gz"
        write_rows(self.set_path, {"meta": {"version": 2}},
                   {"id": "Q1", "text": "find a parcel", "filters": {"project": "ACME"}},
                   {"id": "Q2", "text": "a box", "filters": {}})
        # clear=True: no DISPATCH_TOKEN, no DISPATCH_TOKEN_FILE and no HTTP proxy reach the runner.
        self.enterContext(patch.dict(os.environ, {"DISPATCH_URL": self.DISPATCH_URL,
                                                  "DISPATCH_PROXY_SOCKET": self.socket}, clear=True))

    def serve(self, server):
        self.addCleanup(server.server_close)
        server.requests, server.answers = [], []
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        return server

    def test_without_a_bearer_file_the_run_reads_dispatch_url_through_the_proxy(self):
        self.proxy.answers = [(200, {"results": [{"id": "ACME-1", "kind": "issue", "owner": {"key": "ACME-1"}}],
                                     "took_ms": 7}),
                              (200, {"results": [], "degraded": "no vectors"})]
        run = run_set(self.set_path, self.DISPATCH_URL + "/", None, "keywords_only", 0, "trial", self.out)
        self.assertEqual([route for _, route, *_ in self.proxy.requests], ["/api/v1/search/results"] * 2)
        self.assertEqual(self.proxy.requests[0][2], {"q": ["find a parcel"], "limit": ["50"], "project": ["ACME"],
                                                     "keywords_only": ["true"]})
        self.assertEqual({(agent, bearer) for *_, agent, bearer in self.proxy.requests}, {(SEARCH_USER_AGENT, None)})
        self.assertEqual([[(r["status"], r["took_ms"], r["degraded"], r["error"]) for r in line["requests"]]
                          for line in run.lines], [[(200, 7, None, None)], [(200, None, "no vectors", None)]])
        self.assertEqual(run.lines[0]["results"][0]["id"], "ACME-1")
        self.assertEqual(read_saved_run(self.out), run)

    def test_a_proxy_answer_other_than_200_is_recorded_as_the_bearer_route_records_it(self):
        # The proxy follows no redirect, so a 302 is an attempt that failed, as NoRedirect makes it.
        self.proxy.answers = [(500, {}), (200, {"results": []}), (302, {}), (200, {"results": []})]
        run = run_set(self.set_path, self.DISPATCH_URL, None, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual([[(r["status"], r["error"]) for r in line["requests"]] for line in run.lines],
                         [[(500, "HTTPError 500"), (200, None)], [(302, "HTTPError 302"), (200, None)]])

    def test_an_unreachable_proxy_is_a_transport_failure(self):
        os.environ["DISPATCH_PROXY_SOCKET"] = str(self.directory / "absent")
        with self.assertRaisesRegex(RunRefused, r"^query Q1: last try FileNotFoundError$"):
            run_set(self.set_path, self.DISPATCH_URL, None, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertFalse(self.out.exists())

    def test_without_a_bearer_file_a_run_the_proxy_cannot_carry_is_refused_before_any_request(self):
        # The proxy sends to the session's Dispatch alone, so another server needs a bearer.
        for url, environment in (("http://127.0.0.1:1", {}), (self.DISPATCH_URL, {"DISPATCH_PROXY_SOCKET": None})):
            with self.subTest(url=url, environment=environment):
                for name, value in environment.items():
                    os.environ.pop(name) if value is None else os.environ.__setitem__(name, value)
                with self.assertRaisesRegex(RunRefused, r"^--bearer-file: required unless --url is DISPATCH_URL "
                                                        r"under `dispatch proxy`"):
                    run_set(self.set_path, url, None, "full", 0, "trial", self.out)
        self.assertEqual(self.proxy.requests, [])
        self.assertFalse(self.out.exists())

    def test_a_bearer_file_keeps_the_bearer_route_under_the_proxy(self):
        server = self.serve(HTTPServer(("127.0.0.1", 0), SearchHandler))
        server.answers = [(200, {"results": []}), (200, {"results": []})]
        bearer = self.directory / "bearer"
        bearer.write_text("stand-in-token\n", encoding="utf-8")
        run_set(self.set_path, f"http://127.0.0.1:{server.server_port}", bearer, "full", 0, "trial", self.out)
        self.assertEqual({request[4] for request in server.requests}, {"Bearer stand-in-token"})
        self.assertEqual(self.proxy.requests, [])

    def test_cli_run_without_a_bearer_file_under_the_proxy(self):
        self.proxy.answers = [(200, {"results": []}), (200, {"results": []})]
        with patch("sys.stderr"):
            self.assertEqual(main(["run", "--set", str(self.set_path), "--url", self.DISPATCH_URL,
                                   "--mode", "keywords_only", "--pace", "0", "--label", "production-keywords_only",
                                   "--out", str(self.out)]), 0)
        self.assertEqual(read_saved_run(self.out).header["label"], "production-keywords_only")
        self.assertEqual(len(self.proxy.requests), 2)
