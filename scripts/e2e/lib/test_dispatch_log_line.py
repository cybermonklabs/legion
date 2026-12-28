"""dispatch_log_line over the lines Dispatch has written: testdata/dispatch-log/text.stderr and
head.stderr, the stderr of two local starts of Dispatch (slog's text lines, as this tree's server
writes them, and the lines of a build that logs through logging.NewCloudHandler), slog-json.stderr
(text.stderr's two access lines and head.stderr's dev sign-in warning, each line's record written
through slog.NewJSONHandler; lib/dispatch-log-line.test.ts reads all three and says how), and the
entries Cloud Logging stored of production's lines in both forms, captured in packages/dispatch's
fixtures dispatch-cloud-lines.json and dispatch-text-lines.json. The near misses are those
lib/dispatch-log-line.test.ts holds both TypeScript readers to."""

import json
import pathlib
import sys
import unittest

HERE = pathlib.Path(__file__).absolute().parent
sys.path.insert(0, str(HERE))
from dispatch_log_line import entry_fields, json_line_fields, line_fields  # noqa: E402

FIXTURES = HERE.parent.parent.parent / "packages" / "dispatch" / "e2e" / "fixtures"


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


def as_stored(line):
    """The entry Logging stores of a captured line: a JSON line as its jsonPayload, a Cloud line's
    severity moved onto the entry, and a text line as its textPayload. A line of slog's forms is
    stored at ERROR, as Logging stores a text line, so a read that takes the entry's severity in
    place of the line's own level misreads each captured line below ERROR."""
    if not line.startswith("{"):
        return {"severity": "ERROR", "textPayload": line}
    payload = json.loads(line)
    if "severity" in payload:
        return {"severity": payload.pop("severity"), "jsonPayload": payload}
    return {"severity": "ERROR", "jsonPayload": payload}


class LineFieldsTest(unittest.TestCase):
    def test_each_captured_line_of_every_form_reads_with_a_string_severity_and_message(self):
        for line in TEXT + SLOG_JSON + HEAD:
            fields = line_fields(line)
            self.assertIsNotNone(fields, line)
            self.assertIsInstance(fields["message"], str, line)
            self.assertIn(fields["severity"], ("DEBUG", "INFO", "WARNING", "ERROR"), line)
            self.assertEqual(json_line_fields(line), fields, line)
        for line in HEAD:
            self.assertEqual(json_line_fields(line), json.loads(line), line)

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
        results = json_line_fields(SLOG_JSON[0])
        self.assertEqual({key: str(value) for key, value in results.items()}, json_line_fields(text_results))
        self.assertEqual(results["status"], 404)
        (cloud_sign_in,) = [line for line in HEAD if "dev sign-in" in line]
        self.assertEqual(json_line_fields(SLOG_JSON[2])["severity"], "WARNING")
        self.assertEqual(json_line_fields(SLOG_JSON[2]), json_line_fields(cloud_sign_in))

    def test_a_text_line_names_its_message_and_level_as_cloud_logging_does(self):
        fields = line_fields('time=2026-12-18T17:51:17Z level=WARN msg="a \\"quoted\\" word msg=other path=/inside" path="/x path=/nested msg=ignored"')
        self.assertEqual(fields, {"time": "2026-12-18T17:51:17Z", "path": "/x path=/nested msg=ignored", "message": 'a "quoted" word msg=other path=/inside', "severity": "WARNING"})

    def test_the_near_misses_read_as_no_line(self):
        for line in NEAR_MISSES:
            self.assertIsNone(line_fields(line), line)
            self.assertIsNone(json_line_fields(line), line)


class EntryFieldsTest(unittest.TestCase):
    def test_each_stored_entry_reads_with_its_line_s_severity(self):
        cloud = json.loads((FIXTURES / "dispatch-cloud-lines.json").read_text())
        for entry in cloud:
            fields = entry_fields(entry)
            self.assertIsNotNone(fields, entry["insertId"])
            self.assertEqual(fields["severity"], entry["severity"], entry["insertId"])
            self.assertIsInstance(fields["message"], str, entry["insertId"])
        # Logging stores a text line at its stream's severity, ERROR, so the line's own level is
        # the one read.
        (text_entry,) = json.loads((FIXTURES / "dispatch-text-lines.json").read_text())
        text_request = entry_fields(text_entry)
        self.assertEqual((text_entry["severity"], text_request["severity"]), ("ERROR", "INFO"))
        self.assertEqual((text_request["message"], text_request["route"], text_request["status"]),
                         ("dispatch: request", "/api/v1/asks/{id}", "404"))

    def test_each_captured_line_stored_in_its_form_reads_as_line_fields_reads_the_line(self):
        for line in TEXT + SLOG_JSON + HEAD:
            self.assertEqual(entry_fields(as_stored(line)), line_fields(line), line)
        (cloud_sign_in,) = [line for line in HEAD if "dev sign-in" in line]
        slog_sign_in = entry_fields(as_stored(SLOG_JSON[2]))
        self.assertEqual(slog_sign_in["severity"], "WARNING")
        self.assertEqual(slog_sign_in, entry_fields(as_stored(cloud_sign_in)))

    def test_an_entry_without_a_line_it_can_read_reads_as_none(self):
        stored = json.loads((FIXTURES / "dispatch-cloud-lines.json").read_text())[0]
        payload = {key: value for key, value in stored["jsonPayload"].items() if key != "message"}
        for entry in [
            {**stored, "jsonPayload": payload},
            {key: value for key, value in stored.items() if key != "severity"},
            {"severity": "INFO", "textPayload": 'time=2026-12-18T17:51:17Z msg="dispatch: request"'},
            {"severity": "INFO", "textPayload": json.dumps(stored["jsonPayload"])},
            {"severity": "INFO"},
            "dispatch: request",
            {"severity": "ERROR", "jsonPayload": {"level": "ERROR", "event_id": 4207}},
            {"severity": "INFO", "jsonPayload": {"msg": "dispatch: listening"}},
            *[{"severity": "ERROR", "textPayload": line} for line in NEAR_MISSES if line.startswith("time=")],
        ]:
            self.assertIsNone(entry_fields(entry), entry)


if __name__ == "__main__":
    unittest.main()
