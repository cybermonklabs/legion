import contextlib
import importlib.util
import io
import json
from pathlib import Path
import re
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location(
    "route_p90", Path(__file__).resolve().parents[1] / "c-server-production-route-p90.py"
)
route_p90 = importlib.util.module_from_spec(spec)
spec.loader.exec_module(route_p90)

spec = importlib.util.spec_from_file_location(
    "prof", Path(__file__).resolve().parents[3] / "packages/dispatch/e2e/tools/reference/prof.py"
)
prof = importlib.util.module_from_spec(spec)
spec.loader.exec_module(prof)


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
            "user_agent": 'probe "quoted" \\path \u00e9 elapsed_ms=9000 db_ms=9000',
            "sampled": True,
            "optional": None,
            "ratio": -1.25e20,
        }

        def forms(line):
            fields = []
            for key, value in line.items():
                if isinstance(value, str) and any(c in value for c in ' ="'):
                    value = json.dumps(value)
                fields.append(f'{"msg" if key == "message" else key}={value}')
            return [
                {"textPayload": " ".join(fields)},
                {"jsonPayload": line},
                {"textPayload": json.dumps(line, separators=(",", ":"))},
                {"textPayload": " \t" + json.dumps(dict(reversed(list(line.items()))), indent=2) + "\r\n"},
            ]

        entries = []
        for form, elapsed in enumerate([50, 100, 150, 200]):
            entries.extend([forms({**request, "elapsed_ms": elapsed})[form]] * 20)
        warning = "dispatch: request authenticated with a previous shared agent token"
        hidden = (
            'probe method=GET route=/api/v1/asks/{id} web_build=hidden elapsed_ms=9000 db_ms=9000 '
            '"message":"dispatch: request","method":"GET","route":"/api/v1/asks/{id}","web_build":"hidden" '
        )
        for changes in [
            {"message": warning, "elapsed_ms": 9000, "user_agent": hidden},
            {"method": "DELETE", "elapsed_ms": 9000, "user_agent": hidden},
            {"route": "/another-route", "elapsed_ms": 9000, "user_agent": hidden},
            {"elapsed_ms": True},
            {"elapsed_ms": 1.5},
            {"elapsed_ms": "2x"},
        ]:
            entries.extend(forms({**request, **changes}))
        no_elapsed = dict(request)
        del no_elapsed["elapsed_ms"]
        entries.extend(forms(no_elapsed))
        all_callers = {**request, "elapsed_ms": 250, "user_agent": hidden}
        del all_callers["web_build"]
        entries.extend(forms(all_callers))
        encoded_nonrequests = []
        for message in ["dispatch: request", warning, None]:
            nested = {**request, "details": {"message": "dispatch: request"}, "elapsed_ms": 9000}
            if message is None:
                del nested["message"]
            else:
                nested["message"] = message
            encoded_nonrequests.extend(forms(nested)[2:])
        encoded_nonrequests.extend(forms({**request, "details": [1, 2], "elapsed_ms": 9000})[2:])
        hidden_message = {**request, "user_agent": hidden, "elapsed_ms": 9000}
        del hidden_message["message"]
        encoded_nonrequests.extend(forms(hidden_message)[2:])
        encoded_nonrequests.append({"textPayload": json.dumps(request)[:-1]})
        entries.extend(encoded_nonrequests)

        def matches(query, entry):
            tokens = re.findall(r'"(?:[^"\\]|\\.)*"|=~|>=|[():=*<>]|[^\s():=*<>]+', query)
            position = 0
            missing = object()

            def primary():
                nonlocal position
                field = tokens[position]
                position += 1
                if field == "(":
                    result = conjunction()
                    self.assertEqual(tokens[position], ")")
                    position += 1
                    return result
                op, raw = tokens[position:position + 2]
                position += 2
                if field.startswith("resource.") or field == "timestamp":
                    return True
                if field == "textPayload":
                    actual = entry.get(field, missing)
                elif field.startswith("jsonPayload."):
                    actual = entry.get("jsonPayload", {}).get(field[len("jsonPayload."):], missing)
                else:
                    self.fail(f"unsupported filter field {field}")
                if raw == "*":
                    self.assertEqual(op, ":")
                    return actual is not missing
                value = json.loads(raw)
                if actual is missing:
                    return False
                if op == "=":
                    return actual == value
                if op == ":":
                    return value in actual
                if op == "=~":
                    return re.search(value, actual) is not None
                self.fail(f"unsupported filter operator {op}")

            def disjunction():
                nonlocal position
                result = primary()
                while position < len(tokens) and tokens[position] == "OR":
                    position += 1
                    other = primary()
                    result = result or other
                return result

            def conjunction():
                nonlocal position
                result = disjunction()
                while position < len(tokens) and tokens[position] == "AND":
                    position += 1
                    other = disjunction()
                    result = result and other
                return result

            result = conjunction()
            self.assertEqual(position, len(tokens))
            return result

        queries = []

        def gcloud(args, **kwargs):
            queries.append(args[3])
            selected = [entry for entry in entries if matches(args[3], entry)]
            return route_p90.subprocess.CompletedProcess(
                args=args, returncode=0, stdout=json.dumps(selected), stderr=""
            )

        output = io.StringIO()
        with patch.object(route_p90.subprocess, "run", side_effect=gcloud), \
                patch.dict(route_p90.os.environ, {"LOGGING_PROJECT": "fixture"}), \
                contextlib.redirect_stdout(output):
            code = route_p90.main(["2026-12-18T00:00:00Z", "2026-12-19T00:00:00Z"])
        self.assertEqual(code, 0)
        lines = output.getvalue().splitlines()
        self.assertEqual(len(lines), 7)
        self.assertIn(
            "n=80 p50=100 p90=200 p99=200 | db_ms p90=3 db_wait_ms p90=0 db_calls p90=2 | over 100 ms: 40",
            lines[1],
        )
        for line in lines[2:6]:
            self.assertIn("n=0, fewer than 20: pending", line)
        self.assertIn(
            "n=84 p50=150 p90=200 p99=250 | db_ms p90=3 db_wait_ms p90=0 db_calls p90=2 | over 100 ms: 44",
            lines[6],
        )
        for entry in encoded_nonrequests:
            with self.subTest(entry=entry):
                self.assertFalse(matches(queries[0], entry))
                self.assertIsNone(route_p90.members(entry))

    def test_numbers_reject_booleans_and_partial_digits(self):
        for value in [True, False, "2x", 1.5, None]:
            with self.subTest(value=value):
                self.assertIsNone(route_p90.num({"elapsed_ms": value}, "elapsed_ms"))
        self.assertEqual(route_p90.num({"elapsed_ms": 17}, "elapsed_ms"), 17)
        self.assertEqual(route_p90.num({"elapsed_ms": "17"}, "elapsed_ms"), 17)

    def test_the_row_profile_reads_a_workers_requests_from_either_form(self):
        text = (
            'time=2026-12-18T10:00:01.250Z level=INFO msg="dispatch: request" method=GET '
            "route=/api/v1/issues path=/api/v1/issues user_agent=node status=200 elapsed_ms=17 bytes=44 db_ms=3"
        )
        request = {
            "time": "2026-12-18T10:00:01.25Z", "severity": "INFO", "message": "dispatch: request",
            "method": "GET", "route": "/api/v1/issues", "path": "/api/v1/issues", "user_agent": "node",
            "status": 200, "elapsed_ms": 17, "bytes": 44, "db_ms": 3,
        }
        at = 1797588001250.0
        row = (at, "/api/v1/issues", 200, 17, 3, True)
        nanoseconds = {**request, "time": "2026-12-18T10:00:01.250123456Z"}
        no_database = {key: value for key, value in request.items() if key != "db_ms"}
        forged = {**request, "user_agent": "browser user_agent=node "}
        for line, want in [
            (text, [row]),
            (json.dumps(request), [row]),
            (json.dumps(nanoseconds), [(at + 0.123, *row[1:])]),
            (json.dumps(no_database), [(*row[:4], 0, True)]),
            (json.dumps(forged), [(*row[:5], False)]),
            (json.dumps({**request, "message": "dispatch: request failed"}), []),
            (json.dumps(request)[:-1], []),
        ]:
            with self.subTest(line=line), tempfile.TemporaryDirectory() as artifacts:
                worker = Path(
                    artifacts, "run/ordinary/testlogs/packages/dispatch/target/test.outputs",
                    "dispatch-e2e-record/workers/worker-0",
                )
                worker.mkdir(parents=True)
                (worker / "dispatch.log").write_text(line + "\n")
                got = prof.server_log(artifacts, "target", 0)
                self.assertEqual([entry[1:] for entry in got], [entry[1:] for entry in want])
                for entry, wanted in zip(got, want):
                    self.assertAlmostEqual(entry[0], wanted[0], places=2)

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
