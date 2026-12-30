"""Exercise the coverage wait without waiting for real embedding work."""

import json
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

from copy_coverage import CoverageError, counts_ended, read_coverage, wait_for_coverage

IDENTITY = "dev:hashed-words-v1"
READY = {"status": 200, "identity": IDENTITY, "total": {"items": 2, "current": 2, "lacking": 0, "failed": 0}}


class Clock:
    def __init__(self):
        self.now = 0
        self.sleeps = []

    def monotonic(self):
        return self.now

    def sleep(self, seconds):
        self.sleeps.append(seconds)
        self.now += seconds


class CoverageTest(unittest.TestCase):
    def setUp(self):
        self.clock = Clock()
        self.records = []

    def wait(self, *answers, poll=lambda: None, deadline=300, counted=lambda: True):
        stream = iter(answers)
        return wait_for_coverage(lambda _: next(stream), IDENTITY, poll, self.records.append,
                                 deadline, counted=counted, clock=self.clock)

    def test_nothing_is_read_until_the_servers_first_count_ends(self):
        counted = iter([False, False, True])
        self.assertEqual(self.wait(READY, counted=lambda: next(counted)), READY)
        self.assertEqual(self.clock.sleeps, [1, 1])
        self.assertEqual(self.records, [READY])

    def test_a_count_that_never_ends_ends_the_wait_with_the_build_or_the_deadline(self):
        with self.assertRaisesRegex(CoverageError, "deadline spent during the coverage wait"):
            self.wait(counted=lambda: False, deadline=3)
        statuses = iter([None, 17])
        with self.assertRaisesRegex(CoverageError, "status 17"):
            self.wait(counted=lambda: False, poll=lambda: next(statuses))
        self.assertEqual(self.records, [])

    def test_a_servers_log_says_whether_a_count_ended(self):
        with tempfile.TemporaryDirectory() as directory:
            log = Path(directory, "server.log")
            for line, ended in (
                ("dispatch: listening", False),
                ("dispatch embedqueue: coverage counts fill started", False),
                ("dispatch embedqueue: coverage counts recount started", False),
                ("dispatch embedqueue: coverage counts recount failed; it runs again later", False),
                ("dispatch embedqueue: coverage counts filled", True),
                ("dispatch embedqueue: coverage counts recounted", True),
            ):
                for written in (
                    f'{{"time":"2026-01-01T00:00:00Z","severity":"INFO","message":"{line}","elapsed_ms":9}}\n',
                    f'time=2026-01-01T00:00:00Z level=INFO msg="{line}" elapsed_ms=9\n',
                ):
                    with self.subTest(written=written):
                        log.write_text(written, encoding="ascii")
                        self.assertIs(counts_ended(log), ended)

    def test_the_wait_reads_again_after_each_of_five_not_current_answers_and_answers_after_the_sixth(self):
        answers = iter([
            {"status": 503, "code": "SEARCH_COVERAGE_NOT_FILLED"},
            {"status": 503, "code": "SEARCH_COVERAGE_FOLD_BEHIND"},
            {"status": 503, "code": "SEARCH_COVERAGE_TIMEOUT"},
            READY | {"identity": "dev:other"},
            READY | {"total": {"items": 2, "current": 1, "lacking": 1, "failed": 0}},
            READY,
        ])
        reads = []

        class Route(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_GET(self):
                reads.append((self.path, self.headers["Authorization"]))
                answer = next(answers)
                self.send_response(answer["status"])
                self.end_headers()
                self.wfile.write(json.dumps(answer | {"error": "not a safe field to frame"}).encode())

        with HTTPServer(("127.0.0.1", 0), Route) as server:
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                url = f"http://127.0.0.1:{server.server_port}"
                answer = wait_for_coverage(lambda timeout: read_coverage(url, "example-bearer", timeout),
                                           IDENTITY, lambda: None, self.records.append, 300,
                                           counted=lambda: True, clock=self.clock)
            finally:
                server.shutdown()
                thread.join()
        self.assertEqual(reads, [("/api/v1/search/coverage", "Bearer example-bearer")] * 6)
        self.assertEqual(self.clock.sleeps, [30] * 5)
        self.assertEqual([r.get("code") for r in self.records[:3]], [
            "SEARCH_COVERAGE_NOT_FILLED", "SEARCH_COVERAGE_FOLD_BEHIND", "SEARCH_COVERAGE_TIMEOUT"])
        self.assertEqual(answer["total"], READY["total"])
        self.assertTrue(all("error" not in r for r in self.records))

    def test_no_counts_is_not_current(self):
        self.assertEqual(self.wait({"status": 200, "identity": IDENTITY}, READY), READY)
        self.assertEqual(self.clock.sleeps, [30])

    def test_current_count_must_equal_items_even_when_none_lack(self):
        self.assertEqual(self.wait(READY | {"total": {"items": 2, "current": 1, "lacking": 0}}, READY), READY)
        self.assertEqual(self.clock.sleeps, [30])

    def test_zero_items_can_be_current(self):
        zero = READY | {"total": {"items": 0, "current": 0, "lacking": 0, "failed": 0}}
        self.assertEqual(self.wait(zero), zero)
        self.assertEqual(self.clock.sleeps, [])

    def test_no_lacking_and_failed_items_ends_the_wait_naming_the_count(self):
        with self.assertRaisesRegex(CoverageError, "3 failed items"):
            self.wait(READY | {"total": {"items": 3, "current": 0, "lacking": 0, "failed": 3}})
        self.assertEqual(self.clock.sleeps, [])

    def test_connection_refused_while_the_server_runs_reads_again(self):
        with HTTPServer(("127.0.0.1", 0), BaseHTTPRequestHandler) as server:
            url = f"http://127.0.0.1:{server.server_port}"
        refused = read_coverage(url, "example-bearer", 1)
        self.assertEqual(refused, {"status": None, "error": "ConnectionRefusedError"})
        self.assertEqual(self.wait(refused, READY), READY)
        self.assertEqual(self.clock.sleeps, [30])

    def test_the_build_exiting_ends_the_wait_even_after_a_current_answer(self):
        statuses = iter([None, 17])
        with self.assertRaisesRegex(CoverageError, "status 17"):
            self.wait(READY, poll=lambda: next(statuses))
        self.assertEqual(self.records, [READY])
        self.assertEqual(self.clock.sleeps, [])

    def test_the_runs_remaining_time_bounds_the_wait(self):
        reply = {"status": 503, "code": "SEARCH_COVERAGE_FOLD_BEHIND"}
        with self.assertRaisesRegex(CoverageError, "deadline spent during the coverage wait"):
            self.wait(reply, reply, deadline=35)
        self.assertEqual(self.clock.sleeps, [30, 5])
        self.assertEqual(self.records, [reply, reply])

    def test_a_build_without_the_counts_loop_reads_coverage_at_once(self):
        self.assertEqual(self.wait(READY, counted=None), READY)
        self.assertEqual(self.clock.sleeps, [])
        self.assertEqual(self.records, [READY])


if __name__ == "__main__":
    unittest.main()
