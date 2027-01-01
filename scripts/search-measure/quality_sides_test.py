"""A gate run's two sides against a stand-in Dispatch on one fake clock: runs with a request header
that the stand-in's search records show, and runs with items created, edited and deleted between
them."""

import io
import itertools
import json
import re
import os
import socketserver
import tempfile
import threading
import unittest
import uuid
from collections import Counter, namedtuple
from concurrent.futures import Future
from contextlib import ExitStack, redirect_stderr, redirect_stdout
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, HTTPServer
from itertools import pairwise
from pathlib import Path
from urllib.parse import parse_qs, urlsplit
from unittest.mock import patch

from dispatch_read import DispatchRefused, DispatchUnanswered
from measure_test import FakeClock
from quality_dispatch import ItemReads
from quality_gate import DRY_RECORD, GATE_RECORD
from quality_gate_test import CHANGE, DRY_ISSUE, DispatchFixture
from quality_judge_test import IN_PROCESS_RESAMPLES
from quality_outcome import date_exclusions
from quality_run import (MISSING_RECORD, MODES, NOT_EVERY_PROJECT, SavedRun, _kept_record, mark_state, parse_mark,
                         read_saved_run, write_saved_run)
from quality_set_test import ISSUE, ITEM, agent, held_out
from score_set import main
from stand_in_dispatch import file_path, problem, refusal

ARMS, RERANK = "Dispatch-Meaning-Vector-Arms", "Dispatch-Reranker"
ARMS_MARK, RERANK_MARK = "full:shape-ends=+vectors", "full:step=rerank"
NO_MARK = "keyword-only searches show no sign of the change"
SEPARATE = ("--no-mark", "a separate build shows no mark")
BAD = "issue:ACME-2"
NEW, GONE, EDITED = "issue:ACME-7", "issue:ACME-8", "issue:ACME-9"
POOL = {ITEM: 3, BAD: 0, NEW: 0, GONE: 0, EDITED: 3}
BEFORE, AFTER = "1" * 40, "2" * 40
OLD_PIPELINE, NEW_PIPELINE = "1" * 16, "2" * 16
EMBEDDER = "azure:text-embedding-3-large"
ORIGIN = datetime(2026, 12, 1, tzinfo=timezone.utc)
SEARCH_S, STORE_S = 0.25, 5.0
COMMON_STEPS = [{"name": "bm25_read", "outcome": "ok"}, {"name": "statement", "outcome": "ok"}]
RESULTS, RECORDS, COVERAGE = "/api/v2/search-results", "/api/v2/search-records", "/api/v2/search-coverage"

Search = namedtuple("Search", "text arms rerank keywords start")


def stamp(at):
    return at.strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def parse(text):
    return datetime.fromisoformat(text.replace("Z", "+00:00"))


def hit(key):
    number = key.split(":", 1)[1]
    return {"id": number, "kind": "issue", "owner": {"key": number}, "rank": 1.0}


def issue_route(key):
    return f"/api/v2/issues/{key.split(':', 1)[1]}"


class Clock(FakeClock):
    """The program's and the stand-in's one clock: its wall time is ORIGIN plus the seconds passed."""

    def wall(self):
        return ORIGIN + timedelta(seconds=self.now)


class Site:
    """What the stand-in Dispatch answers: searches, their records, its build and its coverage. A
    search takes SEARCH_S, and Dispatch shows its record STORE_S after the search ends."""

    def __init__(self, clock):
        self.clock = clock
        self.commit = BEFORE
        self.honours = True
        self.arms_always = False
        self.pipeline = OLD_PIPELINE
        self.search_ids = True
        self.unrecorded = set()
        self.store_s = STORE_S
        self.results = lambda text, keywords, arms: [ITEM]
        self.arms_fallback = set()
        self.rerank = lambda text: "reranked"
        self.lacking_since = None
        self.unavailable = set()
        self.release_at = None
        self.proxy_fault = None
        self.failed = 0
        self.coverage_total = True
        self.sees_every_project = True
        self.coverage_refusal = None
        self.records = []
        self.searches = []
        self.reads = []
        self.arrivals = []
        self.after_search = None

    def coverage(self):
        if not self.coverage_total:
            return {"identity": EMBEDDER, "kinds": {}}
        oldest = None
        if self.lacking_since is not None:
            oldest = int((self.clock.wall() - self.lacking_since).total_seconds())
        return {"identity": EMBEDDER, "place": "azure", "model": "text-embedding-3-large",
                "total": {"items": 10, "current": 9, "lacking": int(oldest is not None), "failed": self.failed,
                          "oldest_lacking_seconds": oldest}}

    def answer(self, path, query, headers):
        self.reads.append(path)
        if path == "/healthz":
            if self.release_at is not None and self.clock.now >= self.release_at:
                self.commit = AFTER
            return 200, {"ok": True, "db": True, "commit": self.commit}
        if path == COVERAGE:
            if self.coverage_refusal:
                return self.coverage_refusal
            return (200, self.coverage()) if self.sees_every_project else (404, problem(404, "NOT_FOUND"))
        if path == RECORDS:
            return 200, self.page(query)
        if path != RESULTS:
            return 404, problem(404, "NO_ROUTE")
        if query["q"] in self.unavailable and headers.get(ARMS) != "on":
            return 503, problem(503, "SEARCH_BUSY")
        return 200, self.search(query, headers)

    def search(self, query, headers):
        text, keywords, start = query["q"], query.get("keywords_only") == "true", self.clock.now
        arms = not keywords and (self.arms_always or (headers.get(ARMS) == "on" and self.honours))
        self.searches.append(Search(text, headers.get(ARMS), headers.get(RERANK), keywords, start))
        steps = [{"name": "bm25_read", "us": 4, "outcome": "ok"}, {"name": "statement", "us": 5, "outcome": "ok"}]
        shape, fallback, body = "keyword", None, {"took_ms": 2}
        if not keywords:
            shape = "meaning-every" + ("+vectors" if arms else "")
            if arms and text in self.arms_fallback:
                fallback = body["degraded"] = "meaning_timeout"
                steps.append({"name": "keyword_fallback", "us": 7, "outcome": "ok"})
            outcome = self.rerank(text) if headers.get(RERANK) == "on" and self.honours else None
            if outcome is not None:
                steps.append({"name": "rerank", "us": 9, "outcome": outcome})
            if outcome in ("timed_out", "failed"):
                body["rerank_fallback"] = outcome
        search_id = str(uuid.uuid4())
        self.clock.sleep(SEARCH_S)
        if len(self.searches) not in self.unrecorded:
            self.records.append((self.clock.now + self.store_s, {
                "id": search_id, "searched_at": stamp(ORIGIN + timedelta(seconds=start)),
                "client": headers.get("User-Agent"), "shape": shape, "fallback_reason": fallback, "steps": steps,
                "embedder": EMBEDDER, "pipeline_version": self.pipeline}))
        body["items"] = [hit(key) for key in self.results(text, keywords, arms)]
        body["total"] = len(body["items"])
        if self.search_ids:
            body["search_id"] = search_id
        if self.after_search is not None:
            self.after_search()
        return body

    def page(self, query):
        start, end = parse(query["from"]), parse(query["to"])
        rows = sorted((row for visible, row in self.records if visible <= self.clock.now
                       and start <= parse(row["searched_at"]) < end
                       and row["client"].startswith(query.get("client_prefix", ""))),
                      key=lambda row: (row["searched_at"], row["id"]))
        if "after" in query:
            at, _, last = query["after"].partition(",")
            rows = [row for row in rows if (row["searched_at"], row["id"]) > (at, last)]
        limit = int(query.get("limit", 100))
        return {"items": rows[:limit], "total": len(rows), "limit": limit, "offset": 0}


class StandIn(BaseHTTPRequestHandler):
    def do_GET(self):
        url = urlsplit(self.path)
        query = {name: values[0] for name, values in parse_qs(url.query).items()}
        self.server.site.arrivals.append((self.server.route, url.path, self.headers.get("Authorization")))
        fault = self.server.site.proxy_fault if self.server.route == "proxy" else None
        refused = None if url.path == "/healthz" else refusal(self.path)
        status, body = ((fault and fault(url.path, query)) or refused
                        or self.server.site.answer(url.path, query, self.headers))
        payload = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, *_args):
        pass


class GateFixture(DispatchFixture):
    def set_rows(self, rows):
        super().set_rows(rows)
        for issue in (CHANGE, DRY_ISSUE):
            self.routes[f"/api/v2/issues/{issue}/artifacts"] = []
        for key in (ITEM, BAD, NEW, GONE, EDITED):
            self.routes[issue_route(key)] = {
                "status": "todo", "title": "Parcel label", "created_at": "2026-11-01T00:00:00Z",
                "updated_at": "2026-11-01T00:00:00Z"}


class SidesTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.clock = Clock()
        self.site = Site(self.clock)
        self.url = self.serve(self.site)
        self.bearer = self.root / "bearer"
        self.bearer.write_text("stand-in-token\n", encoding="utf-8")
        held = (qid for n in itertools.count() if held_out(qid := f"H{n:04d}"))
        tuning = (qid for n in itertools.count() if not held_out(qid := f"T{n:04d}"))
        self.ids = [*itertools.islice(held, 40), *itertools.islice(tuning, 2)]
        self.set_path = self.root / "set.jsonl.gz"
        self.use_pool(POOL)
        self.records = {}
        self.enterContext(patch("quality_run.RECORDS_PAGE", 7))
        self.enterContext(patch("quality_run.time", self.clock))
        self.enterContext(patch("quality_run._wall", self.clock.wall))

    def serve(self, site):
        server = self.enterContext(HTTPServer(("127.0.0.1", 0), StandIn))
        server.site, server.route = site, "server"
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        return f"http://127.0.0.1:{server.server_port}"

    def text(self, qid):
        return f"parcel label {qid}"

    def use_pool(self, pool):
        self.client = GateFixture([agent(qid, text=self.text(qid), pool=pool) for qid in self.ids])
        self.client.base = self.url
        self.set_path.write_bytes(self.client.routes[file_path(ISSUE, "set-v2-jsonl-gz")])

    def paired(self, header=ARMS, out=None):
        return ("--paired-header", f"{header}=on", "--paired-label", "with-header",
                "--paired-out", str(out or self.root / "with-header.gz"))

    def run_command(self, *extras, mode="full", out=None, commit=BEFORE, status=0, bearer=True, url=None):
        out = out or self.root / f"plain-{mode}.gz"
        args = ["run", "--set", str(self.set_path), "--set-issue", ISSUE, "--url", url or self.url,
                *(("--bearer-file", str(self.bearer)) if bearer else ()), "--mode", mode, "--pace", "1",
                "--label", "plain", "--out", str(out), *extras]
        if commit is not None:
            args += ["--commit", commit]
        stdout, stderr = io.StringIO(), io.StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            result = main(args)
        self.assertEqual(result, status, stderr.getvalue() + stdout.getvalue())
        return stdout.getvalue(), stderr.getvalue()

    def paired_runs(self, header=ARMS):
        paths = {}
        for mode in MODES:
            paths["main", mode], paths["change", mode] = self.root / f"main-{mode}.gz", self.root / f"change-{mode}.gz"
            self.run_command(*self.paired(header, paths["change", mode]), mode=mode, out=paths["main", mode])
        return paths

    def gate(self, paths, *extras, status=0):
        def write_artifact(issue, name, path, **_):
            self.records.setdefault((issue, name), []).append(Path(path).read_bytes())

        args = ["gate", "--issue", CHANGE, "--commit", AFTER, "--set-issue", ISSUE,
                "--cache", str(self.root / "cache"), "--model-under-test", "none", "--aim", "short", "--no-judge",
                *(item for (side, mode), path in paths.items()
                  for item in (f"--{side}-{'full' if mode == 'full' else 'keywords'}", str(path))), *extras]
        stdout, stderr = io.StringIO(), io.StringIO()
        with ExitStack() as stack:
            stack.enter_context(patch("quality_score.BOOTSTRAP_RESAMPLES", IN_PROCESS_RESAMPLES))
            for target in ("score_set.ReadOnlyDispatch", "quality_gate.ReadOnlyDispatch"):
                stack.enter_context(patch(target, return_value=self.client))
            for target in ("quality_gate.write_artifact", "score_set.write_artifact", "quality_judge.write_artifact"):
                stack.enter_context(patch(target, side_effect=write_artifact))
            stack.enter_context(redirect_stdout(stdout))
            stack.enter_context(redirect_stderr(stderr))
            result = main(args)
        self.assertEqual(result, status, stderr.getvalue() + stdout.getvalue())
        return stdout.getvalue(), stderr.getvalue()

    def record(self, name=GATE_RECORD, issue=CHANGE):
        return json.loads(self.records[issue, name][-1])

    def means(self, name=GATE_RECORD, issue=CHANGE):
        return {mode: {reading: value["agents"]["mean"] for reading, value in numbers["readings"].items()}
                for mode, numbers in self.record(name, issue)["numbers"]["modes"].items()}

    @staticmethod
    def rewrite(path, change):
        run = read_saved_run(path)
        change(run)
        write_saved_run(path, run.header, run.lines)


class PairedRunTest(SidesTest):
    def test_a_paired_run_alternates_keeps_one_second_between_starts_and_saves_each_record(self):
        out, _ = self.run_command(*self.paired(), "--mark", ARMS_MARK)
        n = len(self.ids)
        self.assertEqual([search.arms for search in self.site.searches],
                         list(itertools.chain.from_iterable([None, "on"] if row % 2 else ["on", None]
                                                            for row in range(1, n + 1))))
        texts = [search.text for search in self.site.searches]
        self.assertEqual(texts[0::2], texts[1::2])
        self.assertEqual(len(set(texts[0::2])), n)
        self.assertEqual({later.start - earlier.start for earlier, later in pairwise(self.site.searches)}, {1.0})
        self.assertIn(f"Mark {ARMS_MARK}, without the header: worked 0, fell back 0, no sign {n}\n", out)
        self.assertIn(f"Mark {ARMS_MARK}, with the header: worked {n}, fell back 0, no sign 0\n", out)
        self.assertIn(f"Searches with a search record, with the header: {n} of {n}\n", out)
        self.assertIn(f"Embedder: {EMBEDDER}\n", out)
        self.assertIn("Failed items: 0\n", out)
        self.assertIn(f"Queries answered on both sides: {n} of {n}; with the same ranked items: {n}\n", out)
        ids = {row["id"] for _, row in self.site.records}
        for path, shape, sent in ((self.root / "plain-full.gz", "meaning-every", False),
                                  (self.root / "with-header.gz", "meaning-every+vectors", True)):
            run = read_saved_run(path)
            self.assertEqual(run.header["paired_header"], {"name": ARMS, "value": "on", "sent": sent})
            self.assertEqual(run.header["url"], self.url)
            self.assertEqual(run.header["started_at"], "2026-12-01T00:00:00Z")
            self.assertEqual(run.header["healthz"], {"before": {"commit": BEFORE}, "after": {"commit": BEFORE}})
            self.assertEqual(run.header["coverage"]["identity"], EMBEDDER)
            self.assertEqual(run.header["search_records"], {"searches": n, "found": n})
            for line in run.lines:
                [request] = line["requests"]
                self.assertIn(request["search_id"], ids)
                self.assertEqual(request["record"], {"shape": shape, "fallback_reason": None, "steps": COMMON_STEPS,
                                                     "embedder": EMBEDDER, "pipeline_version": OLD_PIPELINE})

    def test_a_meaning_timeout_answered_by_keywords_counts_as_a_fallback(self):
        self.site.arms_fallback = {self.text(qid) for qid in self.ids[:2]}
        out, _ = self.run_command(*self.paired(), "--mark", ARMS_MARK)
        n = len(self.ids)
        self.assertIn(f"Mark {ARMS_MARK}, with the header: worked {n - 2}, fell back 2, no sign 0\n", out)
        record = read_saved_run(self.root / "with-header.gz").lines[0]["requests"][0]["record"]
        self.assertEqual(record["fallback_reason"], "meaning_timeout")
        self.assertEqual(record["steps"], [*COMMON_STEPS, {"name": "keyword_fallback", "outcome": "ok"}])

    def test_a_run_counts_only_the_marks_of_its_own_mode(self):
        out, _ = self.run_command(*self.paired(), "--mark", ARMS_MARK, mode="keywords_only")
        self.assertNotIn("Mark ", out)

    def proxy(self):
        socket_path = str(self.root / "proxy.socket")
        proxy = self.enterContext(socketserver.ThreadingUnixStreamServer(socket_path, StandIn))
        proxy.site, proxy.route = self.site, "proxy"
        thread = threading.Thread(target=proxy.serve_forever, kwargs={"poll_interval": 0.02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(proxy.shutdown)
        return patch.dict(os.environ, {"DISPATCH_URL": self.url + "/", "DISPATCH_PROXY_SOCKET": socket_path})

    def test_a_fault_of_dispatch_proxy_stops_the_run_and_a_503_of_dispatch_through_it_is_a_failed_search(self):
        asked = []

        def fault(path, query):
            if path == RESULTS:
                asked.append(query["q"])
                if query["q"] == asked[0]:
                    return 502, {"code": code, "message": "stand-in proxy fault"}
            return None

        environment = self.proxy()
        for code in ("PROXY_TRADE_REFUSED", "PROXY_DISPATCH_UNREACHABLE"):
            asked.clear()
            self.site.proxy_fault = fault
            out = self.root / f"{code}.gz"
            with environment:
                _, err = self.run_command(out=out, bearer=False, status=1)
            self.assertRegex(err, rf"^search row 1 query \S+: dispatch proxy answered {code}\n$")
            self.assertEqual(asked[:2], [asked[0], asked[0]])
            self.assertFalse(out.exists())
        self.site.proxy_fault = None
        self.site.unavailable = {asked[0]}
        with environment:
            self.run_command(out=self.root / "unavailable.gz", bearer=False)
        statuses = [[request["status"] for request in line["requests"]]
                    for line in read_saved_run(self.root / "unavailable.gz").lines]
        self.assertEqual(statuses.count([503, 503]), 1)
        self.assertEqual(statuses.count([200]), len(self.ids) - 1)

    def test_a_search_through_dispatch_proxy_that_says_the_program_is_wrong_ends_the_run_at_its_first_answer(self):
        environment = self.proxy()
        for status, code in ((404, "NO_ROUTE"), (400, "QUERY_KEY_UNKNOWN")):
            with self.subTest(code=code):
                self.site.arrivals.clear()
                self.site.proxy_fault = lambda path, _query: (
                    (status, problem(status, code)) if path == RESULTS else None)
                out = self.root / f"{code}.gz"
                with environment:
                    _, err = self.run_command(out=out, bearer=False, status=1)
                self.assertRegex(err, r"^search row 1 query \S+: invalid response\n$")
                self.assertEqual([path for _, path, _ in self.site.arrivals].count(RESULTS), 1)
                self.assertFalse(out.exists())

    def test_a_run_without_a_bearer_file_goes_through_dispatch_proxy_and_reads_healthz_from_the_server(self):
        with self.proxy():
            out, _ = self.run_command(*self.paired(RERANK), "--mark", RERANK_MARK, bearer=False)
        n = len(self.ids)
        self.assertEqual(Counter(search.rerank for search in self.site.searches), {None: n, "on": n})
        self.assertIn(f"Mark {RERANK_MARK}, with the header: worked {n}, fell back 0, no sign 0\n", out)
        self.assertIn(f"Searches with a search record, without the header: {n} of {n}\n", out)
        self.assertEqual({(route, path) for route, path, _ in self.site.arrivals},
                         {("server", "/healthz"), ("proxy", RESULTS), ("proxy", RECORDS), ("proxy", COVERAGE)})
        self.assertEqual({authorization for _, _, authorization in self.site.arrivals}, {None})
        self.assertEqual(read_saved_run(self.root / "with-header.gz").header["url"], self.url)

        self.site.arrivals.clear()
        self.run_command(out=self.root / "with-bearer.gz")
        self.assertEqual({(route, authorization) for route, _, authorization in self.site.arrivals},
                         {("server", "Bearer stand-in-token")})

    def test_a_run_without_a_bearer_file_needs_dispatch_proxy_and_dispatch_url(self):
        socket_path = str(self.root / "proxy.socket")
        for environment in ({"DISPATCH_URL": self.url}, {"DISPATCH_PROXY_SOCKET": socket_path},
                            {"DISPATCH_URL": "http://127.0.0.1:1", "DISPATCH_PROXY_SOCKET": socket_path}):
            with self.subTest(environment=environment), patch.dict(os.environ, environment, clear=True):
                _, err = self.run_command(*self.paired(), bearer=False, status=1)
                self.assertIn("run: without --bearer-file the searches go through dispatch proxy to DISPATCH_URL\n",
                              err)
        self.assertEqual(self.site.arrivals, [])

    def missing_record(self, row):
        return rf"(?m)^run row {row} query \S+: {re.escape(MISSING_RECORD)}$"

    def test_a_record_that_dispatch_stores_within_30_s_of_its_search_is_found(self):
        self.site.store_s = 29.0
        out, _ = self.run_command()
        n = len(self.ids)
        self.assertIn(f"Searches with a search record: {n} of {n}\n", out)
        header = read_saved_run(self.root / "plain-full.gz").header
        waited = (parse(header["coverage"]["read_at"]) - parse(header["ended_at"])).total_seconds()
        self.assertTrue(29.5 <= waited <= 31, waited)

    def test_a_record_still_missing_30_s_after_the_last_search_refuses_the_run_and_names_the_query(self):
        self.site.store_s = 31.0
        _, err = self.run_command(status=1)
        self.assertRegex(err, self.missing_record(len(self.ids)))
        self.assertFalse((self.root / "plain-full.gz").exists())

    def test_a_credential_that_does_not_see_every_project_is_refused_before_the_first_search(self):
        """Dispatch answers the search coverage only to a credential that sees every project. Once a
        project is private, it lists the record of a search that names no project only to such a
        credential or to the session that made it, so another one is found out before any search."""
        self.site.sees_every_project = False
        environment = self.proxy()
        for extras, bearer in (((), True), (self.paired(), True), ((), False)):
            with self.subTest(extras=extras, bearer=bearer), environment:
                _, err = self.run_command(*extras, bearer=bearer, status=1)
                self.assertEqual(err, f"run: {NOT_EVERY_PROJECT}\n")
                self.assertEqual(self.site.searches, [])
                self.assertFalse((self.root / "plain-full.gz").exists())
        self.site.sees_every_project = True
        self.run_command(*self.paired())
        self.assertEqual(len(self.site.searches), 2 * len(self.ids))

    def test_a_coverage_read_that_finds_no_route_is_refused_before_the_first_search(self):
        self.site.coverage_refusal = (404, problem(404, "NO_ROUTE"))
        _, err = self.run_command(status=1)
        self.assertIn("run: cannot read the search coverage\n", err)
        self.assertEqual(self.site.searches, [])

    def test_a_release_while_the_run_waits_for_the_records_does_not_refuse_it(self):
        def release():
            if len(self.site.searches) == len(self.ids):
                self.site.release_at = self.clock.now + 5

        self.site.after_search = release
        self.run_command()
        self.assertGreaterEqual(self.clock.now, self.site.release_at + 25)
        header = read_saved_run(self.root / "plain-full.gz").header
        self.assertEqual(header["healthz"]["after"]["commit"], BEFORE)

    def test_a_search_whose_record_dispatch_never_stores_is_refused(self):
        self.site.unrecorded = {3}
        _, err = self.run_command(*self.paired(), status=1)
        self.assertRegex(err, self.missing_record(2))
        self.assertFalse((self.root / "plain-full.gz").exists())
        self.site.search_ids = False
        _, err = self.run_command(status=1)
        self.assertRegex(err, self.missing_record(1))

    def test_a_run_whose_searches_carry_two_pipeline_versions_is_refused(self):
        def release():
            if len(self.site.searches) == 5:
                self.site.pipeline = NEW_PIPELINE

        self.site.after_search = release
        _, err = self.run_command(status=1)
        self.assertIn("run: searches carry more than one pipeline_version", err)
        self.assertFalse((self.root / "plain-full.gz").exists())

    def test_an_item_lacking_a_vector_since_before_the_first_search_is_refused(self):
        for before in (timedelta(seconds=1), timedelta(seconds=0.5)):
            with self.subTest(before=before):
                self.site.lacking_since = self.clock.wall() - before
                self.site.failed = 3
                _, err = self.run_command(status=1)
                self.assertIn("run: an item may have lacked a current vector since before the first search", err)
                self.assertFalse((self.root / "plain-full.gz").exists())

    def test_an_item_that_began_to_lack_a_vector_during_the_run_and_failed_items_are_only_printed(self):
        def lack():
            if len(self.site.searches) == 5:
                self.site.lacking_since = self.clock.wall()

        self.site.failed = 3
        self.site.after_search = lack
        out, _ = self.run_command()
        self.assertIn("Failed items: 3\n", out)
        run = read_saved_run(self.root / "plain-full.gz")
        self.assertEqual(run.header["ended_at"], "2026-12-01T00:00:41.250000Z")
        self.assertEqual(run.header["coverage"], {"identity": EMBEDDER, "failed": 3, "lacking": 1,
                                                  "oldest_lacking_seconds": 67, "read_at": "2026-12-01T00:01:11Z"})

    def test_a_coverage_read_without_a_total_is_refused(self):
        self.site.coverage_total = False
        _, err = self.run_command(status=1)
        self.assertIn("run: the search coverage names no total\n", err)
        self.assertFalse((self.root / "plain-full.gz").exists())

    def test_a_healthz_read_that_names_another_commit_is_refused(self):
        self.site.commit = AFTER
        _, err = self.run_command(status=1)
        self.assertIn("run: /healthz names another commit than --commit", err)
        self.assertNotIn(RESULTS, self.site.reads)

        self.site.commit = BEFORE
        self.site.after_search = lambda: setattr(self.site, "commit", AFTER)
        _, err = self.run_command(status=1)
        self.assertIn("run: /healthz names another commit than --commit", err)
        self.assertFalse((self.root / "plain-full.gz").exists())

    def test_the_checks_need_a_commit_and_the_options_their_partners(self):
        for extras in (("--mark", ARMS_MARK), self.paired()):
            with self.subTest(extras=extras):
                _, err = self.run_command(*extras, commit=None, status=1)
                self.assertIn("run: --paired-header and --mark need --commit", err)
        for extras in (("--paired-header", f"{ARMS}=on"), ("--paired-header", f"{ARMS}=on", "--paired-label", "x")):
            with self.subTest(extras=extras):
                self.run_command(*extras, status=1)
        for mark in ("shape-ends=+vectors", "full:shape=+vectors", "full:step=", "both:step=rerank"):
            with self.subTest(mark=mark):
                _, err = self.run_command("--mark", mark, status=1)
                self.assertIn("run: expected MODE:shape-ends=VALUE or MODE:step=NAME", err)
        self.assertEqual(self.site.reads, [])

    def test_a_run_without_a_commit_sends_only_its_searches(self):
        self.run_command(commit=None)
        self.assertEqual(set(self.site.reads), {RESULTS})
        run = read_saved_run(self.root / "plain-full.gz")
        for name in ("healthz", "url", "coverage", "search_records"):
            self.assertNotIn(name, run.header)
        self.assertNotIn("record", run.lines[0]["requests"][0])


class GateSidesTest(SidesTest):
    def test_paired_runs_whose_change_side_shows_the_mark_pass_and_a_dry_run_reads_both(self):
        paths = self.paired_runs()
        out, _ = self.gate(paths, "--dry-run", "--record-issue", DRY_ISSUE, "--mark", ARMS_MARK, "--no-mark", NO_MARK)
        n = len(self.ids)
        for line in (f"Answered searches with a search record, full: main {n} of {n}, change {n} of {n}",
                     f"Answered searches with a search record, keywords_only: main {n} of {n}, change {n} of {n}",
                     f"Mark {ARMS_MARK}, main: worked 0, fell back 0, no sign {n}",
                     f"Mark {ARMS_MARK}, change: worked {n}, fell back 0, no sign 0",
                     f"Mark {ARMS_MARK}, change, queries with no sign: none",
                     "Time between the runs, full: 0 s", "Time between the runs, keywords_only: 0 s",
                     f"No mark: {NO_MARK}", "Items removed: 0 created after the first run began, 0 deleted",
                     "Items kept that answer 404 to this reader: 0 in a run's first ten, 0 only in the pool",
                     "Items kept without a creation time: 0", "Dry run verdict: pass"):
            self.assertIn(line + "\n", out)
        self.assertNotIn("Dry run finding", out)
        self.assertEqual(self.means(DRY_RECORD, DRY_ISSUE)["full"], {"failed_as_misses": 0.0, "failed_left_out": 0.0})
        out, _ = self.gate(paths, "--mark", ARMS_MARK, "--no-mark", NO_MARK)
        self.assertIn("Gate verdict: pass", out)
        sides = self.record()["sides"]
        self.assertEqual(sides["marks"], [{"mark": ARMS_MARK, "main": {"worked": 0, "fell_back": 0, "no_sign": n},
                                           "change": {"worked": n, "fell_back": 0, "no_sign": 0}}])
        self.assertEqual(sides["no_mark"], NO_MARK)
        self.assertEqual(sides["records"], {mode: {side: {"answered": n, "found": n} for side in ("main", "change")}
                                            for mode in MODES})
        self.assertEqual(sides["items"], {"late": 0, "deleted": 0, "not_found_ranked": 0, "not_found_pool_only": 0,
                                          "not_found_first_ten": {"main": 0, "change": 0}, "undated": 0})

    def test_a_stand_in_that_ignores_the_header_is_refused(self):
        self.site.honours = False
        paths = self.paired_runs()
        _, err = self.gate(paths, "--mark", ARMS_MARK, "--no-mark", NO_MARK, status=1)
        self.assertIn("gate: no search of the change's side shows the mark at work\n", err)
        self.assertNotIn((CHANGE, GATE_RECORD), self.records)
        out, _ = self.gate(paths, "--dry-run", "--record-issue", DRY_ISSUE, "--mark", ARMS_MARK, "--no-mark", NO_MARK)
        self.assertIn(f"Mark {ARMS_MARK}, change: worked 0, fell back 0, no sign {len(self.ids)}\n", out)
        self.assertIn(f"Mark {ARMS_MARK}, change, queries with no sign: {', '.join(sorted(self.ids))}\n", out)
        self.assertIn("Dry run finding: no search of the change's side shows the mark at work\n", out)

    def test_a_gate_without_a_mark_or_a_reason_is_refused_and_a_reason_is_kept(self):
        paths = self.paired_runs()
        for extras in ((), ("--mark", ARMS_MARK)):
            with self.subTest(extras=extras):
                _, err = self.gate(paths, *extras, status=1)
                self.assertIn("gate: a mode has no --mark and the gate has no --no-mark\n", err)
        out, _ = self.gate(paths, "--dry-run", "--record-issue", DRY_ISSUE)
        self.assertEqual(out.count("Dry run finding: a mode has no --mark and the gate has no --no-mark\n"), 1)
        _, err = self.gate(paths, "--no-mark", "two\nlines", status=1)
        self.assertIn("gate: expected a --no-mark reason in plain words", err)
        self.assertNotIn((CHANGE, GATE_RECORD), self.records)
        _, err = self.gate(paths, "--no-mark", "the change moves no search record", status=1)
        self.assertIn("gate: a mode without a mark needs two sides with different pipeline versions\n", err)
        out, _ = self.gate(paths, "--mark", ARMS_MARK, "--no-mark", "the change moves no search record")
        self.assertIn("No mark: the change moves no search record\n", out)
        self.assertEqual(self.record()["sides"]["no_mark"], "the change moves no search record")

    def test_a_change_side_whose_every_search_fell_back_is_refused(self):
        self.site.rerank = lambda text: "timed_out"
        paths = self.paired_runs(RERANK)
        _, err = self.gate(paths, "--mark", RERANK_MARK, "--no-mark", NO_MARK, status=1)
        self.assertIn("gate: no search of the change's side shows the mark at work\n", err)
        out, _ = self.gate(paths, "--dry-run", "--record-issue", DRY_ISSUE, "--mark", RERANK_MARK, "--no-mark", NO_MARK)
        self.assertIn(f"Mark {RERANK_MARK}, change: worked 0, fell back {len(self.ids)}, no sign 0\n", out)
        self.assertIn("Dry run finding: no search of the change's side shows the mark at work\n", out)

    def test_a_paired_gate_whose_modes_send_different_headers_is_refused(self):
        paths = {}
        for mode, value in (("full", "on"), ("keywords_only", "off")):
            paths["main", mode], paths["change", mode] = self.root / f"main-{mode}.gz", self.root / f"change-{mode}.gz"
            self.run_command("--paired-header", f"{ARMS}={value}", "--paired-label", "with-header", "--paired-out",
                             str(paths["change", mode]), mode=mode, out=paths["main", mode])
        _, err = self.gate(paths, "--mark", ARMS_MARK, "--no-mark", NO_MARK, status=1)
        self.assertIn("gate: the modes of a paired gate send different headers\n", err)

    def test_a_mark_is_counted_in_the_mode_it_names(self):
        paths = self.paired_runs()
        marks = ("--mark", ARMS_MARK, "--mark", "keywords_only:shape-ends=+vectors")
        _, err = self.gate(paths, *marks, status=1)
        self.assertIn("gate: no search of the change's side shows the mark at work\n", err)
        out, _ = self.gate(paths, "--dry-run", "--record-issue", DRY_ISSUE, *marks)
        n = len(self.ids)
        self.assertIn(f"Mark {ARMS_MARK}, change: worked {n}, fell back 0, no sign 0\n", out)
        self.assertIn(f"Mark keywords_only:shape-ends=+vectors, change: worked 0, fell back 0, no sign {n}\n", out)

    def test_a_main_side_that_shows_the_mark_at_work_is_refused(self):
        self.site.arms_always = True
        paths = self.paired_runs()
        _, err = self.gate(paths, "--mark", ARMS_MARK, "--no-mark", NO_MARK, status=1)
        self.assertIn("gate: a search of the main side shows the mark at work\n", err)
        self.assertNotIn((CHANGE, GATE_RECORD), self.records)

    def test_fallbacks_are_counted_and_stay_in_the_scores(self):
        fallback = {self.text(qid) for qid in self.ids[:2]}
        self.site.arms_fallback = fallback
        self.site.results = lambda text, keywords, arms: [BAD, ITEM] if arms and text in fallback else [ITEM]
        paths = self.paired_runs()
        out, _ = self.gate(paths, "--dry-run", "--record-issue", DRY_ISSUE, "--mark", ARMS_MARK, "--no-mark", NO_MARK,
                           status=1)
        self.assertIn(f"Mark {ARMS_MARK}, change: worked {len(self.ids) - 2}, fell back 2, no sign 0\n", out)
        self.assertNotIn("Dry run finding", out)
        means = self.means(DRY_RECORD, DRY_ISSUE)
        self.assertLess(means["full"]["failed_as_misses"], 0)
        self.assertEqual(means["keywords_only"]["failed_as_misses"], 0.0)

    def test_a_dry_run_that_records_on_the_change_issue_checks_and_lists_it_once(self):
        paths = self.paired_runs()
        self.client.reads.clear()
        self.gate(paths, "--dry-run", "--record-issue", CHANGE, "--mark", ARMS_MARK, "--no-mark", NO_MARK)
        self.assertEqual([self.client.reads.count(f"/api/v2/issues/{CHANGE}{part}") for part in ("", "/artifacts")],
                         [1, 1])
        self.assertIn((CHANGE, DRY_RECORD), self.records)
        self.assertNotIn((CHANGE, GATE_RECORD), self.records)

    def test_rerank_records_pass_with_a_step_mark_and_list_the_queries_without_its_sign(self):
        outcomes = {self.text(self.ids[0]): "timed_out", self.text(self.ids[1]): None}
        self.site.rerank = lambda text: outcomes.get(text, "reranked")
        paths = self.paired_runs(RERANK)
        reason = ("--no-mark", "the reranker skips keyword-only searches")
        out, _ = self.gate(paths, "--mark", RERANK_MARK, *reason)
        n = len(self.ids)
        self.assertIn(f"Mark {RERANK_MARK}, change: worked {n - 2}, fell back 1, no sign 1\n", out)
        self.assertIn(f"Mark {RERANK_MARK}, change, queries with no sign: {self.ids[1]}\n", out)
        self.assertIn("Gate verdict: pass", out)

    def test_a_run_without_the_reads_of_production_is_refused(self):
        paths = self.paired_runs()
        for mode in MODES:
            paths["main", mode] = self.root / f"no-reads-{mode}.gz"
            self.run_command(mode=mode, out=paths["main", mode], commit=None)
        _, err = self.gate(paths, "--mark", ARMS_MARK, "--no-mark", NO_MARK, status=1)
        self.assertIn("gate: a run lacks the reads of run --commit\n", err)
        self.assertNotIn((CHANGE, GATE_RECORD), self.records)
        out, _ = self.gate(paths, "--dry-run", "--record-issue", DRY_ISSUE, "--mark", ARMS_MARK, "--no-mark", NO_MARK)
        for finding in ("a run lacks the reads of run --commit", "the gate mixes paired and separate runs"):
            self.assertIn(f"Dry run finding: {finding}\n", out)

    def test_a_step_run_without_the_reads_is_refused(self):
        paths = self.paired_runs()
        marks = ("--mark", ARMS_MARK, "--no-mark", NO_MARK)
        step = {mode: self.root / f"step-{mode}.gz" for mode in MODES}
        option = ("--step", f"early={step['full']},{step['keywords_only']}")
        for mode in MODES:
            self.run_command(mode=mode, out=step[mode], commit=None)
        _, err = self.gate(paths, *option, *marks, status=1)
        self.assertIn("gate: a run lacks the reads of run --commit\n", err)
        for mode in MODES:
            self.run_command(mode=mode, out=step[mode])
        out, _ = self.gate(paths, *option, *marks)
        self.assertIn("Gate verdict: pass", out)

    def test_paired_and_separate_runs_in_one_gate_are_refused(self):
        paths = self.paired_runs()
        paths["main", "keywords_only"] = self.root / "separate.gz"
        self.run_command(mode="keywords_only", out=paths["main", "keywords_only"])
        _, err = self.gate(paths, "--mark", ARMS_MARK, "--no-mark", NO_MARK, status=1)
        self.assertIn("gate: the gate mixes paired and separate runs\n", err)

    def test_the_two_sides_of_a_paired_run_must_match(self):
        paths = self.paired_runs()
        saved = {path: path.read_bytes() for path in paths.values()}
        for change in (lambda run: run.header["paired_header"].update(sent=False),
                       lambda run: run.header["paired_header"].update(value="off"),
                       lambda run: run.header.update(started_at="2026-12-01T00:00:01Z")):
            for mode in MODES:
                with self.subTest(change=change, mode=mode):
                    for path, data in saved.items():
                        path.write_bytes(data)
                    self.rewrite(paths["change", mode], change)
                    _, err = self.gate(paths, "--mark", ARMS_MARK, "--no-mark", NO_MARK, status=1)
                    self.assertIn("gate: the two sides of a paired run do not match\n", err)
        for path, data in saved.items():
            path.write_bytes(data)
        paths["main", "keywords_only"] = paths["change", "keywords_only"]
        _, err = self.gate(paths, "--mark", ARMS_MARK, "--no-mark", NO_MARK, status=1)
        self.assertIn("gate: the two sides of a paired run do not match\n", err)

    def test_the_two_side_files_given_in_swapped_order_are_refused(self):
        for mode in MODES:
            with self.subTest(mode=mode):
                paths = self.paired_runs()
                paths["main", mode], paths["change", mode] = paths["change", mode], paths["main", mode]
                _, err = self.gate(paths, "--mark", ARMS_MARK, "--no-mark", NO_MARK, status=1)
                self.assertIn("gate: the two sides of a paired run do not match\n", err)


class SeparateRunsTest(SidesTest):
    def separate_runs(self, main_hits, change_hits, between):
        paths = {}
        self.site.results = lambda text, keywords, arms: main_hits
        for mode in MODES:
            paths["main", mode] = self.root / f"main-{mode}.gz"
            self.run_command(mode=mode, out=paths["main", mode], commit=BEFORE)
        self.clock.sleep(3600.5)
        between()
        self.site.commit, self.site.pipeline = AFTER, NEW_PIPELINE
        self.site.results = lambda text, keywords, arms: change_hits
        for mode in MODES:
            paths["change", mode] = self.root / f"change-{mode}.gz"
            self.run_command(mode=mode, out=paths["change", mode], commit=AFTER)
        return paths

    def test_a_full_search_mark_does_not_excuse_keyword_only_sides_of_one_build_in_separate_runs(self):
        paths = {("main", "full"): self.root / "main-full.gz"}
        self.run_command(out=paths["main", "full"])
        self.site.commit, self.site.pipeline, self.site.arms_always = AFTER, NEW_PIPELINE, True
        self.site.results = lambda text, keywords, arms: [BAD] if keywords else [ITEM]
        for side, mode in (("main", "keywords_only"), ("change", "full"), ("change", "keywords_only")):
            paths[side, mode] = self.root / f"{side}-{mode}.gz"
            self.run_command(mode=mode, out=paths[side, mode], commit=AFTER)
        _, err = self.gate(paths, "--mark", ARMS_MARK, "--no-mark", NO_MARK, status=1)
        self.assertIn("gate: a mode without a mark needs two sides with different pipeline versions\n", err)
        out, _ = self.gate(paths, "--dry-run", "--record-issue", DRY_ISSUE, "--mark", ARMS_MARK, "--no-mark", NO_MARK)
        n = len(self.ids)
        self.assertIn(f"Mark {ARMS_MARK}, change: worked {n}, fell back 0, no sign 0\n", out)
        self.assertIn("Dry run finding: a mode without a mark needs two sides with different pipeline versions\n", out)

    def test_a_keyword_only_main_side_made_after_a_harmful_release_is_refused(self):
        paths = {("main", "full"): self.root / "main-full.gz"}
        self.run_command(out=paths["main", "full"])
        self.site.commit, self.site.pipeline = AFTER, NEW_PIPELINE
        self.site.results = lambda text, keywords, arms: [BAD] if keywords else [ITEM]
        for side, mode in (("main", "keywords_only"), ("change", "full"), ("change", "keywords_only")):
            paths[side, mode] = self.root / f"{side}-{mode}.gz"
            self.run_command(mode=mode, out=paths[side, mode], commit=AFTER)
        _, err = self.gate(paths, *SEPARATE, status=1)
        self.assertIn("gate: a mode without a mark needs two sides with different pipeline versions\n", err)
        out, _ = self.gate(paths, "--dry-run", "--record-issue", DRY_ISSUE, *SEPARATE)
        self.assertEqual(out.count("Dry run finding: a mode without a mark needs two sides with different pipeline "
                                   "versions\n"), 1)
        self.assertIn("Dry run verdict: pass", out)

    def test_a_side_whose_records_name_no_pipeline_version_is_refused_without_a_mark(self):
        paths = self.separate_runs([ITEM], [ITEM], lambda: None)
        out, _ = self.gate(paths, *SEPARATE)
        self.assertIn("Gate verdict: pass", out)

        def unversioned(run):
            for line in run.lines:
                for request in line["requests"]:
                    request["record"]["pipeline_version"] = None

        self.rewrite(paths["change", "keywords_only"], unversioned)
        _, err = self.gate(paths, *SEPARATE, status=1)
        self.assertIn("gate: a mode without a mark needs two sides with different pipeline versions\n", err)

    def test_two_servers_of_two_builds_over_the_same_items_pass(self):
        change_site = Site(self.clock)
        change_site.records = self.site.records
        change_site.commit, change_site.pipeline = AFTER, NEW_PIPELINE
        change_url = self.serve(change_site)
        paths = {}
        for side, url, commit in (("main", self.url, BEFORE), ("change", change_url, AFTER)):
            for mode in MODES:
                paths[side, mode] = self.root / f"{side}-{mode}.gz"
                self.run_command(mode=mode, out=paths[side, mode], commit=commit, url=url)
        n = len(self.ids)
        self.assertEqual((len(self.site.searches), len(change_site.searches), len(self.site.records)),
                         (2 * n, 2 * n, 4 * n))
        self.assertEqual(read_saved_run(paths["change", "full"]).header["url"], change_url)
        out, _ = self.gate(paths, *SEPARATE)
        self.assertIn(f"Answered searches with a search record, full: main {n} of {n}, change {n} of {n}\n", out)
        self.assertIn("Pipeline versions: main 1, change 1, shared 0\n", out)
        self.assertIn("Gate verdict: pass", out)

    def created_now(self):
        self.client.routes[issue_route(NEW)]["created_at"] = stamp(self.clock.wall())

    def test_an_item_created_between_the_runs_and_put_first_on_the_later_side_changes_no_score(self):
        paths = self.separate_runs([ITEM], [NEW, ITEM], self.created_now)
        out, _ = self.gate(paths, *SEPARATE)
        self.assertIn("Items removed: 1 created after the first run began, 0 deleted\n", out)
        self.assertIn("Time between the runs, full: 3743 s\n", out)
        self.assertIn("Time between the runs, keywords_only: 3743 s\n", out)
        self.assertIn("Pipeline versions: main 1, change 1, shared 0\n", out)
        self.assertEqual(self.means()["full"], {"failed_as_misses": 0.0, "failed_left_out": 0.0})
        self.assertEqual(self.record()["sides"]["items"]["late"], 1)

    def test_an_item_that_answers_404_keeps_its_place_on_both_sides_and_is_counted(self):
        def lose():
            for key in (GONE, EDITED):
                self.client.routes.pop(issue_route(key))

        paths = self.separate_runs([GONE, ITEM], [EDITED, GONE, ITEM], lose)
        out, _ = self.gate(paths, *SEPARATE)
        self.assertIn("Items removed: 0 created after the first run began, 0 deleted\n", out)
        self.assertIn("Items kept that answer 404 to this reader: 2 in a run's first ten, 0 only in the pool\n", out)
        self.assertIn("Items that answer 404 in a query's first ten: main 1, change 2\n", out)
        self.assertEqual(self.record()["sides"]["items"]["not_found_first_ten"], {"main": 1, "change": 2})
        self.assertIn("Warning: Dispatch answers 404 also to a reader who may not see the item's project", out)
        self.assertGreater(self.means()["full"]["failed_as_misses"], 0)

    def test_an_item_marked_deleted_is_removed_and_counted(self):
        def delete():
            self.client.routes[issue_route(GONE)]["deleted_at"] = stamp(self.clock.wall())

        paths = self.separate_runs([GONE, ITEM], [ITEM], delete)
        out, _ = self.gate(paths, *SEPARATE)
        self.assertIn("Items removed: 0 created after the first run began, 1 deleted\n", out)
        self.assertNotIn("Warning: ", out)
        self.assertEqual(self.means()["full"], {"failed_as_misses": 0.0, "failed_left_out": 0.0})

    def test_a_pool_item_that_answers_404_changes_no_score_and_is_counted(self):
        paths = self.separate_runs([ITEM], [ITEM], lambda: self.client.routes.pop(issue_route(BAD)))
        out, _ = self.gate(paths, *SEPARATE)
        self.assertIn("Items kept that answer 404 to this reader: 0 in a run's first ten, 1 only in the pool\n", out)
        self.assertEqual(self.means()["full"], {"failed_as_misses": 0.0, "failed_left_out": 0.0})
        self.assertEqual(self.record()["sides"]["items"]["not_found_pool_only"], 1)

    def test_a_deleted_pool_item_leaves_the_pool_and_a_control_that_keeps_it_scores_otherwise(self):
        self.use_pool({**POOL, GONE: 2})
        paths = self.separate_runs([ITEM], [BAD, ITEM], lambda: None)
        self.gate(paths, *SEPARATE, status=1)
        kept = self.means()["full"]["failed_as_misses"]
        self.client.routes[issue_route(GONE)]["deleted_at"] = stamp(ORIGIN)
        out, _ = self.gate(paths, *SEPARATE, status=1)
        self.assertIn("Items removed: 0 created after the first run began, 1 deleted\n", out)
        removed = self.means()["full"]["failed_as_misses"]
        self.use_pool(POOL)
        self.gate(paths, *SEPARATE, status=1)
        self.assertAlmostEqual(removed, self.means()["full"]["failed_as_misses"], places=12)
        self.assertLess(removed, kept)
        self.assertLess(kept, 0)

    def test_an_item_without_a_creation_time_is_kept_and_listed(self):
        paths = self.separate_runs([ITEM], [EDITED], lambda: self.client.routes[issue_route(EDITED)].pop("created_at"))
        out, _ = self.gate(paths, *SEPARATE)
        self.assertIn(f"Items kept without a creation time: 1\n  {EDITED}\n", out)
        self.assertEqual(self.means()["full"], {"failed_as_misses": 0.0, "failed_left_out": 0.0})

    def test_an_item_only_edited_between_the_runs_keeps_its_place(self):
        def edit():
            self.client.routes[issue_route(EDITED)]["updated_at"] = stamp(self.clock.wall())

        paths = self.separate_runs([ITEM, BAD], [EDITED, BAD], edit)
        out, _ = self.gate(paths, *SEPARATE)
        self.assertIn("Items removed: 0 created after the first run began, 0 deleted\n", out)
        self.assertEqual(self.means()["full"], {"failed_as_misses": 0.0, "failed_left_out": 0.0})

    def test_a_control_without_removal_shows_the_new_item_as_a_loss(self):
        paths = self.separate_runs([ITEM], [NEW, ITEM], lambda: None)
        self.gate(paths, *SEPARATE, status=1)
        self.assertLess(self.means()["full"]["failed_as_misses"], 0)


class DateExclusionsTest(unittest.TestCase):
    def test_a_removed_item_gives_its_place_to_the_next_and_a_404_or_undated_item_keeps_its_own(self):
        keys = [f"issue:ACME-{n}" for n in range(1, 13)]
        line = {"id": "Q1", "requests": [], "results": [{"kind": "issue", "id": key.split(":")[1], "rank": rank}
                                                        for rank, key in enumerate(keys, 1)]}
        runs = {"run": SavedRun({"mode": "full", "set_version": 2}, [line])}
        for first, late in (("deleted", {keys[10]}), ("late", {keys[0], keys[10]}), ("not found", set()),
                            ("undated", set()), (None, set())):
            def created_at(key):
                if key == keys[0] and first == "undated":
                    return None
                newer = key == keys[10] or (key == keys[0] and first == "late")
                return ORIGIN + timedelta(days=1 if newer else -1)

            items = type("Items", (), {"created_at": staticmethod(created_at)})
            gone = first if first in ("deleted", "not found") else None
            with self.subTest(first=first):
                found = date_exclusions(runs, items, lambda key: True, ORIGIN,
                                        gone=lambda key: gone if key == keys[0] else None)
                self.assertEqual(found, (late, {keys[0]} if first == "undated" else set(),
                                         {keys[0]: gone} if gone else {}))


class MarkStateTest(unittest.TestCase):
    def test_each_record_falls_into_one_group(self):
        step, shape = parse_mark(RERANK_MARK, "run"), parse_mark(ARMS_MARK, "run")
        keyword = {"name": "keyword_fallback", "outcome": "ok"}

        def request(shape="meaning-every", fallback=None, *steps):
            return {"status": 200, "record": {"shape": shape, "fallback_reason": fallback,
                                              "steps": [*COMMON_STEPS, *steps]}}

        def rerank(outcome):
            return {"name": "rerank", "outcome": outcome}

        cases = [
            (step, request(), "no_sign"),
            (step, request("meaning-every", None, rerank("reranked")), "worked"),
            (step, request("meaning-every", None, rerank("ok")), "worked"),
            (step, request("meaning-every", None, {"name": "prerank", "outcome": "reranked"}), "no_sign"),
            *((step, request("meaning-every", None, rerank(outcome)), "fell_back")
              for outcome in ("timed_out", "failed", "canceled", "skipped", "other")),
            (step, request("meaning-every", "meaning_timeout", rerank("reranked")), "fell_back"),
            (step, request("meaning-every", None, rerank("reranked"), keyword), "fell_back"),
            (shape, request("meaning-every+vectors"), "worked"),
            (shape, request("meaning-every+vectors", "meaning_timeout"), "fell_back"),
            (shape, request("meaning-every+vectors", None, keyword), "fell_back"),
            (shape, request("meaning-every+vectors-x"), "no_sign"),
            (shape, request("meaning-every"), "no_sign"),
            (shape, {"status": 200, "record": None}, "no_sign"),
            (shape, None, "no_sign"),
        ]
        for mark, searched, state in cases:
            with self.subTest(mark=mark.text, searched=searched):
                self.assertEqual(mark_state(searched, mark), state)

    def test_a_record_word_of_another_shape_is_kept_as_other_and_counts_as_a_fallback(self):
        kept = _kept_record({"shape": "meaning-every+vectors", "fallback_reason": "Not A Word!",
                             "steps": [{"name": "rerank", "us": 3, "outcome": "Re Ranked"}, {"name": "No Name"}]})
        self.assertEqual(kept["steps"], [{"name": "rerank", "outcome": "other"}])
        self.assertEqual(kept["fallback_reason"], "other")
        self.assertEqual(mark_state({"record": kept}, parse_mark(RERANK_MARK, "run")), "fell_back")
        self.assertEqual(mark_state({"record": kept}, parse_mark(ARMS_MARK, "run")), "fell_back")


class GoneTest(unittest.TestCase):
    def test_an_item_is_gone_when_dispatch_no_longer_returns_it(self):
        issue = "/api/v2/issues/ACME-{}?exclude=artifacts".format

        class Client:
            base = "https://example.invalid"
            answers = {
                issue(1): {"key": "ACME-1", "deleted_at": None},
                "/api/v2/comments/c1": {"id": "c1", "deleted_at": None},
                "/api/v2/comments/c2": {"id": "c2", "deleted_at": "2026-12-01T00:00:00Z"},
                "/api/v2/messages/m1": {"id": "m0", "replies": []},
                issue(2): (403, None), issue(3): (404, "ISSUE_NOT_FOUND"), issue(4): (410, "ARTIFACT_DELETED"),
                issue(5): (404, "NO_ROUTE"), issue(6): (500, "INTERNAL"), issue(7): (410, "PAGE_TOKEN_EXPIRED"),
                issue(8): (410, None),
            }

            def get(self, path):
                answer = self.answers[path]
                if isinstance(answer, tuple):
                    status, code = answer
                    raise DispatchRefused(status, "refused", code)
                return answer

        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        items = ItemReads(Client(), root)
        expected = {"issue:ACME-1": None, "comment:c1": None, "comment:c2": "deleted", "message:m1": "not found",
                    "issue:ACME-2": None, "issue:ACME-3": "not found", "issue:ACME-4": "deleted"}
        self.assertEqual({key: items.gone(key) for key in expected}, expected)
        self.assertEqual(items.metadata("message:m1").created_at, None)
        for key in ("issue:ACME-5", "issue:ACME-6", "issue:ACME-7", "issue:ACME-8"):
            with self.subTest(key=key), self.assertRaises(DispatchRefused):
                items.gone(key)
        for key in ("issue:ACME-7", "issue:ACME-8"):
            for read in (items.metadata, items.text):
                with self.subTest(key=key, read=read.__name__), self.assertRaises(DispatchRefused):
                    read(key)

    def test_prefetch_reads_each_item_once_and_leaves_a_failed_read_to_its_caller(self):
        class Client:
            base = "https://example.invalid"

            def __init__(self):
                self.reads = []
                self.lock = threading.Lock()

            def get(self, path):
                with self.lock:
                    self.reads.append(path)
                if path.endswith("ACME-6?exclude=artifacts"):
                    raise DispatchRefused(500, "refused")
                return {"key": urlsplit(path).path.rsplit("/", 1)[1], "created_at": "2026-11-01T00:00:00Z"}

        client = Client()
        items = ItemReads(client, Path(self.enterContext(tempfile.TemporaryDirectory())))
        keys = [f"issue:ACME-{n}" for n in range(1, 7)]
        items.prefetch([*keys, *keys])
        self.assertEqual(sorted(client.reads), [f"/api/v2/issues/{key.split(':')[1]}?exclude=artifacts"
                                                for key in keys])
        self.assertEqual([items.gone(key) for key in keys[:5]], [None] * 5)
        self.assertEqual(len(client.reads), 6)
        with self.assertRaises(DispatchRefused):
            items.gone(keys[5])
        self.assertEqual(len(client.reads), 7)

    def test_prefetch_reads_one_item_at_a_time_when_the_client_has_a_pace(self):
        class Client:
            base = "https://example.invalid"

            def __init__(self, pace):
                self.pace, self.reads, self.active, self.most = pace, [], 0, 0
                self.lock = threading.Lock()

            def get(self, path):
                with self.lock:
                    self.reads.append(path)
                    self.active += 1
                    self.most = max(self.most, self.active)
                threading.Event().wait(0.05)
                with self.lock:
                    self.active -= 1
                return {"key": urlsplit(path).path.rsplit("/", 1)[1], "created_at": "2026-11-01T00:00:00Z"}

        keys = [f"issue:ACME-{n}" for n in range(1, 7)]
        for pace in (3.0, 0.0):
            with self.subTest(pace=pace):
                client = Client(pace)
                ItemReads(client, Path(self.enterContext(tempfile.TemporaryDirectory()))).prefetch(keys)
                if pace:
                    self.assertEqual(client.most, 1)
                    self.assertEqual(client.reads, [f"/api/v2/issues/{key.split(':')[1]}?exclude=artifacts"
                                                    for key in keys])
                else:
                    self.assertGreater(client.most, 1)

    def test_one_run_reads_each_item_path_once_with_refusals_and_threads(self):
        class Client:
            base = "https://example.invalid"

            def __init__(self):
                self.reads, self.lock = [], threading.Lock()

            def get(self, path):
                with self.lock:
                    self.reads.append(path)
                threading.Event().wait(0.05)
                refusals = {"/api/v2/issues/ACME-404?exclude=artifacts": (404, "ISSUE_NOT_FOUND"),
                            "/api/v2/issues/ACME-410?exclude=artifacts": (410, "ARTIFACT_DELETED")}
                if path in refusals:
                    raise DispatchRefused(refusals[path][0], "refused", refusals[path][1])
                return {"key": "ACME-50", "status": "todo", "title": "Owner"}

        client = Client()
        items = ItemReads(client, Path(self.enterContext(tempfile.TemporaryDirectory())))
        for key, reason in (("issue:ACME-404", "not found"), ("issue:ACME-410", "deleted")):
            with self.subTest(key=key):
                self.assertEqual(items.gone(key), reason)
                self.assertIsNone(items.metadata(key).created_at)
                self.assertIsNone(items.text(key))
        titles = []
        threads = [threading.Thread(target=lambda: titles.append(items._issue_title("ACME-50"))) for _ in range(4)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()
        self.assertEqual(titles, ["ACME-50 [todo]: Owner"] * 4)
        self.assertEqual(client.reads, [f"/api/v2/issues/{key}?exclude=artifacts"
                                        for key in ("ACME-404", "ACME-410", "ACME-50")])

    def test_threads_waiting_for_one_read_share_its_failure_and_the_next_caller_reads_again(self):
        waiting, everyone = [], threading.Event()

        class Counted(Future):
            def exception(self, timeout=None):
                if not self.done():
                    waiting.append(self)
                    if len(waiting) == 3:
                        everyone.set()
                return super().exception(timeout)

        class Client:
            base = "https://example.invalid"

            def __init__(self):
                self.reads = []

            def get(self, path):
                self.reads.append(path)
                everyone.wait(5)
                raise DispatchUnanswered(path, 503, "busy")

        client = Client()
        items = ItemReads(client, Path(self.enterContext(tempfile.TemporaryDirectory())))
        failures, lock = [], threading.Lock()

        def ask():
            try:
                items._issue_title("ACME-50")
            except DispatchUnanswered as error:
                with lock:
                    failures.append(error.status)

        with patch("quality_dispatch.Future", Counted):
            threads = [threading.Thread(target=ask) for _ in range(4)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join()
        self.assertTrue(everyone.is_set())
        self.assertEqual(failures, [503] * 4)
        self.assertEqual(client.reads, ["/api/v2/issues/ACME-50?exclude=artifacts"])
        with self.assertRaises(DispatchUnanswered):
            items._issue_title("ACME-50")
        self.assertEqual(client.reads, ["/api/v2/issues/ACME-50?exclude=artifacts"] * 2)

    def test_a_refusal_is_kept_only_when_it_says_the_item_is_unavailable(self):
        class Client:
            base = "https://example.invalid"

            def __init__(self, status, code):
                self.status, self.code, self.reads = status, code, 0

            def get(self, path):
                self.reads += 1
                raise DispatchRefused(self.status, "refused", self.code)

        for status, code, reads in ((403, None, 1), (404, "ISSUE_NOT_FOUND", 1), (410, "ARTIFACT_DELETED", 1),
                                    (404, "NO_ROUTE", 2), (410, "PAGE_TOKEN_EXPIRED", 2), (500, "INTERNAL", 2)):
            with self.subTest(status=status, code=code):
                client = Client(status, code)
                items = ItemReads(client, Path(self.enterContext(tempfile.TemporaryDirectory())))
                for _ in range(2):
                    with self.assertRaises(DispatchRefused) as refused:
                        items._row("/api/v2/issues/ACME-1")
                    self.assertEqual((refused.exception.status, refused.exception.code), (status, code))
                self.assertEqual(client.reads, reads)


class ReadPaceTest(unittest.TestCase):
    def commands(self):
        paths = [str(Path(self.enterContext(tempfile.TemporaryDirectory())) / name) for name in "abcd"]
        return (["outcome", "--later-full", paths[0], "--later-keywords", paths[1], "--model-under-test", "none"],
                ["gate", "--dry-run", "--issue", CHANGE, "--record-issue", DRY_ISSUE, "--commit", "a" * 40,
                 "--aim", "short", "--main-full", paths[0], "--main-keywords", paths[1], "--change-full", paths[2],
                 "--change-keywords", paths[3], "--no-mark", "a test", "--model-under-test", "none"])

    def test_read_pace_reaches_the_client_of_gate_and_outcome(self):
        made = []

        def client(**options):
            made.append(options.get("pace"))
            raise RuntimeError("no Dispatch in this test")

        with patch("score_set.ReadOnlyDispatch", client), redirect_stderr(io.StringIO()):
            for command in self.commands():
                with self.subTest(command=command[0]):
                    made.clear()
                    self.assertEqual(main([*command, "--read-pace", "3"]), 1)
                    self.assertEqual(made[:1], [3.0])

    def test_read_pace_must_be_finite_nonnegative_seconds(self):
        made = []
        with patch("score_set.ReadOnlyDispatch", lambda **options: made.append(options)):
            for command in self.commands():
                for pace in ("-3", "nan", "inf"):
                    with self.subTest(command=command[0], pace=pace), redirect_stderr(io.StringIO()) as stderr:
                        self.assertEqual(main([*command, "--read-pace", pace]), 1)
                        self.assertIn("--read-pace", stderr.getvalue())
        self.assertEqual(made, [])


if __name__ == "__main__":
    unittest.main()
