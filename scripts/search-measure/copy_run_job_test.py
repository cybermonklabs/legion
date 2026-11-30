"""Exercise the copy Job harness without a pod or a live metadata server."""

import base64
import io
import json
import shutil
import subprocess
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest.mock import patch

import copy_run_job as job
from copy_frames import MAX_LINE_BYTES, read_frames
from copy_run import encode_run_plan, load_profile, load_spec

HERE = Path(__file__).resolve().parent


class BootstrapTest(unittest.TestCase):
    @unittest.skipUnless(all(shutil.which(name) for name in ("bash", "gzip", "sha256sum")),
                         "bash, gzip and sha256sum are required")
    def test_the_bash_error_frame_and_end_are_readable(self):
        with tempfile.TemporaryDirectory() as directory:
            log = Path(directory, "bootstrap.log")
            log.write_text("".join(f"apt line {n} " + "x" * 300 + "\n" for n in range(1, 31)), encoding="utf-8")
            result = subprocess.run(
                ["bash", "-c", 'source "$1"; bootstrap_log=$2; set -euo pipefail; bootstrap_error packages 17',
                 "copy-run-test", str(HERE / "copy_run_entry.sh"), str(log)],
                capture_output=True, text=True, check=True, timeout=10)
        self.assertEqual(result.stderr, "")
        self.assertTrue(all(len(line.encode()) <= MAX_LINE_BYTES for line in result.stdout.splitlines()))
        [record] = read_frames(result.stdout.splitlines())
        tail = base64.b64decode(record.pop("log_tail_b64")).decode().splitlines()
        self.assertEqual(record, {"kind": "error", "message": "Bootstrap failed", "step": "packages",
                                  "exit_status": 17})
        # The last 20 lines, each cut to 200 characters.
        self.assertEqual([line.split()[2] for line in tail], [str(n) for n in range(11, 31)])
        self.assertEqual({len(line) for line in tail}, {200})


class ProbeTest(unittest.TestCase):
    def setUp(self):
        self.output = io.StringIO()
        self.result = None
        self.versions = {"kind": "versions", "packages": {"postgresql-18": "18.1"}, "pg_textsearch": "1.3.1"}

    def run_spec(self, spec_name="probe.json"):
        profile = load_profile(HERE / "testdata" / "copy_run_profile.example.json")
        spec = load_spec(HERE / "runs" / spec_name, profile, env={"COPY_RUN_RECORD_ISSUE": "ACME-1"})
        plan = spec | {"tool_commit": "a" * 40, "run_id": "example-run"}
        with (patch.object(job, "installed_versions", return_value=self.versions),
              patch.object(job, "resources", side_effect=lambda step, _: {
                  "kind": "resources", "step": step, "df": "example df", "memory_peak_bytes": 1000,
              }), redirect_stderr(io.StringIO())):
            self.result = job.main([encode_run_plan(plan)], out=self.output)
        lines = self.output.getvalue().splitlines()
        self.assertTrue(lines[-1].startswith("CRF1 END "))
        self.assertTrue(all(len(line) + 1 <= MAX_LINE_BYTES for line in lines))
        return read_frames(lines)

    def test_main_frames_each_probe_result_and_joins_the_large_record(self):
        with (patch.object(job, "probe_env", return_value={
                  "kind": "probe_env", "sent_length": 100_000, "read_length": 100_000, "whole": True,
              }), patch.object(job, "probe_metadata", return_value={
                  "kind": "probe_metadata", "status": 404, "expected_denial": True,
              })):
            records = self.run_spec()
        self.assertEqual(self.result, 0)
        self.assertEqual([r["kind"] for r in records], [
            "start", "versions", "resources", "probe_chunk", "resources", "probe_env", "resources",
            "probe_metadata", "resources",
        ])
        self.assertEqual(records[0], {"kind": "start", "tool_commit": "a" * 40,
                                      "run_id": "example-run", "source": "probe"})
        self.assertEqual(records[1], self.versions)
        self.assertEqual(len(base64.b64decode(records[3]["data"], validate=True)), 50_000)
        self.assertGreater(len(self.output.getvalue().splitlines()), len(records) + 1)
        self.assertEqual(records[5]["read_length"], 100_000)
        self.assertEqual(records[7]["status"], 404)
        self.assertEqual([r["step"] for r in records if r["kind"] == "resources"],
                         ["bootstrap", "probe_chunk", "probe_env", "probe_metadata"])

    def test_a_failed_action_frames_an_error_before_end_without_framing_exception_values(self):
        with patch.object(job, "probe_env", side_effect=ConnectionError("sensitive detail")):
            records = self.run_spec()
        self.assertEqual(self.result, 1)
        self.assertEqual(records[-1], {"kind": "error", "message": "ConnectionError", "step": "probe"})
        self.assertEqual(records[-2]["step"], "probe_chunk")

    def test_an_invalid_plan_still_ends_with_a_framed_error(self):
        with redirect_stderr(io.StringIO()):
            self.assertEqual(job.main(["!"], out=self.output), 1)
        records = read_frames(self.output.getvalue().splitlines())
        self.assertEqual([(r["kind"], r["step"]) for r in records], [("error", "run-plan")])

    def test_child_reads_the_complete_environment_value(self):
        self.assertEqual(job.probe_env(), {"kind": "probe_env", "sent_length": 100_000,
                                           "read_length": 100_000, "whole": True})

    def test_deadline_probe_sleeps_past_its_deadline_and_fails_if_it_wakes(self):
        with patch.object(job.time, "sleep") as sleep:
            records = self.run_spec("probe-deadline.json")
        sleep.assert_called_once()
        self.assertGreater(sleep.call_args.args[0], 120)
        self.assertEqual(self.result, 1)
        self.assertEqual(records[-3]["kind"], "probe_deadline")
        self.assertEqual(records[-2]["step"], "probe_deadline")
        self.assertEqual(records[-1]["kind"], "error")

    def test_oom_probe_records_its_limit_before_allocating(self):
        before = []

        def exhausted(_):
            before.extend(self.output.getvalue().splitlines())
            raise MemoryError

        with patch.object(job, "allocate_past_limit", side_effect=exhausted) as allocate:
            records = self.run_spec("probe-oom.json")
        allocate.assert_called_once_with("512Mi")
        self.assertEqual(records[-3], {"kind": "probe_oom", "memory_limit": "512Mi"})
        self.assertEqual(before, self.output.getvalue().splitlines()[:-2])
        self.assertEqual(self.result, 1)
        self.assertEqual(records[-1]["message"], "MemoryError")


class MetadataProbeTest(unittest.TestCase):
    @patch.object(job, "HTTPConnection")
    def test_metadata_200_keeps_only_the_member_names_and_types(self, connect):
        def encode(value):
            return base64.urlsafe_b64encode(json.dumps(value).encode()).rstrip(b"=")

        connection = connect.return_value
        answer = connection.getresponse.return_value.__enter__.return_value
        answer.status = 200
        answer.read.return_value = b".".join((encode({"alg": "RS256", "kid": "example-key"}),
                                              encode({"email": "job@example.invalid", "exp": 1,
                                                      "nested": {"other_key": "example-value"}, "ok": True}),
                                              b"example-signature"))
        self.assertEqual(job.probe_metadata(), {
            "kind": "probe_metadata", "status": 200, "expected_denial": False,
            "header": {"alg": "str", "kid": "str"},
            "claims": {"email": "str", "exp": "int", "nested": "dict", "ok": "bool"},
        })
        connection.request.assert_called_once_with(
            "GET", "/computeMetadata/v1/instance/service-accounts/default/identity"
            "?audience=example.invalid&format=full", headers={"Metadata-Flavor": "Google"})

    @patch.object(job, "HTTPConnection")
    def test_metadata_denials_are_expected_and_the_response_body_is_not_read(self, connect):
        answer = connect.return_value.getresponse.return_value.__enter__.return_value
        for status in (403, 404, 503):
            with self.subTest(status=status):
                answer.status = status
                self.assertEqual(job.probe_metadata(), {
                    "kind": "probe_metadata", "status": status, "expected_denial": status in (403, 404),
                })
        answer.read.assert_not_called()


class ResourcesTest(unittest.TestCase):
    def test_memory_uses_v2_peak_first_then_falls_back_to_v1(self):
        with tempfile.TemporaryDirectory() as directory:
            cgroup = Path(directory)
            self.assertIsNone(job.memory_peak(cgroup))
            (cgroup / "memory").mkdir()
            (cgroup / "memory/memory.max_usage_in_bytes").write_text("256\n", encoding="ascii")
            self.assertEqual(job.memory_peak(cgroup), 256)
            (cgroup / "memory.peak").write_text("512\n", encoding="ascii")
            self.assertEqual(job.memory_peak(cgroup), 512)


if __name__ == "__main__":
    unittest.main()
