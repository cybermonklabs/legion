"""Exercise the paired time run against a local HTTP server."""

import contextlib
import hashlib
import io
import tempfile
import threading
import time
import unittest
from http.server import ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

import score_set
from measure_test import FakeClock
from quality_run import PairedHeader, RunRefused
from quality_set import ClassRule, classify
from quality_set_test import CLASS_RULE, agent, context, data, header
from quality_times import keys_alone, length_bucket, read_times, run_paired_times, summarize
from stand_in_dispatch import QuietHandler, serving

RERANK = "Dispatch-Reranker"
RULE = ClassRule.parse(CLASS_RULE)
COMMIT = "a" * 40
OTHER_COMMIT = "b" * 40


def record_id(number):
    return f"00000000-0000-4000-8000-{number:012d}"


def on_first_in_round_one(search_id):
    return hashlib.sha256(search_id.encode("utf-8")).digest()[0] % 2 == 1


def answered(number, text, arm):
    return 200, {"items": [{"kind": "issue", "id": "ACME-1", "title": "a secret title"}],
                 "search_id": record_id(number), "took_ms": 5}


class TimedHandler(QuietHandler):
    def do_GET(self):
        server = self.server
        with server.lock:
            server.in_flight += 1
            server.most_in_flight = max(server.most_in_flight, server.in_flight)
        try:
            url = urlsplit(self.path)
            if url.path == "/healthz":
                self.respond(200, {"commit": server.commits.pop(0)})
                return
            text, arm = parse_qs(url.query)["q"][0], self.headers.get(RERANK)
            server.asked.append((server.clock.now if server.clock else None, text, arm))
            status, body = server.answer(len(server.asked), text, arm)
            if server.clock:
                server.clock.now += server.answer_seconds
            if server.sleep:
                time.sleep(server.sleep.pop(0) if server.sleep else 0)
            with contextlib.suppress(BrokenPipeError, ConnectionResetError):
                self.respond(status, body)
        finally:
            with server.lock:
                server.in_flight -= 1


class PairedTimesTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.server = serving(self, ThreadingHTTPServer(("127.0.0.1", 0), TimedHandler))
        server = self.server
        server.lock, server.in_flight, server.most_in_flight = threading.Lock(), 0, 0
        server.asked, server.commits, server.sleep = [], [], []
        server.clock, server.answer_seconds, server.answer = None, 0.0, answered
        self.url = f"http://127.0.0.1:{server.server_port}"
        self.set_path, self.out = self.directory / "set.gz", self.directory / "times.jsonl"
        self.bearer = self.directory / "bearer"
        self.bearer.write_text("stand-in-token\n", encoding="utf-8")
        self.paired = PairedHeader(RERANK, "on", "on", self.out)

    def write_set(self, *searches):
        rows = [agent(qid, text=text, context=context(), **{"class": classify(text, RULE)}) for qid, text in searches]
        self.set_path.write_bytes(data(*rows, meta=header(2, frozen=False)))

    def run_times(self, **options):
        return run_paired_times(self.set_path, self.url, self.bearer, self.paired, self.out,
                                **{"gap_s": 0, **options})

    def fake_clock(self):
        clock = FakeClock()
        self.server.clock = clock
        self.enterContext(patch("quality_times.time", clock))
        return clock

    def test_each_search_is_asked_back_to_back_in_two_rounds_its_id_fixing_the_first_arm_and_round_two_swaps(self):
        searches = [(qid, f"parcel {qid}") for qid in ("A001", "A002", "A004", "A005", "A009", "A010")]
        self.write_set(*searches)
        self.assertEqual({on_first_in_round_one(qid) for qid, _ in searches}, {True, False})
        run = self.run_times()
        expected = []
        for round_ in (1, 2):
            for qid, text in searches:
                on_first = on_first_in_round_one(qid) != (round_ == 2)
                for order, arm in enumerate(("on", "off") if on_first else ("off", "on"), 1):
                    expected.append((qid, text, round_, order, arm))
        self.assertEqual([(text, arm) for _, text, arm in self.server.asked],
                         [(text, "on" if arm == "on" else None) for _, text, _, _, arm in expected])
        self.assertEqual([(line["search"], line["round"], line["order"], line["arm"]) for line in run.lines],
                         [(qid, round_, order, arm) for qid, _, round_, order, arm in expected])
        self.assertEqual(read_times(self.out), run)
        self.assertEqual(run.header["header"], {"name": RERANK, "value": "on"})
        self.assertEqual((run.end["requests"], run.end["stopped"]), (24, None))

    def test_a_request_line_holds_its_time_status_fallback_record_length_and_first_twenty_results_alone(self):
        text = "café délai"
        self.write_set(("A001", text))
        items = [{"kind": "document", "id": f"00000000-0000-4000-8000-{n:012d}", "title": "a secret title",
                  "snippet": "secret words"} for n in range(25)]

        def answer(number, asked, arm):
            body = {"items": items, "search_id": record_id(number), "took_ms": 7}
            return 200, body | ({"rerank_fallback": "timed_out"} if arm == "on" else {})

        self.server.answer = answer
        run = self.run_times()
        on, off = (next(line for line in run.lines if line["arm"] == arm and line["round"] == 1)
                   for arm in ("on", "off"))
        self.assertEqual(set(on), {"search", "arm", "round", "order", "at", "wall_ms", "took_ms", "status", "error",
                                   "rerank_fallback", "search_record", "chars", "keys_alone", "results"})
        self.assertEqual((on["status"], on["error"], on["rerank_fallback"], off["rerank_fallback"]),
                         (200, None, "timed_out", None))
        self.assertEqual((on["chars"], on["keys_alone"], on["took_ms"]), (10, False, 7))
        self.assertIsInstance(on["wall_ms"], float)
        self.assertGreaterEqual(on["wall_ms"], 0)
        self.assertEqual(on["results"], [{"kind": "document", "id": item["id"]} for item in items[:20]])
        records = [line["search_record"] for line in run.lines]
        self.assertEqual(records, [record_id(number) for number in range(1, 5)])
        written = self.out.read_text(encoding="utf-8")
        for private in ("secret", "café", text):
            self.assertNotIn(private, written)

    def test_one_request_is_in_flight_and_each_starts_the_gap_after_the_answer_before_it(self):
        self.write_set(("A001", "parcel one"), ("A002", "parcel two"))
        clock = self.fake_clock()
        self.server.answer_seconds = 1.5
        run_paired_times(self.set_path, self.url, self.bearer, self.paired, self.out)
        starts = [at for at, _, _ in self.server.asked]
        self.assertEqual(len(starts), 8)
        self.assertEqual(starts[0], 0)
        self.assertEqual([later - earlier for earlier, later in zip(starts, starts[1:])], [7.5] * 7)
        self.assertEqual(self.server.most_in_flight, 1)
        self.assertEqual(clock.now, 8 * 1.5 + 7 * 6)
        self.assertEqual(read_times(self.out).header["gap_s"], 6.0)

    def test_the_stop_rule_stops_at_the_first_third_5xx_in_the_last_twenty_requests(self):
        self.write_set(*((f"A00{n}", f"parcel {n}") for n in range(1, 7)))
        for failing, stop_on_5xx, asked in (({2: 500, 10: 503, 21: 502}, True, 21),
                                            ({1: 500, 10: 503, 21: 502}, True, 24),
                                            ({2: 500, 10: 503, 21: 502}, False, 24)):
            with self.subTest(failing=failing, stop_on_5xx=stop_on_5xx):
                self.server.asked = []
                self.server.answer = lambda number, text, arm, failing=failing: (
                    (failing[number], {}) if number in failing else answered(number, text, arm))
                self.out.unlink(missing_ok=True)
                run = self.run_times(stop_on_5xx=stop_on_5xx)
                self.assertEqual(len(self.server.asked), asked)
                self.assertEqual(len(run.lines), asked)
                self.assertEqual([line["status"] for line in run.lines if line["status"] != 200],
                                 [status for number, status in sorted(failing.items()) if number <= asked])
                self.assertEqual(run.end["stopped"], "3 or more 5xx in the last 20 requests" if asked == 21 else None)
                self.assertEqual(read_times(self.out), run)

    def test_a_request_that_outlasts_the_client_timeout_is_counted_as_a_timeout(self):
        self.write_set(("A001", "parcel one"))
        self.server.sleep = [0.6]
        run = self.run_times(client_timeout_s=0.2)
        self.assertEqual((run.lines[0]["status"], run.lines[0]["error"]), (None, "timeout"))
        self.assertEqual([line["status"] for line in run.lines[1:]], [200, 200, 200])
        arm = run.lines[0]["arm"]
        arms = summarize(run.lines)["groups"]["all"]["arms"]
        self.assertEqual((arms[arm]["timeouts"], arms[arm]["answered"], arms[arm]["requests"]), (1, 1, 2))

    def test_query_ids_ask_only_those_queries_in_the_sets_order_and_an_unknown_one_is_refused(self):
        self.write_set(("A001", "parcel one"), ("A002", "parcel two"), ("A003", "parcel three"))
        run = self.run_times(query_ids=["A003", "A001"])
        self.assertEqual(sorted({line["search"] for line in run.lines}), ["A001", "A003"])
        self.assertEqual([line["search"] for line in run.lines][::2], ["A001", "A003"] * 2)
        self.server.asked = []
        for query_ids in (["A001", "A999"], [], ["A001", "A001"]):
            with self.subTest(query_ids=query_ids), self.assertRaises(RunRefused):
                run_paired_times(self.set_path, self.url, self.bearer, self.paired, self.directory / "other.jsonl",
                                 gap_s=0, query_ids=query_ids)
        self.assertEqual(self.server.asked, [])

    def test_the_commit_is_read_from_healthz_before_the_first_search_and_after_the_last(self):
        self.write_set(("A001", "parcel one"))
        self.server.commits = [OTHER_COMMIT]
        with self.assertRaisesRegex(RunRefused, "/healthz names another commit"):
            self.run_times(commit=COMMIT)
        self.assertEqual((self.server.asked, self.out.exists()), ([], False))
        self.server.commits = [COMMIT, OTHER_COMMIT]
        with self.assertRaisesRegex(RunRefused, "/healthz names another commit after the last search"):
            self.run_times(commit=COMMIT)
        run = read_times(self.out)
        self.assertEqual(len(run.lines), 4)
        self.assertEqual((run.header["commit"], run.end["healthz_after"]), (COMMIT, OTHER_COMMIT))

    def test_the_command_runs_the_searches_prints_the_summary_and_reads_the_file_again(self):
        self.write_set(("A001", "parcel one"), ("A002", "ACME-1"))
        arguments = ["paired-times", "--set", str(self.set_path), "--url", self.url, "--bearer-file",
                     str(self.bearer), "--mode", "full", "--paired-header", f"{RERANK}=on", "--out", str(self.out),
                     "--gap", "0", "--seed", "3"]
        printed = io.StringIO()
        with contextlib.redirect_stdout(printed), contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(score_set.main(arguments), 0)
        self.assertEqual(len(self.server.asked), 8)
        self.assertIn("Group all: searches 2", printed.getvalue())
        self.assertIn("Group keys alone, the control: searches 1", printed.getvalue())
        again = io.StringIO()
        with contextlib.redirect_stdout(again):
            self.assertEqual(score_set.main(["paired-times-summary", "--times", str(self.out), "--seed", "3"]), 0)
        self.assertEqual(again.getvalue(), printed.getvalue())
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(score_set.main(arguments), 1)
        self.assertEqual(len(self.server.asked), 8)


def line(search, arm, round_, wall_ms, *, chars=20, keys=False, status=200, error=None, fallback=None):
    return {"search": search, "arm": arm, "round": round_, "order": 1, "at": "2027-01-02T00:00:00Z",
            "wall_ms": wall_ms, "took_ms": None, "status": status, "error": error, "rerank_fallback": fallback,
            "search_record": None, "chars": chars, "keys_alone": keys, "results": []}


class SummaryTest(unittest.TestCase):
    def lines(self):
        rows = []
        for search, chars, difference in (("S1", 10, 50), ("S2", 20, 60), ("S3", 40, 70), ("S4", 100, 80)):
            for round_, off, later in ((1, 100.0, 0.0), (2, 110.0, 10.0)):
                rows.append(line(search, "off", round_, off, chars=chars))
                rows.append(line(search, "on", round_, off + difference + later, chars=chars,
                                 fallback="timed_out" if (search, round_) == ("S1", 1) else None))
        for round_, off in ((1, 100.0), (2, 110.0)):
            rows.append(line("S5", "off", round_, off, chars=10, keys=True))
            rows.append(line("S5", "on", round_, off, chars=10, keys=True))
        rows += [line("S6", "off", 1, 100.0, chars=15),
                 line("S6", "on", 1, 60000.0, chars=15, status=None, error="timeout"),
                 line("S6", "off", 2, 110.0, chars=15), line("S6", "on", 2, 20.0, chars=15, status=503)]
        return rows

    def test_the_summary_gives_each_arm_the_paired_difference_the_fallbacks_and_the_failures(self):
        summary = summarize(self.lines(), seed=11)
        whole = summary["groups"]["all"]
        self.assertEqual(whole["searches"], 6)
        self.assertEqual(whole["arms"]["off"], {"requests": 12, "answered": 12, "median_ms": 105.0, "p95_ms": 110.0,
                                                "5xx": 0, "503": 0, "timeouts": 0, "other": 0})
        self.assertEqual(whole["arms"]["on"], {"requests": 12, "answered": 10, "median_ms": 170.0, "p95_ms": 200.0,
                                               "5xx": 1, "503": 1, "timeouts": 1, "other": 0})
        difference = whole["difference"]
        self.assertEqual((difference["searches"], difference["median_ms"], difference["p95_ms"]), (5, 65.0, 85.0))
        for name in ("median", "p95"):
            low, high = difference[f"{name}_interval"]
            self.assertLessEqual(low, difference[f"{name}_ms"])
            self.assertGreaterEqual(high, difference[f"{name}_ms"])
            self.assertGreaterEqual(low, 0.0)
            self.assertLessEqual(high, 85.0)
        self.assertEqual(whole["fallbacks"], {"answered": 10, "fell_back": 1, "rate": 0.1, "timed_out": 1, "failed": 0})
        self.assertEqual(summarize(self.lines(), seed=11), summary)

    def test_the_keys_alone_searches_are_a_control_apart_from_the_length_buckets(self):
        groups = summarize(self.lines(), seed=11)["groups"]
        self.assertEqual(list(groups), ["all", "keys alone", "1-12", "13-24", "25-48", "49+"])
        control = groups["keys alone"]
        self.assertEqual((control["searches"], control["difference"]["median_ms"], control["difference"]["p95_ms"],
                          control["difference"]["median_interval"]), (1, 0.0, 0.0, (0.0, 0.0)))
        self.assertEqual({name: groups[name]["searches"] for name in ("1-12", "13-24", "25-48", "49+")},
                         {"1-12": 1, "13-24": 2, "25-48": 1, "49+": 1})
        self.assertEqual({name: groups[name]["difference"]["median_interval"] for name in ("1-12", "25-48", "49+")},
                         {"1-12": (55.0, 55.0), "25-48": (75.0, 75.0), "49+": (85.0, 85.0)})
        self.assertEqual((groups["13-24"]["difference"]["searches"], groups["13-24"]["arms"]["on"]["503"]), (1, 1))

    def test_a_search_is_keys_alone_when_every_word_is_an_issue_key_as_dispatch_reads_it(self):
        for text, alone in (("INFRA-5540", True), ("INFRA-5540 INFRA-7302", True), ("infra-5540,", True),
                            ("(INFRA-5540)", True), ("INFRA-5540,INFRA-1", True), ("INFRA-5540 rerank", False),
                            ("INFRA-5540.2", False), ("INFRA-0", False), ("X-1", False), ("", False),
                            ("reranker", False), ("INFRA-5540x", False), ("_INFRA-5540", False),
                            ("INFRA-5540_", False), ("INFRA-5540\u0301", False), ("ACME-1 ACME-2.", True)):
            with self.subTest(text=text):
                self.assertIs(keys_alone(text), alone)

    def test_the_length_buckets_split_at_twelve_twenty_four_and_forty_eight_characters(self):
        self.assertEqual([length_bucket(chars) for chars in (1, 12, 13, 24, 25, 48, 49, 5000)],
                         ["1-12", "1-12", "13-24", "13-24", "25-48", "25-48", "49+", "49+"])


if __name__ == "__main__":
    unittest.main()
