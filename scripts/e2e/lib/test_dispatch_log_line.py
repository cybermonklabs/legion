"""dispatch_log_line over the lines Dispatch has written: testdata/dispatch-log/text.stderr and
head.stderr, the stderr of two local starts of Dispatch (the slog text lines of an older build, and
the lines of a build that logs through logging.NewCloudHandler), slog-json.stderr
(text.stderr's two access lines and head.stderr's dev sign-in warning, each line's record written
through slog.NewJSONHandler; lib/dispatch-log-line.test.ts reads all three and says how). The near
misses are those lib/dispatch-log-line.test.ts holds both TypeScript readers to."""

import json
import pathlib
import sys
import unittest

HERE = pathlib.Path(__file__).absolute().parent
sys.path.insert(0, str(HERE))
from dispatch_log_line import json_line_fields, line_fields  # noqa: E402


def captured(name):
    return [line for line in (HERE / "testdata" / "dispatch-log" / f"{name}.stderr").read_text().split("\n") if line]


TEXT, SLOG_JSON, HEAD = captured("text"), captured("slog-json"), captured("head")
NEAR_MISSES = [
    '{"time":"2026-12-18T17:51:17Z","message":"dispatch: request"}',
    '{"time":"2026-12-18T17:51:17Z","severity":"INFO"}',
    '{"severity":5,"message":"dispatch: request"}',
    '{"severity":"INFO","message":null}',
    '{"time":"2026-12-18T17:51:17Z","level":"INFO"}',
    '{"level":5,"msg":"dispatch: request"}',
    '{"level":"INFO","msg":null}',
    '{"time":"2026-12-18T17:51:17Z","level":"INFO","message":"dispatch: request"}',
    '{"time":"2026-12-18T17:51:17Z","severity":"INFO","msg":"dispatch: request"}',
    '["INFO","dispatch: request"]',
    '"dispatch: request"',
    HEAD[0][:-1],
    SLOG_JSON[0][:-1],
    'time=2026-12-18T17:51:17Z msg="dispatch: request"',
    "time=2026-12-18T17:51:17Z level=INFO",
    "  ✓  1 [chromium] › e2e/doc-links.e2e.ts › a row",
    # Another program's lines that hold slog's keys, but do not open with time=, level= and msg= as
    # Go's dispatchlog.TextLine requires.
    '["trace level=ERROR msg=other"]',
    'go: downloading example.com/m v1.0.0 level=ERROR msg="dispatch: request"',
    'level=INFO time=2026-12-18T17:51:17Z msg="dispatch: request"',
    'time=2026-12-18T17:51:17Z msg="dispatch: request" level=INFO',
    'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening"x addr=127.0.0.1:1',
    'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" addr="127.0.0.1:1"x',
    'time=2026-12-18T17:51:17Z level=WARN msg="a \\"quoted\\""x path=/x',
    'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening addr=127.0.0.1:1',
    'time=2026-12-18T17:51:17Z level=INFO msg=other addr=127.0.0.1:1 msg="dispatch: listening"',
    'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" time=other',
    'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" level=ERROR',
    'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" trace_id=first trace_id=second',
    'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" trace_id="" trace_id=""',
    'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" __proto__=first __proto__=second',
    "",
]


def reads(lines):
    """What a reader of an access line reads of each results or checks read in lines, every value
    as text, since a text line's values are strings."""
    found = []
    for line in lines:
        fields = line_fields(line)
        if fields is None or fields["message"] != "dispatch: request":
            continue
        if str(fields["route"]).endswith(("/results", "/checks")):
            found.append({key: str(fields[key]) for key in ("route", "status", "bytes", "db_calls", "severity")})
    return found


class LineFieldsTest(unittest.TestCase):
    def test_each_captured_line_of_every_form_reads_with_a_string_severity_and_message(self):
        for line in TEXT + SLOG_JSON + HEAD:
            fields = line_fields(line)
            self.assertIsNotNone(fields, line)
            self.assertIsInstance(fields["message"], str, line)
            self.assertIn(fields["severity"], ("DEBUG", "INFO", "WARNING", "ERROR"), line)

    def test_json_line_fields_reads_the_cloud_form_alone(self):
        for line in HEAD:
            self.assertEqual(json_line_fields(line), json.loads(line), line)
        for line in TEXT + SLOG_JSON:
            self.assertIsNone(json_line_fields(line), line)

    def test_the_access_lines_of_each_form_read_alike(self):
        expected = [
            {"route": "/api/v1/issues/{key}/results", "status": "404", "bytes": "47", "db_calls": "1", "severity": "INFO"},
            {"route": "/api/v2/issues/{key}/checks", "status": "404", "bytes": "53", "db_calls": "1", "severity": "INFO"},
        ]
        self.assertEqual(reads(TEXT), expected)
        self.assertEqual(reads(SLOG_JSON), expected)
        self.assertEqual(reads(HEAD), expected)

    def test_a_slog_json_line_reads_as_its_text_line_and_its_cloud_line_do(self):
        # slog-json.stderr's first line is text.stderr's results line through slog's JSON handler,
        # and its last head.stderr's dev sign-in warning, slog's WARN read as WARNING.
        (text_results,) = [line for line in TEXT if "route=/api/v1/issues/{key}/results" in line]
        results = line_fields(SLOG_JSON[0])
        self.assertEqual({key: str(value) for key, value in results.items()}, line_fields(text_results))
        self.assertEqual(results["status"], 404)
        (cloud_sign_in,) = [line for line in HEAD if "dev sign-in" in line]
        self.assertEqual(line_fields(SLOG_JSON[2])["severity"], "WARNING")
        self.assertEqual(line_fields(SLOG_JSON[2]), line_fields(cloud_sign_in))

    def test_a_text_line_names_its_message_and_level_as_cloud_logging_does(self):
        fields = line_fields('time=2026-12-18T17:51:17Z level=WARN msg="a \\"quoted\\" word msg=other path=/inside" path="/x path=/nested msg=ignored"')
        self.assertEqual(fields, {"time": "2026-12-18T17:51:17Z", "path": "/x path=/nested msg=ignored", "message": 'a "quoted" word msg=other path=/inside', "severity": "WARNING"})

    def test_the_near_misses_read_as_no_line(self):
        for line in NEAR_MISSES:
            self.assertIsNone(line_fields(line), line)
            self.assertIsNone(json_line_fields(line), line)


if __name__ == "__main__":
    unittest.main()
