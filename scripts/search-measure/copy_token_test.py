"""Exercise refresh, file replacement, and the expiry probe without sleeping."""

import contextlib
import io
import json
import os
import stat
import tempfile
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch
from urllib.parse import parse_qs, urlsplit

import copy_run_token_probe
import copy_token
from copy_token import FakeTokenSource, TokenUnavailable, run_writer, token_expiry, wait_for_first_token

AUDIENCE = "example.invalid"
START = 1_800_000_000


class EndOfTest(Exception):
    pass


class FakeClock:
    def __init__(self, start=START, late=0):
        self.now = start
        self.late = late
        self.events = []

    def time(self):
        return self.now

    def sleep(self, seconds):
        wake = self.now + seconds
        while self.events and self.events[0][0] <= wake:
            self.now, callback = self.events.pop(0)
            callback()
        self.now = wake + self.late


class TokenWriterTest(unittest.TestCase):
    def setUp(self):
        self.path = Path(self.enterContext(tempfile.TemporaryDirectory())) / "gateway-token"
        self.clock = FakeClock()
        self.records = []
        self.reads = []

    def run_writer(self, source, period=120):
        run_writer(source, self.path, AUDIENCE, self.records.append, period=period, clock=self.clock)

    def read_token(self):
        at = self.clock.time()
        exp = token_expiry(self.path.read_text(encoding="ascii"))
        self.reads.append((at, exp))
        self.assertGreater(exp, at, "the one-minute read found an expired token")

    def read_each_minute(self, minutes):
        self.clock.events.extend((START + 60 * minute, self.read_token) for minute in range(1, minutes + 1))

    def run_through(self, source, seconds, period=120):
        def stop():
            raise EndOfTest

        # Stop after a request scheduled exactly at the end of the observation.
        self.clock.events.append((START + seconds + 0.5, stop))
        with self.assertRaises(EndOfTest):
            self.run_writer(source, period)

    def ask_times(self):
        return [record["at"] - START for record in self.records]

    def test_a_rewrites_with_new_tokens_for_twenty_minutes(self):
        self.read_each_minute(20)
        self.run_through(FakeTokenSource("A", self.clock), 20 * 60)
        self.assertEqual(self.ask_times(), list(range(0, 1201, 120)))
        self.assertEqual([row["exp"] - START for row in self.records], list(range(900, 2101, 120)))
        self.assertEqual(len(self.reads), 20)
        self.assertEqual({exp - START for _, exp in self.reads}, set(range(900, 2100, 120)))
        self.assertEqual(token_expiry(self.path.read_text(encoding="ascii")), START + 2100)

    def test_b_retries_at_120_and_60_seconds_left_then_stops_unexpired(self):
        self.read_each_minute(15)
        with self.assertRaisesRegex(TokenUnavailable, rf"refresh at {START + 840}: ConnectionError"):
            self.run_writer(FakeTokenSource("B", self.clock, file=self.path))
        self.assertEqual(self.ask_times(), [0, 120, 240, 360, 480, 600, 720, 780, 840])
        self.assertEqual(len(self.reads), 14)
        exp = token_expiry(self.path.read_text(encoding="ascii"))
        self.assertEqual(exp, START + 900)
        self.assertGreater(exp - self.clock.time(), 0)
        self.assertLess(exp - self.clock.time(), 60)
        self.assertEqual(self.records[1:], [
            {"at": START + at, "outcome": "failed", "error": "ConnectionError"}
            for at in self.ask_times()[1:]
        ])

    def test_b_still_asks_at_60_seconds_left_when_each_sleep_wakes_late(self):
        # A live run B skipped the request at 60 s left: its sleep woke 1 ms late.
        self.clock = FakeClock(late=0.005)
        with self.assertRaisesRegex(TokenUnavailable, "token has less than 60 s left"):
            self.run_writer(FakeTokenSource("B", self.clock, file=self.path))
        exp = token_expiry(self.path.read_text(encoding="ascii"))
        self.assertEqual([round(exp - record["at"]) for record in self.records[-3:]], [180, 120, 60])
        self.assertGreater(exp - self.clock.time(), 0)
        self.assertLess(exp - self.clock.time(), 60)

    def test_b_keeps_minting_until_the_first_successful_write(self):
        rename = os.rename

        def fail_first_rename(source, destination):
            if self.clock.time() == START:
                raise PermissionError("first write failed")
            rename(source, destination)

        with patch("copy_token.os.rename", side_effect=fail_first_rename):
            self.run_through(FakeTokenSource("B", self.clock, file=self.path), 180)
        self.assertEqual(self.records, [
            {"at": START, "outcome": "failed", "error": "PermissionError"},
            {"at": START + 60, "outcome": "ok", "exp": START + 960},
            {"at": START + 180, "outcome": "failed", "error": "ConnectionError"},
        ])
        self.assertEqual(list(self.path.parent.iterdir()), [self.path])

    def test_c_cached_tokens_renew_before_expiry_for_thirty_minutes(self):
        self.read_each_minute(30)
        self.run_through(FakeTokenSource("C", self.clock), 30 * 60, period=330)
        # T2's period-only times are the failing schedule; D15 first asks at 330 s left.
        self.assertEqual([900 - at for at in self.ask_times()[:6]], [900, 570, 330, 270, 210, 150])
        self.assertEqual([(row["at"] - START, row["exp"] - START) for row in self.records if "exp" in row],
                         [(0, 900), (750, 1650), (1500, 2400)])
        self.assertEqual(len(self.reads), 30)

    def test_c_period_only_gaps_are_too_long_inside_the_refresh_window(self):
        self.run_through(FakeTokenSource("C", self.clock), 900, period=330)
        # A period-only writer would leave 330 s after the request at t=660.
        asks = [at for at in self.ask_times() if 900 - 330 <= at <= 750]
        self.assertGreaterEqual(len(asks), 4)
        self.assertTrue(all(later - earlier <= 60 for earlier, later in zip(asks, asks[1:])))

    def test_earlier_or_equal_expiry_does_not_replace_existing_file(self):
        token = FakeTokenSource("A", self.clock)(AUDIENCE)
        equal = FakeTokenSource("A", self.clock)("other.example.invalid")
        earlier = FakeTokenSource("A", FakeClock(START - 60))(AUDIENCE)
        self.path.write_text(token, encoding="ascii")
        inode = self.path.stat().st_ino
        self.run_through(iter_source(earlier, equal), 120)
        self.assertEqual(self.path.stat().st_ino, inode)
        self.assertTrue(self.path.read_text(encoding="ascii") == token, "the file's token changed")
        self.assertEqual(self.records, [{"at": START, "outcome": "ok"}, {"at": START + 120, "outcome": "ok"}])

    def test_first_request_retries_each_minute_and_wait_ends_at_five_minutes(self):
        def unavailable(_audience):
            raise ConnectionError("source unavailable")

        with self.assertRaisesRegex(TokenUnavailable, "no first token after 300 s"):
            self.run_writer(unavailable)
        self.assertEqual(self.ask_times(), [0, 60, 120, 180, 240])
        self.assertTrue(all(row["error"] == "ConnectionError" for row in self.records))
        self.assertEqual(self.clock.time(), START + 300)
        self.assertFalse(self.path.exists())

        clock = FakeClock()
        with self.assertRaisesRegex(TokenUnavailable, "no first token after 300 s"):
            wait_for_first_token(self.path, clock=clock)
        self.assertEqual(clock.time(), START + 300)

    def test_wait_returns_when_a_complete_token_appears(self):
        def publish():
            self.path.write_text(FakeTokenSource("A", self.clock)(AUDIENCE), encoding="ascii")

        self.clock.events.append((START + 60, publish))
        wait_for_first_token(self.path, clock=self.clock)
        self.assertEqual(self.clock.time(), START + 60)

    def test_non_jwt_metadata_answer_is_a_failed_refresh(self):
        answer = MagicMock(status=200)
        answer.__enter__.return_value = answer
        answer.read.return_value = b"not a JWT"
        with patch("copy_token.HTTPConnection") as connection:
            connection.return_value.getresponse.return_value = answer
            self.run_through(copy_token.metadata_token, 0)
        self.assertEqual(self.records, [{"at": START, "outcome": "failed", "error": "InvalidToken"}])
        self.assertFalse(self.path.exists())

    def test_metadata_request_uses_the_callers_audience_and_format(self):
        audience = "https://example.invalid/gateway?scope=a+b&format=other"
        # The probe Job's sanitized capture replaces the F3 fixture used by FakeTokenSource.
        token = FakeTokenSource("A", self.clock)(audience)
        answer = MagicMock(status=200)
        answer.__enter__.return_value = answer
        answer.read.return_value = token.encode("ascii")
        with patch("copy_token.HTTPConnection") as connection:
            connection.return_value.getresponse.return_value = answer
            returned = copy_token.metadata_token(audience)
        self.assertTrue(returned == token, "the source changed the token")
        method, target = connection.return_value.request.call_args.args
        host = connection.call_args.args[0]
        url = urlsplit(f"http://{host}{target}")
        self.assertEqual(method, "GET")
        self.assertEqual(url.path, "/computeMetadata/v1/instance/service-accounts/default/identity")
        self.assertEqual(url.hostname, "metadata.google.internal")
        self.assertEqual(parse_qs(url.query), {"audience": [audience], "format": ["full"]})
        self.assertEqual(connection.return_value.request.call_args.kwargs["headers"], {"Metadata-Flavor": "Google"})

    def test_write_renames_a_complete_private_file_in_the_same_directory(self):
        rename = os.rename
        observed = []

        def observe_rename(source, destination):
            self.assertEqual(destination, self.path)
            staging = Path(source)
            self.assertNotEqual(staging, destination)
            self.assertEqual(staging.parent, destination.parent)
            self.assertEqual(stat.S_IMODE(staging.stat().st_mode), 0o600)
            previous = token_expiry(destination.read_text(encoding="ascii")) if destination.exists() else None
            new = token_expiry(staging.read_text(encoding="ascii"))
            observed.append((previous, new))
            rename(source, destination)
            self.assertEqual(token_expiry(destination.read_text(encoding="ascii")), new)

        with patch("copy_token.os.rename", side_effect=observe_rename):
            self.run_through(FakeTokenSource("A", self.clock), 120)
        self.assertEqual(observed, [(None, START + 900), (START + 900, START + 1020)])
        self.assertEqual(list(self.path.parent.iterdir()), [self.path])

    def test_records_and_cli_output_omit_even_errors_containing_the_token(self):
        token = FakeTokenSource("A", self.clock)(AUDIENCE)

        def source(_audience):
            if self.clock.time() == START:
                return token
            raise ConnectionError(token)

        def run_with_fake_clock(source, file, audience, emit, *, period):
            def save_and_emit(record):
                self.records.append(record)
                emit(record)

            run_writer(source, file, audience, save_and_emit, period=period, clock=self.clock)

        out, err = io.StringIO(), io.StringIO()
        with (patch("copy_token.metadata_token", source), patch("copy_token.run_writer", run_with_fake_clock),
              contextlib.redirect_stdout(out), contextlib.redirect_stderr(err)):
            status = copy_token.main(["--file", str(self.path), "--audience", AUDIENCE, "--period", "120"])
        self.assertEqual(status, 1)
        self.assertEqual(list(map(json.loads, out.getvalue().splitlines())), self.records)
        self.assertEqual(self.records[0], {"at": START, "outcome": "ok", "exp": START + 900})
        self.assertEqual(self.records[-1], {"at": START + 840, "outcome": "failed", "error": "ConnectionError"})
        self.assertEqual(err.getvalue(), f"copy_token: token has less than 60 s left; refresh at {START + 840}: ConnectionError\n")
        for part in (token, *token.split(".")[:2]):
            if part in out.getvalue() or part in err.getvalue() or part in json.dumps(self.records):
                self.fail("the writer emitted token data")

    def test_probe_reads_expiry_every_minute_and_fails_on_expired_read(self):
        token = FakeTokenSource("A", self.clock)(AUDIENCE)
        self.path.write_text(token, encoding="ascii")
        for minutes, expected_status in [(1, 0), (3, 1)]:
            with self.subTest(minutes=minutes), contextlib.redirect_stdout(io.StringIO()) as out:
                clock = FakeClock(START + 780)
                status = copy_run_token_probe.main(["--file", str(self.path), "--minutes", str(minutes)], clock=clock)
                self.assertEqual(status, expected_status)
                output = out.getvalue()
                for part in (token, *token.split(".")[:2]):
                    if part in output:
                        self.fail("the probe printed token data")
                self.assertEqual(list(map(json.loads, output.splitlines())), [
                    {"at": START + 780 + 60 * minute, "exp": START + 900, "seconds_left": 120 - 60 * minute,
                     "expired": minute >= 2}
                    for minute in range(minutes + 1)
                ])


def iter_source(*tokens):
    tokens = iter(tokens)
    return lambda _audience: next(tokens)


if __name__ == "__main__":
    unittest.main()
