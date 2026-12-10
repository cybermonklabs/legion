#!/usr/bin/env python3
"""Offline acquisition/admission contracts. CI_READING_UNDER_TEST selects an external composition oracle for red runs.

Every response here is derived test data, not a captured GitHub answer. No network or subprocess is allowed: the
actual client's process seam is replaced, and the actual pagination, projections, attempt reader and exporter run.
"""
import base64
import copy
import gzip
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
import zipfile
from unittest.mock import patch
import diagnostic_templates as diagnostics


PATH = Path(os.environ.get("CI_READING_UNDER_TEST", Path(__file__).with_name("ci-reading.py")))
SPEC = importlib.util.spec_from_file_location("reader_inventory_subject", PATH)
reader = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = reader
SPEC.loader.exec_module(reader)
START = 1796688000
RESET = START + 3600
RUN_ID = 101
ROUTE = f"repos/{reader.REPO}/actions"


class Clock:
    def __init__(self):
        self.ns = START * 10**9
        self.sleeps = []

    def now(self):
        return self.ns

    def sleep(self, seconds):
        self.sleeps.append(seconds)
        self.ns += round(seconds * 10**9)


def http(args, data, status=200, resource="core", used=10, reset=RESET, cost=None):
    if cost is not None:
        data = dict(data=dict(rateLimit=dict(cost=cost, remaining=5000 - used)))
    body = json.dumps(data)
    header = (f"HTTP/2.0 {status} fixture\r\nX-RateLimit-Resource: {resource}\r\n"
              f"X-RateLimit-Limit: 5000\r\nX-RateLimit-Used: {used}\r\n"
              f"X-RateLimit-Remaining: {5000 - used}\r\nX-RateLimit-Reset: {reset}\r\n\r\n")
    return subprocess.CompletedProcess(args, 0 if status == 200 else 1,
                                       header + body if "-i" in args else body, "fixture error" if status != 200 else "")


def budget(args):
    return subprocess.CompletedProcess(args, 0, json.dumps(dict(resources={
        r: dict(limit=5000, used=10, remaining=4990, reset=RESET) for r in ("core", "graphql")})), "")


def raw_job(number):
    return dict(id=number, run_id=RUN_ID, run_attempt=1 if number <= 100 else 2,
                name=f"job-{number}", conclusion="skipped" if number == 3 else "cancelled" if number == 4 else "success",
                status="completed", created_at="2026-12-08T00:00:00Z",
                started_at=None if number == 3 else "2026-12-08T00:01:00Z",
                completed_at="2026-12-08T00:02:00Z", runner_name=f"runner-{number}",
                runner_id=number + 1000, runner_group_id=7, labels=["linux"], steps=[],
                check_run_url=f"https://api.github.com/repos/example/project/check-runs/{number}",
                future_sentinel=dict(keep=[number, None, "unchanged"]))


def run_dict():
    return dict(id=RUN_ID, path=".github/workflows/ci.yaml", event="push", status="completed", conclusion="success",
                created_at="2026-12-08T00:00:00Z", updated_at="2026-12-08T00:02:00Z",
                run_started_at="2026-12-08T00:00:00Z", run_attempt=2, head_sha="a" * 40,
                head_branch="main", display_title="inventory fixture")


class ReaderInventoryTests(unittest.TestCase):
    def admitted(self, clock):
        self.assertTrue(callable(getattr(reader, "admit_reading", None)), "the composed admission must exist")
        gh = reader.GitHub(None, 0, 0)
        gh.clock_ns, gh.sleep = clock.now, clock.sleep
        reader.admit_reading(gh, 80)
        return gh

    def test_G29_refusal_names_its_own_resource_and_reset(self):
        """Drive the response parser, resume pace, core projection and CLI error path, not copied messages."""
        reset = 1796731200
        for status in (403, 429):
            gh = reader.GitHub(None, 0, 0)
            gh.remaining, gh.reset = 4000, reset - 3600
            def refused(args, **kwargs):
                self.assertIn("-i", args)
                return http(args, {}, status, "legion-session", 5000, reset)
            with patch.object(reader.subprocess, "run", refused), patch.object(reader.time, "sleep"):
                with self.assertRaises(reader.Budget) as caught:
                    gh.rest(f"{ROUTE}/runs/1")
            self.assertIn("legion-session", str(caught.exception))
            self.assertIn(str(reset), str(caught.exception))
            self.assertEqual(gh.remaining, 4000, "another resource overwrote core remaining")
            self.assertEqual(caught.exception.reset, reset)
        gh = reader.GitHub(None, 0, 0)
        gh.remaining = 4000
        with patch.object(reader.subprocess, "run", lambda args, **kw: http(args, {}, used=4999)):
            gh.rest(f"{ROUTE}/runs/1")
        self.assertEqual(gh.remaining, 1)
        clock = Clock()
        gh = self.admitted(clock)
        gh.pace.note(dict(resource="core", limit=5000, used=10, remaining=4990, reset=reset), clock.now(), "fixture")
        with patch.object(reader.subprocess, "run", lambda args, **kw: http(args, {}, 429, "legion-session", 5000, reset)):
            with self.assertRaises(reader.Budget):
                gh.rest(f"{ROUTE}/runs/1")
        gh.deadline_ns = (reset - 1) * 10**9
        with patch.object(reader.subprocess, "run", side_effect=AssertionError("send during refusal hold")):
            with self.assertRaises(reader.SliceDeadline):
                gh.rest(f"{ROUTE}/runs/2")
        self.assertGreaterEqual(gh.pace.retry_until["core"], reset * 10**9)
        errors = io.StringIO()
        failure = reader.RateRefused(429, f"{ROUTE}/runs/1", "legion-session", reset)
        argv = [str(PATH), "--start", "2026-12-08T00:00:00Z", "--end", "2026-12-08T01:00:00Z"]
        with patch.object(sys, "argv", argv), patch.object(reader, "reading", side_effect=failure), \
             patch.object(reader.subprocess, "run", side_effect=AssertionError("unexpected process")), \
             patch.object(sys, "stderr", errors):
            with self.assertRaises(SystemExit) as stopped:
                reader.main()
        self.assertEqual(stopped.exception.code, 3)
        self.assertIn(f"({reset})", errors.getvalue())
        self.assertIn("legion-session", errors.getvalue())

    def test_G30_x_donor_raw_inventory_composition(self):
        jobs = [raw_job(i) for i in range(1, 102)]
        snapshot = copy.deepcopy(jobs)
        run = reader.slim_run(run_dict())
        clock, calls = Clock(), []
        gh = self.admitted(clock)
        def fake(args, **kwargs):
            path = args[-1]
            calls.append(path)
            if path == "rate_limit":
                return budget(args)
            if "/jobs?" in path:
                page = int(path.rsplit("page=", 1)[1])
                return http(args, dict(total_count=101, jobs=jobs[(page - 1) * 100:page * 100]))
            if path.endswith("/attempts/1"):
                return http(args, dict(run_started_at="2026-12-08T00:00:00Z"))
            raise AssertionError(f"unplanned call {args}")
        with tempfile.TemporaryDirectory() as root, patch.object(reader.subprocess, "run", fake):
            acquired = reader.jobs_all(gh, run)
            self.assertEqual(acquired, snapshot)
            self.assertIs(reader.jobs_all(gh, run), acquired)
            self.assertEqual(reader.jobs_of(gh, run), [reader.slim_job(j) for j in snapshot])
            source = reader.ArchiveSource(gh, root)
            first = reader.read_attempt(gh, source, run_dict(), 1, "skip_archives", 100, None)
            second = reader.read_attempt(gh, source, run_dict(), 2, "skip_archives", 100, None)
            self.assertEqual(first["inventory"] + second["inventory"], snapshot)
            self.assertTrue(first["inventory_complete"] and second["inventory_complete"])
            self.assertEqual(sum("/jobs?" in path for path in calls), 2)
            self.assertEqual(sum(path.endswith("/attempts/1") for path in calls), 1)
            analysis = reader.api_analyze([], {(RUN_ID, j["run_attempt"], j["id"]): dict(
                j, workflow_path=run.path, run_attempt_started_at="2026-12-08T00:00:00Z")
                for j in acquired if j["started_at"] and j["conclusion"] != "skipped"}, {RUN_ID: run},
                reader.when("2026-12-08T00:00:00Z"), reader.when("2026-12-08T01:00:00Z"), inventoried_runs={RUN_ID})
            exports = reader.api_replay_export(analysis, {}, None, "neutral-reader")
            self.assertEqual(len(json.loads(exports[0])["jobs"]), 100)
            self.assertEqual(jobs, snapshot, "an acquisition/projection/export mutated the raw jobs")
        gh = reader.GitHub(None, 0, 0)
        failure = reader.ApiError("derived listing refusal")
        with patch.object(gh, "rest", side_effect=failure) as sent:
            for _ in range(2):
                with self.assertRaises(reader.ApiError) as caught:
                    reader.jobs_all(gh, run)
                self.assertIs(caught.exception, failure)
            self.assertEqual(sent.call_count, 1, "a shared failure was fetched again")

    def test_G31_pagination_requires_exhaustion(self):
        self.assertTrue(callable(getattr(reader, "listing_pages", None)), "positive exhaustion parser must exist")
        jobs = [raw_job(i) for i in range(1, 102)]
        good = [dict(total_count=101, jobs=jobs[:100]), dict(total_count=101, jobs=jobs[100:])]
        self.assertEqual(reader.listing_pages(lambda p: good[p - 1], 100, "derived fixture"), jobs)
        self.assertEqual(reader.listing_pages(lambda p: dict(total_count=0, jobs=[]), 100, "empty fixture"), [])
        for attempt, filt in ((1, "latest"), (2, "all")):
            legacy, sent = reader.GitHub(None, 0, 0), []
            def good_rest(path):
                sent.append(path)
                return good[int(path.rsplit("page=", 1)[1]) - 1]
            with patch.object(legacy, "rest", good_rest):
                got = reader.jobs_of(legacy, reader.slim_run(dict(run_dict(), run_attempt=attempt)))
            self.assertEqual(got, [reader.slim_job(j) for j in jobs], "the legacy projection of a closed listing")
            self.assertEqual(sent, [f"{ROUTE}/runs/{RUN_ID}/jobs?filter={filt}&per_page=100&page={p}" for p in (1, 2)])
        bad = {
            "early empty": [good[0], dict(total_count=101, jobs=[])],
            "count changed": [good[0], dict(total_count=102, jobs=jobs[100:])],
            "short before count": [dict(total_count=101, jobs=jobs[:99])],
            "capped": [dict(total_count=1000, jobs=jobs[:100]), dict(total_count=1000, jobs=[])],
            "missing final": [good[0]],
            "malformed continuation": [good[0], dict(total_count=101, jobs=None)],
            "cyclic continuation": [good[0], dict(total_count=101, jobs=[jobs[0]])],
            "overshoot": [dict(total_count=1, jobs=jobs[:2])],
        }
        for name, pages in bad.items():
            with self.subTest(name=name):
                def page_of(page):
                    if page > len(pages):
                        raise reader.ApiError("missing derived final page")
                    return pages[page - 1]
                with self.assertRaises(reader.ApiError):
                    reader.listing_pages(page_of, 100, name)
                gh = self.admitted(Clock())
                def rest(path):
                    return page_of(int(path.rsplit("page=", 1)[1]))
                with tempfile.TemporaryDirectory() as root, patch.object(gh, "rest", rest):
                    part = reader.read_attempt(gh, reader.ArchiveSource(gh, root), run_dict(), 1,
                                               "skip_archives", 100, None)
                    self.assertFalse(part["inventory_complete"])
                    self.assertIsNone(part["inventory"])
                    self.assertTrue(any("UNKNOWN" in n[1] for n in part["notes"]))
                    with self.assertRaises(reader.ApiError):
                        reader.jobs_of(gh, reader.slim_run(run_dict()))
                    def runs_answer(path, label):
                        page = page_of(int(path.rsplit("page=", 1)[1]))
                        if page.get("jobs") is not None:
                            page = dict(total_count=page["total_count"],
                                        workflow_runs=[dict(run_dict(), id=j["id"]) for j in page["jobs"]])
                        return reader.Answer(200, {}, json.dumps(page).encode())
                    with patch.object(gh, "actions_get", runs_answer):
                        with self.assertRaises(reader.ApiError):
                            reader.list_runs_slice(gh, START * 10**9, (START + 3600) * 10**9, 100, name)
                    legacy = reader.GitHub(None, 0, 0)
                    for attempt in (1, 2):
                        unknown = []
                        legacy_run = reader.slim_run(dict(run_dict(), run_attempt=attempt))
                        with patch.object(legacy, "rest", rest):
                            with self.assertRaises(reader.ApiError):
                                reader.jobs_of(legacy, legacy_run)
                            self.assertIsNone(reader.summarize(legacy, legacy_run, unknown, {}))
                        self.assertEqual([u[0] for u in unknown], [f"run {RUN_ID}"],
                                         "an unclosed legacy listing must stay UNKNOWN, never a shorter job list")
        start, end = reader.when("2026-12-08T00:00:00Z"), reader.when("2026-12-08T01:00:00Z")
        made = [dict(run_dict(), id=i, created_at="2026-12-08T00:30:00Z") for i in range(1, 102)]
        closed = [dict(total_count=101, workflow_runs=made[:100]), dict(total_count=101, workflow_runs=made[100:])]
        listings = {"closed101": closed, "early empty": [closed[0], dict(total_count=101, workflow_runs=[])],
                    "short": [dict(total_count=101, workflow_runs=made[:99])],
                    "inconsistent count": [closed[0], dict(total_count=102, workflow_runs=made[100:])],
                    "too dense": None}
        consumers = {"list_runs": lambda gh: reader.list_runs(gh, start, end),
                     "list_mg_lookback": lambda gh: reader.list_mg_lookback(gh, start)}
        for name, pages in listings.items():
            for consumer, read in consumers.items():
                if pages is None and consumer == "list_mg_lookback":
                    continue   # its 3-hour slices are never subdivided; a dense one is "short" or "early empty"
                with self.subTest(listing=name, consumer=consumer):
                    legacy, sent = reader.GitHub(None, 0, 0), []
                    def rest(path, pages=pages):
                        sent.append(path)
                        if pages is None:   # every interval, however small, answers above the 1,000 a search lists
                            return dict(total_count=1001, workflow_runs=made[:100])
                        n = int(path.rsplit("page=", 1)[1])
                        if n > len(pages):
                            raise reader.ApiError("the derived listing has no such page")
                        return pages[n - 1]
                    with patch.object(legacy, "rest", rest):
                        if name == "closed101":
                            self.assertEqual(sorted(read(legacy)), list(range(1, 102)))
                        else:
                            with self.assertRaises(reader.ApiError):
                                read(legacy)
                    if name == "too dense":
                        self.assertLess(len(sent), 64, "an interval that cannot be split was split again")
                    elif name != "short":
                        self.assertTrue(any(p.endswith("&page=2") for p in sent), "the second page was not read")
                    if name == "closed101" and consumer == "list_runs":
                        self.assertEqual(sent, [f"{ROUTE}/runs?created=2026-12-08T00:00:00Z..2026-12-08T01:00:00Z"
                                                f"&per_page=100&page={n}" for n in (1, 2)])

    def test_G39_no_donor_reset_spread_spacing(self):
        clock, calls = Clock(), []
        gh = self.admitted(clock)
        def fake(args, **kwargs):
            calls.append((args[-1], clock.now()))
            if args[-1] == "rate_limit":
                return budget(args)
            return http(args, {}, resource="graphql" if args[2] == "graphql" else "core",
                        cost=2 if args[2] == "graphql" else None)
        with patch.object(reader.subprocess, "run", fake):
            for number in range(5):
                gh.rest(f"{ROUTE}/runs/{number + 1}")
            self.assertEqual(len({at for _, at in calls}), 1, "the donor's reset-spread spacing survived")
            self.assertEqual(clock.sleeps, [])
            self.assertEqual(sum(path == "rate_limit" for path, _ in calls), 1)
            for resource in ("core", "graphql"):
                gh.pace.stale.add(resource)
            gh.rest(f"{ROUTE}/runs/20")
            self.assertEqual(calls[-2][0], "rate_limit", "a stale resource sent without a probe")
            before = len(calls)
            with self.assertRaises(reader.CapBreach):
                gh.graphql(reader.SEARCH, cache=False, q="repo:example/project")
            self.assertGreater(len(calls), before)
        for held in ("primary", "rolling", "outstanding"):
            with self.subTest(held=held):
                clock = Clock()
                gh = self.admitted(clock)
                gh.deadline_ns = clock.now() + 10**9
                gh.pace.note(dict(resource="core", limit=5000, used=4000 if held == "primary" else 10,
                                  remaining=1000 if held == "primary" else 4990, reset=RESET), clock.now(), "fixture")
                if held != "primary":
                    gh.admission.entries = [dict(admission_id="held", resource="core", admitted_ns=clock.now(),
                        latest_send_ns=clock.now() + 120 * 10**9, request_start_ns=None if held == "outstanding" else clock.now(),
                        reserved_units=999, final_units=None)]
                with patch.object(reader.subprocess, "run", side_effect=AssertionError("send past a bound")):
                    with self.assertRaises(reader.SliceDeadline):
                        gh.rest(f"{ROUTE}/runs/99")

    def test_G40_legacy_retry_and_controller_preservation(self):
        """Pinned controller executable is checked externally; no fixture/baseline code is shipped in public CI."""
        for kind in ("rest", "graphql"):
            with self.subTest(kind=kind):
                gh = reader.GitHub(None, 0, 0)
                gh.remaining = 10000
                attempts, sleeps = [], []
                def fake(args, **kwargs):
                    attempts.append(list(args))
                    if kind == "rest":
                        return http(args, {} if len(attempts) < 4 else dict(ok=True),
                                    status=503 if len(attempts) < 4 else 200)
                    return subprocess.CompletedProcess(args, 1 if len(attempts) < 4 else 0,
                        json.dumps(dict(errors=[dict(type="TRANSIENT")])) if len(attempts) < 4 else
                        json.dumps(dict(data=dict(rateLimit=dict(cost=1, remaining=4999)))), "transient")
                with patch.object(reader.subprocess, "run", fake), patch.object(reader.time, "sleep", sleeps.append):
                    if kind == "rest":
                        self.assertEqual(gh.rest(f"{ROUTE}/runs/1"), dict(ok=True))
                    else:
                        self.assertIn("data", gh.graphql(reader.SEARCH, cache=False, q="repo:example/project"))
                self.assertEqual(len(attempts), 4)
                self.assertEqual(sleeps, [5, 10, 15])
                self.assertTrue(all(a[:2] == ["gh", "api"] for a in attempts))

    def test_G41_rate_limit_probe_counts_as_own_call(self):
        for admitted in (False, True):
            with self.subTest(admitted=admitted):
                gh = self.admitted(Clock()) if admitted else reader.GitHub(None, 0, 0)
                calls = []
                def fake(args, **kwargs):
                    calls.append(args)
                    return budget(args)
                with patch.object(reader.subprocess, "run", fake):
                    gh.rate_limit()
                self.assertEqual(len(calls), 1)
                self.assertEqual(getattr(gh, "rate_calls", 0), 1, "the free probe is still one physical call")
                self.assertEqual(len(gh.own), 1)
                self.assertEqual(gh.own[0]["route"], "/rate_limit")
                self.assertEqual(gh.own[0]["primary_units"], 0)
                self.assertEqual(reader.api_own(gh, None)["rate"], 1)

    def test_computed_report_fields_have_closed_grammars(self):
        text = reader.one_item_part()
        part = reader.parse_part(text)
        window = part["items"][0]["read_window"]
        progress = {"item-1": dict(slices=[dict(window, state="complete", unreadable_jobs=0)])}
        report = json.loads(reader.write_run_report("1", 1, text, progress))
        self.assertIsNone(reader.check_report(report, part))
        bad = []
        for value in ("private input label", "dispatch://EXAMPLE/artifact/report", ""):
            doc = copy.deepcopy(report)
            doc["continues"] = dict(run_id=value, run_attempt=1)
            bad.append(doc)
        doc = copy.deepcopy(report)
        doc["items"][0]["unreadable_jobs"] = False
        bad.append(doc)
        doc = copy.deepcopy(report)
        doc["items"][0]["extra"] = "private input label"
        bad.append(doc)
        for doc in bad:
            with self.subTest(case=bad.index(doc)):
                self.assertIsNotNone(reader.check_report(doc, part))

    def test_part_class_id_uses_opaque_closed_grammar(self):
        part = json.loads(reader.one_item_part())
        for value in ("UpperCase", "private input label", "dispatch://EXAMPLE/artifact/source", "a" * 33, ""):
            with self.subTest(value=value):
                doc = copy.deepcopy(part)
                doc["items"][0]["selection"]["classes"][0]["class_id"] = value
                with self.assertRaises(ValueError):
                    reader.parse_part(reader.jcs(doc).decode())
        for value in ("merge-group", "pr-sample", "a", "a0-"):
            doc = copy.deepcopy(part)
            doc["items"][0]["selection"]["classes"][0]["class_id"] = value
            self.assertEqual(reader.parse_part(reader.jcs(doc).decode()), doc)

    def test_part_event_and_workflow_path_grammars(self):
        part = json.loads(reader.one_item_part())
        cases = [("events", ["private event label"]), ("events", ["unknown_event"]), ("events", ["LEGION-17"]),
                 ("events", ["pull_request_comment"]), ("events", ["dispatch://EXAMPLE/event"]), ("events", []),
                 ("workflow_paths", ["private source"]), ("workflow_paths", [".github/workflows/nested/ci.yaml"]),
                 ("workflow_paths", ["https://example.test/ci.yaml"]), ("workflow_paths", [""])]
        for field, value in cases:
            with self.subTest(field=field, value=value):
                doc = copy.deepcopy(part)
                doc["items"][0]["selection"]["classes"][0][field] = value
                with self.assertRaises(ValueError):
                    reader.parse_part(reader.jcs(doc).decode())
        for paths in (None, [], [".github/workflows/LEGION-17.yaml"]):
            doc = copy.deepcopy(part)
            doc["items"][0]["selection"]["classes"][0]["workflow_paths"] = paths
            self.assertEqual(reader.parse_part(reader.jcs(doc).decode()), doc)
        # The events this repository's own workflows trigger on, and image_version, which the cited page documents.
        for event in ("delete", "merge_group", "pull_request", "pull_request_review", "pull_request_target", "push",
                      "schedule", "workflow_call", "workflow_dispatch", "workflow_run", "image_version"):
            doc = copy.deepcopy(part)
            doc["items"][0]["selection"]["classes"][0]["events"] = [event]
            self.assertEqual(reader.parse_part(reader.jcs(doc).decode()), doc)

    def test_upload_checks_exact_held_credential_values(self):
        self.assertTrue(callable(getattr(reader, "check_upload", None)), "every artifact upload needs its value gate")
        held = dict(GH_TOKEN="job-held-sentinel-a", GITHUB_TOKEN="job-held-sentinel-b",
                    ACTIONS_RUNTIME_TOKEN="runtime-held-sentinel", ACTIONS_ID_TOKEN_REQUEST_TOKEN="oidc-held-sentinel")
        with tempfile.TemporaryDirectory() as root:
            artifact = Path(root, "artifact.json")
            artifact.write_bytes(b'{"name":"build (JDK-17)","head_branch":"legion/LEGION-17"}')
            reader.check_upload(root, held)
            for value in held.values():
                with self.subTest(credential=list(held.values()).index(value)):
                    artifact.write_bytes(b"x" * 65534 + value.encode() + b"end")
                    with self.assertRaises(ValueError) as caught:
                        reader.check_upload(root, held)
                    self.assertNotIn(value, str(caught.exception))
                    errors = io.StringIO()
                    with patch.dict(os.environ, held, clear=True), patch.object(sys, "stderr", errors), \
                         patch.object(sys, "argv", [str(PATH), "--check-upload", root]):
                        with self.assertRaises(SystemExit) as stopped:
                            reader.main()
                    self.assertEqual(stopped.exception.code, 1)
                    self.assertNotIn(value, errors.getvalue())
            artifact.write_bytes(b"public GitHub text without a held value")
            reader.check_upload(root, held)
            Path(root, ".hidden").write_text(held["GH_TOKEN"])
            Path(root, ".ignored").mkdir()
            Path(root, ".ignored", "nested").write_text(held["ACTIONS_RUNTIME_TOKEN"])
            reader.check_upload(root, held)   # upload-artifact's default excludes both

    def test_upload_checks_packed_and_uncompressed_members(self):
        held = {"GH_TOKEN": "held-value-inside-compression"}
        with tempfile.TemporaryDirectory() as root:
            path = Path(root, "source.gz")
            path.write_bytes(gzip.compress(("source " + held["GH_TOKEN"]).encode()))
            with self.assertRaises(ValueError):
                reader.check_upload(root, held)
            path.unlink()
            path = Path(root, "source.zip")
            with zipfile.ZipFile(path, "w", compression=zipfile.ZIP_DEFLATED) as archive:
                archive.writestr("source.json", ("source " + held["GH_TOKEN"]).encode())
            with self.assertRaises(ValueError):
                reader.check_upload(root, held)
            with zipfile.ZipFile(path, "w", compression=zipfile.ZIP_DEFLATED) as archive:
                archive.writestr("nested.gz", gzip.compress(held["GH_TOKEN"].encode()))
            with self.assertRaises(ValueError):
                reader.check_upload(root, held)
            path.unlink()
            packed = io.BytesIO()
            with gzip.GzipFile(filename=held["GH_TOKEN"], fileobj=packed, mode="wb") as gz:
                gz.write(b"no credential in the uncompressed member")
            Path(root, "metadata.gz").write_bytes(packed.getvalue())
            with self.assertRaises(ValueError):
                reader.check_upload(root, held)

    def test_upload_checks_the_job_tokens_basic_forms(self):
        """actions/checkout writes base64("x-access-token:" + token) into git's config. The check derives that form
        from each non-empty job-token spelling, GH_TOKEN and GITHUB_TOKEN, never from the runtime or OIDC token."""
        held = dict(GH_TOKEN="job-basic-sentinel-a", GITHUB_TOKEN="job-basic-sentinel-b",
                    ACTIONS_RUNTIME_TOKEN="runtime-basic-sentinel", ACTIONS_ID_TOKEN_REQUEST_TOKEN="oidc-basic-sentinel")
        basic = lambda value: base64.b64encode(b"x-access-token:" + value.encode())

        def zipped(members):
            packed = io.BytesIO()
            with zipfile.ZipFile(packed, "w", compression=zipfile.ZIP_DEFLATED) as archive:
                for name, data in members.items():
                    archive.writestr(name, data)
            return packed.getvalue()
        with tempfile.TemporaryDirectory() as root:
            artifact = Path(root, "artifact.bin")
            for name in ("GH_TOKEN", "GITHUB_TOKEN"):
                form = basic(held[name])
                # The plain copy straddles a 64 KiB read: only an overlap as long as the form finds it.
                for kind, data in (("plain", b"x" * (65536 - 30) + form + b"end"),
                                   ("gzip", gzip.compress(b"extraheader " + form)),
                                   ("zip", zipped({"config": b"AUTHORIZATION: basic " + form})),
                                   ("nested", zipped({"inner.gz": gzip.compress(form)}))):
                    with self.subTest(credential=name, form=kind):
                        artifact.write_bytes(data)
                        with self.assertRaises(ValueError) as caught:
                            reader.check_upload(root, held)
                        self.assertNotIn(held[name], str(caught.exception))
                        self.assertNotIn(form.decode(), str(caught.exception))
            for name in ("ACTIONS_RUNTIME_TOKEN", "ACTIONS_ID_TOKEN_REQUEST_TOKEN"):
                with self.subTest(underived=name):
                    artifact.write_bytes(basic(held[name]))
                    reader.check_upload(root, held)
            artifact.write_bytes(basic(""))   # an empty job token derives no value
            reader.check_upload(root, dict(held, GH_TOKEN="", GITHUB_TOKEN=""))

    def test_upload_refuses_a_symbolic_link_root_with_or_without_a_trailing_slash(self):
        """A linked root is refused before any member name is read. Otherwise the walk and the name check keep the
        uploader's exact spelling, trailing slash included."""
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp, "target")
            target.mkdir()
            Path(target, "index.json").write_text("{}")
            reader.check_upload(str(target) + "/", {}, artifact_name="ci-reading-report")
            Path(target, "unlisted.json").write_text("{}")   # the name check refuses it if names are read first
            Path(tmp, "link").symlink_to(target, target_is_directory=True)
            Path(tmp, "file-link").symlink_to(Path(target, "index.json"))
            for root in ("link", "link/", "link//", "file-link"):
                for name in (None, "ci-reading-report"):
                    with self.subTest(root=root, artifact_name=name):
                        with self.assertRaises(ValueError) as caught:
                            reader.check_upload(os.path.join(tmp, root), {}, artifact_name=name)
                        self.assertIn("symbolic link", str(caught.exception))
            errors = io.StringIO()
            argv = [str(PATH), "--check-upload", os.path.join(tmp, "link") + "/", "--artifact-name", "ci-reading-report"]
            with patch.object(sys, "stderr", errors), patch.object(sys, "argv", argv):
                with self.assertRaises(SystemExit) as stopped:
                    reader.main()
            self.assertEqual(stopped.exception.code, 1)
            self.assertIn("symbolic link", errors.getvalue())

    def test_upload_refuses_a_nested_symbolic_link_at_any_depth(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp, "upload")
            deep = Path(root, "a", "b")
            deep.mkdir(parents=True)
            Path(root, "index.json").write_text("{}")
            outside = Path(tmp, "outside.json")
            outside.write_text("{}")
            for kind, target in (("file", outside), ("directory", Path(tmp))):
                link = Path(deep, "link")
                link.symlink_to(target, target_is_directory=kind == "directory")
                for spelling in (str(root), str(root) + "/"):
                    with self.subTest(kind=kind, trailing_slash=spelling.endswith("/")):
                        with self.assertRaises(ValueError) as caught:
                            reader.check_upload(spelling, {})
                        self.assertIn("symbolic link", str(caught.exception))
                link.unlink()
            reader.check_upload(str(root) + "/", {})

    def test_diagnostic_template_table_matches_writers(self):
        table = diagnostics.load_table()
        source = PATH.read_text()
        self.assertEqual(table, diagnostics.extract(source))
        before = 'reasons.append("job_close observation_digest differs")'
        self.assertEqual(source.count(before), 1)
        changed = source.replace(before, 'reasons.append("job_close observation_digest changed")')
        self.assertNotEqual(table, diagnostics.extract(changed), "a writer change needs a new delivered table")

    def test_diagnostic_fields_match_template_table(self):
        table = diagnostics.load_table()
        matcher = diagnostics.Matcher(table)
        for group in (table["fields"], table["sub_grammars"]):
            for name, rows in group.items():
                self.assertTrue(rows, name + " has no templates")
                for row in rows:
                    with self.subTest(field=name, writer=row["writer"], template=row["template"]):
                        text, context = matcher.example(row)
                        self.assertTrue(matcher.match_row(row, text, context), "a template's typed positive case failed")
        self.assertTrue(callable(getattr(reader, "check_diagnostics", None)), "artifact readers must enforce the table")
        good = dict(own_requests=[dict(label="GET /rate_limit", route="/rate_limit", n=1, error=None)], admission=[],
                    waits=[], recovery=None)
        reader.check_diagnostics("state", good)
        for label in ("not a writer template", "GET /repos/cybermonklabs/legion/actions/runs/dispatch://EXAMPLE",
                      "GET /repos/cybermonklabs/legion/actions/runs/LEGION-17"):
            bad = copy.deepcopy(good)
            bad["own_requests"][0]["label"] = label
            with self.assertRaises(ValueError):
                reader.check_diagnostics("state", bad)
        route = f"/{ROUTE}/jobs/7001/logs"
        call = dict(n=1, admission_id="123-a1-s1-1", route=route, label="GET " + route, error="fixture gh failure")
        state = dict(own_requests=[call])
        note = "UNKNOWN job 7001: log unreadable (the log of job 7001 was refused: fixture gh failure)"
        part = dict(kind="attempt", notes=[[7001, note]], entries=[], inventory=[])
        reader.check_diagnostics("part", part, state=state)
        forged = dict(part, notes=[[7001, note.replace("fixture gh failure", "a different call's failure")]])
        with self.assertRaises(ValueError):
            reader.check_diagnostics("part", forged, state=state)
        other = dict(call, n=2, admission_id="123-a1-s1-2", error="a different call's failure")
        state["own_requests"].append(other)
        with self.assertRaises(ValueError):
            reader.check_diagnostics("part", part, state=state)
        with self.assertRaises(ValueError):
            reader.check_diagnostics("part", forged, state=state)
        identity = dict(n=1, admission_id=call["admission_id"])
        reader.check_diagnostics("part", part, state=state, call_identity=identity)
        with self.assertRaises(ValueError):
            reader.check_diagnostics("part", forged, state=state, call_identity=identity)

    def test_artifact_and_member_names_use_delivered_templates(self):
        matcher = diagnostics.Matcher(diagnostics.load_table())
        matcher.check_names("ci-reading-state-a1-s8", ["state.json", "parts/" + "a" * 64 + ".json"])
        with self.assertRaises(ValueError):
            matcher.check_names("not-a-reader-artifact", ["state.json"])
        with self.assertRaises(ValueError):
            matcher.check_names("ci-reading-state-a1-s8", ["unlisted.json"])
        with tempfile.TemporaryDirectory() as root:
            Path(root, "index.json").write_text("{}")
            reader.check_upload(root, {}, artifact_name="ci-reading-report")
            with self.assertRaises(ValueError):
                reader.check_upload(root, {}, artifact_name="not-a-reader-artifact")
            Path(root, "unlisted.json").write_text("{}")
            with self.assertRaises(ValueError):
                reader.check_upload(root, {}, artifact_name="ci-reading-report")

    def test_github_origin_fields_survive_export_and_report_part(self):
        self.assertTrue(callable(getattr(reader, "check_upload", None)), "the upload gate must not ban public shapes")
        github_origin_round_trip(self, "build (JDK-17)", "legion/LEGION-17",
                                 "fix: handle LEGION-17 unchanged\n\nbody names LEGION-18")


def github_origin_round_trip(case, job_name, head_branch, message):
    """Carry a GitHub job name, head_branch and commit message (GitHub's display_title of a push run) through the
    retained run projection, the slice part, the replay exports and the upload check, byte for byte. A private pod
    fixture calls this with deployment-shaped keys that the repository's own text must not hold."""
    job = dict(raw_job(1), name=job_name)
    raw = dict(run_dict(), run_attempt=1, head_branch=head_branch, display_title=message.split("\n", 1)[0],
               head_commit=dict(message=message))
    run = reader.slim_run_dict(raw)
    gh = reader.GitHub(None, 0, 0)
    with tempfile.TemporaryDirectory() as root, patch.object(gh, "rest", return_value=dict(total_count=1, jobs=[job])):
        part = reader.read_attempt(gh, reader.ArchiveSource(gh, root), run, 1, "skip_archives", 100, None)
        stored = reader.get_part(root, reader.put_part(root, dict(parts={}), part))
        case.assertEqual(stored["run"]["head_branch"], head_branch)
        case.assertEqual(stored["run"]["display_title"], raw["display_title"])
        case.assertEqual([j["name"] for j in stored["inventory"]], [job_name])
        analysis = reader.api_analyze([], {(RUN_ID, 1, 1): dict(job, workflow_path=run["path"])},
            {RUN_ID: reader.slim_run(run)}, reader.when("2026-12-08T00:00:00Z"),
            reader.when("2026-12-08T01:00:00Z"), inventoried_runs={RUN_ID})
        manifest, bindings, reference = reader.api_replay_export(analysis, {}, None, "neutral-reader")
        case.assertEqual(json.loads(bindings)["jobs"][0]["job_name"], job_name)
        for name, data in (("traces.json", manifest), ("bindings.json", bindings), ("reference.jsonl", reference)):
            Path(root, name).write_bytes(data)
        reader.check_upload(root, {"GH_TOKEN": "a-different-held-sentinel"})
        return stored, bindings


if __name__ == "__main__":
    unittest.main()
