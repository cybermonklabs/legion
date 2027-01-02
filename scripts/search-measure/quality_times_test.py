"""Exercise the paired time run against a local HTTP server."""

import contextlib
import hashlib
import io
import json
import os
import socketserver
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
from datetime import datetime, timedelta, timezone
from http.server import ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

import score_set
from measure_test import FakeClock
from quality_run import PairedHeader, RunRefused
from quality_set import ClassRule, classify
from quality_set_test import CLASS_RULE, agent, context, data, header, held_out
from quality_times import keys_alone, length_bucket, read_times, run_paired_times, summarize, summary_lines
from stand_in_dispatch import QuietHandler, serving

RERANK = "Dispatch-Reranker"
RULE = ClassRule.parse(CLASS_RULE)
COMMIT = "a" * 40
OTHER_COMMIT = "b" * 40
ORIGIN = datetime(2027, 1, 2, tzinfo=timezone.utc)
IDS = [f"A{number:03d}" for number in range(1, 30)]
HELD = next(qid for qid in IDS if held_out(qid))
TUNING = [qid for qid in IDS if not held_out(qid)][:3]
SEARCH = "/api/v2/search-results"
STOPPED = "paired-times: stopped at 3 or more failures in the last 20 requests\n"
COMMIT_AFTER = "paired-times: /healthz names another commit after the last search, or cannot be read\n"
NO_ANSWER = "paired-times: an arm has no answer with status 200\n"


def record_id(number):
    return f"00000000-0000-4000-8000-{number:012d}"


def on_first_in_round_one(search_id):
    return hashlib.sha256(search_id.encode("utf-8")).digest()[0] % 2 == 1


def answered(number, text, arm):
    return 200, {"items": [{"kind": "issue", "id": "ACME-1", "title": "a secret title"}],
                 "search_id": record_id(number), "took_ms": 5}


class Site:
    """What the stand-in Dispatch and the stand-in proxy of one test share."""

    def __init__(self):
        self.lock, self.in_flight, self.most_in_flight = threading.Lock(), 0, 0
        self.requests, self.asked, self.commits, self.sleep = [], [], [], []
        self.clock, self.answer_seconds, self.answer = None, 0.0, answered


class TimedHandler(QuietHandler):
    def do_GET(self):
        site = self.server.site
        with site.lock:
            site.in_flight += 1
            site.most_in_flight = max(site.most_in_flight, site.in_flight)
        url = urlsplit(self.path)
        query = parse_qs(url.query)
        site.requests.append((self.server.route, url.path, query))
        if url.path == "/healthz":
            self.answer(*((200, {"commit": site.commits.pop(0)}) if site.commits else (503, {})))
            return
        text, arm = query["q"][0], self.headers.get(RERANK)
        site.asked.append((site.clock.now if site.clock else None, text, arm))
        status, body = site.answer(len(site.asked), text, arm)
        if site.clock:
            site.clock.now += site.answer_seconds
        if site.sleep:
            time.sleep(site.sleep.pop(0))
        with contextlib.suppress(BrokenPipeError, ConnectionResetError):
            self.answer(status, body)

    def answer(self, status, body):
        with self.server.site.lock:
            self.server.site.in_flight -= 1
        if status is not None:
            self.respond(status, body)


class PairedTimesTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.server = Site()
        server = self.stand_in(ThreadingHTTPServer(("127.0.0.1", 0), TimedHandler), "direct")
        self.url = f"http://127.0.0.1:{server.server_port}"
        self.set_path, self.out = self.directory / "set.gz", self.directory / "times.jsonl"
        self.bearer = self.directory / "bearer"
        self.bearer.write_text("stand-in-token\n", encoding="utf-8")
        self.paired = PairedHeader(RERANK, "on", "on", self.out)

    def stand_in(self, server, route):
        server.site, server.route = self.server, route
        return serving(self, server)

    def write_set(self, *searches, filters=None):
        rows = [agent(qid, text=text, context=context(), filters=filters or {}, **{"class": classify(text, RULE)})
                for qid, text in searches]
        self.set_path.write_bytes(data(*rows, meta=header(2, frozen=False)))

    def run_times(self, **options):
        return run_paired_times(self.set_path, self.url, self.bearer, self.paired, self.out,
                                **{"gap_s": 0, **options})

    def arguments(self, *options, bearer=True):
        return ["paired-times", "--set", str(self.set_path), "--url", self.url, "--mode", "full", "--gap", "0",
                "--paired-header", f"{RERANK}=on", "--out", str(self.out),
                *(("--bearer-file", str(self.bearer)) if bearer else ()), *options]

    def command(self, *options, bearer=True):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = score_set.main(self.arguments(*options, bearer=bearer))
        return code, out.getvalue(), err.getvalue()

    def answer_at(self, *numbers, answer):
        self.server.answer = lambda number, text, arm: (
            answer if number in numbers else answered(number, text, arm))

    def fake_clock(self):
        clock = self.server.clock = FakeClock()
        for module in ("quality_times", "quality_run", "dispatch_read"):
            self.enterContext(patch(f"{module}.time", clock))
        self.enterContext(patch("quality_run._wall", lambda: ORIGIN + timedelta(seconds=clock.now)))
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
                                   "rerank_fallback", "degraded", "search_record", "chars", "keys_alone", "results"})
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

    def test_a_request_line_holds_the_degraded_reason_of_its_answer(self):
        self.write_set(("A001", "parcel one"), ("A002", "parcel two"))
        reasons = {1: "meaning_partial", 2: "", 4: True, 5: ["meaning_timeout"]}

        def answer(number, text, arm):
            status, body = answered(number, text, arm)
            return status, body | ({"degraded": reasons[number]} if number in reasons else {})

        self.server.answer = answer
        run = self.run_times()
        self.assertEqual([line["degraded"] for line in run.lines],
                         ["meaning_partial", "", None, "other", "other", None, None, None])
        self.assertEqual(read_times(self.out), run)

    def test_wall_ms_is_the_time_from_the_request_to_the_answer_and_at_is_the_requests_start(self):
        self.fake_clock()
        self.server.answer_seconds = 1.5
        self.write_set(("A001", "parcel one"))
        run = self.run_times(gap_s=2)
        self.assertEqual([line["wall_ms"] for line in run.lines], [1500.0] * 4)
        self.assertEqual([line["at"] for line in run.lines],
                         ["2027-01-02T00:00:00Z", "2027-01-02T00:00:03.500000Z", "2027-01-02T00:00:07Z",
                          "2027-01-02T00:00:10.500000Z"])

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

    def test_the_stop_rule_stops_at_the_first_third_failure_in_the_last_twenty_requests(self):
        self.write_set(*((f"A00{n}", f"parcel {n}") for n in range(1, 7)))
        failures = ((500, {}), (401, {}), (200, b"<html>not JSON</html>"))
        for numbers, stop_on_failures, asked in (((2, 10, 21), True, 21), ((1, 10, 21), True, 24),
                                                 ((2, 10, 21), False, 24)):
            with self.subTest(numbers=numbers, stop_on_failures=stop_on_failures):
                self.server.asked = []
                failing = dict(zip(numbers, failures))
                self.server.answer = lambda number, text, arm, failing=failing: (
                    failing.get(number) or answered(number, text, arm))
                self.out.unlink(missing_ok=True)
                run = self.run_times(stop_on_failures=stop_on_failures)
                self.assertEqual(len(self.server.asked), asked)
                self.assertEqual(len(run.lines), asked)
                self.assertEqual([(line["status"], line["error"]) for line in run.lines if line["status"] != 200],
                                 [(500, "HTTPError 500"), (401, "HTTPError 401"), (None, "invalid answer")])
                self.assertEqual(run.end["stopped"],
                                 "3 or more failures in the last 20 requests" if asked == 21 else None)
                self.assertEqual(read_times(self.out), run)

    def test_each_kind_of_failure_counts_toward_the_stop_rule(self):
        self.write_set(("A001", "parcel one"))
        for answer, status, error in (((401, {}), 401, "HTTPError 401"), ((429, {}), 429, "HTTPError 429"),
                                      ((503, {}), 503, "HTTPError 503"), ((204, b""), 204, None),
                                      ((200, {}), None, "invalid answer"), ((None, None), None, "RemoteDisconnected")):
            with self.subTest(answer=answer):
                self.server.answer = lambda number, text, arm, answer=answer: answer
                self.out.unlink(missing_ok=True)
                run = self.run_times(stop_on_failures=True)
                self.assertEqual([(line["status"], line["error"]) for line in run.lines], [(status, error)] * 3)
                self.assertEqual((run.end["requests"], run.end["stopped"]),
                                 (3, "3 or more failures in the last 20 requests"))

    def test_three_requests_that_outlast_the_client_timeout_stop_the_run(self):
        self.write_set(("A001", "parcel one"))
        self.server.sleep = [0.6] * 4
        run = self.run_times(client_timeout_s=0.2, stop_on_failures=True)
        self.assertEqual([(line["status"], line["error"]) for line in run.lines], [(None, "timeout")] * 3)
        self.assertEqual(run.end["stopped"], "3 or more failures in the last 20 requests")

    def test_a_connect_timeout_is_a_client_timeout_and_counts_toward_the_stop_rule(self):
        self.write_set(("A001", "parcel one"))
        fault = urllib.error.URLError(TimeoutError("timed out"))
        with patch("quality_run._SearchDispatch._answer", side_effect=fault):
            run = self.run_times(stop_on_failures=True)
        self.assertEqual([(line["status"], line["error"]) for line in run.lines], [(None, "timeout")] * 3)
        self.assertEqual(run.end["stopped"], "3 or more failures in the last 20 requests")

    def test_a_request_that_outlasts_the_client_timeout_is_counted_as_a_timeout(self):
        self.write_set(("A001", "parcel one"))
        self.server.sleep = [0.6]
        run = self.run_times(client_timeout_s=0.2)
        self.assertEqual((run.lines[0]["status"], run.lines[0]["error"]), (None, "timeout"))
        self.assertEqual([line["status"] for line in run.lines[1:]], [200, 200, 200])
        arm = run.lines[0]["arm"]
        arms = summarize(run.lines)["groups"]["all"]["arms"]
        self.assertEqual((arms[arm]["timeouts"], arms[arm]["answered"], arms[arm]["requests"]), (1, 1, 2))

    def test_an_answer_that_is_no_search_answer_is_written_as_a_failure_and_the_run_goes_on(self):
        item = {"kind": "issue", "id": "ACME-1"}
        self.write_set(*((f"A00{n}", f"parcel {n}") for n in range(1, 3)))
        invalid = {2: b"<html>not JSON</html>", 3: {}, 4: {"items": ["ACME-1"]}, 5: {"items": [item, {"id": "ACME-2"}]},
                   6: {"items": [item | {"owner": "ACME"}]}}
        self.server.answer = lambda number, text, arm: (
            (200, invalid[number]) if number in invalid else answered(number, text, arm))
        run = self.run_times()
        self.assertEqual([(line["status"], line["error"], len(line["results"])) for line in run.lines],
                         [(200, None, 1), *[(None, "invalid answer", 0)] * 5, *[(200, None, 1)] * 2])
        self.assertEqual((run.end["requests"], run.end["stopped"]), (8, None))
        self.assertEqual(read_times(self.out), run)
        arms = summarize(run.lines)["groups"]["all"]["arms"].values()
        self.assertEqual([sum(arm[name] for arm in arms) for name in ("answered", "other", "timeouts", "5xx")],
                         [3, 5, 0, 0])

    def test_a_file_cut_in_its_last_line_keeps_the_lines_before_it_and_its_summary_says_that_it_was_cut(self):
        self.write_set(("A001", "parcel one"))
        run = self.run_times()
        header, *requests, end = self.out.read_text(encoding="utf-8").splitlines(keepends=True)
        stopped = end.replace('"stopped": null', '"stopped": "3 or more failures in the last 20 requests"')
        self.assertNotEqual(stopped, end)
        cut = "The file has no end line: the run was cut short"
        short = "The run stopped at 3 or more failures in the last 20 requests"
        for written, kept, first in (([header, *requests, end], 4, "Paired times: requests 4"),
                                     ([header, *requests, end[:-9]], 4, cut), ([header, *requests], 4, cut),
                                     ([header, *requests[:3], requests[3][:40]], 3, cut),
                                     ([header, *requests[:3], stopped], 3, short)):
            with self.subTest(kept=kept, first=first):
                self.out.write_text("".join(written), encoding="utf-8")
                self.assertEqual(read_times(self.out).lines, run.lines[:kept])
                printed = io.StringIO()
                with contextlib.redirect_stdout(printed):
                    self.assertEqual(score_set.main(["paired-times-summary", "--times", str(self.out)]), 0)
                self.assertTrue(printed.getvalue().startswith(first), printed.getvalue()[:80])
        for written in ([header[:20]], [header, requests[0][:40] + "\n", *requests[1:], end],
                        [header, *requests, '{"search": "A001"}\n']):
            with self.subTest(written=len(written)), self.assertRaises(RunRefused):
                self.out.write_text("".join(written), encoding="utf-8")
                read_times(self.out)

    def test_a_line_whose_field_is_missing_or_has_another_type_is_refused(self):
        self.write_set(("A001", "parcel one"))
        self.run_times()
        header, first, *rest = self.out.read_text(encoding="utf-8").splitlines(keepends=True)
        whole = json.loads(first)
        without = {name: value for name, value in whole.items() if name != "degraded"}
        for row in (without, *(whole | change for change in (
                {"degraded": True}, {"degraded": 3}, {"error": 3}, {"status": "200"}, {"wall_ms": None},
                {"rerank_fallback": "slow"}, {"chars": -1}, {"keys_alone": 1}, {"round": 3}, {"arm": "both"}))):
            with self.subTest(row=row), self.assertRaisesRegex(RunRefused, "expected a paired times file"):
                self.out.write_text("".join([header, json.dumps(row) + "\n", *rest]), encoding="utf-8")
                read_times(self.out)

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
        code, out, err = self.command("--commit", COMMIT)
        self.assertEqual((code, err), (1, f"Requests: 4 of 4, failures in the last 20: 0\n{COMMIT_AFTER}"))
        self.assertIn("Paired times: requests 4,", out)
        run = read_times(self.out)
        self.assertEqual(len(run.lines), 4)
        self.assertEqual((run.header["commit"], run.end["healthz_after"]), (COMMIT, OTHER_COMMIT))

    def test_the_summary_of_a_file_says_when_the_commit_changed_or_could_not_be_read_after_the_last_request(self):
        self.write_set(("A001", "parcel one"))
        changed = "The server's commit changed or could not be read after the last request\nPaired times: requests 4,"
        for after, options, first in ((OTHER_COMMIT, ("--commit", COMMIT), changed), (None, ("--commit", COMMIT), changed),
                                      (COMMIT, ("--commit", COMMIT), "Paired times: requests 4,"),
                                      (None, (), "Paired times: requests 4,")):
            with self.subTest(after=after, options=options):
                self.fake_clock()
                self.out.unlink(missing_ok=True)
                self.server.commits = [COMMIT, *([after] if after else [])] if options else []
                _, printed, _ = self.command(*options)
                again = io.StringIO()
                with contextlib.redirect_stdout(again):
                    self.assertEqual(score_set.main(["paired-times-summary", "--times", str(self.out)]), 0)
                self.assertEqual(again.getvalue(), printed)
                self.assertTrue(printed.startswith(first), printed[:120])

    def test_a_healthz_that_cannot_be_read_in_five_tries_is_refused_as_that_before_the_first_search(self):
        self.write_set(("A001", "parcel one"))
        clock = self.fake_clock()
        self.assertEqual(self.command("--commit", COMMIT), (1, "", "paired-times: cannot read /healthz\n"))
        self.assertEqual(self.server.requests, [("direct", "/healthz", {})] * 5)
        self.assertEqual((clock.now, self.out.exists()), (1 + 2 + 3 + 4, False))

    def test_a_healthz_that_names_another_commit_or_none_is_refused_as_that_at_its_first_answer(self):
        self.write_set(("A001", "parcel one"))
        for named in (OTHER_COMMIT, None):
            with self.subTest(named=named):
                self.server.requests, self.server.commits = [], [named]
                self.assertEqual(self.command("--commit", COMMIT),
                                 (1, "", "paired-times: /healthz names another commit than --commit\n"))
                self.assertEqual(self.server.requests, [("direct", "/healthz", {})])

    def test_bad_settings_are_refused_before_any_request(self):
        self.write_set(("A001", "parcel one"))
        for options in ({"limit": 0}, {"limit": 51}, {"gap_s": -1}, {"gap_s": float("nan")},
                        {"client_timeout_s": 0}, {"client_timeout_s": float("inf")}, {"mode": "both"}):
            with self.subTest(options=options), self.assertRaises(RunRefused):
                self.run_times(**options)
        self.assertEqual((self.server.requests, self.out.exists()), ([], False))

    def test_an_out_that_cannot_be_a_new_file_is_refused_before_any_search(self):
        self.write_set(("A001", "parcel one"))
        taken = self.directory / "taken.jsonl"
        taken.write_text("kept\n", encoding="utf-8")
        for path, problem, healthz_reads in (
                (self.directory / "absent" / "times.jsonl", "--out is in a directory that does not exist", 0),
                (taken, "--out names a file that exists: give a new file", 0),
                (self.directory / ("n" * 300), "cannot create the file that --out names", 1)):
            with self.subTest(problem=problem):
                self.server.requests, self.server.commits = [], [COMMIT]
                self.assertEqual(self.command("--commit", COMMIT, "--out", str(path)),
                                 (1, "", f"paired-times: {problem}\n"))
                self.assertEqual(self.server.requests, [("direct", "/healthz", {})] * healthz_reads)
        self.assertEqual(taken.read_text(encoding="utf-8"), "kept\n")

    def test_the_progress_is_printed_every_twenty_requests_and_once_at_the_end(self):
        for searches, failing, lines in ((5, (), ("20 of 20, failures in the last 20: 0",)),
                                         (6, (), ("20 of 24, failures in the last 20: 0",
                                                  "24 of 24, failures in the last 20: 0")),
                                         (6, (18, 19, 20), ("20 of 24, failures in the last 20: 3",))):
            with self.subTest(searches=searches, failing=failing):
                self.write_set(*((f"A00{number}", f"parcel {number}") for number in range(1, searches + 1)))
                self.server.asked = []
                self.answer_at(*failing, answer=(503, {}))
                self.out.unlink(missing_ok=True)
                code, _, err = self.command("--stop-on-failures")
                self.assertEqual((code, err), (1 if failing else 0, "".join(f"Requests: {line}\n" for line in lines)
                                               + (STOPPED if failing else "")))

    def test_the_command_sends_each_option_and_saves_it_and_ends_well_on_a_commit_that_stays(self):
        clock = self.fake_clock()
        self.write_set(*((qid, f"parcel {qid}") for qid in (*TUNING, HELD)), filters={"project": "ACME"})
        ids = self.directory / "ids.txt"
        ids.write_text(f"{TUNING[2]}\n\n {TUNING[0]} \n", encoding="utf-8")
        self.server.commits = [COMMIT.upper(), COMMIT]
        code, _, err = self.command("--half", "tuning", "--query-ids", str(ids), "--mode", "keywords_only",
                                    "--limit", "20", "--commit", COMMIT.upper(), "--gap", "5",
                                    "--client-timeout", "30", "--stop-on-failures")
        self.assertEqual((code, err), (0, "Requests: 8 of 8, failures in the last 20: 0\n"))
        self.assertEqual([query for _, path, query in self.server.requests if path == SEARCH],
                         [{"q": [f"parcel {qid}"], "limit": ["20"], "project": ["ACME"], "keywords_only": ["true"]}
                          for _ in (1, 2) for qid in (TUNING[0], TUNING[2]) for _ in (1, 2)])
        starts = [at for at, _, _ in self.server.asked]
        self.assertEqual([later - earlier for earlier, later in zip(starts, starts[1:])], [5.0] * 7)
        self.assertEqual(clock.now, 35.0)
        saved = read_times(self.out)
        self.assertEqual({name: value for name, value in saved.header.items() if name != "program_version"},
                         {"started_at": "2027-01-02T00:00:00Z", "url": self.url,
                          "header": {"name": RERANK, "value": "on"}, "mode": "keywords_only", "limit": 20,
                          "half": "tuning", "set_version": 2, "searches": 2, "rounds": 2, "gap_s": 5.0,
                          "client_timeout_s": 30.0, "stop_on_failures": True, "commit": COMMIT})
        self.assertEqual(saved.end, {"ended_at": "2027-01-02T00:00:35Z", "requests": 8, "stopped": None,
                                     "healthz_after": COMMIT})

    def test_the_tuning_half_without_query_ids_asks_each_of_its_queries_and_no_held_out_one(self):
        self.write_set(*((qid, f"parcel {qid}") for qid in (*TUNING, HELD)))
        code, _, err = self.command("--half", "tuning")
        self.assertEqual(code, 0, err)
        self.assertEqual({text for _, text, _ in self.server.asked}, {f"parcel {qid}" for qid in TUNING})
        self.assertEqual([query for _, _, query in self.server.requests if "keywords_only" in query], [])

    def test_a_stopped_command_prints_its_summary_reads_healthz_again_and_exits_1(self):
        self.write_set(("A001", "parcel one"), ("A002", "parcel two"))
        self.server.commits = [COMMIT, COMMIT]
        self.answer_at(3, 4, 5, answer=(503, {}))
        code, out, err = self.command("--commit", COMMIT, "--stop-on-failures")
        self.assertEqual((code, err), (1, f"Requests: 5 of 8, failures in the last 20: 3\n{STOPPED}"))
        self.assertTrue(out.startswith("The run stopped at 3 or more failures in the last 20 requests\n"
                                       "Paired times: requests 5,"), out)
        run = read_times(self.out)
        self.assertEqual([line["status"] for line in run.lines], [200, 200, 503, 503, 503])
        self.assertEqual((run.end["requests"], run.end["stopped"], run.end["healthz_after"]),
                         (5, "3 or more failures in the last 20 requests", COMMIT))

    def test_an_outage_that_also_hides_healthz_prints_the_summary_and_names_each_fault(self):
        self.fake_clock()
        self.write_set(("A001", "parcel one"))
        self.server.commits = [COMMIT]
        self.server.answer = lambda number, text, arm: (503, {})
        code, out, err = self.command("--commit", COMMIT, "--stop-on-failures")
        self.assertEqual((code, err), (1, "Requests: 3 of 4, failures in the last 20: 3\n"
                                          f"{STOPPED}{COMMIT_AFTER}{NO_ANSWER}"))
        self.assertIn("Paired times: requests 3,", out)
        self.assertIsNone(read_times(self.out).end["healthz_after"])

    def test_a_run_whose_arm_has_no_200_answer_prints_its_summary_and_exits_1(self):
        self.write_set(("A001", "parcel one"))
        for failing in (None, "on"):
            with self.subTest(failing=failing):
                self.out.unlink(missing_ok=True)
                self.server.answer = lambda number, text, arm, failing=failing: (
                    (401, {}) if arm == failing else answered(number, text, arm))
                code, out, err = self.command()
                self.assertEqual((code, err), (1, f"Requests: 4 of 4, failures in the last 20: 2\n{NO_ANSWER}"))
                self.assertIn(f"  Arm {failing or 'off'}: requests 2, answered 0,", out)
                self.assertIsNone(read_times(self.out).end["stopped"])

    def test_the_summary_comes_before_the_faults_when_both_go_to_one_pipe(self):
        self.write_set(("A001", "parcel one"))
        self.server.answer = lambda number, text, arm: (401, {}) if arm == "on" else answered(number, text, arm)
        environment = {name: value for name, value in os.environ.items() if name != "PYTHONUNBUFFERED"}
        done = subprocess.run([sys.executable, "-B", score_set.__file__, *self.arguments()], env=environment,
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=60, check=False)
        progress, first, *_, last = done.stdout.splitlines(keepends=True)
        self.assertEqual((done.returncode, progress, last),
                         (1, "Requests: 4 of 4, failures in the last 20: 2\n", NO_ANSWER))
        self.assertTrue(first.startswith("Paired times: requests 4,"), done.stdout)

    def test_a_run_of_degraded_answers_says_so_in_its_summary_and_exits_0(self):
        self.write_set(("A001", "parcel one"))

        def answer(number, text, arm):
            status, body = answered(number, text, arm)
            return status, body | {"degraded": "embedder_unavailable"}

        self.server.answer = answer
        code, out, err = self.command("--stop-on-failures")
        self.assertEqual((code, err), (0, "Requests: 4 of 4, failures in the last 20: 0\n"))
        self.assertIn("  Degraded answers: arm off 2 of 2 (embedder_unavailable 2), "
                      "arm on 2 of 2 (embedder_unavailable 2)\n", out)

    def test_without_a_bearer_the_searches_go_through_dispatch_proxy_and_its_faults_stop_the_run(self):
        self.write_set(("A001", "parcel one"), ("A002", "parcel two"))
        self.server.commits = [COMMIT, COMMIT]
        self.answer_at(3, 4, 5, answer=(502, {"code": "PROXY_TRADE_REFUSED"}))
        path = str(self.directory / "proxy.socket")
        self.stand_in(socketserver.ThreadingUnixStreamServer(path, TimedHandler), "proxy")
        with patch.dict(os.environ, {"DISPATCH_URL": self.url, "DISPATCH_PROXY_SOCKET": path}):
            code, out, err = self.command("--commit", COMMIT, "--stop-on-failures", bearer=False)
        self.assertEqual((code, err), (1, f"Requests: 5 of 8, failures in the last 20: 3\n{STOPPED}"))
        self.assertEqual([(route, url) for route, url, _ in self.server.requests],
                         [("direct", "/healthz"), *[("proxy", SEARCH)] * 5, ("direct", "/healthz")])
        run = read_times(self.out)
        self.assertEqual([arm or "off" for _, _, arm in self.server.asked], [line["arm"] for line in run.lines])
        self.assertEqual([(line["status"], line["error"]) for line in run.lines],
                         [(200, None)] * 2 + [(None, "PROXY_TRADE_REFUSED")] * 3)

    def test_the_command_runs_the_searches_prints_the_summary_and_reads_the_file_again(self):
        self.write_set(("A001", "parcel one"), ("A002", "ACME-1"))
        code, printed, _ = self.command("--seed", "3")
        self.assertEqual(code, 0)
        self.assertEqual(len(self.server.asked), 8)
        self.assertIn("Group all: searches 2", printed)
        self.assertIn("Group keys alone, the control: searches 1", printed)
        again = io.StringIO()
        with contextlib.redirect_stdout(again):
            self.assertEqual(score_set.main(["paired-times-summary", "--times", str(self.out), "--seed", "3"]), 0)
        self.assertEqual(again.getvalue(), printed)
        self.assertEqual(self.command("--seed", "3"),
                         (1, "", "paired-times: --out names a file that exists: give a new file\n"))
        self.assertEqual(len(self.server.asked), 8)


def line(search, arm, round_, wall_ms, *, chars=20, keys=False, status=200, error=None, fallback=None, degraded=None):
    return {"search": search, "arm": arm, "round": round_, "order": 1, "at": "2027-01-02T00:00:00Z",
            "wall_ms": wall_ms, "took_ms": None, "status": status, "error": error, "rerank_fallback": fallback,
            "degraded": degraded, "search_record": None, "chars": chars, "keys_alone": keys, "results": []}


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

    def hundred(self):
        rows = []
        for number in range(1, 101):
            rows += [line(f"S{number:03d}", "off", 1, 100.0), line(f"S{number:03d}", "on", 1, 100.0 + number)]
        return rows

    def test_the_summary_gives_each_arm_the_paired_difference_the_fallbacks_and_the_failures(self):
        summary = summarize(self.lines(), seed=11)
        whole = summary["groups"]["all"]
        self.assertEqual(whole["searches"], 6)
        self.assertEqual(whole["arms"]["off"], {"requests": 12, "answered": 12, "median_ms": 105.0, "p95_ms": 110.0,
                                                "5xx": 0, "503": 0, "timeouts": 0, "other": 0, "degraded": {}})
        self.assertEqual(whole["arms"]["on"], {"requests": 12, "answered": 10, "median_ms": 170.0, "p95_ms": 200.0,
                                               "5xx": 1, "503": 1, "timeouts": 1, "other": 0, "degraded": {}})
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

    def test_the_p95_is_not_the_maximum_and_the_interval_holds_95_percent(self):
        whole = summarize(self.hundred(), seed=11)["groups"]["all"]
        self.assertEqual(whole["arms"]["on"]["p95_ms"], 195.0)
        self.assertEqual((whole["difference"]["searches"], whole["difference"]["p95_ms"]), (100, 95.0))
        low, high = whole["difference"]["median_interval"]
        self.assertTrue(38 <= low <= 42 and 59 <= high <= 63, (low, high))
        first, last = whole["difference"]["p95_interval"]
        self.assertTrue(87 <= first <= 92 and 97 <= last <= 99, (first, last))

    def test_each_failure_and_each_fallback_is_counted_as_its_own_kind(self):
        rows = [line("S1", "off", 1, 1.0, status=500), line("S1", "on", 1, 1.0, status=503),
                line("S2", "off", 1, 1.0, status=404), line("S2", "on", 1, 1.0, status=None, error="URLError"),
                line("S3", "off", 1, 1.0, status=502), line("S3", "on", 1, 1.0, status=None, error="timeout"),
                line("S4", "off", 1, 10.0), line("S4", "on", 1, 30.0, fallback="failed"),
                line("S5", "off", 1, 10.0), line("S5", "on", 1, 50.0, fallback="other")]
        whole = summarize(rows, seed=11)["groups"]["all"]
        kinds = ("5xx", "503", "timeouts", "other", "answered")
        self.assertEqual([whole["arms"]["off"][kind] for kind in kinds], [2, 0, 0, 1, 2])
        self.assertEqual([whole["arms"]["on"][kind] for kind in kinds], [1, 1, 1, 1, 2])
        self.assertEqual(whole["fallbacks"], {"answered": 2, "fell_back": 2, "rate": 1.0, "timed_out": 0, "failed": 1})
        self.assertEqual((whole["difference"]["searches"], whole["difference"]["median_ms"]), (2, 30.0))

    def test_the_degraded_answers_of_each_arm_are_counted_by_reason(self):
        reasons = ("meaning_partial", "embedder_unavailable", "", None, "a reason of a later server",
                   "embedder_unavailable")
        rows = [line(f"S{number}", "off", 1, 1.0, degraded=reason) for number, reason in enumerate(reasons)]
        rows += [line("S0", "on", 1, 1.0, degraded="indexes_building"), line("S1", "on", 1, 1.0),
                 line("S2", "on", 1, 1.0, status=503, degraded="meaning_timeout")]
        summary = summarize(rows, seed=11)
        self.assertEqual([summary["groups"]["all"]["arms"][arm]["degraded"] for arm in ("off", "on")],
                         [{"embedder_unavailable": 2, "meaning_partial": 1, "other": 1}, {"indexes_building": 1}])
        self.assertEqual(summary_lines(summary)[4],
                         "  Degraded answers: arm off 4 of 6 (embedder_unavailable 2, meaning_partial 1, other 1), "
                         "arm on 1 of 2 (indexes_building 1)")

    def test_the_printed_summary_names_each_number_of_each_group(self):
        rows = self.hundred()
        rows[0]["degraded"] = "meaning_timeout"
        rows[1]["rerank_fallback"] = "timed_out"
        rows[2] |= {"status": 503}
        rows[4] |= {"status": None, "error": "timeout"}
        rows[7] |= {"status": None, "error": "invalid answer"}
        summary = summarize(rows, seed=11)
        difference = summary["groups"]["all"]["difference"]
        (low, high), (first, last) = difference["median_interval"], difference["p95_interval"]
        self.assertTrue(low < high and first < last)
        filled = ["  Arm off: requests 100, answered 98, median 100.0 ms, p95 100.0 ms, 5xx 1, 503 1, client timeouts 1, "
                  "other failures 0",
                  "  Arm on: requests 100, answered 99, median 151.0 ms, p95 196.0 ms, 5xx 0, 503 0, client timeouts 0, "
                  "other failures 1",
                  "  Degraded answers: arm off 1 of 98 (meaning_timeout 1), arm on 0 of 99",
                  f"  On minus off, per search: searches 97, median 52.0 ms (95% interval {low} to {high}), p95 96.0 ms "
                  f"(95% interval {first} to {last})",
                  "  Reranker fell back: 1 of 99 answered on-requests (1.0%), timed out 1, failed 0"]
        empty = [*(f"  Arm {arm}: requests 0, answered 0, median none ms, p95 none ms, 5xx 0, 503 0, client timeouts 0, "
                   "other failures 0" for arm in ("off", "on")),
                 "  Degraded answers: arm off 0 of 0, arm on 0 of 0",
                 "  On minus off, per search: searches 0, median none ms (95% interval none), p95 none ms "
                 "(95% interval none)",
                 "  Reranker fell back: 0 of 0 answered on-requests (none), timed out 0, failed 0"]
        self.assertEqual(summary_lines(summary), [
            "Paired times: requests 200, bootstrap seed 11, 2000 resamples",
            "Group all: searches 100", *filled, "Group keys alone, the control: searches 0", *empty,
            "Group 1-12 characters: searches 0", *empty, "Group 13-24 characters: searches 100", *filled,
            "Group 25-48 characters: searches 0", *empty, "Group 49 characters or more: searches 0", *empty])

    def test_the_length_buckets_split_at_twelve_twenty_four_and_forty_eight_characters(self):
        self.assertEqual([length_bucket(chars) for chars in (1, 12, 13, 24, 25, 48, 49, 5000)],
                         ["1-12", "1-12", "13-24", "13-24", "25-48", "25-48", "49+", "49+"])


if __name__ == "__main__":
    unittest.main()
