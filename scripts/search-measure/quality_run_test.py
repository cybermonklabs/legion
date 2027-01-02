"""Exercise the search runner against a local HTTP server."""

import gzip
import hashlib
import json
import re
import tempfile
import time
import unittest
import uuid
from datetime import datetime, timedelta
from http.server import HTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit
from unittest.mock import patch

from dispatch_read import SEARCH_QUALITY_VERSION, SEARCH_USER_AGENT
from measure_test import FakeClock
from quality_run import (PairedHeader, RunRefused, parse_time, read_saved_run, run_paired_set, run_set,
                         write_saved_run)
from quality_score import score_runs
from quality_score_test import answer, run_main
from quality_set import Query, QuerySet, SetRefused, format_diagnostic, held_out
from quality_set_test import ISSUE, ITEM, agent as agent_row, context, data, header, json_lines, sourced
from stand_in_dispatch import QuietHandler, V2Reads, refusal, serving

DOC = "00000000-0000-0000-0000-000000000001"
ARMS = "Dispatch-Meaning-Vector-Arms"


def write_rows(path, *rows):
    path.write_bytes(gzip.compress(json_lines(*rows)))


def production_run(header, lines, *, pipeline, shape="meaning-every", steps=(), url="https://example.invalid"):
    """Give a hand-written saved run what a run with --commit saves for a gate: its server, --pace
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


class SearchHandler(QuietHandler):
    def do_GET(self):
        url = urlsplit(self.path)
        self.server.requests.append((time.monotonic(), url.path, parse_qs(url.query),
                                     self.headers.get("User-Agent"), self.headers.get("Authorization")))
        status, body = refusal(self.path) or self.server.answers.pop(0)
        self.respond(status, body, location="/unexpected" if status == 302 else None)


def search_server(test, answers, handler=SearchHandler):
    """Serve handler, SearchHandler unless named, on 127.0.0.1 with answers until test ends."""
    server = HTTPServer(("127.0.0.1", 0), handler)
    server.requests, server.answers = [], answers
    return serving(test, server)


class HeaderHandler(SearchHandler):
    def do_GET(self):
        self.server.arms.append(self.headers.get(ARMS))
        super().do_GET()


class RunnerTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.server = search_server(self, [], HeaderHandler)
        self.server.arms = []
        self.url = f"http://127.0.0.1:{self.server.server_port}"
        self.set_path, self.out = self.directory / "set.gz", self.directory / "run.gz"
        self.bearer = self.directory / "bearer"
        self.bearer.write_text("stand-in-token\n", encoding="utf-8")
        self.a = self.row("Q1", "find a parcel", {"project": "ACME"})
        self.b = self.row("Q2", "a box", {})

    @staticmethod
    def row(qid, text, filters):
        return agent_row(qid, text=text, filters=filters, context=context())

    def write_set(self, *rows, version=2):
        """Write rows as a canonical set of version that is not frozen, so a few queries make a whole set."""
        rows = [sourced(row) for row in rows] if version >= 3 else rows
        self.set_path.write_bytes(data(*rows, meta=header(version, frozen=False)))

    def write_halves(self):
        """Write a set of one tuning and one held-out query, and return their IDs in that order."""
        ids = [f"A{number:03d}" for number in range(1, 99)]
        tuning, held = (next(qid for qid in ids if held_out(qid) is half) for half in (False, True))
        self.write_set(self.row(tuning, "a box", {}), self.row(held, "held out parcel", {}))
        return tuning, held

    def test_retry_pace_saved_shape_and_scores(self):
        self.write_set(self.a, self.b)
        self.server.answers = [
            (500, {"error": "find a parcel", "items": [{"id": "ACME-9", "kind": "issue"}]}),
            (200, {"items": [{"id": "ACME-1", "kind": "issue", "owner": {"key": "ACME-1"},
                                "rank": 2.25, "snippet": "private result text"},
                               {"id": DOC, "kind": "document", "owner": {"project": "ACME"},
                                "rank": 0.75, "block_id": "b-parcel"}], "took_ms": 15, "degraded": "no vectors",
                    "rerank_fallback": "timed_out"}),
            (200, {"items": [], "took_ms": 9}),
        ]
        self.fake_time()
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

    def test_the_author_and_since_filters_go_to_the_search_and_another_filter_is_refused(self):
        since = "2026-11-01T00:00:00Z"
        filtered = self.row("Q3", "a label", {"author": "someone@example.invalid", "since": since})
        self.write_set(self.a, filtered)
        self.server.answers = [(200, {"items": []}), (200, {"items": []})]
        run = run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
        self.assertEqual([[row["status"] for row in line["requests"]] for line in run.lines], [[200], [200]])
        self.assertEqual([row[2] for row in self.server.requests], [
            {"limit": ["50"], "q": ["find a parcel"], "project": ["ACME"]},
            {"limit": ["50"], "q": ["a label"], "author": ["someone@example.invalid"], "from": [since]},
        ])
        for filters, problem in (({"status": "todo"}, "query Q3: unknown filter status"),
                                 ({"author": 7}, "query Q3: expected a string for the author filter"),
                                 ({"since": ["x"]}, "query Q3: expected a string for the since filter")):
            with self.subTest(filters=filters):
                self.write_set(self.a, filtered | {"filters": filters})
                with self.assertRaisesRegex(RunRefused, re.escape(problem)):
                    run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.directory / "refused.gz")
        self.assertEqual(len(self.server.requests), 2)

    def test_v3_run_saves_supported_query_ids_and_only_a_checked_block_reference(self):
        ids = ["A001", "P003", "0123456789abcdef0123456789abcdef",
               "01234567-89ab-4def-89ab-0123456789ab", "record_2026.12-26"]
        wording = "synthetic query wording mistaken for a block ID"
        self.write_set(*(self.row(qid, "find a parcel", {"project": "ACME"}) for qid in ids), version=3)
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
        self.write_set(self.a, version=3)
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

    def test_v3_run_saves_each_reason_the_server_gives_for_a_degraded_answer_by_name(self):
        self.write_set(self.a, version=3)
        for reason in ("embedder_unavailable", "meaning_timeout", "meaning_partial", "indexes_building"):
            with self.subTest(reason=reason):
                self.server.answers = [(200, {"items": [{"id": "ACME-1", "kind": "issue"}], "degraded": reason})]
                path = self.directory / f"{reason}.gz"
                run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", path)
                self.assertEqual(read_saved_run(path).lines[0]["requests"][0]["degraded"], reason)

    def test_a_set_of_bare_queries_is_refused_before_any_search(self):
        bare = {"id": "Q1", "text": "find a parcel", "filters": {"project": "ACME"}}
        write_rows(self.set_path, {"meta": {"version": 2}}, bare)
        with self.assertRaisesRegex(SetRefused, "header: missing judge_model"):
            run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
        self.assertEqual(self.server.requests, [])
        self.assertFalse(self.out.exists())

    def test_a_set_the_runner_cannot_read_is_named_in_protected_output(self):
        version_zero = data(self.a, meta=header(2, frozen=False) | {"version": 0})
        for content, shown in ((b"not gzip", "set: invalid gzipped JSON Lines"),
                               (version_zero, "set row 1: invalid header")):
            with self.subTest(shown=shown):
                self.set_path.write_bytes(content)
                with self.assertRaises(SetRefused) as refused:
                    run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
                self.assertEqual(format_diagnostic(refused.exception, blind=True, source="run"), shown)
                self.assertEqual(self.server.requests, [])

    def test_a_redirect_is_recorded_and_not_followed(self):
        self.write_set(self.a)
        self.server.answers = [(302, {}), (200, {"items": []})]
        run = run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual([route for _, route, *_ in self.server.requests], ["/api/v2/search-results"] * 2)
        self.assertEqual([row["status"] for row in run.lines[0]["requests"]], [302, 200])

    def test_a_200_without_a_list_of_items_is_refused_and_writes_no_file(self):
        self.write_set(self.a)
        for body in ({}, {"items": None}, {"items": {}}):
            with self.subTest(body=body):
                self.server.answers = [(200, body)]
                with self.assertRaisesRegex(RunRefused, "search answered 200 without a list of items"):
                    run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out)
                self.assertFalse(self.out.exists())

    def test_a_tuning_run_asks_no_held_out_query_and_its_header_names_the_half(self):
        tuning, _ = self.write_halves()
        self.server.answers = [(200, {"items": []}) for _ in range(2)]
        run = run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, half="tuning")
        self.assertEqual([query["q"] for _, _, query, *_ in self.server.requests], [["a box"]])
        self.assertEqual([line["id"] for line in run.lines], [tuning])
        self.assertEqual(run.header["half"], "tuning")
        self.assertEqual(read_saved_run(self.out), run)

    def test_the_run_command_passes_its_half_to_the_run(self):
        tuning, _ = self.write_halves()
        self.server.answers = [(200, {"items": []}) for _ in range(2)]
        run_main(self, ["run", "--set", str(self.set_path), "--url", self.url, "--bearer-file", str(self.bearer),
                        "--mode", "full", "--pace", "0", "--label", "trial", "--out", str(self.out),
                        "--half", "tuning"])
        self.assertEqual([query["q"] for _, _, query, *_ in self.server.requests], [["a box"]])
        saved = read_saved_run(self.out)
        self.assertEqual(([line["id"] for line in saved.lines], saved.header["half"]), ([tuning], "tuning"))

    def test_the_score_command_leaves_the_held_out_rows_of_a_run_and_a_sample_out_of_a_tuning_score(self):
        tuning, held = self.write_halves()
        write_saved_run(self.out, {"mode": "full", "set_version": 2},
                        [answer(tuning, ITEM), answer(held, "issue:ACME-99")])
        sample = self.directory / "sample.jsonl"
        sample.write_bytes(json_lines(*({"pair": f"{qid}|{ITEM}", "model": "openai/gpt-6.2-sol", "score": 3}
                                        for qid in (tuning, held))))
        client = V2Reads({"/api/v2/issues/INFRA-4896": {"children": []}})
        with patch("score_set.ReadOnlyDispatch", return_value=client):
            out, _ = run_main(self, ["score", "--set-issue", ISSUE, "--set-file", str(self.set_path),
                                     "--sample", str(sample), "--run", f"trial={self.out}", "--half", "tuning",
                                     "--no-judge", "--no-save", "--model-under-test", "none",
                                     "--cache", str(self.directory / "cache")])
        self.assertIn("Part (a) tuning: success@1 1.000 [1.000, 1.000] (n=1)", out)
        self.assertIn("over 1 pairs", out)
        self.assertNotIn("held-out", out)
        self.assertNotIn(held, out)

    def test_a_blank_project_filter_is_left_out_of_the_search(self):
        blanks = ("", "  ", None)
        self.write_set(*(self.row(f"Q{row}", "a box", {"project": blank}) for row, blank in enumerate(blanks)))
        self.server.answers = [(200, {"items": []}) for _ in blanks]
        run_set(self.set_path, self.url, self.bearer, "full", 0, "trial", self.out, retry_wait_s=0)
        self.assertEqual([query for _, _, query, *_ in self.server.requests],
                         [{"q": ["a box"], "limit": ["50"]}] * len(blanks))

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
        return parse_time(request["at"])

    def test_a_failed_search_is_tried_again_and_saved_on_its_own_side_alone(self):
        self.write_set(self.a, self.b)
        hit = [{"id": "ACME-1", "kind": "issue"}]
        self.server.answers = [(200, {"items": hit}), (500, {}), (500, {}),
                               (503, {}), (200, {"items": hit}), (200, {"items": hit})]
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

    def test_a_paired_header_is_refused_unless_it_is_plain(self):
        self.write_set(self.a)
        for name, value in ((ARMS, "on\r\nX: y"), ("A B", "on"), (ARMS, "")):
            with self.subTest(name=name, value=value), self.assertRaises(ValueError):
                run_paired_set(self.set_path, self.url, self.bearer, "full", 0, "plain", self.out,
                               PairedHeader(name, value, "with-arms", self.directory / "with.gz"))
        with self.assertRaises(ValueError):
            run_paired_set(self.set_path, self.url, self.bearer, "full", 0, "plain", self.out,
                           PairedHeader(ARMS, "on", "with-arms", self.out))
        self.assertEqual(self.server.requests, [])
