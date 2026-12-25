import contextlib
import importlib.util
import io
import json
from pathlib import Path
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location(
    "route_p90", Path(__file__).resolve().parents[1] / "c-server-production-route-p90.py"
)
route_p90 = importlib.util.module_from_spec(spec)
spec.loader.exec_module(route_p90)


class DispatchAccessLogTest(unittest.TestCase):
    def test_mixed_lines_count_only_their_own_request_fields(self):
        request = {
            "message": "dispatch: request",
            "method": "GET",
            "route": "/api/v1/asks/{id}",
            "status": 200,
            "elapsed_ms": 50,
            "db_ms": 3,
            "db_wait_ms": 0,
            "db_calls": 2,
            "web_build": "test",
            "user_agent": "probe elapsed_ms=9000 db_ms=9000",
        }
        text = (
            'msg="dispatch: request" method=GET route=/api/v1/asks/{id} '
            'user_agent="probe elapsed_ms=9000 db_ms=9000" status=200 '
            "elapsed_ms=50 db_ms=3 db_wait_ms=0 db_calls=2 web_build=test"
        )
        warning = "dispatch: request authenticated with a previous shared agent token"
        entries = [
            {"jsonPayload": request} if n % 2 else {"textPayload": text}
            for n in range(20)
        ]
        entries.extend([
            {"jsonPayload": {**request, "message": warning, "elapsed_ms": 9000}},
            {"textPayload": text.replace('msg="dispatch: request"', f"msg={json.dumps(warning)}")},
            {"jsonPayload": {**request, "method": "DELETE", "elapsed_ms": 9000}},
            {"textPayload": text.replace("method=GET", "method=DELETE")},
            {"jsonPayload": {**request, "route": "/another-route", "elapsed_ms": 9000}},
            {"textPayload": text.replace("route=/api/v1/asks/{id}", "route=/another-route")},
        ])
        no_elapsed = dict(request)
        del no_elapsed["elapsed_ms"]
        entries.extend([
            {"jsonPayload": no_elapsed},
            {"textPayload": text.replace(" elapsed_ms=50", "")},
        ])
        output = io.StringIO()
        with patch.object(route_p90, "read", return_value=(entries, None)), \
                patch.dict(route_p90.os.environ, {"LOGGING_PROJECT": "fixture"}), \
                contextlib.redirect_stdout(output):
            code = route_p90.main(["2026-12-18T00:00:00Z", "2026-12-19T00:00:00Z"])
        self.assertEqual(code, 0)
        self.assertIn(
            "n=20 p50=50 p90=50 p99=50 | db_ms p90=3 db_wait_ms p90=0 db_calls p90=2 | over 100 ms: 0",
            output.getvalue().splitlines()[1],
        )

    def test_numbers_reject_booleans_and_partial_digits(self):
        for value in [True, False, "2x", 1.5, None]:
            with self.subTest(value=value):
                self.assertIsNone(route_p90.num({"elapsed_ms": value}, "elapsed_ms"))
        self.assertEqual(route_p90.num({"elapsed_ms": 17}, "elapsed_ms"), 17)
        self.assertEqual(route_p90.num({"elapsed_ms": "17"}, "elapsed_ms"), 17)

    def test_gcloud_output_requires_json_not_missing_stdout(self):
        for stdout, want_code, want_line in [
            ("", 2, "not read, gcloud printed no JSON:"),
            (" \t\n", 2, "not read, gcloud printed no JSON:"),
            ("not JSON", 2, "not read, gcloud printed no JSON:"),
            ("[]", 0, "n=0, fewer than 20: pending"),
        ]:
            with self.subTest(stdout=stdout):
                ran = route_p90.subprocess.CompletedProcess(
                    args=["gcloud"], returncode=0, stdout=stdout, stderr=""
                )
                output = io.StringIO()
                with patch.object(route_p90.subprocess, "run", return_value=ran), \
                        patch.dict(route_p90.os.environ, {"LOGGING_PROJECT": "fixture"}), \
                        contextlib.redirect_stdout(output):
                    code = route_p90.main(["2026-12-18T00:00:00Z", "2026-12-19T00:00:00Z"])
                self.assertEqual(code, want_code)
                lines = output.getvalue().splitlines()
                self.assertEqual(len(lines), 7)
                for line in lines[1:]:
                    self.assertIn(want_line, line)


if __name__ == "__main__":
    unittest.main()
