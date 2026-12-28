"""Exercise the copy Job harness without a pod or a live metadata server."""

import base64
import gzip
import hashlib
import http.server
import io
import json
import os
import re
import shutil
import socket
import subprocess
import sys
import tarfile
import tempfile
import threading
import unittest
from concurrent.futures import ThreadPoolExecutor
from contextlib import redirect_stderr, redirect_stdout
from http.server import HTTPServer
from pathlib import Path
from unittest.mock import Mock, patch

import copy_run_job as job
from copy_frames import MAX_LINE_BYTES, FrameWriter, read_frames
from copy_run import Refused, bucket_report, encode_run_plan, environment_parts, load_spec
from copy_run_test import example_profile
from quality_dispatch import read_seeded_items
from quality_gate import GATE_RECORD
from quality_gate_test import CHANGE
from quality_judge_test import OTHER_MODEL, PROMPT
from quality_run import MODES, SavedRun, read_saved_run, write_saved_run
from quality_run_test import SearchHandler, write_rows
from quality_score_test import FixtureReads, answer
from quality_set import REFERENCE_SET_ISSUE
from quality_set_test import DOC, ISSUE, ITEM, agent, context, data, header, held_out, person, sourced
from score_set import main as score_main

HERE = Path(__file__).resolve().parent
CORPUS_COPY = HERE.parents[1] / "packages/envoy/scripts/testdata/corpus-copy"


class BootstrapTest(unittest.TestCase):
    @unittest.skipUnless(all(shutil.which(name) for name in ("bash", "gzip", "sha256sum")),
                         "bash, gzip and sha256sum are required")
    def test_the_bash_error_frame_and_end_are_readable(self):
        with tempfile.TemporaryDirectory() as directory:
            log = Path(directory, "bootstrap.log")
            log.write_text("".join(f"git line {n} " + "x" * 300 + "\n" for n in range(1, 31)), encoding="utf-8")
            result = subprocess.run(
                ["bash", "-c", 'source "$1"; bootstrap_log=$2; set -euo pipefail; bootstrap_error image 17',
                 "copy-run-test", str(HERE / "copy_run_entry.sh"), str(log)],
                capture_output=True, text=True, check=True, timeout=10)
        self.assertEqual(result.stderr, "")
        self.assertTrue(all(len(line.encode()) <= MAX_LINE_BYTES for line in result.stdout.splitlines()))
        [record] = read_frames(result.stdout.splitlines())
        tail = base64.b64decode(record.pop("log_tail_b64")).decode().splitlines()
        self.assertEqual(record, {"kind": "error", "message": "Bootstrap failed", "step": "image",
                                  "exit_status": 17})

        self.assertEqual([line.split()[2] for line in tail], [str(n) for n in range(11, 31)])
        self.assertEqual({len(line) for line in tail}, {200})


class ProbeTest(unittest.TestCase):
    def setUp(self):
        self.output = io.StringIO()
        self.result = None
        self.versions = {"kind": "versions", "packages": {"postgresql-18": "18.1"}, "pg_textsearch": "1.3.1"}

    def run_spec(self, spec_name="probe.json"):
        profile = example_profile()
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
    @patch.object(job, "HTTPSConnection")
    @patch.object(job, "HTTPConnection")
    def test_inventory_keeps_both_pages_and_flags_the_unlisted_dump(self, metadata, storage):
        profile = example_profile()
        pages = json.loads((CORPUS_COPY / "gcs-list.json").read_text())
        info = metadata.return_value.getresponse.return_value.__enter__.return_value
        info.status = 200
        token = json.dumps({"access_token": "fixture"}).encode()
        info.read.side_effect = [profile["google_account"].encode(), token, token]
        listing = storage.return_value.getresponse.return_value.__enter__.return_value
        listing.status = 200
        listing.read.side_effect = [json.dumps(page).encode() for page in pages]

        objects = job.bucket_objects(profile)
        self.assertIn("pageToken=second%2B%3Dpage", storage.return_value.request.call_args.args[1])
        self.assertCountEqual(
            [item["name"] for item in objects],
            ["dump/2026-01-02/issues.sql.gz", "dump/2026-01-01/embedding_sets.sql.gz",
             *(f"dump/2026-01-01/{path.name}" for path in (CORPUS_COPY / "pgdump").glob("*.sql.gz"))])
        keyword = {"name": "dump/2026-01-01/search_items.sql.gz", "generation": "2",
                   "timeCreated": "2026-01-01T02:00:00Z"}
        marker = keyword | {"name": "dump/2026-01-01/search_items_fill.sql.gz"}
        progress = keyword | {"name": "dump/2026-01-01/embeddings_project_key_backfill.sql.gz"}
        report = bucket_report([
            {"kind": "bucket_objects", "phase": "start", "objects": [marker, progress]},
            {"kind": "bucket_objects", "phase": "end", "objects": [*objects, keyword, marker, progress]},
        ], "dump/")
        self.assertEqual([item["name"] for item in report["unexpected"]],
                         ["dump/2026-01-01/embedding_sets.sql.gz"])

    def test_new_progress_files_are_unexpected_even_inside_the_export_window(self):
        def entry(table, generation):
            return {"name": f"dump/2026-01-02/{table}.sql.gz", "generation": generation,
                    "timeCreated": "2026-01-02T02:10:00Z"}

        progress = entry("embeddings_project_key_backfill", "2")
        replaced = entry("search_items_fill", "3")
        report = bucket_report([
            {"kind": "bucket_objects", "phase": "start", "objects": [entry("search_items_fill", "1")]},
            {"kind": "bucket_objects", "phase": "end", "objects": [entry("search_items", "2"), progress, replaced]},
        ], "dump/")
        self.assertEqual(report["unexpected"], [progress, replaced])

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




STUB_SERVER = """
import json
import os
import signal
import socket
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
import sys
from urllib.parse import urlsplit

name = os.environ["STUB_NAME"]
events = Path(os.environ["STUB_EVENTS"])

def note(event):
    with events.open("a") as stream:
        stream.write(f"{name}:{event}\\n")

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        status = 200
        path = urlsplit(self.path).path
        assert os.environ["DISPATCH_SERVER_URL"].endswith(":" + os.environ["DISPATCH_PORT"])
        bearer = None if path == "/healthz" else "Bearer " + os.environ["DISPATCH_AGENT_TOKEN"]
        assert self.headers["Authorization"] == bearer
        if path == "/healthz":
            note("healthz")
            if "STUB_HEALTH_STDERR" in os.environ:
                print(os.environ["STUB_HEALTH_STDERR"], file=sys.stderr, flush=True)
            status = int(os.environ.get("STUB_HEALTH_STATUS", "200"))
            reply = {"commit": json.loads(os.environ["STUB_HEALTH_COMMIT"]),
                     "schema_version": 27 if status == 200 else None,
                     "detail": "private health detail"}
        elif path.endswith("/coverage"):
            note("coverage")
            reply = {"identity": os.environ["STUB_IDENTITY"],
                     "total": {"items": 2, "current": 2, "lacking": 0, "failed": 0}}
        elif path.endswith("/results"):
            note("keywords" if "keywords_only=true" in self.path else "full")
            score = json.loads(os.environ.get("STUB_SEARCH_SCORE", "1.0"))
            block_id = os.environ.get("STUB_SEARCH_BLOCK_ID")
            reply = {"took_ms": 7, "degraded": "meaning_timeout",
                     "results": [{"id": "ACME-1", "kind": "issue", "owner": {"key": "ACME-1"},
                                  "snippet": "private snippet", "rank": score, "block_id": block_id}]}
        elif path.endswith("/comments/pooled"):
            note("pooled")
            reply = {"comment": {"issue_key": "ACME-1", "author": {"kind": "person"},
                                 "body": "Unreturned comment"}}
        else:
            note("item")
            reply = {"status": "todo", "title": "Seeded title"}
        self.send_response(status)
        self.end_headers()
        self.wfile.write(json.dumps(reply).encode())

def stop(*_):
    note("stop")
    raise SystemExit(0)

signal.signal(signal.SIGTERM, stop)
note("boot")
if os.environ.get("STUB_NO_COUNTS_LOG") != "1":
    print("coverage counts recounted", flush=True)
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
        self.write_migrations(self.tool, (
            20261101182501, 20261109120100, 20261117100016, 20261124011834, 20261201082431,
            20261203101734, 20261204124952, 20261205103102, 20261206010102, 20261206095644,
        ))
        self.profile = example_profile()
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

    def write_migrations(self, tree, versions):
        migrations = tree / "packages/envoy/internal/dispatch/store/migrations"
        migrations.mkdir(parents=True, exist_ok=True)
        for existing in migrations.glob("*.up.sql"):
            existing.unlink()
        for version in versions:
            (migrations / f"{version}_migration.up.sql").write_text("", encoding="ascii")

    def build(self, name, commit=None, *, mark=False, production=False):
        identity = f"dev:{name}"
        return {"name": name, "commit": commit or self.commit, "identity": identity, "mark": mark,
                "production_model": production, "sentinel_identity": "copy-run:forced:2" if mark else None,
                "rows": {"STUB_NAME": name, "STUB_IDENTITY": identity, "STUB_EVENTS": str(self.events),
                         "STUB_HEALTH_COMMIT": json.dumps(commit or self.commit),
                         "DISPATCH_DEV_SIGNIN": "1"}, "scripts": []}

    def job(self):
        run = job.CopyJob(self.plan, self.writer, self.scratch, tool_tree=self.tool)
        self.addCleanup(run.close)
        return run

    def records(self):
        self.writer.end()
        return read_frames(self.output.getvalue().splitlines())

class SeedPostgresTest(JobFixture):
    def test_seed_server_disables_textsearch_segment_compression(self):
        run = self.job()
        with patch.object(run, "command", return_value=(0, "")) as command:
            run.seed(self.tool / "seed", self.tool / "migrate")
        [start] = [call.args[0] for call in command.call_args_list
                   if Path(call.args[0][0]).name == "pg_ctl"]
        self.assertIn("pg_textsearch.compress_segments=off", start[start.index("-o") + 1])

    def test_no_textsearch_control_overrides_the_image_preload(self):
        self.plan["test"]["no_textsearch"] = True
        run = self.job()
        with patch.object(run, "command", return_value=(0, "")) as command:
            run.seed(self.tool / "seed", self.tool / "migrate")
        [start] = [call.args[0] for call in command.call_args_list
                   if Path(call.args[0][0]).name == "pg_ctl"]
        self.assertNotIn("shared_preload_libraries", start[start.index("-o") + 1])
        self.assertNotIn("pg_textsearch", start[start.index("-o") + 1])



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

    def row(self, name, *, version=None, digest=None):
        return (f"  - name: {name}\n"
                f"    version: {version or self.version}\n"
                f"    digest: {digest or hashlib.sha256(self.binary).hexdigest()}\n"
                '    primary: ""\n'
                "    # The registry package holds the binary.\n"
                f'    npm_package: "@example/{name}"\n'
                f"    npm_member: {self.member}\n")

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
        self.write_manifest(self.row("bun-linux-x64"), self.row("bun-linux-aarch64"))
        for machine, row in (("x86_64", "bun-linux-x64"), ("aarch64", "bun-linux-aarch64")):
            with self.subTest(machine=machine):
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
        self.write_migrations(other_tree, SeedGuardAndCoverageLoopTest.ALL_CREATORS)
        all_migrations = "\n".join(str(v) for v in SeedGuardAndCoverageLoopTest.ALL_CREATORS)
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

        def psql(sql):
            if "schema_migrations" in sql:
                return all_migrations
            if sql.startswith("DELETE"):
                self.assertIsNone(run.server)
                with self.events.open("a") as stream:
                    stream.write("clear\n")
            return ""

        with (patch.dict(os.environ, {job.SET_PART + "1": packed[10:], job.SET_PART + "0": packed[:10]}),
              patch.object(run, "seed", side_effect=seed), patch.object(run, "psql", side_effect=psql),
              patch.object(run, "build", return_value=self.server) as build_binary):
            run.run()
        self.assertEqual([call.args[:2] for call in build_binary.call_args_list], [
            (self.commit, "dispatch"), (self.other, "dispatch"), (self.commit, "dispatch-migrate"),
            (self.commit, "dispatch-seed"),
        ])
        self.assertEqual(self.events.read_text().splitlines(), [
            "main:boot", "main:coverage", "main:healthz", "main:full", "main:keywords", "main:script",
            "main:coverage", "main:stop", "clear",
            "change:boot", "change:coverage", "change:healthz", "change:full", "change:keywords", "change:script",
            "change:coverage", "change:pooled", "change:item", "change:stop", "clear",
        ])
        records = self.records()
        self.assertEqual([row for row in records if row["kind"] == "healthz"], [
            {"kind": "healthz", "build": build["name"], "commit": build["commit"], "status": 200,
             "answered_commit": build["commit"], "schema_version": 27}
            for build in (main, change)
        ])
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


class SeededExcerptTest(unittest.TestCase):
    excerpts = {
        "introduction": "SYNTHETIC_DOCUMENT_INTRODUCTION",
        "kept": "SYNTHETIC_RETAINED_MATCH",
        "excluded-good": "SYNTHETIC_EXCLUDED_SUPPORT",
        "excluded-bad": "SYNTHETIC_EXCLUDED_CONTRADICTION",
    }

    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        agents = (qid for n in range(100) if held_out(qid := f"A{n:03d}"))
        self.excluded, self.retained = next(agents), next(agents)
        self.rows = [
            sourced(agent(self.excluded, text="old route", pool={ITEM: 3})),
            sourced(agent(self.retained, text="parcel routing", pool={ITEM: 3})),
            sourced(person("P003")),
        ]
        self.gateway_token = self.root / "gateway-token"
        self.gateway_token.write_text("fixture-token\n", encoding="utf-8")

    def write_seed(self, set_path, runs, routes):
        from copy_run import write_seeded_items

        output = io.StringIO()
        writer = FrameWriter(output)
        plan = {"source": {"kind": "seeded"}, "test": {}, "tool_commit": "a" * 40,
                "blind_gate": True, "builds": []}
        worker = job.CopyJob(plan, writer, set_path.parent, tool_tree=self.root)
        self.addCleanup(worker.close)
        with patch.object(job, "ReadOnlyDispatch", return_value=FixtureReads(routes)):
            worker.seeded_items(set_path, runs, "http://127.0.0.1:1")
        writer.end()
        frames = read_frames(output.getvalue().splitlines())
        return write_seeded_items(frames, set_path.parent / "seeded-items.jsonl", seeded=True)

    def document_routes(self):
        path = f"/api/v1/artifacts/{DOC.split(':', 1)[1]}"
        markdown = ("\n\n" + "Unrelated text. " * 150 + "\n\n").join(self.excerpts.values())
        blocks = [{"id": block, "from": markdown.index(text), "to": markdown.index(text) + len(text)}
                  for block, text in self.excerpts.items()]
        return {
            path: {"name": "Parcel handbook", "issue_key": "ACME-1"},
            path + "/text": {"markdown": markdown},
            path + "/blocks": blocks,
            "/api/v1/issues/ACME-1": {"status": "todo", "title": "Parcel label"},
        }

    def gate(self, name, *, excluded_block="excluded-good", retained_block="kept",
             reverse_saved=False, reverse_queries=False):
        root = self.root / name
        root.mkdir()
        set_path = root / "set.jsonl.gz"
        rows = self.rows[::-1] if reverse_queries else self.rows
        set_path.write_bytes(data(*rows, meta=header(3)))
        commit = "b" * 40
        args = ["gate", "--issue", CHANGE, "--commit", commit, "--set-issue", ISSUE,
                "--aim", "short", "--model-under-test", "none", "--judge-workers", "1",
                "--gateway-url", "http://127.0.0.1:1", "--gateway-token-file", str(self.gateway_token),
                "--cache", str(root / "gate-cache")]
        runs = []
        for side, side_commit in (("main", "a" * 40), ("change", commit)):
            for mode, suffix in zip(MODES, ("full", "keywords"), strict=True):
                lines = []
                for row in (self.rows[::-1] if reverse_saved else self.rows):
                    qid = row["id"]
                    block = {self.excluded: excluded_block, self.retained: retained_block}.get(qid)
                    if side == "change" and block is not None:
                        line = answer(qid, DOC, ITEM)
                        line["results"][0]["block_sha256"] = hashlib.sha256(block.encode()).hexdigest()
                    else:
                        line = answer(qid, ITEM)
                    lines.append(line)
                path = root / f"{side}-{mode}.jsonl.gz"
                write_saved_run(path, {"label": f"{side}-{mode}", "mode": mode,
                                      "set_version": 3, "commit": side_commit}, lines)
                runs.append(read_saved_run(path, blind_gate=True))
                args.extend((f"--{side}-{suffix}", str(path)))
        args.extend(("--items", str(self.write_seed(set_path, runs, self.document_routes()))))

        index = f"/api/v1/issues/{ISSUE}/artifacts"
        prior = f"/api/v1/issues/{REFERENCE_SET_ISSUE}/artifacts"
        ruling = "/api/v1/issues/INFRA-8556/artifacts"
        client = FixtureReads({
            f"/api/v1/issues/{REFERENCE_SET_ISSUE}": {"children": []},
            f"/api/v1/issues/{CHANGE}": {"key": CHANGE},
            f"/api/v1/issues/{CHANGE}/artifacts": [],
            index: [
                {"kind": "file", "slug": "set-v3-jsonl-gz", "versions": [{"number": 1}]},
                {"kind": "file", "slug": "judge2-sample-v3-jsonl", "versions": [{"number": 1}]},
                {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"},
            ],
            f"{index}/set-v3-jsonl-gz/versions/1": set_path.read_bytes(),
            f"{index}/judge2-sample-v3-jsonl/versions/1": (json.dumps(
                {"pair": f"{self.retained}|{ITEM}", "model": OTHER_MODEL, "score": 3}) + "\n").encode(),
            "/api/v1/artifacts/parcel-rubric/text": {"markdown": PROMPT},
            prior: [{"kind": "file", "slug": "set-v2-jsonl-gz", "versions": [{"number": 1}]}],
            f"{prior}/set-v2-jsonl-gz/versions/1": data(
                agent(self.excluded, text="prior manifest", context=context()),
                *(agent(f"PRIOR{n:03d}", text=f"archived manifest {n}", context=context()) for n in range(299)),
                meta=header(2)),
            ruling: [{"kind": "file", "name": "ruling-search-cases.json", "slug": "ruling-search-cases-json",
                      "versions": [{"number": 1}]}],
            f"{ruling}/ruling-search-cases-json/versions/1": json.dumps({"cases": [
                {"id": "S1", "queries": [{"q": f"Unrelated ruling query {n}"} for n in range(104)]}
            ]}).encode(),
        })
        uploads, prompts = {}, []

        def upload(issue, artifact, path, **_):
            uploads[issue, artifact] = Path(path).read_bytes()

        def judge(_judge, prompt, _url, _token):
            prompts.append(prompt)
            [block] = [block for block, marker in self.excerpts.items() if marker in prompt]
            return {"grade": 0 if block == "excluded-bad" else 3}, 1

        out, err = io.StringIO(), io.StringIO()
        with (patch("score_set.ReadOnlyDispatch", return_value=client),
              patch("score_set.write_artifact", side_effect=upload),
              patch("quality_gate.write_artifact", side_effect=upload),
              patch("quality_judge.write_artifact", side_effect=upload),
              patch("quality_judge._gateway_grade", side_effect=judge),
              redirect_stdout(out), redirect_stderr(err)):
            status = score_main(args)
        self.assertEqual(err.getvalue(), "")
        self.assertIn((CHANGE, GATE_RECORD), uploads, out.getvalue())
        [judgment] = [json.loads(line) for (issue, artifact), payload in uploads.items()
                      if issue == ISSUE and artifact.startswith("judgments-") for line in payload.splitlines()]
        self.assertEqual((judgment["query"], judgment["item"]), (self.retained, DOC))
        return status, uploads[CHANGE, GATE_RECORD], judgment, prompts

    def test_v3_gate_seeded_scores_ignore_excluded_block_and_input_order(self):
        status, expected, judgment, prompts = self.gate("control")
        self.assertEqual(len(prompts), 1)
        self.assertIn(self.excerpts["kept"], prompts[0])
        record = json.loads(expected)
        self.assertEqual((status, record["verdict"], judgment["grade"]), (0, "pass", 3))
        leave_out = record["numbers"]["leave_out"]
        self.assertEqual((leave_out["left_out"], leave_out["scored"]["by_part"]), (1, {"a": 1, "b": 1}))
        for name, order in (
            ("excluded-block-only", {}),
            ("reverse-saved-rows", {"reverse_saved": True}),
            ("reverse-set-queries", {"reverse_queries": True}),
            ("reverse-both", {"reverse_saved": True, "reverse_queries": True}),
        ):
            with self.subTest(name=name):
                status, artifact, judgment, prompts = self.gate(name, excluded_block="excluded-bad", **order)
                self.assertEqual(artifact, expected)
                self.assertEqual((status, judgment["grade"]), (0, 3))
                self.assertEqual(len(prompts), 1)
                self.assertIn(self.excerpts["kept"], prompts[0])

        status, artifact, judgment, _ = self.gate("retained-block-only", retained_block="excluded-bad")
        self.assertEqual((status, json.loads(artifact)["verdict"], judgment["grade"]), (1, "fail", 0))

    def test_v3_gate_seeded_missing_exact_block_is_unjudged(self):
        status, artifact, judgment, prompts = self.gate(
            "missing-block", retained_block="missing-block", reverse_saved=True)
        record = json.loads(artifact)
        self.assertEqual((status, record["verdict"]), (1, "fail"))
        self.assertEqual((judgment["grade"], judgment["unjudged"]), (None, "item unavailable"))
        stats = record["numbers"]["judge_stats"]
        self.assertEqual((stats["calls"], stats["unjudged"], prompts), (0, 1, []))

    def test_seeded_issue_comment_message_and_ask_text_and_owner_round_trip(self):
        from quality_dispatch import ItemReads

        comment = "00000000-0000-4000-8000-000000000001"
        message = "00000000-0000-4000-8000-000000000002"
        ask = "00000000-0000-4000-8000-000000000003"
        keys = (ITEM, f"comment:{comment}", f"message:{message}", f"ask:{ask}")
        body = {"issue_key": "ACME-1", "author": {"kind": "person"}}
        routes = {
            "/api/v1/issues/ACME-1": {"status": "todo", "title": "Seeded issue title"},
            f"/api/v1/comments/{comment}": {"comment": body | {"body": "Seeded comment body"}},
            f"/api/v1/messages/{message}": {"message": None, "replies": [
                body | {"id": message, "body": "Seeded message reply"}]},
            f"/api/v1/asks/{ask}": {"ask": body | {"state": "answered", "question": "Seeded ask question",
                                                 "answer": {"text": "Seeded ask answer"}}},
        }
        set_path = self.root / "set.jsonl.gz"
        set_path.write_bytes(data(*self.rows, meta=header(3)))
        row = answer(self.retained, *keys)
        items = self.write_seed(set_path, [SavedRun({"mode": "full", "set_version": 3}, [row])], routes)
        reader = ItemReads(FixtureReads({}), self.root / "unavailable", read_seeded_items(items))
        expected = ("Seeded issue title", "Seeded comment body", "Seeded message reply", "Seeded ask answer")
        for key, hit, marker in zip(keys, row["results"], expected, strict=True):
            with self.subTest(item=key):
                self.assertEqual(reader.owner(key), "ACME-1")
                self.assertIn(marker, reader.ranked_text(key, hit))


class GuardedWorkerTest(JobFixture):
    def invoke(self, build, *, status, extra_builds=()):
        self.plan["blind_gate"] = True
        self.plan["run_id"] = "1" * 32
        self.plan["set"]["version"] = 3
        self.plan["builds"] = [build, *extra_builds]
        build["rows"].update(STUB_HEALTH_STATUS=str(status), STUB_HEALTH_STDERR=build["name"])
        set_path = self.scratch / "queries.jsonl.gz"
        write_rows(set_path, {"meta": {"version": 3}},
                   {"id": "q1", "text": "synthetic query", "filters": {}, "pool": []})
        packed = base64.b64encode(set_path.read_bytes()).decode("ascii")

        def build_binary(run, commit, program, _filename=None):
            run.trees[commit] = self.tool
            run.binaries[commit, program] = self.server
            return self.server

        def seed(run, _seed, _migrate):
            run.database = job.local_database(job.PG_PORT, "dispatch_seed")

        all_migrations = "\n".join(str(v) for v in SeedGuardAndCoverageLoopTest.ALL_CREATORS)
        stderr = io.StringIO()
        with (patch.dict(os.environ, {job.SET_PART + "0": packed}),
              patch.object(job.CopyJob, "build", build_binary),
              patch.object(job.CopyJob, "seed", seed),
              patch.object(job.CopyJob, "prepare_scripts", return_value=None),
              patch.object(job.CopyJob, "psql",
                           side_effect=lambda sql, **_: all_migrations if "schema_migrations" in sql else ""),
              patch.object(job, "installed_versions", return_value={"kind": "versions"}),
              redirect_stderr(stderr)):
            exit_status = job.main([encode_run_plan(self.plan)], out=self.output, scratch=self.scratch)
        records = read_frames(self.output.getvalue().splitlines())
        workdirs = list(self.scratch.glob("copy-run-*"))
        self.assertEqual(len(workdirs), 1, records)
        [work] = workdirs
        logs = list(work.rglob("*.log"))
        for log in logs:
            with self.subTest(log=str(log.relative_to(work))):
                self.assertNotIn(build["name"].encode(), log.read_bytes())
        with self.subTest(surface="worker stderr"):
            self.assertNotIn(build["name"], stderr.getvalue())
        with self.subTest(surface="decoded frames"):
            self.assertNotIn(build["name"], json.dumps(records))
        return exit_status, records, logs

    def assert_server_event(self, build, event):
        self.assertTrue(self.events.exists(), "the worker did not boot the loopback server")
        self.assertIn(f"{build['name']}:{event}", self.events.read_text().splitlines())

    def test_direct_v3_worker_uses_plan_order_and_carries_ranked_answers(self):
        build = self.build("syntheticCallerBuildName")
        script = self.tool / "test-guarded-worker.sh"
        script.write_text(f"echo {build['name']}; echo {build['name']} >&2\n", encoding="ascii")
        build["scripts"] = [{"path": script.name, "args": []}]

        status, records, logs = self.invoke(build, status=200)

        self.assertEqual(status, 0)
        self.assertTrue({"full.stderr.log", "keywords_only.stderr.log"} <= {log.name for log in logs})
        self.assertEqual([row for row in records if row["kind"] == "healthz"], [
            {"kind": "healthz", "build": "build 1", "commit": self.commit, "status": 200,
             "answered_commit": self.commit, "schema_version": 27},
        ])
        self.assert_server_event(build, "healthz")
        saved = [row for row in records if row["kind"] == "saved_run"]
        self.assertEqual([(row["build"], row["mode"]) for row in saved],
                         [("build 1", "full"), ("build 1", "keywords_only")])
        for row in saved:
            header, answer = row["lines"]
            self.assertEqual(header["saved_run"]["commit"], self.commit)
            self.assertEqual(header["saved_run"]["mode"], row["mode"])
            self.assertEqual(header["saved_run"]["label"], f"build-1-{row['mode']}")
            self.assertNotIn("settings", header["saved_run"])
            self.assertEqual(answer["id"], "q1")
            self.assertEqual(answer["requests"][0]["status"], 200)
            self.assertEqual(answer["requests"][0]["took_ms"], 7)
            self.assertEqual(answer["requests"][0]["degraded"], "meaning_timeout")
            self.assertEqual(answer["results"], [
                {"id": "ACME-1", "kind": "issue", "owner": "ACME-1", "rank": 1,
                 "score": 1.0, "block_id": None},
            ])
        [script_row] = [row for row in records if row["kind"] == "script"]
        self.assertEqual((script_row["build"], script_row["exit_status"], script_row["log_lines"]),
                         ("build 1", 0, 2))
        self.assertNotIn("output", script_row)

    def test_direct_v3_worker_uses_original_slot_in_healthz_failure_stream(self):
        build = self.build("syntheticCallerBuildName")
        build["slot"] = 2
        other = self.build("unused", self.other) | {"slot": 1}
        build["rows"]["STUB_HEALTH_COMMIT"] = json.dumps(self.other)

        status, records, _ = self.invoke(build, status=503, extra_builds=(other,))

        self.assertEqual(status, 1)
        self.assertEqual([row for row in records if row["kind"] == "healthz"], [
            {"kind": "healthz", "build": "build 2", "commit": self.commit, "status": 503,
             "answered_commit": self.other, "schema_version": None},
        ])
        self.assert_server_event(build, "healthz")
        timing, resources = [row for row in records if row.get("step") == "healthz"
                             and row["kind"] in ("timing", "resources")]
        self.assertEqual((timing["build"], timing["status"]), ("build 2", "failed"))
        self.assertGreaterEqual(timing["seconds"], 0)
        self.assertEqual(resources["build"], "build 2")
        self.assertGreater(resources["df"]["total_kib"], 0)
        [failure] = [row for row in records if row["kind"] == "server_failure"]
        self.assertEqual((failure["build"], failure["step"], failure["log_lines"]), ("build 2", "healthz", 2))
        self.assertEqual((records[-1]["build"], records[-1]["step"]), ("build 2", "healthz"))
        self.assertIn("HTTP 503", records[-1]["message"])
        self.assertNotIn("saved_run", [row["kind"] for row in records])

    def test_direct_v3_worker_refuses_unstructured_ranked_answer_fields(self):
        build = self.build("syntheticCallerBuildName")
        payload = "syntheticOpaqueScore"
        build["rows"]["STUB_SEARCH_SCORE"] = json.dumps(payload)

        status, records, _ = self.invoke(build, status=200)

        self.assert_server_event(build, "full")
        self.assertEqual(status, 1)
        self.assertNotIn(payload, json.dumps(records))
        self.assertNotIn("saved_run", [row["kind"] for row in records])
        self.assertEqual((records[-1]["build"], records[-1]["step"]), ("build 1", "search"))


    def test_direct_v3_worker_frames_only_a_digest_of_an_author_controlled_block_reference(self):
        build = self.build("syntheticCallerBuildName")
        wording = "synthetic query"
        build["rows"]["STUB_SEARCH_BLOCK_ID"] = wording

        status, records, _ = self.invoke(build, status=200)

        self.assert_server_event(build, "full")
        self.assertEqual(status, 0, records)
        self.assertNotIn(wording, json.dumps(records))
        saved = [row for row in records if row["kind"] == "saved_run"]
        self.assertEqual({row["mode"] for row in saved}, {"full", "keywords_only"})
        for row in saved:
            hit = row["lines"][1]["results"][0]
            self.assertIsNone(hit["block_id"])
            self.assertEqual(hit["block_sha256"], hashlib.sha256(wording.encode()).hexdigest())


    def test_direct_v3_worker_does_not_echo_a_raw_job_error(self):
        build = self.build("syntheticCallerBuildName")
        script = self.tool / "test-guarded-worker.sh"
        script.write_text("exit 0\n", encoding="ascii")
        variable = "SYNTHETICWORKERINPUT"
        build["scripts"] = [{"path": script.name, "args": [],
                             "files": {variable: {"index": 42, "size": 11, "sha256": "0" * 64}}}]

        status, records, _ = self.invoke(build, status=200)

        self.assertEqual(status, 1)
        self.assertNotIn(variable, json.dumps(records))
        self.assertEqual(records[-1], {"kind": "error", "step": "script", "build": "build 1",
                                       "message": "worker operation failed"})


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

    def test_v3_comparison_worker_hides_a_held_out_id_after_a_real_http_403(self):
        server = self.enterContext(HTTPServer(("127.0.0.1", 0), SearchHandler))
        server.requests = []
        server.answers = [(403, {"error": "denied"})] * 2
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        self.plan["blind_gate"] = True
        self.plan["set"]["version"] = 3
        build = self.build("main")
        set_path = self.scratch / "set.jsonl.gz"
        write_rows(set_path, {"meta": {"version": 3}}, {"id": "q1", "text": "blue parcel", "filters": {}})
        output = io.StringIO()
        search_errors = []

        def run_set(run):
            directory = run.work / "build-1"
            directory.mkdir()
            try:
                with run.stage("search"):
                    run.run_mode(build, f"http://127.0.0.1:{server.server_port}", directory, set_path, "full")
            finally:
                search_errors.append((directory / "full.stderr.log").read_bytes())

        with (patch.object(job.CopyJob, "run", run_set),
              patch("copy_run.decode_run_plan", return_value=self.plan),
              patch.object(job, "installed_versions", return_value={"kind": "versions"})):
            self.assertEqual(job.main(["plan"], out=output, scratch=self.scratch), 1)
        self.assertEqual([request[1] for request in server.requests], ["/api/v1/search/results"] * 2)
        records = read_frames(output.getvalue().splitlines())
        self.assertNotIn("q1", json.dumps(records))
        expected = "search row 1 query <held-out>: request failed (HTTP 403)"
        self.assertEqual(search_errors, [(expected + "\n").encode("ascii")])
        self.assertEqual(records[-1], {
            "kind": "error", "step": "search", "message": f"build 1 full {expected}", "build_index": 1,
            "search_mode": "full", "search_failure": [1, "<held-out>", 403],
        })

    def test_filtered_worker_does_not_wait_for_an_inherited_stderr_descriptor(self):
        run = self.job()
        release = self.scratch / "release"
        script = (
            "import os, sys, time\n"
            "if os.fork() == 0:\n"
            "    for _ in range(500):\n"
            "        if os.path.exists(sys.argv[1]) or not os.path.isdir(os.path.dirname(sys.argv[1])): break\n"
            "        time.sleep(0.02)\n"
            "os._exit(0)\n"
        )
        with ThreadPoolExecutor(max_workers=1) as pool:
            result = pool.submit(run.command, [sys.executable, "-c", script, str(release)], blind_stderr=True)
            try:
                self.assertEqual(result.result(timeout=3), (0, ""))
            except TimeoutError:
                self.fail("worker waited for a descendant that inherited stderr")
            finally:
                release.touch()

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
        stub.write_text(f'#!/bin/sh\nprintf \"%s\\n\" \"PGOPTIONS=$PGOPTIONS\" \"$@\" >> \"{self.events}\"\n'
                        f'cat >> \"{self.events}\"\n',
                        encoding="utf-8")
        stub.chmod(0o700)
        with patch.object(job, "PG_BIN", pg_bin):
            run.prepare_identity(first, first["identity"])
            self.assertFalse(self.events.exists())
            run.prepare_identity(marked, first["identity"])
            run.prepare_identity(later, marked["identity"])
        sql = self.events.read_text()
        self.assertEqual(sql.count("PGOPTIONS=-c statement_timeout=0\n"), 2)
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
        run.run_script(script, build, run.work, self.tool, self.server, url)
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
                    expected = self.other if program == "dispatch-migrate" else self.commit
                    self.assertEqual(commit, expected, f"Unexpected {program} build")
                    run.binaries[commit, program] = self.server
                    return self.server

                def seed(*_):
                    run.database = job.local_database(job.PG_PORT, "dispatch_seed")

                all_migrations = "\n".join(str(v) for v in SeedGuardAndCoverageLoopTest.ALL_CREATORS)
                with (patch.object(run, "checkout", side_effect=checkout),
                      patch.object(run, "build", side_effect=build_binary),
                      patch.object(run, "seed", side_effect=seed),
                      patch.object(run, "psql", side_effect=lambda sql: all_migrations if "schema_migrations" in sql else "")):
                    run.run()
                self.assertEqual(main.exists(), bool(args))

        scripts = [r for r in self.records() if r["kind"] == "script"]
        self.assertEqual([(r["exit_status"], r["output"]) for r in scripts],
                         [(0, "head only\n"), (0, "base contents\n")])

    def test_a_script_the_run_stops_still_frames_its_output_with_no_exit_status(self):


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


class KeywordHitsTest(JobFixture):
    def keyword_run(self, index, *queries, mode="keywords_only"):
        # A run as the Job labels it (run_mode): the run, the build's place in the plan, the mode.
        # Each query is the kinds of its results, in rank order.
        return SavedRun(header={"mode": mode, "set_version": 2, "label": f"example-run-build-{index}-{mode}"},
                        lines=[{"id": f"q{i}", "results": [{"id": f"x{r}", "kind": kind, "rank": r + 1}
                                                            for r, kind in enumerate(kinds)]}
                               for i, kinds in enumerate(queries)])

    def job_with_builds(self, main="main"):
        # A change build at main's commit is listed first: the plan's main build, which copy_run
        # chose (copy_run.main_build), is the one read, not the first build at main's commit.
        self.plan["source"] = {"kind": "export", "night": "2026-01-02"}
        self.plan["builds"] = [self.build("change"), self.build("main"), self.build("other", self.other)]
        self.plan["main_build"] = main
        return self.job()

    def test_a_non_issue_hit_in_mains_build_passes_and_frames_the_count(self):
        run = self.job_with_builds()
        run.keyword_hits_present([self.keyword_run(1, []), self.keyword_run(2, [], ["issue", "comment"], ["document"]),
                                  self.keyword_run(2, mode="full"), self.keyword_run(3, [])])
        [frame] = [r for r in self.records() if r["kind"] == "keyword_hits"]
        self.assertEqual((frame["runs"], frame["main_build"], frame["build_commit"], frame["queries_with_hits"]),
                         (3, "main", self.commit, 2))

    def test_issue_hits_alone_fail_the_restored_run(self):
        # A query that is only a key is answered by the named-key arm from issues, so issue hits
        # appear with search_items empty: they prove nothing about the keyword half.
        run = self.job_with_builds()
        with self.assertRaisesRegex(job.JobError, "hold no hit but issues"):
            run.keyword_hits_present([self.keyword_run(2, ["issue"], [], ["issue", "issue"])])

    def test_hits_only_in_another_build_fail_the_restored_run(self):
        # The change build shares main's commit and is listed first, but the plan names main.
        run = self.job_with_builds()
        with self.assertRaisesRegex(job.JobError, "hold no hit but issues"):
            run.keyword_hits_present([self.keyword_run(1, ["comment"]), self.keyword_run(2, [], []),
                                      self.keyword_run(3, ["comment"], ["document"])])

    def test_the_plans_main_build_is_read_whatever_its_name(self):
        run = self.job_with_builds(main="change")
        run.keyword_hits_present([self.keyword_run(1, ["comment"]), self.keyword_run(2, [])])
        [frame] = [r for r in self.records() if r["kind"] == "keyword_hits"]
        self.assertEqual((frame["main_build"], frame["queries_with_hits"]), ("change", 1))

    def test_a_copy_without_a_main_build_checks_its_first_builds_keyword_hits(self):
        run = self.job_with_builds(main=None)
        run.keyword_hits_present([self.keyword_run(1, ["comment"]), self.keyword_run(2, [])])
        [frame] = [row for row in self.records() if row["kind"] == "keyword_hits"]
        self.assertEqual((frame["main_build"], frame["queries_with_hits"]), (None, 1))

    def test_an_ordinary_issue_only_copy_keeps_answers_without_keyword_evidence(self):
        run = self.job_with_builds()
        run.plan["require_keyword_hits"] = False
        run.keyword_hits_present([self.keyword_run(2, ["issue"])])
        [frame] = [row for row in self.records() if row["kind"] == "keyword_hits"]
        self.assertEqual((frame["main_build"], frame["queries_with_hits"]), ("main", 0))

    def test_no_keyword_run_of_the_main_build_fails_the_restored_run(self):
        run = self.job_with_builds()
        with self.assertRaisesRegex(job.JobError, "hold no hit but issues"):
            run.keyword_hits_present([self.keyword_run(2, mode="full"), self.keyword_run(1, ["comment"])])


class RestoredSearchItemsTest(JobFixture):
    def check(self, restored):
        self.plan["set"] = None
        self.plan["source"] = {"kind": "export", "night": "2026-01-02"}
        run = self.job()
        with patch.object(run, "psql", return_value=json.dumps(restored)):
            run.restored_search_items()
        return [r for r in self.records() if r["kind"] == "restored_search_items"]

    sources = {"issue": 4, "document": 3, "comment": 9, "message": 2, "ask": 1}

    def test_a_filled_copy_with_every_kind_passes_and_is_framed(self):
        restored = {"items": {"issue": 4, "document": 3, "comment": 9, "message": 2, "ask": 1},
                    "sources": self.sources}
        [frame] = self.check(restored)
        self.assertEqual({k: frame[k] for k in restored}, restored)

    def test_an_empty_or_missing_kind_whose_sources_hold_rows_is_refused(self):
        with self.assertRaisesRegex(job.JobError, "no row of comment, document, issue, whose"):
            self.check({"items": {"message": 2, "ask": 1}, "sources": self.sources})

    def test_a_search_items_with_no_row_at_all_is_refused_whatever_its_sources_hold(self):
        empty = {"issue": 0, "document": 0, "comment": 0, "message": 0, "ask": 0}
        for items, sources in ((empty, empty), ({}, empty), (empty, self.sources)):
            with self.subTest(items=items, sources=sources):
                self.output = io.StringIO()
                self.writer = FrameWriter(self.output)
                with self.assertRaisesRegex(job.JobError, "search_items holds no row:"):
                    self.check({"items": items, "sources": sources})

    def test_a_kind_with_no_source_rows_may_be_absent(self):
        self.check({"items": {"issue": 4, "comment": 9},
                    "sources": {"issue": 4, "document": 0, "comment": 9, "message": 0, "ask": 0}})


class HistoricalPlacementTest(JobFixture):
    def setUp(self):
        super().setUp()
        self.plan["source"] = {"kind": "export"}
        self.plan["builds"] = [self.build("parent", "3b8d7cee3d2815d40826a34af33478fb8368651c"),
                               self.build("placement", "43af488104861324adfd669a95f5cdaab64901e0")]

    def test_an_export_with_keyword_rows_needs_one_completed_fill_row(self):
        self.check_incomplete_marker()

    def check_incomplete_marker(self):
        run = self.job()
        counts = json.dumps({"items": {"issue": 1}, "sources": {"issue": 1}})
        with patch.object(run, "psql", side_effect=[counts, json.dumps({"rows": 1, "done": False, "completed_at": None})]):
            with self.assertRaisesRegex(job.JobError, "search_items_fill"):
                run.restored_search_items()

    def check_served(self, builds, remaining, events):
        run = self.job()
        (self.tool / "packages/envoy/internal/dispatch/store/embedding_project_key_fill.go").touch()
        for build in builds:
            run.trees[build["commit"]] = self.tool
            run.binaries[build["commit"], "dispatch"] = self.server

        def progress(sql):
            if "session_titles_backfill" not in sql:
                return ""
            left = next(remaining)
            if isinstance(left, Exception):
                raise left
            events.append(left)
            return str(left)

        def probe(*args, **kwargs):
            events.append("search")
            return 200, ""

        with (patch.object(run, "psql", side_effect=progress), patch.object(job.time, "sleep"),
              patch.object(run, "boot", return_value="http://127.0.0.1:1"), patch.object(run, "healthz"),
              patch.object(run, "coverage", side_effect=lambda *args: events.append("coverage")),
              patch.object(job, "read_search_degraded", side_effect=probe), patch.object(run, "answer")):
            for index, build in enumerate(builds):
                run.serve(index, build, self.scratch / "set.jsonl.gz", runs=[])

    def test_both_builds_wait_for_the_last_fill_before_the_first_probe(self):
        events = []
        self.check_served(self.plan["builds"], iter([1, 0, 2, 0]), events)
        self.assertEqual(events, [1, 0, "coverage", "search", 2, 0, "coverage", "search"])

    def test_each_build_records_its_initial_and_final_counts_before_coverage(self):
        self.check_served(self.plan["builds"], iter([8, 2, 0, 3, 0]), [])
        self.assertEqual([(row["build"], row["first"], row["last"]) for row in self.records()
                          if row["kind"] == "retired_fills"], [("parent", 8, 0), ("placement", 3, 0)])

    def test_another_older_build_also_waits_before_coverage(self):
        events = []
        self.check_served([self.build("other")], iter([1, 0]), events)
        self.assertEqual(events, [1, 0, "coverage", "search"])

    def test_an_unreadable_fill_stops_before_the_first_probe(self):
        events = []
        with self.assertRaisesRegex(job.JobError, "relation missing"):
            self.check_served(self.plan["builds"], iter([job.JobError("relation missing")]), events)
        self.assertEqual(events, [])

    def test_a_current_measured_build_also_refuses_an_incomplete_marker(self):
        self.plan["builds"] = [self.build("current")]
        self.check_incomplete_marker()


class SearchIndexesTest(JobFixture):
    def answered(self, *degraded):
        return SavedRun(header={"mode": "full", "set_version": 2}, lines=[
            {"id": f"q{i}", "results": [], "requests": [{"status": 200, "degraded": d}]}
            for i, d in enumerate(degraded)])

    def test_answers_on_built_indexes_pass_and_frame_the_count(self):
        self.plan["source"] = {"kind": "export", "night": "2026-01-02"}
        run = self.job()
        run.answers_read_built_indexes([self.answered(None, "", "meaning_timeout")])
        [frame] = [r for r in self.records() if r["kind"] == "answers_indexed"]
        self.assertEqual(frame["indexes_building_answers"], 0)

    def test_an_answer_read_around_an_unbuilt_index_fails_the_run(self):
        self.plan["source"] = {"kind": "export", "night": "2026-01-02"}
        run = self.job()
        with self.assertRaisesRegex(job.JobError, "1 answers were read around search indexes"):
            run.answers_read_built_indexes([self.answered("", job.INDEXES_BUILDING)])

    def test_the_wait_answers_only_once_the_probe_is_unmarked(self):
        self.plan["source"] = {"kind": "export", "night": "2026-01-02"}
        run = self.job()
        # (200, None) is a 200 whose body the reader could not read as an object: not ready.
        reads = iter([(503, None), (200, job.INDEXES_BUILDING), (200, None), (200, "")])
        with patch.object(run, "check"):
            run.wait_for_search_indexes(self.build("main"), "http://127.0.0.1:1",
                                        read=lambda: next(reads), interval=0)
        frames = [(r["status"], r["degraded"]) for r in self.records() if r["kind"] == "search_indexes"]
        self.assertEqual(frames, [(503, None), (200, job.INDEXES_BUILDING), (200, None), (200, "")])

    def test_the_wait_stops_at_the_run_deadline(self):
        self.plan["source"] = {"kind": "export", "night": "2026-01-02"}
        run = self.job()
        with patch.object(run, "check", side_effect=job.JobError("Run deadline spent")):
            with self.assertRaisesRegex(job.JobError, "deadline"):
                run.wait_for_search_indexes(self.build("main"), "http://127.0.0.1:1",
                                            read=lambda: (200, job.INDEXES_BUILDING), interval=0)

    def serve_export(self, set_path, scripts=()):
        self.plan["source"] = {"kind": "export", "night": "2026-01-02"}
        run = self.job()
        run.database = job.local_database(job.PG_PORT, "dispatch_corpus")
        run.binaries[self.commit, "dispatch"] = self.server
        build = self.build("main")
        build["scripts"] = list(scripts)
        order = []
        with (patch.object(run, "wait_for_search_indexes", side_effect=lambda *a: order.append("wait")),
              patch.object(run, "answer", side_effect=lambda *a: order.append("answer")),
              patch.object(run, "psql", return_value="")):
            run.serve(1, build, set_path, runs=[])
        return order

    def test_an_export_build_waits_for_its_indexes_before_it_answers_or_runs_a_script(self):
        self.assertEqual(self.serve_export(self.scratch / "set.jsonl.gz"), ["wait", "answer"])
        self.assertEqual(self.serve_export(None, [{"path": "x.sh", "args": []}]), ["wait", "answer"])

    def test_an_export_build_that_searches_nothing_does_not_wait(self):
        self.assertEqual(self.serve_export(None), ["answer"])

    def test_an_export_run_checks_its_restored_items_and_then_the_answers_it_kept(self):
        self.plan["source"] = {"kind": "export", "night": "2026-01-02"}
        self.plan["builds"] = [self.build("main")]
        run = self.job()
        calls, kept = [], [SavedRun(header={"mode": "keywords_only"}, lines=[])]
        note = lambda name: (lambda *a, **k: calls.append(name))
        with (patch.object(run, "inventory"), patch.object(run, "build", return_value=self.server),
              patch.object(run, "restore", side_effect=note("restore")),
              patch.object(run, "psql", return_value='{"items": 0, "current": 0, "not_current": 0}'),
              patch.object(run, "restored_search_items", side_effect=note("restored_search_items")),
              patch.object(run, "start_services"), patch.object(run, "prepare_identity"),
              patch.object(job, "set_file", return_value=self.scratch / "set.jsonl.gz"),
              patch.object(run, "serve", side_effect=lambda *a, runs, last: (calls.append("serve"), runs.extend(kept))),
              patch.object(run, "answers_read_built_indexes", side_effect=lambda runs: calls.append(("indexed", runs))),
              patch.object(run, "keyword_hits_present", side_effect=lambda runs: calls.append(("keywords", runs)))):
            run.run()
        self.assertEqual(calls, ["restore", "restored_search_items", "serve", ("indexed", kept), ("keywords", kept)])


class ReadSearchDegradedTest(unittest.TestCase):
    def serve(self, status, body):
        seen = []

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                seen.append((self.path, self.headers.get("Authorization")))
                self.send_response(status)
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        answer = job.read_search_degraded(f"http://127.0.0.1:{server.server_port}", "probe-bearer", timeout=5)
        return answer, seen

    def test_the_probe_is_a_keyword_search_of_the_present_with_the_jobs_bearer(self):
        _, [(path, auth)] = self.serve(200, b'{"results": []}')
        self.assertEqual(path, "/api/v1/search/results?q=dispatch&keywords_only=true&limit=1")
        self.assertEqual(auth, "Bearer probe-bearer")

    def test_only_an_object_answer_reads_as_its_mark(self):
        for status, body, want in (
            (200, b'{"results": []}', (200, "")),
            (200, b'{"results": [], "degraded": null}', (200, "")),
            (200, b'{"results": [], "degraded": "indexes_building"}', (200, "indexes_building")),
            (200, b'{"degraded": 7}', (200, None)),
            (200, b'[]', (200, None)),
            (200, b'not json', (200, None)),
            (503, b'{"code": "SEARCH_ITEMS_NOT_FILLED"}', (503, None)),
        ):
            with self.subTest(status=status, body=body):
                self.assertEqual(self.serve(status, body)[0], want)

    def test_no_server_reads_as_no_answer(self):
        with socket.socket() as unused:
            unused.bind(("127.0.0.1", 0))
            port = unused.getsockname()[1]
        self.assertEqual(job.read_search_degraded(f"http://127.0.0.1:{port}", "b", timeout=5), (None, None))


class ScriptRedactionTest(JobFixture):
    def run_script(self, *, seeded, snippet_safe):
        if not seeded:
            self.plan["source"] = {"kind": "export", "night": "2026-01-02"}
        run = self.job()
        run.database = job.local_database(job.PG_PORT, "dispatch_seed")
        path = self.tool / "smoke.sh"
        path.write_text("#!/bin/sh\nprintf 'an item snippet\\nanother line\\n'\n", encoding="utf-8")
        path.chmod(0o755)
        run.run_script({"path": path.name, "args": [], "snippet_safe": snippet_safe},
                       self.build("main"), run.work, self.tool, self.server, "http://127.0.0.1:12345")
        [record] = [r for r in self.records() if r["kind"] == "script"]
        return record

    def test_a_copy_run_redacts_an_unsafe_scripts_output(self):
        record = self.run_script(seeded=False, snippet_safe=False)
        self.assertNotIn("output", record)
        self.assertEqual((record["lines"], record["redacted"]), (2, True))
        self.assertNotIn("sha256", record)
        self.assertNotIn("item snippet", json.dumps(record))

    def test_a_copy_run_keeps_a_snippet_safe_scripts_output(self):
        record = self.run_script(seeded=False, snippet_safe=True)
        self.assertEqual(record["output"], "an item snippet\nanother line\n")

    def test_a_seeded_run_keeps_an_unsafe_scripts_output(self):
        record = self.run_script(seeded=True, snippet_safe=False)
        self.assertEqual(record["output"], "an item snippet\nanother line\n")


class MeasuredSourceTest(JobFixture):
    def setUp(self):
        super().setUp()
        self.plan.update(source={"kind": "export", "night": "2026-01-02"}, builds=[self.build("main")])
        self.profile["export_prefix"] = "dump/"
        self.files = [{"name": "dump/2026-01-02/" + table + ".sql.gz", "generation": gen,
                       "timeCreated": "2026-01-02T02:10:00Z"} for table, gen in (
                           ("search_items", "21"), ("search_items_fill", "22"), ("schema_migrations", "29"))]

    def restore_inventory(self, run, inventory):
        def source(args, **kwargs):
            path = args[args.index("--report") + 1]
            rows = [{"kind": "night", "night": "2026-01-02", "status": "selected"}]
            rows.extend({"kind": "file", **row} for row in self.files)
            path.write_text("".join(json.dumps(row) + "\n" for row in rows))
            return 0, "DATABASE_URL=" + job.local_database(job.PG_PORT, "dispatch_corpus")

        with patch.object(job, "bucket_objects", return_value=inventory), patch.object(run, "command", side_effect=source):
            run.inventory("start")
            run.restore("gs://example-bucket/dump", self.tool / "dispatch-migrate", None)

    def test_a_stale_generation_at_download_stops_before_copy_ready(self):
        run = self.job()
        with self.assertRaisesRegex(job.JobError, "generation"):
            self.restore_inventory(run, [self.files[0], self.files[1] | {"generation": "15"}, self.files[2]])
        self.assertNotIn("copy_ready", [r["kind"] for r in self.records()])

    def test_a_different_ledger_name_cannot_pass_as_the_original_ledger(self):
        self.files[2]["name"] = "dump/2026-01-02/schema_migrations_backup.sql.gz"
        with self.assertRaisesRegex(job.JobError, "same-night ledger"):
            self.restore_inventory(self.job(), self.files)
        self.assertNotIn("copy_ready", [r["kind"] for r in self.records()])

    def test_a_duplicate_listed_marker_cannot_hide_a_replaced_generation(self):
        inventory = [self.files[1] | {"generation": "15"}, *self.files]
        with self.assertRaisesRegex(job.JobError, "generation"):
            self.restore_inventory(self.job(), inventory)
        self.assertNotIn("copy_ready", [r["kind"] for r in self.records()])

    def test_a_replacement_or_disappearance_at_the_end_invalidates_the_measurement(self):
        for i in range(len(self.files)):
            for replacement in ([], [self.files[i] | {"generation": "40"}]):
                with self.subTest(file=self.files[i]["name"], replacement=bool(replacement)):
                    run = self.job()
                    self.restore_inventory(run, self.files)
                    after = self.files[:i] + replacement + self.files[i + 1:]
                    with patch.object(job, "bucket_objects", return_value=after):
                        with self.assertRaisesRegex(job.JobError, "generation"):
                            run.inventory("end")

    def test_marker_evidence_keeps_the_source_generation_and_database_result(self):
        run = self.job()
        self.restore_inventory(run, self.files)
        counts = {"items": {"issue": 1}, "sources": {"issue": 1}}
        marker = {"rows": 1, "done": True, "completed_at": "2026-01-01T18:00:00+00:00"}
        with patch.object(run, "psql", side_effect=[json.dumps(counts), json.dumps(marker)]):
            run.restored_search_items()
        with patch.object(job, "bucket_objects", return_value=list(reversed(self.files))):
            run.inventory("end")
        [receipt] = [r for r in self.records() if r["kind"] == "search_fill"]
        self.assertEqual(receipt, {"kind": "search_fill", "generation": "22", **marker})

    def test_the_protected_worker_frames_marker_provenance_and_search_counts(self):
        self.plan["blind_gate"] = True
        self.plan["builds"][0]["slot"] = 1
        run = self.job()
        self.restore_inventory(run, self.files)
        counts = {"items": {"issue": 7}, "sources": {"issue": 8}}
        marker = {"rows": 1, "done": True, "completed_at": "2026-01-01T18:00:00+00:00"}
        with patch.object(run, "psql", side_effect=[json.dumps(counts), json.dumps(marker)]):
            run.restored_search_items()
        [receipt] = [r for r in self.records() if r["kind"] == "search_fill"]
        self.assertEqual(receipt, {"kind": "search_fill", "generation": 22, **marker})
        [receipt] = [r for r in self.records() if r["kind"] == "restored_search_items"]
        self.assertEqual(receipt, {"kind": "restored_search_items", **counts})


class RestoreTest(JobFixture):
    def marker_flag(self, *, selection=None, issue="ACME-1", fill_file=None, script=None):
        self.plan.update(source={"kind": "export"}, set=selection, builds=[self.build("current")], record_issue=issue)
        if script:
            self.plan["builds"][0]["scripts"] = [{"path": script, "args": []}]
        if fill_file:
            (self.tool / "packages/envoy/internal/dispatch/store" / fill_file).touch()
        run = self.job()
        with patch.object(run, "command", return_value=(1, "")) as command:
            with self.assertRaisesRegex(job.JobError, "corpus-copy.sh failed"):
                run.restore("gs://example-bucket/dump", self.tool / "dispatch-migrate", None)
        return "--require-search-fill" in command.call_args.args[0]

    def test_script_measurements_require_the_marker_on_an_unrelated_record_issue(self):
        for path in ("packages/envoy/scripts/search-reads-compare.sh",
                     "packages/envoy/scripts/search-latency-compare.sh",
                     "scripts/search-measure/run_search.py", "scripts/search-measure/analyze.py"):
            with self.subTest(path=path):
                self.assertTrue(self.marker_flag(script=path))

    def test_the_ordinary_smoke_script_does_not_require_retired_progress(self):
        self.assertFalse(self.marker_flag(script="packages/envoy/scripts/search-smoke.sh"))

    def test_measured_current_build_requires_the_exported_marker(self):
        self.assertTrue(self.marker_flag(selection={"issue": "ACME-1"}))

    def test_search_verification_requires_the_marker_even_without_a_set(self):
        self.assertTrue(self.marker_flag(issue="INFRA-5540"))

    def test_each_retired_fill_source_on_its_own_requires_the_marker(self):
        for path in ("document_search_fill.go", "embedding_project_key_fill.go"):
            with self.subTest(path=path):
                fill = self.tool / "packages/envoy/internal/dispatch/store" / path
                try:
                    self.assertTrue(self.marker_flag(fill_file=path))
                finally:
                    fill.unlink()

    def test_ordinary_current_restore_needs_no_retired_files(self):
        self.assertFalse(self.marker_flag())

    def test_export_restore_uses_the_tools_script_and_mains_migrations(self):
        self.plan["set"] = None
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

        all_migrations = "\n".join(str(v) for v in SeedGuardAndCoverageLoopTest.ALL_CREATORS)
        with (patch.object(run, "build"), patch.object(run, "seed"),
              patch.object(run, "psql", side_effect=lambda sql, **_: all_migrations if "schema_migrations" in sql else ""),
              patch.object(run, "serve"), patch.object(run, "command", side_effect=command)):
            run.database = job.local_database(job.PG_PORT, "dispatch_seed")
            run.run()
        self.assertEqual(run.database, job.local_database(job.PG_PORT + 1, "dispatch_corpus"))

    def test_a_round_trip_dumps_an_optional_table_only_where_the_seed_has_it(self):
        self.assertIn("artifact_version_forms", job.OPTIONAL_TABLES)
        for present in (True, False):
            with self.subTest(present=present):
                run = self.job()
                run.database = job.local_database(job.PG_PORT, "dispatch_seed")
                dumped = []

                def command(args, **_):
                    dumped.append(Path(args[args.index("--file") + 1]).name.removesuffix(".sql.gz"))
                    return 0, ""

                with (patch.object(run, "psql", return_value="f" if present else "t") as psql,
                      patch.object(run, "command", side_effect=command),
                      patch.object(run, "restore"), patch.object(run, "migration_versions")):
                    run.round_trip({}, [], self.tool / "dispatch-migrate", None)
                self.assertEqual([call.kwargs for call in psql.call_args_list],
                                 [{"name": f"public.{table}"} for table in job.TABLES if table in job.OPTIONAL_TABLES])
                self.assertEqual(dumped, [table for table in job.TABLES if present or table not in job.OPTIONAL_TABLES])

    def test_dispatch_migrate_is_built_from_the_main_commit_whose_files_it_applies(self):
        self.plan["source"]["round_trip"] = {}
        self.plan["set"] = None
        self.plan["main_commit"] = self.other
        self.plan["builds"] = [self.build("main", self.other, production=True)]
        run = self.job()
        main = self.scratch / "main"
        self.write_migrations(main, SeedGuardAndCoverageLoopTest.ALL_CREATORS)
        run.trees[self.other] = main
        ledger = "\n".join(str(v) for v in SeedGuardAndCoverageLoopTest.ALL_CREATORS)
        restored, seeded = [], []

        def build(commit, program, filename=None):
            return Path("/bin", commit, program)

        def command(args, **_):
            if args[0] == "bash":
                self.assertEqual(args[args.index("--migrations-dir") + 1], main / job.MIGRATIONS_DIR)
                restored.append(Path(args[args.index("--dispatch-migrate") + 1]))
                return 0, f"DATABASE_URL={job.local_database(job.PG_PORT + 1, 'dispatch_corpus')}\n"
            return 0, ""

        with (patch.object(run, "build", side_effect=build),
              patch.object(run, "seed", side_effect=lambda _seed, migrate: seeded.append(migrate)),
              patch.object(run, "psql", side_effect=lambda sql, **_: ledger if "schema_migrations" in sql else ""),
              patch.object(run, "serve"),
              patch.object(run, "command", side_effect=command)):
            run.database = job.local_database(job.PG_PORT, "dispatch_seed")
            run.run()
        migrate = Path("/bin", self.other, "dispatch-migrate")
        self.assertEqual((seeded, restored), ([migrate], [migrate]))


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
    def test_omitting_a_migration_preserves_the_other_rows_and_checksums(self):
        with tempfile.TemporaryDirectory() as directory:
            dump = Path(directory, "schema_migrations.sql.gz")
            shutil.copyfile(CORPUS_COPY / "pgdump" / dump.name, dump)
            source = gzip.decompress(dump.read_bytes())
            [row] = re.findall(rb"^20261124011834\t.*\n", source, re.MULTILINE)
            job.omit_dump_version(dump, 20261124011834)
            self.assertEqual(gzip.decompress(dump.read_bytes()), source.replace(row, b""))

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
        profile = example_profile()
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory, "run.json")
            for key, value in (("round_trip", {"omit_version": 23}), ("seed_commit", "main")):
                path.write_text(json.dumps({"source": {"kind": "export", key: value},
                                            "rates_issue": "ACME-1", "record_issue": "ACME-2"}), encoding="utf-8")
                with self.subTest(key=key), self.assertRaisesRegex(Refused, f"source.{key}"):
                    load_spec(path, profile)



class SeedGuardAndCoverageLoopTest(JobFixture):
    ALL_CREATORS = (
        20261101182501, 20261109120100, 20261117100016, 20261124011834, 20261201082431,
        20261203101734, 20261204124952, 20261205103102, 20261206010102, 20261206095644,
    )

    def test_serve_refuses_a_seeded_database_lacking_a_retired_fill_creator_before_boot(self):
        for label, db_versions, refusal in (
            ("an older seed", (*self.ALL_CREATORS[:4], 20261201075933), "20261201082431.*seed_commit"),
            ("a gap below the newest creator", tuple(v for v in self.ALL_CREATORS if v != 20261204124952),
             r"migration\(s\) 20261204124952 held by .*seed_commit"),
        ):
            with self.subTest(label=label):
                self.events.unlink(missing_ok=True)
                run = self.job()
                run.database = job.local_database(job.PG_PORT, "dispatch_seed")
                run.binaries[self.commit, "dispatch"] = self.server
                ledger = "\n".join(str(v) for v in db_versions)
                with patch.object(run, "psql", side_effect=lambda sql: ledger if "schema_migrations" in sql else ""):
                    with self.assertRaisesRegex(job.JobError, refusal):
                        run.serve(1, self.build("head"), None)
                self.assertFalse(self.events.exists())

    def test_run_refuses_an_incomplete_seed_before_starting_services_or_earlier_builds(self):
        old_tree = self.scratch / "old-build"
        old_tree.mkdir()
        self.write_migrations(old_tree, self.ALL_CREATORS[:4])
        self.plan["builds"] = [self.build("older", self.other), self.build("head", self.commit)]
        self.plan["set"] = None
        run = self.job()
        run.trees[self.other] = old_tree
        old_ledger = "\n".join(str(v) for v in (*self.ALL_CREATORS[:4], 20261201075933))

        def seed(*_):
            run.database = job.local_database(job.PG_PORT, "dispatch_seed")

        with (patch.object(run, "build", return_value=self.server),
              patch.object(run, "seed", side_effect=seed),
              patch.object(run, "psql", side_effect=lambda sql: old_ledger if "schema_migrations" in sql else ""),
              patch.object(run, "start_services") as start_services,
              patch.object(run, "serve") as serve):
            with self.assertRaisesRegex(job.JobError, "20261201082431.*seed_commit"):
                run.run()
        start_services.assert_not_called()
        serve.assert_not_called()

    def test_round_trip_prepare_vectors_refuses_a_seeded_database_lacking_a_retired_fill_creator(self):
        run = self.job()
        run.database = job.local_database(job.PG_PORT, "dispatch_seed")
        run.binaries[self.commit, "dispatch"] = self.server
        old_ledger = "\n".join(str(v) for v in (*self.ALL_CREATORS[:4], 20261201075933))
        with (patch.object(run, "psql", side_effect=lambda sql, **_: old_ledger if "schema_migrations" in sql else ""),
              patch.object(run, "command") as command):
            with self.assertRaisesRegex(job.JobError, "20261201082431"):
                run.round_trip({"prepare_vectors": True}, [self.build("head")], self.tool / "dispatch-migrate", None)
        self.assertFalse(self.events.exists())
        command.assert_not_called()

    def test_serve_accepts_a_seeded_database_holding_the_builds_creating_migrations(self):
        for label, build_versions, db_versions in (
            ("all ten creators", self.ALL_CREATORS, self.ALL_CREATORS),
            ("matching older build and seed", self.ALL_CREATORS[:4], self.ALL_CREATORS[:4]),
        ):
            with self.subTest(label=label):
                self.events.unlink(missing_ok=True)
                self.write_migrations(self.tool, build_versions)
                run = self.job()
                run.database = job.local_database(job.PG_PORT, "dispatch_seed")
                run.binaries[self.commit, "dispatch"] = self.server
                ledger = "\n".join(str(v) for v in db_versions)
                with patch.object(run, "psql", side_effect=lambda sql: ledger if "schema_migrations" in sql else ""):
                    run.serve(1, self.build("head"), None)
                self.assertIn("head:boot", self.events.read_text().splitlines())

    def test_serve_refuses_an_empty_or_malformed_schema_migrations_ledger(self):
        for bad in ("", "not-a-version"):
            with self.subTest(bad=bad):
                self.events.unlink(missing_ok=True)
                run = self.job()
                run.database = job.local_database(job.PG_PORT, "dispatch_seed")
                run.binaries[self.commit, "dispatch"] = self.server
                with patch.object(run, "psql", side_effect=lambda sql: bad if "schema_migrations" in sql else ""):
                    with self.assertRaisesRegex(job.JobError, "schema_migrations"):
                        run.serve(1, self.build("head"), None)
                self.assertFalse(self.events.exists())

    def test_a_build_from_before_the_counts_loop_reads_coverage_without_a_log_line(self):
        self.write_migrations(self.tool, (114, 20261101182501, 20261109120100, 20261117100016))
        run = self.job()
        run.database = job.local_database(job.PG_PORT, "dispatch_seed")
        run.binaries[self.commit, "dispatch"] = self.server
        fake_clock = type("FakeClock", (), {
            "now": run.deadline - 10,
            "sleeps": [],
            "monotonic": lambda self: self.now,
            "sleep": lambda self, s: (self.sleeps.append(s), setattr(self, "now", self.now + s)),
        })()
        build = self.build("old")
        build["rows"]["STUB_NO_COUNTS_LOG"] = "1"
        ledger = "114\n20261101182501\n20261109120100\n20261117100016"
        with (patch.object(job, "RunClock", return_value=fake_clock),
              patch.object(run, "psql", side_effect=lambda sql, **_: ledger if "schema_migrations" in sql else "")):
            run.serve(1, build, None)
        self.assertEqual(fake_clock.sleeps, [])
        self.assertEqual(self.events.read_text().splitlines(),
                         ["old:boot", "old:coverage", "old:healthz", "old:coverage", "old:stop"])

    def test_a_build_with_the_counts_loop_still_waits_for_the_log_line(self):
        run = self.job()
        run.database = job.local_database(job.PG_PORT, "dispatch_seed")
        run.binaries[self.commit, "dispatch"] = self.server
        fake_clock = type("FakeClock", (), {
            "now": run.deadline - 10,
            "sleeps": [],
            "monotonic": lambda self: self.now,
            "sleep": lambda self, s: (self.sleeps.append(s), setattr(self, "now", self.now + s)),
        })()
        build = self.build("current")
        build["rows"]["STUB_NO_COUNTS_LOG"] = "1"
        ledger = "\n".join(str(v) for v in self.ALL_CREATORS)
        with (patch.object(job, "RunClock", return_value=fake_clock),
              patch.object(run, "psql", side_effect=lambda sql, **_: ledger if "schema_migrations" in sql else "")):
            with self.assertRaisesRegex(job.JobError, "deadline spent during the coverage wait"):
                run.serve(1, build, None)
        self.assertEqual(sum(fake_clock.sleeps), 10)
        events = self.events.read_text().splitlines() if self.events.exists() else []
        self.assertNotIn("current:coverage", events)

    def test_build_migration_versions_fails_closed_when_migrations_are_absent(self):
        empty = self.scratch / "empty-tree"
        empty.mkdir()
        with self.assertRaisesRegex(job.JobError, "migrations"):
            job.build_migration_versions(empty)

if __name__ == "__main__":
    unittest.main()
