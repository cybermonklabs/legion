"""Exercise the copy Job harness without a pod or a live metadata server."""

import base64
import gzip
import hashlib
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest.mock import Mock, patch

import copy_run_job as job
import load_fixture
import pg
from copy_frames import MAX_LINE_BYTES, FrameWriter, read_frames
from copy_run import Refused, encode_run_plan, environment_parts, load_profile, load_spec
from quality_dispatch import read_seeded_items
from quality_run import read_saved_run, write_saved_run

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

    def test_shape_accepts_a_token_at_the_byte_cap_without_requiring_an_expiry(self):
        token = b"e30.e30.signature"
        at_limit = token.ljust(16_384)
        self.assertEqual(job.jwt_shape(at_limit), {"header": {}, "claims": {}})
        for invalid in (at_limit + b" ", token + b"\xff", b"not-a-token"):
            with self.subTest(length=len(invalid)), self.assertRaisesRegex(job.JobError, "invalid identity token"):
                job.jwt_shape(invalid)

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


    def test_meminfo_keeps_its_peak_when_memory_falls(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory, "meminfo")
            sampler = job.MemorySampler(path)
            for available in (100, 50, 75):
                path.write_text(f"MemTotal: 200 kB\nMemAvailable: {available} kB\n", encoding="ascii")
                sampler.sample()
            self.assertEqual(sampler.peak, 150 * 1024)


# The settle step's spill, as psql prints SETTLE_SPILL_SQL's answer.
SPILLED = [{"index": "search_items_bm25_comment", "result": "12"},
           {"index": "search_items_bm25_issue", "result": "3"}]


class SkippedSleeps(job.RunClock):
    """A RunClock whose sleeps pass at once and move its monotonic time on by their length."""

    def __init__(self, run):
        super().__init__(run)
        self.slept = 0

    def monotonic(self):
        return time.monotonic() + self.slept

    def sleep(self, seconds):
        self.slept += seconds


# This server adopts a real held-port socket. Its read log lets the test check that
# queries and seeded item reads only happen while the corresponding server serves.
STUB_SERVER = """
import json
import os
import signal
import socket
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

name = os.environ["STUB_NAME"]
events = Path(os.environ["STUB_EVENTS"])
# Each settle probe takes the next answer, a status or status:code, and the last one repeats.
# A 200's code names its body: none is an answer with no mark, indexes_building is the answer
# Dispatch marks while it reads around an index still being built, malformed is not JSON, and
# not_object is JSON that is not an object.
probe_answers = os.environ.get("STUB_PROBE_ANSWERS", "200").split(",")

def note(event):
    with events.open("a") as stream:
        stream.write(f"{name}:{event}\\n")

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        status = 200
        target = urlsplit(self.path)
        path, query = target.path, parse_qs(target.query)
        assert os.environ["DISPATCH_SERVER_URL"].endswith(":" + os.environ["DISPATCH_PORT"])
        bearer = None if path == "/healthz" else "Bearer " + os.environ["DISPATCH_AGENT_TOKEN"]
        assert self.headers["Authorization"] == bearer
        if path == "/healthz":
            note("healthz")
            status = int(os.environ.get("STUB_HEALTH_STATUS", "200"))
            reply = {"commit": json.loads(os.environ["STUB_HEALTH_COMMIT"]),
                     "schema_version": 27 if status == 200 else None,
                     "detail": "private health detail"}
        elif path.endswith("/coverage"):
            note("coverage")
            reply = {"identity": os.environ["STUB_IDENTITY"],
                     "total": {"items": 2, "current": 2, "lacking": 0, "failed": 0}}
        elif path.endswith("/results") and query.get("q") == [os.environ["STUB_PROBE_WORD"]]:
            assert query == {"q": [os.environ["STUB_PROBE_WORD"]], "keywords_only": ["true"], "limit": ["1"]}
            note("probe")
            answer, _, code = (probe_answers.pop(0) if len(probe_answers) > 1 else probe_answers[0]).partition(":")
            status = int(answer)
            if status == 200:
                reply = {"results": []}
                if code == "indexes_building":
                    reply["degraded"] = "indexes_building"
                elif code == "malformed":
                    reply = b"{"
                elif code == "not_object":
                    reply = []
            else:
                reply = {"code": code, "error": "private refusal detail"}
        elif path.endswith("/results"):
            note("keywords" if "keywords_only=true" in self.path else "full")
            reply = {"results": [{"id": "ACME-1", "kind": "issue", "owner": {"key": "ACME-1"},
                                  "snippet": "private snippet", "rank": 1.0}]}
        elif path.endswith("/comments/pooled"):
            note("pooled")
            reply = {"comment": {"issue_key": "ACME-1", "author": {"kind": "person"},
                                 "body": "Unreturned comment"}}
        else:
            note("item")
            reply = {"status": "todo", "title": "Seeded title"}
        self.send_response(status)
        self.end_headers()
        self.wfile.write(reply if isinstance(reply, bytes) else json.dumps(reply).encode())

def stop(*_):
    note("stop")
    raise SystemExit(0)

signal.signal(signal.SIGTERM, stop)
note("boot")
server = HTTPServer(("127.0.0.1", 0), Handler, bind_and_activate=False)
server.socket.close()
server.socket = socket.socket(fileno=int(os.environ["DISPATCH_LISTEN_FD"]))
server.serve_forever()
"""


class JobFixture(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.scratch = Path(tmp.name)
        self.tool = self.scratch / "tool"
        self.tool.mkdir()
        self.events = self.scratch / "events"
        (self.tool / "scripts").symlink_to(HERE.parent, target_is_directory=True)
        self.profile = load_profile(HERE / "testdata/copy_run_profile.example.json")
        self.commit, self.other = "a" * 40, "b" * 40
        self.plan = {"source": {"kind": "seeded", "scale": 0.01}, "profile": self.profile,
                     "tool_commit": self.commit, "main_commit": self.commit, "run_id": "example-run", "test": {},
                     "set": {"issue": "ACME-1"}, "cache": None, "gateway_token": None, "builds": []}
        self.profile["azure"]["token_path"] = "/example/azure-token"
        self.output = io.StringIO()
        self.writer = FrameWriter(self.output)
        self.server = self.tool / "envoy-dispatch"
        self.server.write_text(f"#!{sys.executable}\n" + STUB_SERVER, encoding="utf-8")
        self.server.chmod(0o700)

    def build(self, name, commit=None, *, mark=False, production=False):
        identity = f"dev:{name}"
        return {"name": name, "commit": commit or self.commit, "identity": identity, "mark": mark,
                "production_model": production, "sentinel_identity": "copy-run:forced:2" if mark else None,
                "rows": {"STUB_NAME": name, "STUB_IDENTITY": identity, "STUB_EVENTS": str(self.events),
                         "STUB_HEALTH_COMMIT": json.dumps(commit or self.commit),
                         "STUB_PROBE_WORD": job.SETTLE_PROBE_WORD, "DISPATCH_DEV_SIGNIN": "1"}, "scripts": []}

    def job(self):
        run = job.CopyJob(self.plan, self.writer, self.scratch, tool_tree=self.tool)
        self.addCleanup(run.close)
        return run

    def note(self, event):
        with self.events.open("a") as stream:
            stream.write(event + "\n")

    def settle_psql(self, run, *, queue=("0",), spilled=SPILLED):
        """A psql that answers the settle step's queue count and spill, noting each as an event.

        Each queue count takes the next of queue, and the last one repeats. An exception for
        spilled is raised for the spill, as a failed statement raises."""
        counts = list(queue)

        def psql(sql):
            if sql == job.SETTLE_QUEUE_SQL:
                self.note("queue")
                return counts.pop(0) if len(counts) > 1 else counts[0]
            if sql == job.SETTLE_SPILL_SQL:
                self.note("spill")
                if isinstance(spilled, Exception):
                    raise spilled
                return json.dumps(spilled)
            if sql.startswith("DELETE"):
                self.assertIsNone(run.server)
                self.note("clear")
            return ""

        return psql

    def records(self):
        self.writer.end()
        return read_frames(self.output.getvalue().splitlines())


class BunTest(JobFixture):
    version = "9.8.7"
    member = "package/bin/bun"
    binary = f"#!/bin/sh\nprintf '%s\\n' '{version}'\n".encode()

    def setUp(self):
        super().setUp()
        (self.tool / ".github").mkdir()
        self.manifest = self.tool / ".github" / "ci-tools.yaml"
        (self.tool / ".bun-version").write_text(self.version + "\n", encoding="ascii")
        self.script = self.tool / "measure.sh"
        self.script.write_text("printf '%s\\n' \"${PATH%%:*}\"\nbun --version\n", encoding="ascii")
        self.plan["builds"] = [self.build("main"), self.build("head", self.other)]
        for build in self.plan["builds"]:
            build["scripts"] = [{"path": self.script.name, "args": []}]

    def row(self, name, *, version=None, digest=None, comment=""):
        return (f"  - name: {name}\n"
                f"    version: {version or self.version}{comment}\n"
                f"    digest: {digest or hashlib.sha256(self.binary).hexdigest()}{comment}\n"
                f'    primary: ""{comment}\n'
                "    # The registry package holds the binary.\n"
                f'    npm_package: "@example/{name}"{comment}\n'
                f"    npm_member: {self.member}{comment}\n")

    def write_manifest(self, *rows):
        self.manifest.write_text("tools:\n" + "".join(rows), encoding="utf-8")

    def write_tarball(self, filename):
        with tarfile.open(filename, "w:gz") as archive:
            entry = tarfile.TarInfo(self.member)
            entry.size = len(self.binary)
            archive.addfile(entry, io.BytesIO(self.binary))

    def execute_plan(self, run, *, machine="x86_64", fetch=None, execute=None):
        def make_job(_plan, writer, _scratch):
            run.writer = writer
            return run

        command = run.command

        def invoke(args, **kwargs):
            if args[0] == "curl":
                self.assertIsNotNone(fetch, "Bun fetch was not expected")
                return fetch(args[-1], args[args.index("--output") + 1])
            return command(args, **kwargs)

        output = io.StringIO()
        with (patch("copy_run.decode_run_plan", return_value=self.plan),
              patch.object(job.platform, "machine", return_value=machine),
              patch.object(job, "installed_versions", return_value={"kind": "versions"}),
              patch.object(job, "CopyJob", side_effect=make_job),
              patch.object(run, "command", side_effect=invoke),
              patch.object(run, "run", side_effect=execute) as serve):
            status = job.main(["plan"], out=output, scratch=self.scratch)
        return status, read_frames(output.getvalue().splitlines()), serve

    def test_installs_the_machine_pin_and_puts_it_first_on_each_scripts_path(self):
        rows = self.row("bun-linux-x64") + self.row("bun-linux-aarch64")
        commented = self.row("bun-linux-x64", comment="  # a trailing comment ")
        for machine, row, manifest in (("x86_64", "bun-linux-x64", rows), ("aarch64", "bun-linux-aarch64", rows),
                                       ("x86_64", "bun-linux-x64", commented)):
            with self.subTest(machine=machine, commented=manifest is commented):
                self.write_manifest(manifest)
                run = self.job()
                run.database = job.local_database(job.PG_PORT, "dispatch_seed")
                destination = run.work / "bin" / "bun"

                def fetch(_url, archive):
                    self.assertFalse(destination.exists())
                    self.write_tarball(archive)
                    return 0, ""

                def serve():
                    self.assertEqual(destination.read_bytes(), self.binary)
                    self.assertEqual(destination.stat().st_mode & 0o777, 0o755)
                    for build in self.plan["builds"]:
                        run.run_script(build["scripts"][0], build, run.work, self.tool, self.server,
                                       "http://127.0.0.1:12345")

                fetch = Mock(side_effect=fetch)
                status, records, served = self.execute_plan(run, machine=machine, fetch=fetch, execute=serve)
                self.assertEqual(status, 0, records)
                served.assert_called_once()
                [(url, _archive)] = [call.args for call in fetch.call_args_list]
                self.assertEqual(url, f"https://registry.npmjs.org/@example/{row}/-/{row}-{self.version}.tgz")
                self.assertEqual([r for r in records if r["kind"] == "versions"],
                                 [{"kind": "versions", "bun": self.version}])
                self.assertEqual([(r["step"], r["status"]) for r in records if r["kind"] == "timing"],
                                 [(step, "ok") for step in ("bun-pin", "bun-fetch", "bun-install")])
                self.assertEqual([(r["output"], r["exit_status"]) for r in records if r["kind"] == "script"],
                                 [(f"{destination.parent}\n{self.version}\n", 0)] * 2)

    def test_refuses_invalid_pins_and_digest_mismatches_before_serving(self):
        row = "bun-linux-x64"
        valid = self.row(row)
        for manifest, machine, step, message in (
            (self.row(row, digest="0" * 64), "x86_64", "bun-install", f"{row}: Bun sha256 digest mismatch"),
            (self.row(row, version="9.8.6"), "x86_64", "bun-pin", f"{row}: version differs from .bun-version"),
            (self.row("bun-linux-aarch64"), "x86_64", "bun-pin", f"{row}: missing row in .github/ci-tools.yaml"),
            (valid, "riscv64", "bun-pin", "No Bun row for machine riscv64"),
            (valid.replace(f"    npm_member: {self.member}\n", ""), "x86_64", "bun-pin",
             f"{row}: missing npm_member in .github/ci-tools.yaml"),
            (valid + "    malformed field\n", "x86_64", "bun-pin", f"{row}: cannot read row in .github/ci-tools.yaml"),
        ):
            with self.subTest(message=message):
                self.write_manifest(manifest)
                run = self.job()

                def fetch(_url, archive):
                    self.write_tarball(archive)
                    return 0, ""

                fetch = Mock(side_effect=fetch)
                status, records, serve = self.execute_plan(run, machine=machine, fetch=fetch)
                self.assertEqual(status, 1, records)
                self.assertEqual(records[-1], {"kind": "error", "step": step, "message": message})
                self.assertEqual(fetch.call_count, int(step == "bun-install"))
                self.assertFalse((run.work / "bin").exists())
                serve.assert_not_called()

    def test_refuses_a_failed_fetch_without_framing_transport_details(self):
        row = "bun-linux-x64"
        self.write_manifest(self.row(row))
        run = self.job()
        fetch = Mock(side_effect=OSError("private transport detail"))
        status, records, serve = self.execute_plan(run, fetch=fetch)
        self.assertEqual(status, 1, records)
        fetch.assert_called_once()
        self.assertEqual(records[-1], {"kind": "error", "step": "bun-fetch",
                                       "message": f"{row}: npm package fetch failed"})
        self.assertNotIn("private transport detail", json.dumps(records))
        self.assertFalse((run.work / "bin").exists())
        serve.assert_not_called()

    def test_a_plan_with_no_named_scripts_does_not_fetch_or_report_bun(self):
        self.plan["builds"] = [self.build("main")]
        run = self.job()
        status, records, serve = self.execute_plan(run)
        self.assertEqual(status, 0, records)
        self.assertEqual([r for r in records if r["kind"] == "versions"], [{"kind": "versions"}])
        self.assertFalse((run.work / "bin").exists())
        serve.assert_called_once()


class ScoringJoinTest(JobFixture):
    def test_two_builds_answer_in_order_and_save_both_modes_and_seeded_items(self):
        main, change = self.build("main"), self.build("change", self.other)
        self.plan["builds"] = [main, change]
        run = self.job()
        other_tree = self.scratch / "other-tree"
        other_tree.mkdir()
        for tree, build in ((self.tool, main), (other_tree, change)):
            script = tree / "measure.sh"
            script.write_text(f'echo "{build["name"]}:script" >> "$1"\necho "script output"\n',
                              encoding="utf-8")
            build["scripts"] = [{"path": script.name, "args": [str(self.events)]}]
            run.trees[build["commit"]] = tree
            run.binaries[build["commit"], "dispatch"] = self.server
        packed = base64.b64encode(gzip.compress(b'{"meta":{"version":2}}\n'
                                              b'{"id":"q1","text":"seeded","filters":{},'
                                              b'"pool":["comment:pooled"]}\n')).decode()

        def seed(_binary, _migrate):
            run.database = job.local_database(job.PG_PORT, "dispatch_seed")

        with (patch.dict(os.environ, {job.SET_PART + "1": packed[10:], job.SET_PART + "0": packed[:10]}),
              patch.object(run, "seed", side_effect=seed),
              patch.object(run, "psql", side_effect=self.settle_psql(run)),
              patch.object(run, "build", return_value=self.server) as build_binary):
            run.run()
        self.assertEqual([call.args[:2] for call in build_binary.call_args_list], [
            (self.commit, "dispatch"), (self.other, "dispatch"), (self.commit, "dispatch-migrate"),
            (self.commit, "dispatch-seed"),
        ])
        # Each build settles once, after its /healthz and before its first measured search: the
        # probe answers 200, the queue reads empty, and the spill runs.
        self.assertEqual(self.events.read_text().splitlines(), [
            "main:boot", "main:coverage", "main:healthz", "main:probe", "queue", "spill",
            "main:full", "main:keywords", "main:script", "main:coverage", "main:stop", "clear",
            "change:boot", "change:coverage", "change:healthz", "change:probe", "queue", "spill",
            "change:full", "change:keywords", "change:script", "change:coverage", "change:pooled", "change:item",
            "change:stop", "clear",
        ])
        records = self.records()
        self.assertEqual([row for row in records if row["kind"] == "healthz"], [
            {"kind": "healthz", "build": build["name"], "commit": build["commit"], "status": 200,
             "answered_commit": build["commit"], "schema_version": 27}
            for build in (main, change)
        ])
        settles = [row for row in records if row["kind"] == "settle"]
        self.assertEqual([(row["build"], row["indexes"], row["not_filled_answers"], row["indexes_building_answers"])
                          for row in settles], [("main", SPILLED, 0, 0), ("change", SPILLED, 0, 0)])
        for row in settles:
            self.assertEqual(set(row), {"kind", "build", "indexes", "at", "ready_seconds", "not_filled_answers",
                                        "indexes_building_answers"})
            self.assertIsInstance(row["at"], float)
            self.assertGreaterEqual(row["ready_seconds"], 0)
        self.assertEqual([row["build"] for row in records if row["kind"] == "timing" and row["step"] == "settle"
                          and row["status"] == "ok"], ["main", "change"])
        saved = [row for row in records if row["kind"] == "saved_run"]
        self.assertEqual([(row["build"], row["mode"]) for row in saved],
                         [(name, mode) for name in ("main", "change") for mode in ("full", "keywords_only")])
        for row in saved:
            index = 1 if row["build"] == "main" else 2
            original = read_saved_run(run.work / f"build-{index}" / f"{row['mode']}.jsonl.gz")
            self.assertEqual(original.header["label"], f"example-run-build-{index}-{row['mode']}")
            rebuilt = self.scratch / "rebuilt.gz"
            write_saved_run(rebuilt, row["lines"][0]["saved_run"], row["lines"][1:])
            self.assertEqual(read_saved_run(rebuilt), original)
        self.assertNotIn("private snippet", json.dumps(saved))
        [items] = [row["items"] for row in records if row["kind"] == "items"]
        file = self.scratch / "items.jsonl"
        file.write_text("".join(json.dumps(item) + "\n" for item in items), encoding="utf-8")
        read = read_seeded_items(file)
        self.assertEqual(set(read), {"comment:pooled", "issue:ACME-1"})
        self.assertEqual(read["comment:pooled"]["owner"], "ACME-1")
        self.assertIn("Unreturned comment", read["comment:pooled"]["text"])
        self.assertIn("Seeded title", read["issue:ACME-1"]["text"])

    def test_a_copy_run_writes_no_item_text(self):
        self.plan["source"]["kind"] = "export"
        run = self.job()
        with self.assertRaisesRegex(job.JobError, "only on a seeded run"):
            run.emit("items", items=[{"text": "not for the log"}])
        self.assertEqual(self.records(), [])


class SettleTest(JobFixture):
    """The settle step of one served build, after its /healthz and before its first measured search."""

    def setUp(self):
        super().setUp()
        self.enterContext(patch.object(job, "RunClock", SkippedSleeps))
        self.set_path = self.scratch / "set.jsonl.gz"
        self.set_path.write_bytes(gzip.compress(b'{"meta":{"version":2}}\n'
                                                b'{"id":"q1","text":"seeded","filters":{}}\n'))

    def reset(self):
        self.output = io.StringIO()
        self.writer = FrameWriter(self.output)
        self.events.unlink(missing_ok=True)

    def serve(self, probe, *, deadline=None, **psql):
        """Serve one build with the set to measure; its probe takes the answers probe lists."""
        build = self.build("main")
        build["rows"]["STUB_PROBE_ANSWERS"] = probe
        self.served = run = self.job()
        run.database = job.local_database(job.PG_PORT, "dispatch_seed")
        run.binaries[self.commit, "dispatch"] = self.server
        if deadline is not None:
            run.deadline = time.monotonic() + deadline
        with patch.object(run, "psql", side_effect=self.settle_psql(run, **psql)):
            run.serve(1, build, self.set_path, runs=[])

    def assert_refused(self, message, probe, **serve):
        with self.assertRaises(job.JobError) as refusal:
            self.serve(probe, **serve)
        self.assertEqual(str(refusal.exception), message)
        self.assertEqual(self.served.failed_step, "settle")
        events = self.events.read_text().splitlines()
        self.assertEqual(events[:3], ["main:boot", "main:coverage", "main:healthz"])
        self.assertEqual(events[-1], "main:stop")
        self.assertFalse({"main:full", "main:keywords"} & set(events), events)
        records = self.records()
        kinds = [row["kind"] for row in records]
        self.assertNotIn("saved_run", kinds)
        self.assertNotIn("settle", kinds)
        timings = [(row["step"], row["status"]) for row in records if row["kind"] == "timing"]
        self.assertIn(("settle", "failed"), timings)
        self.assertNotIn("search", [step for step, _ in timings])
        self.assertNotIn("private refusal detail", json.dumps(records))
        return events

    def test_a_search_answered_not_filled_waits_and_asks_again_and_then_settles(self):
        self.serve("503:SEARCH_ITEMS_NOT_FILLED,503:SEARCH_ITEMS_NOT_FILLED,200", queue=("2", "0"))
        self.assertEqual(self.events.read_text().splitlines(), [
            "main:boot", "main:coverage", "main:healthz", "main:probe", "main:probe", "main:probe",
            "queue", "queue", "spill", "main:full", "main:keywords", "main:coverage", "main:stop", "clear",
        ])
        records = self.records()
        [settle] = [row for row in records if row["kind"] == "settle"]
        self.assertEqual((settle["build"], settle["indexes"], settle["not_filled_answers"],
                          settle["indexes_building_answers"]), ("main", SPILLED, 2, 0))
        # Two waits come before the 200 that ends the readiness wait; the queue's wait is not in it.
        self.assertGreaterEqual(settle["ready_seconds"], 2 * job.SETTLE_POLL_SECONDS)
        self.assertLess(settle["ready_seconds"], 3 * job.SETTLE_POLL_SECONDS)
        self.assertEqual([row["mode"] for row in records if row["kind"] == "saved_run"], ["full", "keywords_only"])

    def test_indexes_building_answers_wait_for_ready_before_queue_spill_and_measurement(self):
        self.serve("503:SEARCH_ITEMS_NOT_FILLED,200:indexes_building,200:indexes_building,200",
                   queue=("2", "0"))
        self.assertEqual(self.events.read_text().splitlines(), [
            "main:boot", "main:coverage", "main:healthz", "main:probe", "main:probe", "main:probe",
            "main:probe", "queue", "queue", "spill", "main:full", "main:keywords",
            "main:coverage", "main:stop", "clear",
        ])
        records = self.records()
        [settle] = [row for row in records if row["kind"] == "settle"]
        self.assertEqual((settle["build"], settle["indexes"], settle["not_filled_answers"],
                          settle["indexes_building_answers"]), ("main", SPILLED, 1, 2))
        # Three readiness waits precede the unmarked 200; the queue's wait is not in this time.
        self.assertGreaterEqual(settle["ready_seconds"], 3 * job.SETTLE_POLL_SECONDS)
        self.assertLess(settle["ready_seconds"], 4 * job.SETTLE_POLL_SECONDS)
        self.assertEqual([row["mode"] for row in records if row["kind"] == "saved_run"], ["full", "keywords_only"])

    def test_a_search_not_ready_by_the_runs_deadline_refuses_the_build(self):
        # The clock skips each wait, so the 60 s left reach the deadline after a few probes.
        events = self.assert_refused("Run deadline spent during settle", "503:SEARCH_ITEMS_NOT_FILLED",
                                     deadline=60)
        self.assertGreater(events.count("main:probe"), 1)
        self.assertNotIn("spill", events)

    def test_indexes_building_until_the_runs_deadline_refuses_the_build(self):
        events = self.assert_refused("Run deadline spent during settle", "200:indexes_building", deadline=60)
        self.assertGreater(events.count("main:probe"), 1)
        self.assertNotIn("queue", events)
        self.assertNotIn("spill", events)

    def test_a_malformed_200_refuses_the_build_before_queue_or_spill(self):
        for probe in ("200:malformed", "200:not_object"):
            with self.subTest(probe=probe):
                self.reset()
                events = self.assert_refused("main settle search answered HTTP 200 without a JSON object", probe)
                self.assertEqual(events, ["main:boot", "main:coverage", "main:healthz", "main:probe", "main:stop"])

    def test_any_other_answer_to_the_search_refuses_the_build(self):
        for probe, message in (("500:INTERNAL", "main settle search answered HTTP 500 INTERNAL"),
                               ("503:SEARCH_TIMEOUT", "main settle search answered HTTP 503 SEARCH_TIMEOUT"),
                               ("503:not an api code", "main settle search answered HTTP 503"),
                               ("404", "main settle search answered HTTP 404")):
            with self.subTest(probe=probe):
                self.reset()
                events = self.assert_refused(message, probe)
                self.assertEqual(events, ["main:boot", "main:coverage", "main:healthz", "main:probe", "main:stop"])

    def test_a_failed_or_empty_spill_refuses_the_build(self):
        for spilled, message in ((job.JobError("psql failed (status 3)"), "psql failed (status 3)"),
                                 ([], "main found no bm25 index to spill")):
            with self.subTest(message=message):
                self.reset()
                events = self.assert_refused(message, "200", spilled=spilled)
                self.assertEqual(events, ["main:boot", "main:coverage", "main:healthz", "main:probe", "queue",
                                          "spill", "main:stop"])

    def test_a_prepare_serve_measures_nothing_and_does_not_settle(self):
        run = self.job()
        run.database = job.local_database(job.PG_PORT, "dispatch_seed")
        run.binaries[self.commit, "dispatch"] = self.server
        with patch.object(run, "psql", side_effect=self.settle_psql(run)):
            run.serve(0, self.build("main"), None, prepare_only=True)
        self.assertEqual(self.events.read_text().splitlines(),
                         ["main:boot", "main:coverage", "main:healthz", "main:stop", "clear"])
        self.assertNotIn("settle", [row["kind"] for row in self.records()])



class RunRefusalTest(JobFixture):
    def run_with_stderr(self, mode, stderr, status):
        build = self.build("main")
        set_path = self.scratch / "set.jsonl.gz"
        output = io.StringIO()

        def run_set(run):
            directory = run.work / "build-1"
            directory.mkdir()

            def command(_args, *, check, error_log, **_):
                self.assertFalse(check)
                self.assertEqual(error_log.parent, directory)
                error_log.write_bytes(stderr)
                return status, ""

            with patch.object(run, "command", side_effect=command), run.stage("search"):
                run.run_mode(build, "http://127.0.0.1:12345", directory, set_path, mode)

        with (patch.object(job.CopyJob, "run", run_set),
              patch("copy_run.decode_run_plan", return_value=self.plan),
              patch.object(job, "installed_versions", return_value={"kind": "versions"}),
              patch.object(job, "resources", return_value={"kind": "resources"})):
            self.assertEqual(job.main(["plan"], out=output, scratch=self.scratch), 1)
        records = read_frames(output.getvalue().splitlines())
        self.assertNotIn("saved_run", [row["kind"] for row in records])
        return records

    def test_frames_only_the_last_line_of_a_run_refusal(self):
        progress = b"main: 25 of 50 queries, 0 with no 200 answer\n"
        for mode, line in (("full", b"query q1: last try HTTPError 401\n"),
                           ("keywords_only", b"query q2: last try HTTP status 404\r\n"),
                           ("full", b"query q._-3: last try ConnectionError")):
            with self.subTest(mode=mode, line=line):
                records = self.run_with_stderr(mode, progress + line, 1)
                self.assertEqual(records[-1], {"kind": "error", "step": "search",
                                               "message": f"main {mode}: {line.decode().rstrip()}"})
                self.assertNotIn(progress.decode().strip(), json.dumps(records))

    def test_frames_generic_failure_without_unrecognized_stderr(self):
        refusal = b"query q1: last try HTTPError 401"
        for stderr in (refusal + b" for https://example.invalid/?q=secret words\n",
                       refusal + b"\nTraceback\n", refusal + b"\n\n",
                       b"query " + b"q" * 65 + b": last try ConnectionError\n", b""):
            with self.subTest(stderr=stderr):
                records = self.run_with_stderr("full", stderr, 17)
                self.assertEqual(records[-1], {
                    "kind": "error", "step": "search",
                    "message": "score_set.py run failed for main full (status 17)",
                })
                for line in stderr.decode().splitlines():
                    if line:
                        self.assertNotIn(line, json.dumps(records))


class OrderTest(JobFixture):
    def test_a_marked_build_gets_a_sentinel_identity(self):
        self.plan["source"]["kind"] = "export"
        run = self.job()
        run.database = job.local_database(job.PG_PORT, "dispatch_corpus")
        first, marked = self.build("main", production=True), self.build("same", mark=True, production=True)
        marked["identity"] = first["identity"]
        later = self.build("later", production=True)
        pg_bin = self.scratch / "pg-bin"
        pg_bin.mkdir()
        stub = pg_bin / "psql"
        stub.write_text(f'#!/bin/sh\nprintf \"%s\\n\" \"$@\" >> \"{self.events}\"\ncat >> \"{self.events}\"\n',
                        encoding="utf-8")
        stub.chmod(0o700)
        with patch.object(job, "PG_BIN", pg_bin):
            run.prepare_identity(first, first["identity"])
            self.assertFalse(self.events.exists())
            run.prepare_identity(marked, first["identity"])
            run.prepare_identity(later, marked["identity"])
        sql = self.events.read_text()
        self.assertIn("--set=identity=copy-run:forced:2\n--set=forced=true", sql)
        self.assertIn("--set=identity=dev:later\n--set=forced=false", sql)
        self.assertLess(sql.index("DROP INDEX"), sql.index("UPDATE public.embeddings"))
        self.assertLess(sql.index("TRUNCATE public.search_coverage_counts"), sql.index("SELECT definition FROM"))

    def test_healthz_refuses_a_missing_or_wrong_commit_or_failed_status(self):
        self.plan["source"]["kind"] = "export"
        for status, claimed, answered, detail in (
            (200, None, None, "null"),
            (200, self.other, self.other, self.other),
            (503, self.commit, self.commit, self.commit),
            (200, "https://user:secret@example.invalid", None, "an invalid commit"),
        ):
            with self.subTest(status=status, answer=detail):
                self.output = io.StringIO()
                self.writer = FrameWriter(self.output)
                self.events.unlink(missing_ok=True)
                run = self.job()
                run.database = job.local_database(job.PG_PORT, "dispatch_corpus")
                run.binaries[self.commit, "dispatch"] = self.server
                build = self.build("main")
                build["rows"].update(STUB_HEALTH_STATUS=str(status), STUB_HEALTH_COMMIT=json.dumps(claimed))
                with self.assertRaises(job.JobError) as refusal:
                    run.serve(1, build, None)
                self.assertEqual(run.failed_step, "healthz")
                self.assertEqual(str(refusal.exception),
                                 f"main /healthz expected commit {self.commit}, answered {detail} (HTTP {status})")
                records = self.records()
                self.assertEqual([row for row in records if row["kind"] == "healthz"], [
                    {"kind": "healthz", "build": "main", "commit": self.commit, "status": status,
                     "answered_commit": answered, "schema_version": 27 if status == 200 else None},
                ])
                self.assertEqual(self.events.read_text().splitlines(),
                                 ["main:boot", "main:coverage", "main:healthz", "main:stop"])
                self.assertNotIn("private health detail", json.dumps(records))
                self.assertNotIn("secret", json.dumps(records))

    def test_a_copy_build_exiting_before_it_serves_frames_exit_status_but_not_its_log(self):
        self.plan["source"]["kind"] = "export"
        run = self.job()
        run.database = job.local_database(job.PG_PORT, "dispatch_corpus")
        self.server.write_text("#!/bin/sh\nprintf 'private log line\\n' >&2\nexit 17\n", encoding="utf-8")
        run.binaries[self.commit, "dispatch"] = self.server
        with self.assertRaisesRegex(job.JobError, "status 17"):
            run.serve(1, self.build("main"), None, last=True)
        [failure] = [record for record in self.records() if record["kind"] == "server_failure"]
        self.assertEqual(failure["exit_status"], 17)
        self.assertEqual(failure["log_lines"], 1)
        self.assertNotIn("private log line", self.output.getvalue())
        self.assertNotIn("log_tail", failure)


# The columns of each table REWRITE_SQL and RESTORED_COVERAGE_SQL read or write, as the migrations
# make them (0072's embeddings, embedder_active, the coverage tables, and 20261130135509's vector
# set catalog with its rows, counts, owed marks and moves), less the columns no statement names, so
# the test needs no migration run and no pgvector. A B-tree named as the index function names a
# set's own indexes (vectorsets.IndexStatements, embedding_set_rows_<id>_<name>) stands for each of
# them, and the issue text functions stand for the migrations' (0140, 20261130135509) with a text
# that names the version, so a count read at the wrong version finds no current issue.
CURRENT_SET_SCHEMA = """
create table issues (key text primary key, title text);
create function issue_embedding_spec(key text) returns text language sql as $$ select '' $$;
create function issue_embedding_text(title text, spec text) returns text language sql as $$ select title $$;
create function embedding_issue_text(version smallint, key text, title text, spec text) returns text
  language sql as $$ select case version when 1 then title else key || ': ' || title end $$;
create table embeddings (kind text, id text, model text, embedding real[], text_snapshot text, content_hash text,
  embedded_hash text, primary key (kind, id));
create table embedder_active (identity text);
create table search_coverage_counts (kind text);
create table search_coverage_deltas (kind text);
create table search_coverage_issues (key text);
create table search_coverage_filled (filled boolean);
create table embedding_sets (
  id integer generated by default as identity primary key,
  store text not null check (store in ('embeddings', 'embedding_set_rows')),
  identity text, text_version smallint not null, dimension integer not null, dropped_at timestamptz);
create unique index embedding_sets_live on embedding_sets (identity, text_version)
  where store = 'embedding_set_rows' and dropped_at is null;
create table embedding_set_rows (set_id integer, kind text, id text, embedding real[], text_snapshot text,
  content_hash text, embedded_hash text, primary key (kind, id, set_id));
create table embedding_set_counts (set_id integer, kind text, items bigint);
create table embedding_set_count_deltas (set_id integer, kind text, items bigint);
create table embedding_windows_owed (set_id integer, kind text, owner_key text);
create table embedding_set_moves (from_set_id integer, to_set_id integer, moved_at timestamptz,
  primary key (from_set_id, to_set_id));
"""
# A restored night after search moved from the embeddings store's set (1) to set 2 and then to
# set 3, with set 2 not yet dropped and a next set (31), whose index names start as set 3's do.
CURRENT_SET_NIGHT = """
insert into embedder_active values ('azure:prod.example/embed-v-4-0');
insert into embedding_sets (id, store, identity, text_version, dimension, dropped_at) values
  (1, 'embeddings', null, 1, 1536, '2026-11-02'),
  (2, 'embedding_set_rows', 'azure:prod.example/embed-next', 2, 1024, null),
  (3, 'embedding_set_rows', 'azure:prod.example/embed-later', 2, 1536, null),
  (31, 'embedding_set_rows', 'azure:prod.example/embed-probe', 2, 1024, null);
insert into embedding_set_moves values (1, 2, '2026-11-01'), (2, 3, '2026-11-03');
insert into embedding_set_rows select s.id, k.kind, k.id from (values (2), (3), (31)) s(id)
  cross join (values ('issue', 'ACME-1'), ('comment_block', 'c1#0')) k(kind, id);
insert into embedding_set_counts select id, 'issue', 1 from (values (2), (3), (31)) s(id);
insert into embedding_set_count_deltas select id, 'issue', 1 from (values (3), (31)) s(id);
insert into embedding_windows_owed select id, 'comment_block', 'c1' from (values (3), (31)) s(id);
create index embedding_set_rows_2_cosine on embedding_set_rows (id) where set_id = 2;
create index embedding_set_rows_3_cosine on embedding_set_rows (id) where set_id = 3;
create index embedding_set_rows_3_kind_project on embedding_set_rows (kind) where set_id = 3;
create index embedding_set_rows_31_cosine on embedding_set_rows (id) where set_id = 31;
"""


class CurrentSetStatementsTest(unittest.TestCase):
    def test_the_rewrite_runs_corpus_copys_current_set_statements_in_its_transaction(self):
        statements = (HERE.parents[1] / "packages/envoy/scripts/corpus-copy-current-set.sql").read_text(encoding="utf-8")
        sql = job.REWRITE_SQL
        self.assertEqual(sql.count(statements), 1)
        self.assertLess(sql.index("UPDATE public.embedder_active"), sql.index(statements))
        self.assertLess(sql.index(statements), sql.index("SELECT definition FROM copy_hnsw"))
        self.assertLess(sql.index(statements), sql.index("COMMIT;"))


class CurrentSetOnPostgresTest(unittest.TestCase):
    """REWRITE_SQL, run by the real psql as the Job runs it, on a restored night's catalog.

    The server is SEARCH_MEASURE_TEST_PG_DSN, else LEGION_TEST_PG_DSN, and the test skips when
    neither is set, as in CI, as stream_test's copy into Postgres does. It writes a database of its
    own, named afresh for each test, and drops it after. The Job's psql is its cluster's
    superuser, and a test server's role need not be one, so the statement runs without its
    session_replication_role, which only stops triggers, and the test's schema has none."""

    def setUp(self):
        server = os.environ.get("SEARCH_MEASURE_TEST_PG_DSN") or os.environ.get("LEGION_TEST_PG_DSN")
        if not server:
            self.skipTest("no Postgres server: set SEARCH_MEASURE_TEST_PG_DSN or LEGION_TEST_PG_DSN")
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        replica = "SET LOCAL session_replication_role = replica;\n"
        self.assertEqual(job.REWRITE_SQL.count(replica), 1)
        self.rewrite_file = Path(directory.name, "rewrite.sql")
        self.rewrite_file.write_text(job.REWRITE_SQL.replace(replica, ""), encoding="utf-8")
        database = f"search_measure_current_set_{os.urandom(8).hex()}"
        load_fixture.psql(server, f'create database "{database}"')
        self.addCleanup(load_fixture.psql, server, f'drop database if exists "{database}"')
        self.dsn = load_fixture.replace_database(server, database)
        load_fixture.psql(self.dsn, CURRENT_SET_SCHEMA + CURRENT_SET_NIGHT)

    def rewrite(self, identity, *, forced):
        pg.run(self.dsn, "-X", "-q", "-A", "-t", "--no-password", f"--set=identity={identity}",
               f"--set=forced={'true' if forced else 'false'}", "-f", str(self.rewrite_file), label="rewrite")

    def identities(self):
        return {row["id"]: row["identity"] for row in pg.rows(self.dsn, "select id, identity from embedding_sets")}

    def held(self, table):
        return {row["set_id"]: row["n"] for row in pg.rows(
            self.dsn, f"select set_id, count(*) as n from {table} group by set_id")}

    def set_indexes(self):
        return {row["relname"] for row in pg.rows(
            self.dsn, "select c.relname from pg_index i join pg_class c on c.oid = i.indexrelid "
                      "where i.indrelid = 'embedding_set_rows'::regclass and c.relname ~ '_[0-9]+_'")}

    def embeddings_identity(self):
        rows = pg.rows(self.dsn, "select (select identity from embedder_active) as active, "
                                 "array(select model from embeddings order by id) as models")
        return rows[0]["active"], rows[0]["models"]

    def test_the_identity_names_the_set_of_the_newest_restored_move_and_no_other(self):
        before = self.identities()
        self.rewrite("azure:eval.example/embed-copy", forced=False)
        self.assertEqual(self.identities(), before | {3: "azure:eval.example/embed-copy"})
        self.assertEqual(self.held("embedding_set_rows"), {2: 2, 3: 2, 31: 2})
        self.assertEqual(len(self.set_indexes()), 4)

    def test_a_newest_move_to_a_dropped_set_leaves_the_identity_to_the_embeddings_store(self):
        load_fixture.psql(self.dsn, "update embedding_sets set dropped_at = now() where id = 3; "
                                    "insert into embeddings values ('issue', 'ACME-1', "
                                    "'azure:prod.example/embed-v-4-0', '{0.5}')")
        before = self.identities()
        self.rewrite("azure:eval.example/embed-copy", forced=False)
        self.assertEqual(self.identities(), before)
        self.assertEqual(self.embeddings_identity(), ("azure:eval.example/embed-copy", ["azure:eval.example/embed-copy"]))

    def test_a_copy_with_no_move_leaves_the_identity_to_the_embeddings_store(self):
        load_fixture.psql(self.dsn, "delete from embedding_set_moves")
        before = self.identities()
        self.rewrite("azure:eval.example/embed-copy", forced=False)
        self.assertEqual(self.identities(), before)
        self.assertEqual(self.embeddings_identity(), ("azure:eval.example/embed-copy", []))

    def test_a_forced_whole_embedding_deletes_the_current_set_with_its_rows_and_no_other_set(self):
        before = self.identities()
        self.rewrite("copy-run:forced:2", forced=True)
        self.assertEqual(self.identities(), {key: value for key, value in before.items() if key != 3})
        self.assertEqual(self.held("embedding_set_rows"), {2: 2, 31: 2})
        self.assertEqual(self.held("embedding_set_counts"), {2: 1, 31: 1})
        self.assertEqual(self.held("embedding_set_count_deltas"), {31: 1})
        self.assertEqual(self.held("embedding_windows_owed"), {31: 1})
        self.assertEqual(self.set_indexes(), {"embedding_set_rows_2_cosine", "embedding_set_rows_31_cosine"})
        self.assertEqual(len(pg.rows(self.dsn, "select * from embedding_set_moves")), 2)

    def test_a_copy_migrated_before_the_catalog_takes_the_embeddings_write_alone(self):
        load_fixture.psql(self.dsn, "drop table embedding_sets, embedding_set_rows, embedding_set_counts, "
                                    "embedding_set_count_deltas, embedding_windows_owed, embedding_set_moves; "
                                    "insert into embeddings values ('issue', 'ACME-1', "
                                    "'azure:prod.example/embed-v-4-0', '{0.5}')")
        for forced in (False, True):
            with self.subTest(forced=forced):
                self.rewrite(f"azure:eval.example/embed-copy-{forced}", forced=forced)
                self.assertEqual(self.embeddings_identity()[1], [f"azure:eval.example/embed-copy-{forced}"])

    def test_the_restored_coverage_counts_the_set_of_the_newest_restored_move(self):
        # Set 3, at text version 2, holds ACME-1's issue at that version's text and two windows,
        # one embedded; set 2 holds ACME-2's issue, and the embeddings store ACME-1's at version 1,
        # so a count of any other set gives other numbers.
        load_fixture.psql(self.dsn, """
            insert into issues values ('ACME-1', 'Example'), ('ACME-2', 'Second');
            delete from embedding_set_rows;
            insert into embedding_set_rows (set_id, kind, id, embedding, text_snapshot, content_hash, embedded_hash)
            select set_id, kind, id, embedding, text, hash, case when embedding is null then null else hash end
            from (values (3, 'issue', 'ACME-1', '{0.5}'::real[], 'ACME-1: Example'),
                         (3, 'comment_block', 'c1#0', '{0.5}', 'The gauge drifts.'),
                         (3, 'message_block', 'm1#0', null, 'The brass arrived.'),
                         (3, 'ask_part', 'a1#0', null, '  '),
                         (2, 'issue', 'ACME-2', '{0.5}', 'ACME-2: Second')) v(set_id, kind, id, embedding, text)
            cross join lateral (select encode(sha256(convert_to(v.text, 'UTF8')), 'hex') as hash) h;
            insert into embeddings (kind, id, model, embedding, text_snapshot, content_hash, embedded_hash)
            values ('issue', 'ACME-1', 'azure:prod.example/embed-v-4-0', '{0.5}', 'Example',
                    encode(sha256(convert_to('Example', 'UTF8')), 'hex'), encode(sha256(convert_to('Example', 'UTF8')), 'hex'));
        """)
        coverage_file = self.rewrite_file.with_name("coverage.sql")
        coverage_file.write_text(job.RESTORED_COVERAGE_SQL, encoding="utf-8")

        def coverage():
            return json.loads(pg.run(self.dsn, "-X", "-q", "-A", "-t", "--no-password", "-f", str(coverage_file),
                                     label="restored coverage"))

        self.assertEqual(coverage(), {"vector_set": 3, "items": 4, "current": 2, "not_current": 2})
        embeddings_store = {"vector_set": None, "items": 2, "current": 1, "not_current": 1}
        load_fixture.psql(self.dsn, "update embedding_sets set dropped_at = now() where id = 3")
        self.assertEqual(coverage(), embeddings_store)
        load_fixture.psql(self.dsn, "drop table embedding_sets, embedding_set_moves")
        self.assertEqual(coverage(), embeddings_store)


class ScriptTest(JobFixture):
    def test_a_script_runs_from_its_builds_tree_with_the_jobs_base_environment_and_no_build_row(self):
        run = self.job()
        build = self.build("main")
        path = self.tool / "measure.py"
        path.write_text(
            'import json, os, sys\n'
            'keys = ("DATABASE_URL", "FIXTURE_DATABASE_URL", "DISPATCH_BENCH_DATABASE_URL",'
            ' "DISPATCH_SIGNING_KEY", "COPY_RUN_URL", "COPY_RUN_TOKEN_FILE", "STUB_NAME")\n'
            'print(json.dumps({"cwd": os.getcwd(), "values": {k: os.environ.get(k) for k in keys},'
            ' "args": sys.argv[1:]}))\nraise SystemExit(9)\n', encoding="utf-8")
        run.database = job.local_database(job.PG_PORT, "dispatch_seed")
        url = "http://127.0.0.1:12345"
        script = {"path": path.name, "args": ["{url}", "{database_url}", "{token_file}", "{binary}", "{tree}", "{out}"]}
        with patch.object(run, "command", wraps=run.command) as command:
            run.run_script(script, build, run.work, self.tool, self.server, url)
        # A key run_script sets that SCRIPT_ENV_ROWS lacks would let a script file variable replace it.
        self.assertEqual(command.call_args.kwargs["env"].keys() - job.SCRIPT_ENV_ROWS, set())
        [record] = self.records()
        self.assertEqual(record["exit_status"], 9)
        payload = json.loads(record["output"])
        self.assertEqual(payload, {"cwd": str(self.tool), "args": [
            url, run.database, str(run.token_file), str(self.server), str(self.tool), str(run.work)],
            "values": {"DATABASE_URL": run.database, "FIXTURE_DATABASE_URL": run.database,
                       "DISPATCH_BENCH_DATABASE_URL": run.database,
                       "DISPATCH_SIGNING_KEY": run.signing_key, "COPY_RUN_URL": url,
                       "COPY_RUN_TOKEN_FILE": str(run.token_file), "STUB_NAME": None}})

    def test_a_script_file_size_or_sha256_mismatch_names_the_variable(self):
        run = self.job()
        run.database = job.local_database(job.PG_PORT, "dispatch_seed")
        data = b"test input\n"
        parts = environment_parts(gzip.compress(data), job.file_part_prefix(0))
        env = {part["name"]: part["value"] for part in parts}
        entry = {"index": 0, "size": len(data), "sha256": hashlib.sha256(data).hexdigest()}
        for reason, changed in (("size", {"size": len(data) + 1}), ("sha256", {"sha256": "0" * 64})):
            with self.subTest(reason=reason), patch.dict(os.environ, env), patch.object(run, "command") as command:
                script = {"path": "measure.py", "args": [], "files": {"EXAMPLE_QUERIES": entry | changed}}
                with self.assertRaisesRegex(job.JobError, f"Script file EXAMPLE_QUERIES: {reason} mismatch"):
                    run.run_script(script, self.build("main"), run.work, self.tool, self.server,
                                   "http://127.0.0.1:12345")
                command.assert_not_called()
                self.assertFalse((run.work / "files").exists())

    def test_a_head_script_can_read_main_without_building_it(self):
        for args in ([], ["{main_tree}"]):
            with self.subTest(args=args):
                self.plan.update(main_commit=self.other, set=None)
                build = self.build("head")
                build["scripts"] = [{"path": "read-main.py", "args": args}]
                self.plan["builds"] = [build]
                run = self.job()
                main = run.work / "base"
                path = self.tool / "read-main.py"
                path.write_text(
                    'import sys\nfrom pathlib import Path\n'
                    'print((Path(sys.argv[1]) / "base.txt").read_text() if len(sys.argv) > 1 else "head only")\n',
                    encoding="utf-8")

                def checkout(commit):
                    self.assertEqual(commit, self.other)
                    main.mkdir()
                    (main / "base.txt").write_text("base contents", encoding="utf-8")
                    run.trees[commit] = main

                def build_binary(commit, program, filename=None):
                    self.assertEqual(commit, self.commit, f"Unexpected {program} build")
                    run.binaries[commit, program] = self.server
                    return self.server

                def seed(*_):
                    run.database = job.local_database(job.PG_PORT, "dispatch_seed")

                with (patch.object(run, "checkout", side_effect=checkout),
                      patch.object(run, "build", side_effect=build_binary),
                      patch.object(run, "seed", side_effect=seed),
                      patch.object(run, "psql", side_effect=self.settle_psql(run))):
                    run.run()
                self.assertEqual(main.exists(), bool(args))

        scripts = [r for r in self.records() if r["kind"] == "script"]
        self.assertEqual([(r["exit_status"], r["output"]) for r in scripts],
                         [(0, "head only\n"), (0, "base contents\n")])

    def test_a_script_the_run_stops_still_frames_its_output_with_no_exit_status(self):
        # cp-gateway-token run B: the token writer ends the run while the reading script runs,
        # and the script's reads up to that end are the check's evidence.
        run = self.job()
        build = self.build("main")
        path = self.tool / "reads.py"
        path.write_text('import time\nprint("read 1", flush=True)\ntime.sleep(60)\n', encoding="utf-8")
        run.database = job.local_database(job.PG_PORT, "dispatch_seed")
        run.gateway = type("Stopped", (), {"failure": None, "close": lambda self: None})()
        log = run.work / "script.log"

        def stop_once_read():
            if log.exists() and "read 1" in log.read_text(encoding="utf-8"):
                run.gateway.failure = "token has less than 60 s left"

        original = run.check
        with patch.object(run, "check", side_effect=lambda: (stop_once_read(), original())):
            with self.assertRaisesRegex(job.JobError, "less than 60 s left"):
                run.run_script({"path": path.name, "args": []}, build, run.work, self.tool, self.server,
                               "http://127.0.0.1:12345")
        [record] = self.records()
        self.assertIsNone(record["exit_status"])
        self.assertEqual(record["output"], "read 1\n")


class RestoreTest(JobFixture):
    def test_export_restore_uses_the_tools_script_and_mains_migrations(self):
        self.plan["source"] = {"kind": "export", "night": "2026-01-02"}
        self.plan["main_commit"] = self.other
        run = self.job()
        main = self.scratch / "main"
        run.trees[self.other] = main
        script = self.tool / "packages/envoy/scripts/corpus-copy.sh"
        script.parent.mkdir(parents=True)
        script.write_text(
            'while (($#)); do\n'
            '  case "$1" in\n'
            '    --report) report="$2";;\n'
            '    --migrations-dir) migrations="$2";;\n'
            '    --account) account="$2";;\n'
            '    --night) night="$2";;\n'
            '    --rewrite-identity) identity="$2";;\n'
            '    --port) port="$2";;\n'
            '  esac\n'
            '  shift 2\n'
            'done\n'
            'printf \'{"kind":"test_arguments","migrations":"%s","account":"%s","night":"%s","identity":"%s"}\\n\''
            ' "$migrations" "$account" "$night" "$identity" > "$report"\n'
            'printf "DATABASE_URL=postgresql://postgres@127.0.0.1:%s/dispatch_corpus?sslmode=disable\\n" "$port"\n',
            encoding="utf-8")
        with patch.object(job, "job_elapsed", return_value=825):
            run.restore("gs://example-bucket/dump", self.tool / "dispatch-migrate", "azure:example.invalid/embed")
        self.assertEqual(run.database, job.local_database(job.PG_PORT, "dispatch_corpus"))
        records = self.records()
        [report] = [r["report"] for r in records if r["kind"] == "restore"]
        self.assertEqual(report, {"kind": "test_arguments",
                                  "migrations": str(main / "packages/envoy/internal/dispatch/store/migrations"),
                                  "account": self.profile["google_account"], "night": "2026-01-02",
                                  "identity": "azure:example.invalid/embed"})
        self.assertIn({"kind": "copy_ready", "seconds": 825}, records)

    def test_restore_names_missing_migration_versions_without_framing_stderr(self):
        self.plan["source"] = {"kind": "export"}
        run = self.job()
        script = self.tool / "packages/envoy/scripts/corpus-copy.sh"
        script.parent.mkdir(parents=True)
        message = "schema_migrations.sql.gz: versions 23 and 35 are missing"
        report = {"kind": "refused", "message": message}
        script.write_text(
            'while [[ $1 != --report ]]; do shift; done\n'
            f"printf '%s\\n' '{json.dumps(report)}' > \"$2\"\n"
            "echo 'private restore detail' >&2\nexit 1\n", encoding="utf-8")
        with self.assertRaisesRegex(job.JobError, "versions 23 and 35 are missing"):
            run.restore("gs://example-bucket/dump", self.tool / "dispatch-migrate", None)
        records = self.records()
        self.assertIn({"kind": "restore", "report": report}, records)
        self.assertNotIn("copy_ready", {r["kind"] for r in records})
        self.assertNotIn("private restore detail", json.dumps(records))


class RoundTripRewriteTest(JobFixture):
    def test_a_round_trip_restores_for_the_first_unmarked_production_model(self):
        self.plan["source"]["round_trip"] = {}
        self.plan["set"] = None
        marked = self.build("marked", production=True, mark=True)
        first, later = self.build("first", production=True), self.build("later", production=True)
        self.plan["builds"] = [marked, first, later]
        run = self.job()

        def command(args, **_):
            if args[0] == "bash":
                self.assertEqual(args[args.index("--rewrite-identity") + 1], first["identity"])
                expected = job.local_database(job.PG_PORT + 1, "dispatch_corpus")
                return 0, f"DATABASE_URL={expected}\n"
            self.assertEqual(Path(args[0]).name, "pg_dump")
            return 0, ""

        with (patch.object(run, "build"), patch.object(run, "seed"),
              patch.object(run, "psql", return_value=""), patch.object(run, "serve"),
              patch.object(run, "command", side_effect=command)):
            run.database = job.local_database(job.PG_PORT, "dispatch_seed")
            run.run()
        self.assertEqual(run.database, job.local_database(job.PG_PORT + 1, "dispatch_corpus"))


class BuildTest(JobFixture):
    def test_only_the_dispatch_server_is_stamped_with_the_commit_it_serves(self):
        run = self.job()
        run.trees[self.commit] = self.tool
        builds = []

        def command(args, **_):
            builds.append(args)
            return 0, ""

        with patch.object(run, "command", side_effect=command), run.stage("builds"):
            run.build(self.commit, "dispatch", "envoy-dispatch")
            run.build(self.commit, "dispatch-migrate")
        self.assertEqual(builds[0][:4], ["go", "build", "-ldflags", f"-X main.buildCommit={self.commit}"])
        self.assertEqual(builds[0][-1], "./cmd/dispatch")
        self.assertEqual(builds[1][:3], ["go", "build", "-o"])
        self.assertNotIn("-ldflags", builds[1])


class RoundTripTest(unittest.TestCase):
    def test_only_the_named_version_inside_copy_is_removed(self):
        with tempfile.TemporaryDirectory() as directory:
            dump = Path(directory, "schema_migrations.sql.gz")
            source = b"-- version 23\nCOPY public.schema_migrations (version) FROM stdin;\n7\n23\n42\n\\.\n"
            dump.write_bytes(gzip.compress(source))
            job.omit_dump_version(dump, 23)
            self.assertEqual(gzip.decompress(dump.read_bytes()), source.replace(b"\n23\n", b"\n"))
            with self.assertRaisesRegex(job.JobError, "version 23, found 0"):
                job.omit_dump_version(dump, 23)

    def test_the_round_trip_and_seed_commit_are_refused_on_an_export(self):
        profile = load_profile(HERE / "testdata/copy_run_profile.example.json")
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory, "run.json")
            for key, value in (("round_trip", {"omit_version": 23}), ("seed_commit", "main")):
                path.write_text(json.dumps({"source": {"kind": "export", key: value},
                                            "rates_issue": "ACME-1", "record_issue": "ACME-2"}), encoding="utf-8")
                with self.subTest(key=key), self.assertRaisesRegex(Refused, f"source.{key}"):
                    load_spec(path, profile)


if __name__ == "__main__":
    unittest.main()
