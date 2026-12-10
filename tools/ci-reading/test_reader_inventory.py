#!/usr/bin/env python3
"""Offline acquisition/admission contracts. CI_READING_UNDER_TEST selects an external composition oracle for red runs.

Every response here is derived test data, not a captured GitHub answer.
The process seam replaces every API client; changed-file controls use runtime local Git repositories only.
"""
import base64
import copy
import gzip
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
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


class ChangedFileFixture:
    """A merged PR, retained writer answers and an empty verifier checkout with a local bare origin."""

    def __init__(self, root, fallback=False):
        self.source, self.checkout, self.origin = [os.path.join(root, name) for name in ("source", "check", "origin.git")]
        for path in (self.source, self.checkout, self.origin):
            os.makedirs(path)
        self.git = reader.init_repo(self.source)
        paths = ["a/a.test.sh", "m/a.test.sh", "v/a.test.sh", "z/a.test.sh", "old/a.test.sh", "main/a.test.sh"]
        for path in paths:
            Path(self.source, path).parent.mkdir(parents=True, exist_ok=True)
            Path(self.source, path).write_text("zero\n")
        self.base = self.commit("base")
        if fallback:
            self.git("checkout", "-q", "-b", "old-head")
            Path(self.source, paths[0]).write_text("one\n")
            old_head = self.commit("old head")
        self.git("checkout", "-q", "-b", "topic", self.base)
        Path(self.source, "old/a.test.sh").write_text("one\n")
        self.h = self.commit("head at group creation")
        for path in paths[:4]:
            Path(self.source, path).write_text("one\n")
        self.commit("change the named tests")
        Path(self.source, "v/a.test.sh").write_text("zero\n")
        self.commit("revert one test")
        self.git("checkout", "-q", "main")
        Path(self.source, "main/a.test.sh").write_text("one\n")
        self.commit("main changes a matching file")
        self.git("checkout", "-q", "topic")
        self.git("merge", "-q", "--no-ff", "main", "-m", "merge main into topic")
        self.head = self.git("rev-parse", "HEAD").strip()
        self.git("update-ref", "refs/remotes/pull/7/head", self.head)
        self.git("checkout", "-q", "main")
        self.git("merge", "-q", "--squash", "topic")
        self.merge = self.commit("squash topic")
        if fallback:
            self.h = old_head
        self.git("init", "--bare", "-q", self.origin)
        for oid in (self.merge, self.head, self.h):
            self.git("--git-dir=" + self.origin, "fetch", "--no-tags", "--quiet", self.source, oid)
        self.check_git = reader.init_repo(self.checkout)
        self.check_git("remote", "add", "origin", self.origin)
        self.files = {}
        self.start, self.end = reader.when("2026-12-01T00:00:00Z"), reader.when("2026-12-01T03:00:00Z")
        run = lambda number, event, sha, at, branch: dict(
            run_dict(), id=number, run_attempt=1, event=event, head_sha=sha, head_branch=branch, created_at=at,
            updated_at=at, run_started_at=at)
        runs = [run(11, "pull_request", self.h, "2026-12-01T00:05:00Z", "topic"),
                run(12, "merge_group", "b" * 40, "2026-12-01T00:20:00Z", "gh-readonly-queue/main/pr-7-" + "c" * 40),
                run(13, "pull_request", self.head, "2026-12-01T01:00:00Z", "topic")]
        self.retain(f"{reader.R}/runs?created={reader.iso(self.start)}..{reader.iso(self.end)}&per_page=100&page=1",
                    dict(total_count=len(runs), workflow_runs=runs))
        for i in range(int(reader.LOOKBACK / reader.SLICE)):
            a = self.start - reader.LOOKBACK + i * reader.SLICE
            b = a + reader.SLICE - reader.timedelta(seconds=1)
            self.retain(f"{reader.R}/workflows/ci.yaml/runs?event=merge_group&created={reader.iso(a)}..{reader.iso(b)}&per_page=100&page=1",
                        dict(total_count=0, workflow_runs=[]))
        self.job_id = reader.CONTROL_OWN[0]
        job = dict(raw_job(self.job_id), run_id=12, run_attempt=1, name="build", conclusion="failure",
                   created_at="2026-12-01T00:21:00Z", started_at="2026-12-01T00:22:00Z",
                   completed_at="2026-12-01T00:29:00Z")
        self.retain(f"{reader.R}/runs/12/jobs?filter=all&per_page=100&page=1", dict(total_count=1, jobs=[job]))
        self.pr = dict(number=7, state="MERGED", mergedAt="2026-12-01T02:00:00Z", baseRefName="main", headRefName="topic",
                       reviews=dict(nodes=[]), commits=dict(nodes=[dict(commit=dict(oid=self.head, checkSuites=dict(nodes=[])))]),
                       timelineItems=dict(pageInfo=dict(hasNextPage=False, endCursor=None), nodes=[
                           dict(__typename="RemovedFromMergeQueueEvent", createdAt="2026-12-01T00:30:00Z",
                                reason="FAILED_CHECKS", actor=dict(login="public-user")),
                           dict(__typename="MergedEvent", createdAt="2026-12-01T02:00:00Z", commit=dict(oid=self.merge))]))
        self.pr_key = "graphql\n" + reader.PR_FIELDS + " fixture\n{}"
        self.sync_pr()
        self.log = b"##[group]a.test.sh: exit 1\n"
        self.files[f"logs/{self.job_id}.log.gz"] = gzip.compress(self.log, mtime=0)
        gh = reader.GitHub(None, 0, 0)
        gh.git = reader.LocalGit(self.source)
        gh.pr_facts[7] = dict(base="main", merged=True, merge_commit=self.merge)
        self.changed = reader.pushed_files(gh, 7, self.h, self.head)
        self.evidence = reader.follows_head_decision(False, False, None, self.changed,
                                                   reader.log_signatures(self.log.decode().splitlines())[0], set())
        self.line = f"  - #7 2026-12-01T00:30:00Z, run 12, job {self.job_id} (`build`), {self.evidence}"
        self.control = f"- job {self.job_id}: #7, the entry's own fault (test), {self.evidence}"
        self.state = reader.new_state({}, 9999, 1, "a" * 40, [])
        self.part = dict(kind="merge_path", window_id="a" * 64, start=reader.iso(self.start), end=reader.iso(self.end),
                         markdown=self.line + "\n" + self.control, merged_changes=None, unknown=[])
        self.expected = dict(repository=reader.REPO, workflow=reader.READER_WORKFLOW, format=reader.ACTIONS_STATE_FORMAT,
                             run_id="9999", run_attempt=1, source_revision="a" * 40)

    def commit(self, message):
        self.git("add", "-A")
        self.git("commit", "-q", "-m", message)
        return self.git("rev-parse", "HEAD").strip()

    def retain(self, key, value):
        member = "gh-cache/" + reader.hashlib.sha1(key.encode()).hexdigest() + ".json"
        self.files[member] = reader.json_bytes(value)

    def sync_pr(self):
        self.retain(self.pr_key, dict(data=dict(repository=dict(p7=self.pr))))

    def packed(self, markdown=None):
        files = dict(self.files)
        part = dict(self.part, markdown=self.part["markdown"] if markdown is None else markdown)
        data = reader.json_bytes(part)
        digest = reader.sha_tag(data)
        member = "parts/" + digest[7:] + ".json"
        files[member] = data
        state = dict(self.state, parts={digest: "merge_path"})
        files["state.json"] = reader.json_bytes(state)
        files["manifest.json"] = reader.json_bytes(dict(schema_version=1, format=reader.ACTIONS_STATE_FORMAT,
            run_id="9999", run_attempt=1, state_sha256=reader.sha_tag(files["state.json"]), parts={digest: member}))
        return files

    def local_origin(self):
        """Test-only seam: this subclass is never selected by production code or an environment/CLI input."""
        expected = self.origin
        class LocalOriginGit(reader.FixedCommitGit):
            def check_origin(self):
                if self.git("remote", "get-url", "--all", "origin").splitlines() != [expected]:
                    raise reader.ApiError("the test origin is not its generated bare repository")
        return patch.object(reader, "FixedCommitGit", LocalOriginGit)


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

    def test_line_templates_have_typed_examples_bound_in_their_own_artifact(self):
        """Every extracted line template of both renderings, with valid typed values and a source its own artifact
        (or its run attempt's bound states) holds, passes as one line; a template that needs a source its artifact
        cannot hold is an owner fault the table lists, and its line fails even where every other source is present."""
        table = diagnostics.load_table()
        matcher = diagnostics.Matcher(table)
        parts = {"part-run", "part-inventory", "part-entry", "part-ceiling"}
        faults = {(u["rendering"], u["slot_type"]) for u in table["unbound_slots"]}
        passed = refused = 0
        for name, spec in table["line_templates"].items():
            kinds = set(spec["documents"]) | (parts | {"state-identity"} if spec["bound_states"] else set())
            rows = spec["rows"]
            self.assertTrue(rows, name + " has no line templates")
            for row in rows:
                with self.subTest(rendering=name, template=row["template"], writers=row["sources"][:1]):
                    self.assertTrue(row["sources"], "a line template names no writer line")
                    try:
                        text, context = matcher.example(row, kinds, spec["validated"])
                    except ValueError:
                        reach = {t for kind in row["slots"].values() for t in line_slot_types(table, kind)}
                        self.assertTrue({kind for rendering, kind in faults if rendering == name} & reach,
                                        "a template with no source in its artifact is not listed as an owner fault")
                        refused += 1
                        try:
                            text, context = matcher.example(row)
                        except ValueError:
                            continue   # an unbound slot: no value of any artifact can fill it
                        own = diagnostics.source_context(
                            context["calls"], [{"public-value": "public-value"}],
                            documents=[d for d in context["documents"] if d[0] in kinds], validated=context["validated"])
                        with self.assertRaises(ValueError):
                            matcher.check_line(name, text, own)
                        continue
                    matcher.check_line(name, text, context)
                    passed += 1
        self.assertGreater(passed, refused)

    def test_rendered_lines_refuse_unmatched_private_and_unbound_text(self):
        """The three required failures on a real merge reading: an inserted line no writer builds, a slot holding a
        private-origin issue key or dispatch:// reference, and a GitHub-text slot no retained answer holds."""
        matcher = diagnostics.Matcher(diagnostics.load_table())
        name = "parts[kind=merge_path].markdown"
        with tempfile.TemporaryDirectory() as root:
            ctx, fixed = acceptance_flow(root, start="2026-12-01T00:00:00Z", end="2026-12-01T03:00:00Z", logs="skip")
            state = reader.load_closed(fixed, ctx.run_id, ctx.run_attempt)   # its merge reading's lines are checked
            parts = {digest: reader.get_part(fixed, digest) for digest in state["parts"]}
            merge = next(p for p in parts.values() if p["kind"] == "merge_path")
            context = reader.diagnostic_context(state, directory=fixed, parts=parts)
            markdown = merge["markdown"]
            matcher.check_lines(name, markdown, context)
            self.assertIn("| build |", markdown, "the real merge reading names no job")
            planted = {
                "inserted line": markdown.replace("\n## UNKNOWN\n", "\nan inserted line no writer builds\n## UNKNOWN\n"),
                "issue key in a GitHub-text slot": markdown.replace("| build |", "| LEGION-17 |"),
                "dispatch reference in a GitHub-text slot": markdown.replace("| build |", "| dispatch://EXAMPLE/artifact/x |"),
                "issue key in a typed slot": markdown.replace("- This read (at read time): ", "- This read (at read time): LEGION-17 "),
                "GitHub text no retained answer holds": markdown.replace("| build |", "| deploy |"),
                "a final newline": markdown + "\n",
            }
            for why, text in planted.items():
                with self.subTest(control=why):
                    self.assertNotEqual(text, markdown)
                    with self.assertRaises(ValueError):
                        matcher.check_lines(name, text, context)
            # The same job name passes only while a retained answer or part of the artifact holds it.
            bare = reader.diagnostic_context(state, parts={})
            with self.assertRaises(ValueError):
                matcher.check_lines(name, markdown, bare)

    def test_line_matching_two_writer_lines_is_ambiguous(self):
        table = copy.deepcopy(diagnostics.load_table())
        name = "parts[kind=merge_path].markdown"
        rows = table["line_templates"][name]["rows"]
        original = next(r for r in rows if r["template"] == "## UNKNOWN")
        twin = dict(template="## {s0}", slots={"s0": "window_status"},
                    sources=[dict(writer="another_writer", expression="f'## {window_status(w)}'")])
        rows.append(twin)
        with self.assertRaises(ValueError) as caught:
            diagnostics.Matcher(table).check_lines(name, "## UNKNOWN")
        self.assertIn("more than one writer line", str(caught.exception))
        twin["sources"] = list(original["sources"])   # two typings of one writer line are one template
        diagnostics.Matcher(table).check_lines(name, "## UNKNOWN")

    def test_full_mode_reading_binds_to_its_run_attempts_closed_states(self):
        """A full-mode reading.md with an observed job and the reading job's own acceptance identity passes, bound to
        the verified closed state at the read job's fixed path and, alike, to the state a validator's own listing of
        the run gives, through the shared validator; the six state-binding failures, the read job's seventh (a
        fixed-path state of another attempt or revision) and the slice-job controls each fail."""
        with tempfile.TemporaryDirectory() as root:
            ctx, fixed = acceptance_flow(root, execution_input=reader.one_item_part())
            state = reader.load_closed(fixed, ctx.run_id, ctx.run_attempt)
            self.assertEqual((state["identity"]["mode"], state["identity"]["job"]), ("acceptance", "slice-1"))
            window = next(w for w in state["windows"] if w["read_mode"] == "full")
            md, detail, coverage, analysis = reader.render_window(window, state, fixed)
            observed = [j for j in analysis["jobs"] if j["rows"]]
            self.assertTrue(observed, "the window holds no observed job")
            key, own = observed[0]["job_key"], state["own_requests"]
            for text in (key, "actions_repository:1", "job slice-1's"):
                self.assertIn(text, md)
            outcomes = json.loads(ctx.planned_outcomes)
            check = lambda bound, text=md: diagnostics.check_bound_reading(text, detail, coverage, own, bound)
            states = os.path.join(root, "states")
            expected, slices, found = reader.fixed_path_states(states, ctx, outcomes)
            bound = diagnostics.bind_closed_states(expected, slices, found)
            self.assertEqual([(r["slice"], r["artifact"], r["path"], r["bound"]) for r in bound[1]],
                             [(1, "ci-reading-state-a1-s1", fixed, True)])
            check(bound)
            self.assertTrue(diagnostics.binding_lines(bound[1])[0].endswith(": bound"))
            planted = {
                "a job_key no bound part holds": md.replace(key, ".github/workflows/ci.yaml:LEGION-17"),
                "a budget owner no bound part holds": md.replace("actions_repository:1", "actions_repository:2"),
                "the fixture job id slice": md.replace("job slice-1's", "job slice's"),
                "a valid slice job id the state does not name": md.replace("job slice-1's", "job slice-2's"),
            }
            for why, text in planted.items():
                with self.subTest(control=why):
                    self.assertNotEqual(text, md)
                    with self.assertRaises(ValueError):
                        check(bound, text)
            with self.assertRaises(ValueError):
                diagnostics.check_reading(md, detail, coverage, own)   # no bound state at all
            artifact = dict(id=11, name="ci-reading-state-a1-s1", expired=False,
                            workflow_run=dict(id=int(ctx.run_id), head_sha=ctx.revision))
            blob = zip_directory(fixed)
            def listed(listing, data=blob, run=expected):
                return diagnostics.bind_closed_states(run, [1], diagnostics.listed_states(
                    run, [1], listing, lambda a: unzip(data)))
            check(listed([artifact]))   # the listing-based validator binds through the same code
            other = dict(expected, source_revision="c" * 40)
            failures = {
                "a state of the same name from another run": listed(
                    [dict(artifact, workflow_run=dict(id=int(ctx.run_id) + 1, head_sha=ctx.revision))]),
                "a state of the same name from another attempt": listed(
                    [dict(artifact, name="ci-reading-state-a2-s1")], run=dict(expected, run_attempt=2)),
                "a part whose bytes differ from its recorded digest": listed([artifact], data=zip_directory(
                    fixed, change=corrupt_part)),
                "another source revision": listed(
                    [dict(artifact, workflow_run=dict(id=int(ctx.run_id), head_sha="c" * 40))], run=other),
                "a missing state": listed([]),
                "an expired state": listed([dict(artifact, expired=True)]),
                "a part that fails its own field rules": listed([artifact], data=zip_directory(
                    fixed, change=unwritten_note)),
            }
            for why, refused in failures.items():
                with self.subTest(control=why):
                    self.assertFalse(refused[1][0]["bound"])
                    with self.assertRaises(ValueError):
                        check(refused)
            # The read job's own control: its fixed path holds a state of another attempt, or another revision.
            for env in (dict(GITHUB_RUN_ID=ctx.run_id, GITHUB_RUN_ATTEMPT="2", GITHUB_SHA=ctx.revision),
                        dict(GITHUB_RUN_ID=ctx.run_id, GITHUB_RUN_ATTEMPT="1", GITHUB_SHA="c" * 40)):
                with self.subTest(control="a fixed-path state of another attempt or revision", env=env["GITHUB_RUN_ATTEMPT"]):
                    elsewhere = reader.ActionsContext(env)
                    path = os.path.join(states, f"ci-reading-state-a{elsewhere.run_attempt}-s1")
                    if not os.path.exists(path):
                        shutil.copytree(fixed, path)
                    refused = diagnostics.bind_closed_states(*reader.fixed_path_states(states, elsewhere, outcomes))
                    self.assertFalse(refused[1][0]["bound"])
                    with self.assertRaises(ValueError):
                        check(refused)

    def test_embedded_merge_block_is_its_verified_parts_rendering(self):
        """A dispatch window's reading.md holds its merge part's markdown whole. It passes only while that block is
        byte-identical to the markdown of the merge part its bound state digest-binds, once that part passed its own
        field and line checks; the block's lines never match as reading.md's own."""
        with tempfile.TemporaryDirectory() as root:
            ctx, fixed = acceptance_flow(root, start="2026-12-01T00:00:00Z", end="2026-12-01T03:00:00Z", logs="skip")
            state = reader.load_closed(fixed, ctx.run_id, ctx.run_attempt)
            window = next(w for w in state["windows"] if w["merge_path"]["state"] == "complete")
            merge = reader.get_part(fixed, window["merge_path"]["part"])
            md, detail, coverage, _ = reader.render_window(window, state, fixed)
            self.assertIn("\n" + merge["markdown"] + "\n", md)
            self.assertIn("| build |", merge["markdown"])
            own, outcomes = state["own_requests"], json.loads(ctx.planned_outcomes)
            expected, slices, found = reader.fixed_path_states(os.path.join(root, "states"), ctx, outcomes)
            bound = diagnostics.bind_closed_states(expected, slices, found)
            check = lambda b, text=md: diagnostics.check_bound_reading(text, detail, coverage, own, b)
            check(bound)
            artifact = dict(id=11, name="ci-reading-state-a1-s1", expired=False,
                            workflow_run=dict(id=int(ctx.run_id), head_sha=ctx.revision))
            listed = lambda change: diagnostics.bind_closed_states(expected, [1], diagnostics.listed_states(
                expected, [1], [artifact], lambda a: unzip(zip_directory(fixed, change=change))))
            planted_line = lambda part: part.update(markdown=part["markdown"].replace(
                "\n## UNKNOWN", "\nan inserted line no writer builds\n## UNKNOWN", 1))
            self.assertIn("\n## UNKNOWN", merge["markdown"])
            without = (dict(bound[0]), bound[1])
            del without[0][window["merge_path"]["part"]]
            controls = {
                "a block differing by one byte": (bound, md.replace("| build |", "| buile |", 1)),
                "a block whose part fails its own line checks": (
                    listed(lambda files: replace_part(files, "merge_path", planted_line)), md),
                "a block whose part's bytes differ from its digest": (listed(corrupt_merge_part), md),
                "a block whose digest-bound part is not among the verified parts": (without, md),
            }
            for why, (binding, text) in controls.items():
                with self.subTest(control=why):
                    with self.assertRaises(ValueError):
                        check(binding, text)
            with self.assertRaises(ValueError):   # the block's lines are no line of reading.md's own
                diagnostics.check_reading(md, detail, coverage, own, bound[0].values(), {"slice-1"}, ())

    def test_line_slot_derivations_bind_only_their_exact_sources(self):
        """A removal reason is str.lower() of a retained timeline reason, a suite family name.split(' / ', 1)[0]
        .strip() of a retained job name, and a slice job one of the nine job ids the same state's identity names;
        no other retained string, spelling or id counts."""
        matcher = diagnostics.Matcher(diagnostics.load_table())
        timeline = {"data": {"repository": {"p7": {"timelineItems": {"nodes": [{"reason": "FAILED_CHECKS"}]}}}}}
        jobs = {"jobs": [{"name": "envoy-go / build"}, {"name": "lint"}]}
        other = {"workflow_runs": [{"display_title": "merge_conflict"}, {"display_title": "build"}]}
        context = diagnostics.source_context(documents=[("gh-cache", d) for d in (timeline, jobs, other)])
        self.assertTrue(matcher.matches("removal_reason", "failed_checks", context))
        for value in ("FAILED_CHECKS", "Failed_checks", "merge_conflict"):
            with self.subTest(slot="removal_reason", value=value):
                self.assertFalse(matcher.matches("removal_reason", value, context))
        for value in ("envoy-go", "lint"):
            self.assertTrue(matcher.matches("job_family", value, context))
        for value in ("envoy-go / build", "envoy", "build", "merge_conflict"):
            with self.subTest(slot="job_family", value=value):
                self.assertFalse(matcher.matches("job_family", value, context))
        named = diagnostics.source_context(state_jobs={"slice-1"})
        self.assertTrue(matcher.matches("slice_job", "slice-1", named))
        for value, jobs_named in (("slice", {"slice"}), ("slice-2", {"slice-1"}), ("read", {"slice-1"}),
                                  ("slice-9", {"slice-9"}), ("slice-1", set())):
            with self.subTest(slot="slice_job", value=value):
                self.assertFalse(matcher.matches("slice_job", value, diagnostics.source_context(state_jobs=jobs_named)))

    def test_changed_file_paths_stay_unbound_without_an_authorized_pair(self):
        """Branch membership and arbitrary retained file names do not supply the exact removal-row computation."""
        table = diagnostics.load_table()
        matcher = diagnostics.Matcher(table)
        self.assertNotIn("localgit_file", {u["slot_type"] for u in table["unbound_slots"]})
        c1, c2, c3 = "1" * 40, "2" * 40, "3" * 40
        run = lambda sha: dict(event="pull_request", head_branch="topic", head_sha=sha)
        pr = {"data": {"repository": {"p7": {"headRefName": "topic", "commits": {"nodes": [
            {"commit": {"oid": oid}} for oid in (c1, c2, c3)]}}}}}
        context = lambda *documents: diagnostics.source_context(documents=[("gh-cache", d) for d in documents])
        cases = {
            "retained pull_request heads of one branch": context({"workflow_runs": [run(c1), run(c2), run(c3)]}),
            "a pull request's commits and files": context(pr, [{"filename": "b.txt"}]),
            "nothing at all": diagnostics.source_context(),
        }
        for why, ctx in cases.items():
            with self.subTest(case=why):
                self.assertFalse(matcher.matches("localgit_file", "b.txt", ctx))

    def test_changed_file_exact_writer_rendering_and_unique_removal(self):
        with tempfile.TemporaryDirectory() as root:
            fixture = ChangedFileFixture(root)
            self.assertIn("v/a.test.sh", fixture.changed, "the changed-then-reverted file was lost")
            self.assertNotIn("main/a.test.sh", fixture.changed, "the merge's main-only file was counted")
            self.assertIn("`v/a.test.sh`", fixture.evidence)
            self.assertNotIn("`z/a.test.sh`", fixture.evidence, "the writer's touched[:3] cut was lost")
            hook = reader.changed_file_computation(fixture.checkout, fetch=True, log=lambda line: None)
            verify = lambda text=None: diagnostics.verify_state(fixture.packed(text), fixture.expected, changed_files=hook)
            with fixture.local_origin():
                verify()
                closed = os.path.join(root, "closed")
                for name, data in fixture.packed().items():
                    path = Path(closed, name)
                    path.parent.mkdir(parents=True, exist_ok=True)
                    path.write_bytes(data)
                reader.load_closed(closed, 9999, 1, repo_dir=fixture.checkout,
                                   source_revision=fixture.expected["source_revision"], fetch=True, log=lambda line: None)
                reader.verify_artifact_state(fixture.packed(), dict(id=9999, run_attempt=1, workflow_id=555,
                    head_sha=fixture.expected["source_revision"]), repo_dir=fixture.checkout, log=lambda line: None)
                for why, rendered in {
                    "reordered list": fixture.evidence.replace("`a/a.test.sh`, `m/a.test.sh`", "`m/a.test.sh`, `a/a.test.sh`"),
                    "missing file": fixture.evidence.replace(", `v/a.test.sh`", ""),
                    "own diff but before the exact push": fixture.evidence.replace("`v/a.test.sh`", "`old/a.test.sh`"),
                    "main-only merge file": fixture.evidence.replace("`v/a.test.sh`", "`main/a.test.sh`"),
                    "beyond the rendering cut": fixture.evidence + ", `z/a.test.sh`",
                }.items():
                    with self.subTest(control=why), self.assertRaises(ValueError):
                        verify(fixture.line.replace(fixture.evidence, rendered))
                for why, change in (
                    ("no removal row", lambda: fixture.pr["timelineItems"]["nodes"].pop(0)),
                    ("two identical removal rows", lambda: fixture.pr["timelineItems"]["nodes"].insert(
                        0, copy.deepcopy(fixture.pr["timelineItems"]["nodes"][0]))),
                    ("an open PR", lambda: fixture.pr.update(mergedAt=None, state="OPEN")),
                    ("a non-hex retained head", lambda: fixture.pr["commits"]["nodes"][0]["commit"].update(oid="refs/heads/main")),
                ):
                    before = copy.deepcopy(fixture.pr)
                    change()
                    fixture.sync_pr()
                    with self.subTest(control=why), patch.object(reader.LocalGit, "git", side_effect=AssertionError(
                            "an unauthorized source reached Git")), self.assertRaises(ValueError):
                        verify()
                    fixture.pr = before
                    fixture.sync_pr()
                # The other prototype's ordered-pair union admits a real earlier path; this exact pair does not.
                self.assertIn("old/a.test.sh", reader.LocalGit(fixture.source).compare_files(fixture.base, fixture.head))
                with self.assertRaises(ValueError):
                    verify(fixture.line.replace(fixture.evidence, "a push after the failing head changed `old/a.test.sh`"))

    def test_changed_file_three_dot_fallback_uses_writer_order_and_filter(self):
        with tempfile.TemporaryDirectory() as root:
            fixture = ChangedFileFixture(root, fallback=True)
            net = reader.LocalGit(fixture.source).names("diff", "--name-only", "-M", "-z", fixture.h, fixture.head)
            self.assertNotIn("a/a.test.sh", net)
            self.assertIn("a/a.test.sh", fixture.changed, "the three-dot file absent from the net diff was lost")
            with fixture.local_origin():
                diagnostics.verify_state(fixture.packed(), fixture.expected,
                    changed_files=reader.changed_file_computation(fixture.checkout, fetch=True, log=lambda line: None))

    def test_changed_file_fixed_commit_tail_pagination_and_fallback_cap(self):
        with tempfile.TemporaryDirectory() as root:
            fixture = ChangedFileFixture(root)
            fixture.git("checkout", "-q", "topic")
            for i in range(101):
                fixture.git("commit", "--allow-empty", "-q", "-m", f"fixed tail {i}")
            for i in range(305):
                Path(fixture.source, f"extra-{i:03}.txt").write_text("one\n")
            head = fixture.commit("more than one commit-file page")
            fixture.git("update-ref", "refs/remotes/pull/7/head", head)
            writer = reader.GitHub(None, 0, 0)
            writer.git = reader.LocalGit(fixture.source)
            writer.pr_facts[7] = dict(base="main", merged=True, merge_commit=fixture.merge)
            fixed = reader.ChangedFileAnswers({})
            fixed.git = reader.FixedCommitGit(fixture.source, fixture.merge, head, fixture.h, head)
            nodes = fixed.git.pr_commits(7, None)
            self.assertEqual(len(nodes), 100)
            self.assertNotIn(fixture.h, [c["commit"]["oid"] for c in nodes])
            self.assertEqual(reader.commit_files(fixed, head), reader.commit_files(writer, head))
            self.assertEqual(len(reader.commit_files(fixed, head)), 305)
            for h, target in ((fixture.h, head), (head, fixture.h)):
                with self.subTest(pair=(h, target)):
                    self.assertEqual(reader.pushed_files(fixed, 7, h, target), reader.pushed_files(writer, 7, h, target))
            self.assertEqual(len(reader.pushed_files(fixed, 7, fixture.h, head)), 300)

    def test_changed_file_merge_only_fallback_log_is_not_a_retained_source(self):
        """ArchiveSource.lines can render a fixed-cost/merge-only failure without retaining its own-log fallback."""
        with tempfile.TemporaryDirectory() as root:
            fixture = ChangedFileFixture(root)
            source = reader.ArchiveSource(reader.GitHub(None, 0, 0), os.path.join(root, "archives"))
            with patch.object(source.reader, "own_log", return_value=fixture.log.decode().splitlines()) as own:
                lines = source.lines(fixture.job_id)
            own.assert_called_once_with(None, fixture.job_id, physical=True)
            evidence = reader.follows_head_decision(False, False, None, fixture.changed,
                                                    reader.log_signatures(lines)[0], set())
            self.assertEqual(evidence, fixture.evidence)
            self.assertFalse(Path(source.work, f"{fixture.job_id}.log.gz").exists())
            del fixture.files[f"logs/{fixture.job_id}.log.gz"]
            with patch.object(reader.LocalGit, "git", side_effect=AssertionError(
                    "an unretained failure reached Git")), self.assertRaises(ValueError):
                diagnostics.verify_state(fixture.packed(), fixture.expected,
                    changed_files=reader.changed_file_computation(fixture.checkout, fetch=True))

    def test_changed_file_git_acquisition_refuses_missing_ids_and_wrong_origin(self):
        with tempfile.TemporaryDirectory() as root:
            fixture = ChangedFileFixture(root)
            lines = []
            hook = reader.changed_file_computation(fixture.checkout, fetch=True, log=lines.append)
            files = fixture.packed()
            # Production cannot select the local-origin seam, even for valid retained ids.
            with self.assertRaises(ValueError):
                diagnostics.verify_state(files, fixture.expected, changed_files=hook)
            self.assertEqual(lines, [])
            commands = []
            real_git = reader.LocalGit.git
            def tracked_git(instance, *args, **kwargs):
                commands.append(args)
                return real_git(instance, *args, **kwargs)
            with fixture.local_origin(), patch.object(reader.LocalGit, "git", tracked_git):
                diagnostics.verify_state(files, fixture.expected, changed_files=hook)
            fetches = [args for args in commands if args[0] == "fetch"]
            self.assertTrue(fetches)
            self.assertTrue(all(len(args) == 5 and args[:4] == ("fetch", "--no-tags", "--quiet", "origin")
                                and reader.re.fullmatch(r"[0-9a-f]{40}", args[4]) for args in fetches))
            self.assertTrue(lines)
            self.assertTrue(all(reader.re.fullmatch(r"changed-file git fetch [0-9a-f]{40}: exit 0; present", s) for s in lines))
            lines.clear()
            fixture.pr["timelineItems"]["nodes"][1]["commit"]["oid"] = "f" * 40
            fixture.sync_pr()
            with fixture.local_origin(), self.assertRaises(ValueError):
                diagnostics.verify_state(fixture.packed(), fixture.expected, changed_files=hook)
            self.assertTrue(any("f" * 40 in line and "; missing" in line for line in lines))
            provider = reader.FixedCommitGit(fixture.checkout, fixture.merge, fixture.head, fixture.h, fixture.head, fetch=True)
            for oid in ("refs/pull/7/head", "F" * 40, "e" * 40):
                with self.subTest(unauthorized=oid), patch.object(provider, "git", side_effect=AssertionError(
                        "an unauthorized id reached Git")), self.assertRaises(reader.ApiError):
                    provider.need(oid)

    def test_changed_file_hook_adds_no_live_api_call_site(self):
        self.assertEqual(reader.api_inventory_gaps(reader.api_request_sites(PATH.read_text())), ([], []))

    def test_changed_file_hook_waits_for_every_provenance_and_field_check(self):
        with tempfile.TemporaryDirectory() as root:
            fixture = ChangedFileFixture(root)
            good = fixture.packed()
            variants = []
            for key, value in (("run_id", "10000"), ("run_attempt", 2), ("source_revision", "c" * 40)):
                variants.append((key, good, dict(fixture.expected, **{key: value})))
            corrupt = dict(good)
            corrupt_merge_part(corrupt)
            variants.append(("part digest", corrupt, fixture.expected))
            bad_field = dict(good)
            replace_part(bad_field, "merge_path", lambda p: p.update(unknown=[["PR 7", "unwritten diagnostic"]]))
            variants.append(("part field", bad_field, fixture.expected))
            for why, files, expected in variants:
                with self.subTest(control=why), self.assertRaises(ValueError):
                    diagnostics.verify_state(files, expected, changed_files=lambda *args: self.fail(
                        "the computation ran before all provenance and field checks"))
            with patch.object(reader.LocalGit, "git", side_effect=AssertionError("the offline check fetched")):
                with self.assertRaises(ValueError):
                    diagnostics.verify_state(good, fixture.expected)

    def test_cancelled_slice_supplies_no_source(self):
        """A report rendered from a cancelled slice's state binds nothing to it, even where that state was uploaded
        and downloaded: the expected slices are those that ended success or failure, and the slice job the rendering
        names is then no bound state's."""
        with tempfile.TemporaryDirectory() as root:
            world = reader.World(reader.FakeClock("2026-12-02T00:00:00Z"))
            ctx, codes = reader.run_flow(world, root, slices=2, execution_input=reader.one_item_part())
            self.assertEqual(codes, [0, 0])
            states = os.path.join(root, "states")
            k, state = reader.newest_closed(states, ctx.run_id, ctx.run_attempt)
            self.assertEqual((k, state["identity"]["job"]), (2, "slice-2"))
            window = next(w for w in state["windows"] if w["read_mode"] == "full")
            md, detail, coverage, _ = reader.render_window(window, state, os.path.join(states, "ci-reading-state-a1-s2"))
            done = json.loads(ctx.planned_outcomes)
            cancelled = dict(done, **{"slice-2": dict(result="cancelled")})
            self.assertEqual((diagnostics.expected_slices(done), diagnostics.expected_slices(cancelled)), ([1, 2], [1]))
            check = lambda outcomes: diagnostics.check_bound_reading(md, detail, coverage, state["own_requests"],
                diagnostics.bind_closed_states(*reader.fixed_path_states(states, ctx, outcomes)))
            check(done)
            with self.assertRaises(ValueError):
                check(cancelled)

    def test_slice_step_keeps_a_refused_merge_rendering_out_of_its_state(self):
        """The slice step checks its merge part before the part enters the closed state, which uploads even when the
        slice fails: a rendering line no writer builds fails the slice, and the state it closes holds no merge part,
        still verifies on every read, and passes the name and byte gate as the valid state it is."""
        real = reader.run_merge_path
        def planted(*args, **kwargs):
            part = real(*args, **kwargs)
            return dict(part, markdown=part["markdown"] + "\nan inserted line no writer builds")
        with tempfile.TemporaryDirectory() as root, patch.object(reader, "run_merge_path", planted):
            world = reader.World(reader.FakeClock("2026-12-02T00:00:00Z"))
            ctx, codes = reader.run_flow(world, root, start="2026-12-01T00:00:00Z", end="2026-12-01T03:00:00Z",
                                         logs="skip")
            self.assertEqual(codes, [1])
            fixed = os.path.join(root, "states", "ci-reading-state-a1-s1")
            state = reader.load_closed(fixed, ctx.run_id, ctx.run_attempt)
            self.assertEqual([w["merge_path"]["state"] for w in state["windows"]], ["pending"])
            self.assertNotIn("merge_path", state["parts"].values())
            self.assertEqual(state["slices"][-1]["outcome"], "failed")
            reader.check_upload(fixed, {"GH_TOKEN": "a-held-sentinel"}, artifact_name="ci-reading-state-a1-s1")

    def test_report_step_writes_reading_md_only_once_bound(self):
        """The read job's report step binds each window's reading.md to the expected slices' states and checks its
        lines before it writes it, logging the binding; it refuses an unmatched line or a missing expected state, so
        its step fails and no report reaches the upload. The generic name and byte gate takes PATH and NAME alone."""
        with tempfile.TemporaryDirectory() as root:
            ctx, fixed = acceptance_flow(root, execution_input=reader.one_item_part())
            out = os.path.join(root, "rrr", "api-replay")
            report = lambda name, **kw: reader.actions_report(reader.flow_args(
                root, 0, report_out=os.path.join(root, name), api_replay_traces_out=os.path.join(out, "traces.json"),
                api_replay_bindings_out=os.path.join(out, "bindings.json"),
                api_replay_reference_out=os.path.join(out, "reference.jsonl"), **kw), ctx, lines.append)
            lines = []
            self.assertEqual(report("report", slice_outcomes=ctx.planned_outcomes), 0)
            self.assertIn(f"reading.md binding: slice 1 read ci-reading-state-a1-s1 at {fixed}: bound", lines)
            reader.check_upload(os.path.join(root, "report"), {"GH_TOKEN": "a-held-sentinel"},
                                artifact_name="ci-reading-report")
            written = lambda name: sorted(os.path.relpath(os.path.join(d, f), os.path.join(root, name))
                                          for d, _, fs in os.walk(os.path.join(root, name)) for f in fs)
            real = reader.render_window
            def planted(*args):
                md, *rest = real(*args)
                return (md + "an inserted line no writer builds\n", *rest)
            with patch.object(reader, "render_window", planted):
                with self.assertRaises(reader.StateInvalid):
                    report("inserted", slice_outcomes=ctx.planned_outcomes)
            self.assertEqual(written("inserted"), [])
            missing = json.dumps(dict(json.loads(ctx.planned_outcomes), **{"slice-2": dict(result="failure")}))
            with self.assertRaises(reader.StateInvalid):   # an expected slice whose state did not download
                report("missing", slice_outcomes=missing)
            self.assertEqual(written("missing"), [])

    def test_G26_table_marks_slots_and_actual_members(self):
        table = diagnostics.load_table()
        self.assertEqual((table["schema_version"], table["table_version"]), (4, 4))
        for rows in [*table["fields"].values(), *table["sub_grammars"].values(),
                     *table["line_grammars"].values(), *[v["rows"] for v in table["line_templates"].values()]]:
            for row in rows:
                self.assertEqual(set(row["g26_slots"]), set(row["slots"]))
                for mark in row["g26_slots"].values():
                    if mark["kind"] in ("own-activity", "own-rate-state", "identity"):
                        self.assertTrue(mark.get("source"))
        group = next(g for g in table["artifacts"] if g["template"] == "ci-reading-report")
        self.assertEqual(set(group["g26_members"]), set(group["members"]))
        self.assertEqual(table["g26"]["read_time"], "record-derived")
        self.assertNotIn("windows/{hex64}/execution-part.json", group["g26_paths"])

    def test_G26_all_members_and_fail_closed_controls(self):
        request = reader.parse_dispatch_inputs(start="2026-12-01T00:00:00Z", end="2026-12-01T03:30:00Z", logs="api")
        wid = reader.window_id_of_inputs(request)
        prefix = f"windows/{wid}/"
        budget_line = ("- API calls and budget (at read time): REST 0 made and 0 answered from the cache "
                       "(core budget left 500, floor 0); GraphQL 0 queries made (0 points) and 0 answered from the cache.\n")
        members = {"index.json": b'{"run_id":"9999","run_attempt":1}',
                   prefix + "reading.md": budget_line.encode(),
                   prefix + "detail.json": reader.json_bytes(dict(window_id=wid, status="complete")),
                   prefix + "coverage.json": reader.json_bytes(dict(window_id=wid)),
                   prefix + "execution-part.json": b"null\n", prefix + "own-requests.jsonl": b""}
        sources = dict(request=request, inputs=dict(run_id="9999", run_attempt=1), merge_journal=[],
                       merge_answers=[reader.Answer(200, reader.rate_headers(used=14500))])
        compare = lambda left, right=members, table=None: reader.g26_compare_reports(left, right, sources, sources, table)
        result = compare(members)
        self.assertTrue(result["passed"], result["errors"])
        self.assertEqual(len(result["members"]), 6)
        controls = {
            "changed record-derived slot": dict(members, **{
                prefix + "detail.json": reader.json_bytes(dict(window_id=wid, status="pending"))}),
            "scalar normalization of a record count in a mixed line": dict(members, **{
                prefix + "reading.md": budget_line.replace("REST 0 made and 0 answered", "REST 0 made and 1 answered").encode()}),
            "observation unequal to named source": dict(members, **{
                prefix + "reading.md": budget_line.replace("left 500", "left 501").encode()}),
            "wrong identity recomputation": dict(members, **{
                prefix + "coverage.json": reader.json_bytes(dict(window_id="0" * 64))}),
            "unlisted member": dict(members, **{"unlisted.json": b"{}"}),
            "output filter dropping a member": {k: v for k, v in members.items() if not k.endswith("execution-part.json")},
            "changed execution input is not an identity": dict(members, **{prefix + "execution-part.json": b"{}\n"}),
            "changed read time is not an observation": dict(members, **{
                prefix + "reading.md": b"- This read (at read time): 2026-12-02T00:00:00Z.\n"}),
        }
        for name, planted in controls.items():
            with self.subTest(control=name):
                failed = compare(planted)
                self.assertFalse(failed["passed"], name)
                print(f"G26 control {name}: FAILS as required: {'; '.join(failed['errors'])}", file=sys.stderr)
        both_wrong = controls["observation unequal to named source"]
        self.assertFalse(compare(both_wrong, both_wrong)["passed"], "cross-run equality cannot validate an observation")
        table = copy.deepcopy(diagnostics.load_table())
        row = next(r for r in table["line_templates"]["parts[kind=merge_path].markdown"]["rows"]
                   if r["template"].startswith("- API calls and budget"))
        del row["g26_slots"]["s2"]["source"]
        self.assertFalse(compare(members, table=table)["passed"], "an observation with no named source passed")

    def test_G26_cassette_identity_occurrences_and_accounting_controls(self):
        clock = reader.FakeClock("2026-12-02T00:00:00Z")
        url = f"https://api.github.com/repos/{reader.REPO}/actions/runs/7002/attempts/1"
        key = reader.g26_request_identity("GET", url)
        good = reader.Answer(200, reader.rate_headers(), b'{"run_started_at":"2026-12-01T01:30:00Z"}')
        item = dict(start="2026-12-01T01:00:00Z", end="2026-12-01T03:00:00Z")
        check = dict(start="2026-12-01T00:00:00Z", end="2026-12-01T03:30:00Z")
        self.assertEqual(reader.outside_window(item, check), [])
        def pair(answers=(good,)):
            result = [reader.G26Cassette(clock, {key: list(answers)}) for _ in range(2)]
            for cassette in result:
                for _ in answers:
                    cassette.send("GET", url)
            return result
        left, right = pair()
        self.assertEqual(reader.g26_account(left, right, item, check), {})
        with self.assertRaisesRegex(AssertionError, "no occurrence"):
            left.send("GET", url)
        a, b = pair()
        a.counts[key] = 0
        a.send("GET", url)
        controls = {
            "reused cassette answer": lambda: reader.g26_account(a, b, item, check),
            "duplicate attempt read in both paths": lambda: reader.g26_account(*pair((good, good)), item, check),
        }
        extra, reference = pair()
        extra.entries = {key: [good, good]}
        extra.send("GET", url)
        controls["extra union call outside derived difference"] = lambda: reader.g26_account(extra, reference, item, check)
        for name, control in controls.items():
            with self.subTest(control=name):
                with self.assertRaises(AssertionError) as caught:
                    control()
                print(f"G26 control {name}: FAILS as required: {caught.exception}", file=sys.stderr)
        retry = reader.Answer(502, reader.rate_headers(), b'{"message":"busy"}')
        reader.g26_account(*pair((retry, good)), item, check)
        unused = reader.G26Cassette(clock, {key: [good]})
        with self.assertRaisesRegex(AssertionError, "unused cassette answer"):
            unused.require_complete()
        different = reader.G26Cassette(clock, {key: [good]})
        for method, target, body in (("GET", url + "?page=2", None), ("POST", url, b"{}"),
                                     ("POST", "https://api.github.com/graphql", b'{"query":"different"}')):
            with self.assertRaisesRegex(AssertionError, "no occurrence"):
                different.send(method, target, body)
        other = reader.g26_request_identity("GET", url + "?page=2")
        order_free = [reader.G26Cassette(clock, {key: [good], other: [good]}) for _ in range(2)]
        for cassette, targets in zip(order_free, ((url, url + "?page=2"), (url + "?page=2", url))):
            for target in targets:
                cassette.send("GET", target)
        reader.g26_account(*order_free, item, check)

    def test_G26_disjoint_listing_preserves_independent_selection(self):
        def acquire(part, bounds, failure=None, other_sources=False):
            request = reader.parse_dispatch_inputs(execution=reader.jcs(part).decode(),
                start=bounds["start"] if bounds else "", end=bounds["end"] if bounds else "", logs="api" if bounds else "")
            state = dict(windows=reader.register_windows(request))
            gh = reader.GitHub(None, 0, 0)
            gh.admission = reader.types.SimpleNamespace(context={})
            world = reader.World(reader.FakeClock("2026-12-02T00:00:00Z"))
            world.runs[7004] = reader.run_dict(7004, "2026-12-01T02:15:00Z", event="push",
                                                path=".github/workflows/other.yaml")
            if failure == "failed page":
                world.runs.update({8000 + i: reader.run_dict(8000 + i, f"2026-12-01T01:00:{i % 60:02}Z")
                                   for i in range(101)})
            calls = []
            if other_sources:
                # Existing workflow-specific lookbacks are not the raw repository listing namespace.
                gh.shared[("workflow-runs", ".github/workflows/ci.yaml", "merge_group")] = [world.runs[7001]]
            def get(path, label):
                calls.append(path)
                query = reader.urllib.parse.parse_qs(reader.urllib.parse.urlsplit(path).query)
                lo, hi = query["created"][0].split("..")
                page, per = int(query["page"][0]), int(query["per_page"][0])
                is_check = bounds is not None and lo == bounds["start"] and hi == reader.utc_text(reader.utc_ns(bounds["end"]) - 1)
                if is_check and (failure == "failed answer" or failure == "failed page" and page == 2):
                    return reader.Answer(502, {}, b'{"message":"busy"}')
                rows = [r for r in world.runs.values()
                        if reader.utc_ns(lo) <= reader.utc_ns(r["created_at"]) <= reader.utc_ns(hi)]
                count = len(rows) + (1 if is_check and failure == "unexhausted" else 0)
                return reader.Answer(200, {}, json.dumps(dict(
                    total_count=count, workflow_runs=rows[(page - 1) * per:page * per])).encode())
            gh.actions_get = get
            reader.prepare_listing(gh, gh, state, lambda _: None)
            return state["windows"][0], calls

        check = dict(start="2026-12-01T00:00:00Z", end="2026-12-01T03:30:00Z")
        part = json.loads(reader.one_item_part(read_window=dict(
            start="2026-12-01T01:00:00Z", end="2026-12-01T03:00:00Z")))
        variants = [part]
        other = copy.deepcopy(part)
        other["items"][0]["selection"] = dict(list_partition_seconds=7200, classes=[
            dict(class_id="push-only", events=["push"], workflow_paths=[".github/workflows/other.yaml"],
                 attempts="all", take="all"),
            dict(class_id="first-pr", events=["pull_request"], workflow_paths=None, attempts="first", take=1)])
        variants.append(other)
        for variant in variants:
            with self.subTest(selection=variant["items"][0]["selection"]):
                reused, calls = acquire(variant, check)
                separate, direct = acquire(variant, None, other_sources=True)
                self.assertEqual(len(calls), 1)
                self.assertTrue(direct, "a workflow-filtered lookback replaced a repository listing")
                self.assertTrue(all(v["kind"] == "check" for v in reused["lists"].values()))
                bounds = variant["items"][0]["read_window"]
                listed = [r for r in reused["runs"].values() if
                          reader.utc_ns(bounds["start"]) <= reader.utc_ns(r["created_at"]) < reader.utc_ns(bounds["end"])]
                picked = set(reader.select_attempts(listed, reused["selection"], reused["window_id"]))
                self.assertEqual(picked, {tuple(map(int, key.split("/"))) for key in separate["attempts"]})
                self.assertEqual({int(r["id"]) for r in listed}, {int(rid) for rid in separate["runs"]})
        for failure in ("unexhausted", "failed answer", "failed page"):
            with self.subTest(control=failure):
                result, calls = acquire(part, check, failure)
                self.assertFalse(any("created=2026-12-01T01:00:00Z..2026-12-01T01:59:59Z" in c for c in calls))
                self.assertFalse(result["selected"])
        partial = dict(check, end="2026-12-01T02:00:00Z")
        long_slice = copy.deepcopy(part)
        long_slice["items"][0]["selection"]["list_partition_seconds"] = 7200
        _, calls = acquire(long_slice, partial)
        self.assertTrue(any("created=2026-12-01T02:00:00Z..2026-12-01T02:59:59Z" in c for c in calls))
        self.assertFalse(any("created=2026-12-01T01:00:00Z..2026-12-01T02:59:59Z" in c for c in calls))

    def test_G26_census_requires_exhausted_covering_search(self):
        start, end = map(reader.when, ("2026-12-01T00:00:00Z", "2026-12-01T03:30:00Z"))
        window = dict(read_window=dict(start="2026-12-01T01:00:00Z", end="2026-12-01T03:00:00Z"),
                      check_bounds=dict(start=reader.iso(start), end=reader.iso(end)))
        for complete, covering in ((True, True), (False, True), (True, False)):
            with self.subTest(complete=complete, covering=covering):
                gh, queries = reader.GitHub(None, 0, 0), []
                def graphql(query, cache=True, **variables):
                    queries.append((query, variables))
                    nodes = [dict(number=1, mergedAt="2026-12-01T01:30:00Z", baseRefName="main")]
                    return dict(data=dict(search=dict(issueCount=1 if complete else 2, nodes=nodes,
                        pageInfo=dict(hasNextPage=False, endCursor=None))))
                gh.graphql = graphql
                reader.pr_numbers(gh, start if covering else reader.when("2026-12-01T02:00:00Z"), end)
                gh.window_prs = {1: dict(merged=reader.ts("2026-12-01T01:30:00Z"), base="main"),
                                 2: dict(merged=reader.ts("2026-12-01T03:10:00Z"), base="main"),
                                 3: dict(merged=reader.ts("2026-12-01T02:00:00Z"), base="other")}
                queries.clear()
                result = reader.window_census(gh, window)
                if complete and covering:
                    self.assertEqual((result["value"], queries), (1, []))
                else:
                    self.assertEqual(len(queries), 1)
                    self.assertEqual(queries[0], (reader.MERGED, dict(
                        q=f"repo:{reader.REPO} is:pr is:merged base:main merged:2026-12-01T01:00:00Z..2026-12-01T03:00:00Z")))

    def test_G26_item_context_and_source_only_view(self):
        with tempfile.TemporaryDirectory() as root:
            result = reader.g26_run_case(reader.g26_world(), "B", root)
            union, reference = result["union"], result["reference"]
            raw_part = next(data for name, data in union["members"].items() if name.endswith("/execution-part.json"))
            self.assertNotEqual(raw_part, b"null\n")
            self.assertEqual(next(data for name, data in result["view_members"].items()
                                 if name.endswith("/execution-part.json")), b"null\n")
            self.assertIsNone(reference["state"]["request"].get("part_text"))
            for member in union["members"]:
                planted = dict(union["members"])
                planted[member] += b" "
                with self.subTest(control="raw member outside item context", member=member):
                    with self.assertRaises(AssertionError):
                        reader.g26_check_item_context(planted, union["state"], union["ctx"], union["work"],
                            union["outcomes"], union["state"]["request"]["part_text"])
            with patch.object(reader.G26Cassette, "send", side_effect=AssertionError("view attempted a request")), \
                    patch.object(reader.subprocess, "run", side_effect=AssertionError("view attempted a process")):
                _, rebuilt = reader.g26_build_view(union["state"], union["ctx"], union["work"],
                    union["outcomes"], os.path.join(root, "second-view"))
            self.assertEqual(rebuilt, result["view_members"])


def line_slot_types(table, kind):
    """Every slot type a slot reaches through its sub-grammars and joined items."""
    grammars = {**table["sub_grammars"], **table["fields"], **table["line_grammars"]}
    seen, todo = set(), [kind]
    while todo:
        k = todo.pop()
        if k in seen:
            continue
        seen.add(k)
        if k in grammars:
            todo += [t for row in grammars[k] for t in row["slots"].values()]
        elif "delimited" in table["slot_types"][k]:
            todo.append(table["slot_types"][k]["item"])
    return seen


def acceptance_flow(root, **inputs):
    """One slice of the real prepare and slice steps outside Actions (run_flow), each in its job's own context, so
    the identity the reading names is the reading job's acceptance one (job slice-1), its closed state at the read
    job's fixed path for slice 1. Returns the read job's context and that path."""
    world = reader.World(reader.FakeClock("2026-12-02T00:00:00Z"))
    ctx, codes = reader.run_flow(world, root, **inputs)
    if codes != [0]:
        raise AssertionError(f"the slice step exited {codes}")
    return ctx, os.path.join(root, "states", "ci-reading-state-a1-s1")


def zip_directory(path, change=None):
    """The zip of an artifact directory as its upload carries it (no hidden file), as a listing-based validator
    downloads it; change(files) edits it first."""
    files = {name: Path(path, name).read_bytes() for name in reader.artifact_members(path)}
    if change:
        change(files)
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as archive:
        for name, data in sorted(files.items()):
            archive.writestr(name, data)
    return buf.getvalue()


def unzip(blob):
    """{name: bytes} of an artifact zip, as a listing-based validator's own acquisition reads it."""
    with zipfile.ZipFile(io.BytesIO(blob)) as archive:
        return {name: archive.read(name) for name in archive.namelist() if not name.endswith("/")}


def corrupt_part(files):
    name = next(n for n in sorted(files) if n.startswith("parts/"))
    files[name] = files[name].rstrip(b"\n") + b" \n"


def corrupt_merge_part(files):
    state, manifest = json.loads(files["state.json"]), json.loads(files["manifest.json"])
    name = manifest["parts"][next(d for d, kind in state["parts"].items() if kind == "merge_path")]
    files[name] = files[name].rstrip(b"\n") + b" \n"


def replace_part(files, kind, change):
    """change(part) the first part of this kind, with every digest the state records made to match it again."""
    state, manifest = json.loads(files["state.json"]), json.loads(files["manifest.json"])
    digest = next(d for d, k in state["parts"].items() if k == kind)
    part = json.loads(files[manifest["parts"][digest]])
    change(part)
    data = reader.json_bytes(part)
    new = reader.sha_tag(data)
    del files[manifest["parts"][digest]]
    files["parts/" + new.removeprefix("sha256:") + ".json"] = data
    state["parts"] = {(new if d == digest else d): k for d, k in state["parts"].items()}
    manifest["parts"] = {(new if d == digest else d): ("parts/" + new.removeprefix("sha256:") + ".json" if d == digest
                                                       else member) for d, member in manifest["parts"].items()}
    for w in state["windows"]:
        if (w.get("merge_path") or {}).get("part") == digest:
            w["merge_path"]["part"] = new
        for a in w["attempts"].values():
            if a.get("part") == digest:
                a["part"] = new
    files["state.json"] = reader.json_bytes(state)
    manifest["state_sha256"] = reader.sha_tag(files["state.json"])
    files["manifest.json"] = reader.json_bytes(manifest)


def unwritten_note(files):
    """An attempt part whose note no writer makes, with every digest the state records made to match it again."""
    replace_part(files, "attempt", lambda part: part.update(notes=[[None, "a note no writer makes"]]))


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
