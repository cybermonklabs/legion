#!/usr/bin/env python3
"""CJ1 to CJ11: collect-journals.py run against a stand-in `dispatch` on PATH.

Run: python3 scripts/e2e/fork-drill/collect_journals_test.py
or, from scripts/e2e/fork-drill: python3 -m unittest -v collect_journals_test
Needs python3 (standard library only), bash, and no network.

The stand-in answers `dispatch api --path <path>` as Dispatch's CLI does: the report issue's list
of artifacts as JSON, and a numbered version's bytes with ?download=true, from a state file of
the test's. It logs each path it was asked, refuses a path the state names, and can serve bytes
other than the ones its metadata's sha256 names.

CJ1   a window's day files at their newest version and its registrations at version 1, each
      reference the artifact's slug, each digest the bytes' sha256, each published_at version 1's
      created_at as Dispatch gives it; a registration's later version is never read; the day after
      the reading's last day is collected, and a registration published after its last hour is
      not; standard output holds no record's body.
CJ2   a whole unit lost from the day files across midnight: the registration of a unit
      registered on the day before the window, whose lines no day file holds, is collected with
      that day's file.
CJ3   every earlier day journal and every earlier registration is collected, a unit with no close
      and a unit closed whole alike: the reader, not the collector, decides what reaches the window.
CJ4   history the reader needs from days earlier: a unit whose close is kept while its last answer
      is missing, a subject's first change and later attempts, and a unit whose open line is a day
      before the rest of its lines, each with its day file and its registration.
CJ5   bytes that do not match the version's sha256: exit 1 and no manifest.json.
CJ6   a refused download, or a refused list of artifacts: exit 1 and no manifest.json, never an
      empty inventory.
CJ7   version metadata with no sha256, or a registration with no version 1: exit 1.
CJ8   a usage error (a time that is not UTC, an end not after the start, an output directory
      that is not empty, no issue key): exit 2, and nothing is read.
CJ9   a day file holding a line that is no record is collected byte for byte.
CJ10  a unit registered at 23:50 UTC whose lines are published in the next day's file at 00:10,
      read over a window whose last hour ends at 24:00: the collector, launched as the fork route's
      proof launches it as the operator and as the daemon's controller, takes every day file the
      list holds, the next day's among them, each at its newest version and digest, and the unit
      whole with its registration; both launches write the same manifest.
CJ11  a unit registered at 23:50 UTC on the reading's last day whose lines are published at 01:00
      two UTC days later, collected after that publication: both launches take that day file, with
      no fixed one-day allowance, and the unit whole; the units of the later days, started after
      the window, reach the reader only as lines of their day files, at their own recorded times,
      and their registrations, published after the window's last hour, are not taken.
"""

import hashlib
import json
import os
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

PROGRAM = Path(__file__).resolve().with_name("collect-journals.py")
ISSUE = "ACME-7"
CANARY = "a-record-body-canary-session"
# The two launches of the collector in the fork route's proof (fork_route_collection_live_test.go).
LAUNCHES = ("operator", "controller")

STUB = r'''#!/usr/bin/env python3
import json, os, sys
state = json.load(open(os.environ["STUB_STATE"]))
args = sys.argv[1:]
if args[:2] != ["api", "--path"] or len(args) != 3:
    print("stub: unexpected arguments", args, file=sys.stderr)
    sys.exit(2)
path = args[2]
with open(os.environ["STUB_LOG"], "a") as log:
    log.write(path + "\n")
if any(path.startswith(p) for p in state["refuse"]):
    print("dispatch: 403 FORBIDDEN: the stand-in refuses " + path, file=sys.stderr)
    sys.exit(1)
if path == "/api/v1/issues/" + state["issue"] + "/artifacts":
    sys.stdout.write(json.dumps(state["artifacts"], indent=2))
    sys.exit(0)
prefix = "/api/v1/issues/" + state["issue"] + "/artifacts/"
if path.startswith(prefix) and path.endswith("?download=true"):
    key = path[len(prefix):-len("?download=true")].replace("/versions/", "@")
    if key in state["bytes"]:
        sys.stdout.buffer.write(bytes.fromhex(state["bytes"][key]))
        sys.exit(0)
print("dispatch: 404 NOT_FOUND " + path, file=sys.stderr)
sys.exit(1)
'''


def line(record):
    return json.dumps(record, sort_keys=True, separators=(",", ":"))


def unit_lines(unit, started, requests=(), close=True, subject=None):
    """A unit's journal lines: its unit_open (of a subject's pull request, where subject is given), a
    start and a response for each request time, and its close."""
    lines = [line({"kind": "unit_open", "observation_id": unit + "/open", "unit_id": unit, "session": CANARY,
                   "subject": subject, "unit_started_at": started})]
    for seq, at in enumerate(requests, 1):
        lines.append(line({"kind": "request_start", "observation_id": f"{unit}/{seq}/start", "unit_id": unit,
                           "request_seq": str(seq), "request_started_at": at, "response_at": None}))
        lines.append(line({"kind": "response", "observation_id": f"{unit}/{seq}/response", "unit_id": unit,
                           "request_seq": str(seq), "request_started_at": at, "response_at": at}))
    if close:
        lines.append(line({"kind": "unit_close", "observation_id": unit + "/close", "unit_id": unit,
                           "summary": {"expected_request_count": str(len(requests))}}))
    return lines


def journal(*units):
    """A day file's bytes: each unit's lines in order, one a line."""
    return "".join(l + "\n" for unit in units for l in unit).encode("utf-8")


class Issue:
    """The report issue as the stand-in serves it: its files, each with versions of bytes."""

    def __init__(self):
        self.artifacts, self.bytes, self.refuse = [], {}, []

    def add(self, name, versions, sha=None):
        """versions: [(created_at, bytes)], numbered from 1. sha: a sha256 to name in place of the bytes'."""
        slug = name.replace(".", "-")
        listed = []
        for number, (created, data) in enumerate(versions, 1):
            self.bytes[f"{slug}@{number}"] = data.hex()
            digest = hashlib.sha256(data).hexdigest() if sha is None else sha
            listed.append({"number": number, "named": False, "created_at": created, "size": len(data),
                           "sha256": digest, "mime": "application/x-ndjson"})
        self.artifacts.append({"name": name, "slug": slug, "kind": "file", "versions": listed})
        return slug

    def day(self, day, *lines_of_units):
        data = "".join(l + "\n" for unit in lines_of_units for l in unit).encode("utf-8")
        return self.add(f"fork-route-journal-{day}.jsonl", [(f"{day}T23:59:59.000000001Z", data)])

    def registration(self, unit, started, published, subject=None):
        open_line = unit_lines(unit, started, close=False, subject=subject)[0] + "\n"
        return self.add(f"fork-route-unit-{unit}.jsonl", [(published, open_line.encode("utf-8"))])


class CollectJournals(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp(prefix="collect-journals-test."))
        self.bin = self.dir / "bin"
        self.bin.mkdir()
        stub = self.bin / "dispatch"
        stub.write_text(STUB)
        stub.chmod(0o755)
        self.log = self.dir / "calls.log"
        self.out = self.dir / "out"

    def tearDown(self):
        shutil.rmtree(self.dir)

    def run_collector(self, issue, start, end, launch="operator", out=None):
        """The collector over [start, end) into out (self.out where none is given), launched as the
        fork route's proof launches it: "operator" runs its words as a process of the harness
        (collectAsOperator), and "controller" gives bash the same words, each shell-quoted, as one
        command line, from a working directory of its own, as the daemon's controller runs it with
        its bash tool (collectAsController)."""
        state = self.dir / "state.json"
        state.write_text(json.dumps({"issue": ISSUE, "artifacts": issue.artifacts, "bytes": issue.bytes,
                                     "refuse": issue.refuse}))
        env = dict(os.environ, PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}", STUB_STATE=str(state),
                   STUB_LOG=str(self.log))
        args = [sys.executable, str(PROGRAM), "--issue", ISSUE, "--start", start, "--end", end,
                "--output", str(out or self.out)]
        cwd = None
        if launch == "controller":
            cwd = self.dir / "controller"
            cwd.mkdir(exist_ok=True)
            args = ["bash", "-c", shlex.join(args)]
        return subprocess.run(args, cwd=cwd, env=env, capture_output=True, text=True, timeout=60)

    def manifest(self, run, out=None):
        self.assertEqual(run.returncode, 0, run.stderr)
        return json.loads(((out or self.out) / "manifest.json").read_text())

    def collect_as(self, launch, issue, start, end):
        """The collector launched as launch over [start, end) into a directory of that launch: the
        directory and its manifest, whose sha256 the run printed, as the proof holds the
        controller's call's result to the manifest it left."""
        out = self.dir / f"out-{launch}"
        run = self.run_collector(issue, start, end, launch, out)
        m = self.manifest(run, out)
        self.assertIn("manifest manifest.json sha256:" + hashlib.sha256((out / "manifest.json").read_bytes()).hexdigest(),
                      run.stdout)
        return out, m

    def assert_newest(self, issue, out, m):
        """Each day file m names is its artifact's newest listed version, with that version's sha256,
        and its bytes under out are that version's."""
        listed = {a["name"]: a for a in issue.artifacts}
        for f in m["files"]:
            entry = listed[f["path"]]
            newest = max(v["number"] for v in entry["versions"])
            data = bytes.fromhex(issue.bytes[f"{entry['slug']}@{newest}"])
            self.assertEqual((f["artifact"], f["version"], f["digest"]),
                             (f"dispatch://{ISSUE}/artifact/{entry['slug']}", newest, "sha256:" + hashlib.sha256(data).hexdigest()))
            self.assertEqual((out / f["path"]).read_bytes(), data)

    def assert_whole(self, out, m, lines):
        """What the reader reads under out holds the unit of lines whole: each of its lines in a
        collected day file, and its registration, holding its unit_open line alone."""
        unit = json.loads(lines[0])["unit_id"]
        collected = {l for f in m["files"] for l in (out / f["path"]).read_text().splitlines()}
        self.assertEqual([l for l in lines if l not in collected], [], f"lines of {unit} no collected day file holds")
        registration = [g for g in m["registrations"] if g["unit_id"] == unit]
        self.assertEqual(len(registration), 1, f"the registrations of {unit} collected: {registration}")
        self.assertEqual((out / registration[0]["path"]).read_text(), lines[0] + "\n")

    def calls(self):
        return self.log.read_text().splitlines() if self.log.exists() else []

    def refused(self, run, code=1):
        self.assertEqual(run.returncode, code, run.stdout + run.stderr)
        self.assertFalse((self.out / "manifest.json").exists(), "a refused read wrote a manifest")

    def test_cj1_window(self):
        issue = Issue()
        a = unit_lines("a", "2026-12-07T01:10:00.000001Z", ["2026-12-07T01:10:02.000000Z"])
        b = unit_lines("b", "2026-12-07T02:20:00.000001Z", ["2026-12-07T02:20:01.000000Z"])
        v1 = "".join(l + "\n" for l in a).encode()
        v2 = "".join(l + "\n" for l in a + b).encode()
        day_slug = issue.add("fork-route-journal-2026-12-07.jsonl", [("2026-12-07T01:11:00Z", v1), ("2026-12-07T02:21:00Z", v2)])
        reg_a = issue.registration("a", "2026-12-07T01:10:00.000001Z", "2026-12-07T01:10:01.123456789Z")
        reg_b = issue.registration("b", "2026-12-07T02:20:00.000001Z", "2026-12-07T02:20:00.5+00:00")
        # b's registration has a later version, which is never read.
        issue.artifacts[-1]["versions"].append({"number": 2, "created_at": "2026-12-07T05:00:00Z", "sha256": "0" * 64})
        issue.registration("late", "2026-12-07T03:30:00.000001Z", "2026-12-07T03:30:01Z")
        tomorrow_lines = unit_lines("tomorrow", "2026-12-08T00:10:00.000001Z")
        tomorrow = issue.day("2026-12-08", tomorrow_lines)
        issue.add("notes.md", [("2026-12-07T00:00:00Z", b"# notes\n")])
        run = self.run_collector(issue, "2026-12-07T01:00:00Z", "2026-12-07T02:30:00Z")
        m = self.manifest(run)
        self.assertEqual(set(m), {"schema_version", "repository", "files", "registrations"})
        self.assertEqual((m["schema_version"], m["repository"]), (1, "cybermonklabs/legion"))
        self.assertEqual(m["files"], [{"path": "fork-route-journal-2026-12-07.jsonl", "day": "2026-12-07",
                                       "artifact": f"dispatch://{ISSUE}/artifact/{day_slug}", "version": 2,
                                       "digest": "sha256:" + hashlib.sha256(v2).hexdigest()},
                                      {"path": "fork-route-journal-2026-12-08.jsonl", "day": "2026-12-08",
                                       "artifact": f"dispatch://{ISSUE}/artifact/{tomorrow}", "version": 1,
                                       "digest": "sha256:" + hashlib.sha256(journal(tomorrow_lines)).hexdigest()}])
        self.assertEqual((self.out / "fork-route-journal-2026-12-07.jsonl").read_bytes(), v2)
        self.assertEqual((self.out / "fork-route-journal-2026-12-08.jsonl").read_bytes(), journal(tomorrow_lines))
        self.assertEqual([g["unit_id"] for g in m["registrations"]], ["a", "b"])
        for g, slug, published in ((m["registrations"][0], reg_a, "2026-12-07T01:10:01.123456789Z"),
                                   (m["registrations"][1], reg_b, "2026-12-07T02:20:00.5+00:00")):
            data = (self.out / g["path"]).read_bytes()
            self.assertEqual(g, {"unit_id": g["unit_id"], "path": f"fork-route-unit-{g['unit_id']}.jsonl", "day": "2026-12-07",
                                 "artifact": f"dispatch://{ISSUE}/artifact/{slug}", "version": 1,
                                 "digest": "sha256:" + hashlib.sha256(data).hexdigest(), "published_at": published})
        # The stand-in logs each download's whole path: version 1 of b's registration is read, never version 2.
        versions_of_b = f"/api/v1/issues/{ISSUE}/artifacts/{reg_b}/versions/"
        self.assertIn(versions_of_b + "1?download=true", self.calls())
        self.assertNotIn(versions_of_b + "2?download=true", self.calls())
        self.assertFalse(any("fork-route-unit-late" in c for c in self.calls()), "a registration after the window was read")
        self.assertNotIn(CANARY, run.stdout + run.stderr)
        self.assertIn("manifest manifest.json sha256:" + hashlib.sha256((self.out / "manifest.json").read_bytes()).hexdigest(),
                      run.stdout)

    def test_cj2_whole_unit_lost_across_midnight(self):
        issue = Issue()
        issue.day("2026-12-06", unit_lines("x", "2026-12-06T23:00:00.000001Z", ["2026-12-06T23:00:01.000000Z"]))
        issue.day("2026-12-07", unit_lines("y", "2026-12-07T00:30:00.000001Z", ["2026-12-07T00:30:01.000000Z"]))
        issue.registration("x", "2026-12-06T23:00:00.000001Z", "2026-12-06T23:00:00.5Z")
        issue.registration("lost", "2026-12-06T23:45:55.000000Z", "2026-12-06T23:45:55.5Z")
        issue.registration("y", "2026-12-07T00:30:00.000001Z", "2026-12-07T00:30:00.5Z")
        m = self.manifest(self.run_collector(issue, "2026-12-07T00:00:00Z", "2026-12-07T02:00:00Z"))
        self.assertEqual([f["day"] for f in m["files"]], ["2026-12-06", "2026-12-07"])
        self.assertEqual([g["unit_id"] for g in m["registrations"]], ["lost", "x", "y"])
        self.assertEqual(next(g for g in m["registrations"] if g["unit_id"] == "lost")["day"], "2026-12-06")

    def test_cj3_every_earlier_day_and_registration(self):
        issue = Issue()
        issue.day("2026-12-01", unit_lines("ended", "2026-12-01T05:00:00.000001Z", ["2026-12-01T05:00:01.000000Z"]))
        issue.day("2026-12-03", unit_lines("killed", "2026-12-03T10:00:00.000001Z", ["2026-12-03T10:00:01.000000Z"], close=False),
                  unit_lines("beside", "2026-12-03T11:00:00.000001Z", ["2026-12-03T11:00:01.000000Z"]))
        issue.day("2026-12-07", unit_lines("now", "2026-12-07T01:00:00.000001Z", ["2026-12-07T01:00:01.000000Z"]))
        issue.registration("ended", "2026-12-01T05:00:00.000001Z", "2026-12-01T05:00:00.5Z")
        issue.registration("killed", "2026-12-03T10:00:00.000001Z", "2026-12-03T10:00:00.5Z")
        issue.registration("beside", "2026-12-03T11:00:00.000001Z", "2026-12-03T11:00:00.5Z")
        issue.registration("now", "2026-12-07T01:00:00.000001Z", "2026-12-07T01:00:00.5Z")
        run = self.run_collector(issue, "2026-12-07T01:00:00Z", "2026-12-07T02:00:00Z")
        m = self.manifest(run)
        self.assertEqual([f["day"] for f in m["files"]], ["2026-12-01", "2026-12-03", "2026-12-07"])
        self.assertEqual([g["unit_id"] for g in m["registrations"]], ["beside", "ended", "killed", "now"])
        self.assertIn("3 day files through 2026-12-07 and 4 registrations published before 2026-12-07T02:00:00Z", run.stdout)

    def test_cj4_history_from_days_earlier(self):
        issue = Issue()
        subject = "cybermonklabs/legion#9"
        # A unit whose close is kept while its second answer is missing, five days before the window.
        tail = unit_lines("tail", "2026-12-02T08:00:00.000001Z", ["2026-12-02T08:00:01.000000Z", "2026-12-02T08:00:02.000000Z"])
        del tail[-2]
        issue.day("2026-12-02", tail)
        # A subject's first change, its later attempt, and its unit in the window.
        issue.day("2026-12-03", unit_lines("first", "2026-12-03T09:00:00.000001Z", ["2026-12-03T09:00:01.000000Z"], subject=subject))
        # A unit whose open line is published a day before the rest of its lines.
        split = unit_lines("split", "2026-12-05T23:59:59.000001Z", ["2026-12-06T00:00:01.000000Z"])
        issue.day("2026-12-05", split[:1], unit_lines("again", "2026-12-05T09:00:00.000001Z", ["2026-12-05T09:00:01.000000Z"], subject=subject))
        issue.day("2026-12-06", split[1:])
        issue.day("2026-12-07", unit_lines("now", "2026-12-07T01:00:00.000001Z", ["2026-12-07T01:00:01.000000Z"], subject=subject))
        issue.registration("tail", "2026-12-02T08:00:00.000001Z", "2026-12-02T08:00:00.5Z")
        issue.registration("first", "2026-12-03T09:00:00.000001Z", "2026-12-03T09:00:00.5Z", subject=subject)
        issue.registration("again", "2026-12-05T09:00:00.000001Z", "2026-12-05T09:00:00.5Z", subject=subject)
        issue.registration("split", "2026-12-05T23:59:59.000001Z", "2026-12-05T23:59:59.5Z")
        issue.registration("now", "2026-12-07T01:00:00.000001Z", "2026-12-07T01:00:00.5Z", subject=subject)
        m = self.manifest(self.run_collector(issue, "2026-12-07T01:00:00Z", "2026-12-07T02:00:00Z"))
        self.assertEqual([f["day"] for f in m["files"]], ["2026-12-02", "2026-12-03", "2026-12-05", "2026-12-06", "2026-12-07"])
        self.assertEqual([g["unit_id"] for g in m["registrations"]], ["again", "first", "now", "split", "tail"])
        self.assertEqual((self.out / "fork-route-journal-2026-12-02.jsonl").read_bytes(), "".join(l + "\n" for l in tail).encode())
        self.assertEqual(next(g for g in m["registrations"] if g["unit_id"] == "split")["day"], "2026-12-05")

    def test_cj5_bytes_unlike_their_metadata(self):
        issue = Issue()
        issue.day("2026-12-07", unit_lines("a", "2026-12-07T01:00:00.000001Z"))
        issue.add("fork-route-unit-a.jsonl", [("2026-12-07T01:00:00.5Z", b"{}\n")], sha="1" * 64)
        run = self.run_collector(issue, "2026-12-07T01:00:00Z", "2026-12-07T02:00:00Z")
        self.refused(run)
        self.assertIn("fork-route-unit-a.jsonl version 1", run.stderr)
        self.assertIn("sha256", run.stderr)

    def test_cj6_refused_reads(self):
        issue = Issue()
        issue.day("2026-12-07", unit_lines("a", "2026-12-07T01:00:00.000001Z"))
        slug = issue.registration("a", "2026-12-07T01:00:00.000001Z", "2026-12-07T01:00:00.5Z")
        issue.refuse = [f"/api/v1/issues/{ISSUE}/artifacts/{slug}/versions/1"]
        run = self.run_collector(issue, "2026-12-07T01:00:00Z", "2026-12-07T02:00:00Z")
        self.refused(run)
        self.assertIn("403 FORBIDDEN", run.stderr)
        shutil.rmtree(self.out, ignore_errors=True)
        issue.refuse = [f"/api/v1/issues/{ISSUE}/artifacts"]
        self.refused(self.run_collector(issue, "2026-12-07T01:00:00Z", "2026-12-07T02:00:00Z"))

    def test_cj7_metadata_without_a_fixed_version(self):
        issue = Issue()
        issue.day("2026-12-07", unit_lines("a", "2026-12-07T01:00:00.000001Z"))
        issue.artifacts[-1]["versions"][0]["sha256"] = None
        self.refused(self.run_collector(issue, "2026-12-07T01:00:00Z", "2026-12-07T02:00:00Z"))
        issue = Issue()
        issue.registration("a", "2026-12-07T01:00:00.000001Z", "2026-12-07T01:00:00.5Z")
        issue.artifacts[-1]["versions"][0]["number"] = 2
        self.refused(self.run_collector(issue, "2026-12-07T01:00:00Z", "2026-12-07T02:00:00Z"))

    def test_cj8_usage(self):
        issue = Issue()
        for start, end in (("2026-12-07T01:00:00+01:00", "2026-12-07T02:00:00Z"),
                           ("2026-12-07T02:00:00Z", "2026-12-07T02:00:00Z"),
                           ("2026-12-07", "2026-12-07T02:00:00Z")):
            self.refused(self.run_collector(issue, start, end), code=2)
        self.out.mkdir()
        (self.out / "left.txt").write_text("an earlier run's file\n")
        run = self.run_collector(issue, "2026-12-07T01:00:00Z", "2026-12-07T02:00:00Z")
        self.assertEqual(run.returncode, 2, run.stderr)
        state = self.dir / "state.json"
        env = dict(os.environ, PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}", STUB_STATE=str(state),
                   STUB_LOG=str(self.log))
        bad = subprocess.run([sys.executable, str(PROGRAM), "--issue", "acme-7", "--start", "2026-12-07T01:00:00Z",
                              "--end", "2026-12-07T02:00:00Z", "--output", str(self.dir / "other")],
                             env=env, capture_output=True, text=True, timeout=60)
        self.assertEqual(bad.returncode, 2, bad.stderr)
        self.assertEqual(self.calls(), [], "a usage error read Dispatch")

    def test_cj9_a_line_that_is_no_record(self):
        issue = Issue()
        ended = unit_lines("ended", "2026-12-01T05:00:00.000001Z", ["2026-12-01T05:00:01.000000Z"])
        issue.day("2026-12-01", ended, ["{not a record"])
        issue.registration("ended", "2026-12-01T05:00:00.000001Z", "2026-12-01T05:00:00.5Z")
        run = self.run_collector(issue, "2026-12-07T01:00:00Z", "2026-12-07T02:00:00Z")
        m = self.manifest(run)
        self.assertEqual([g["unit_id"] for g in m["registrations"]], ["ended"])
        self.assertEqual([f["day"] for f in m["files"]], ["2026-12-01"])
        self.assertEqual((self.out / "fork-route-journal-2026-12-01.jsonl").read_bytes(),
                         "".join(l + "\n" for l in ended + ["{not a record"]).encode())

    def test_cj10_publication_after_midnight(self):
        issue = Issue()
        before = unit_lines("before", "2026-12-07T23:10:00.000001Z", ["2026-12-07T23:10:01.000000Z"])
        beside = unit_lines("beside", "2026-12-07T23:20:00.000001Z", ["2026-12-07T23:20:01.000000Z"])
        issue.add("fork-route-journal-2026-12-07.jsonl", [("2026-12-07T23:11:00Z", journal(before)),
                                                          ("2026-12-07T23:21:00Z", journal(before, beside))])
        issue.registration("before", "2026-12-07T23:10:00.000001Z", "2026-12-07T23:10:00.5Z")
        issue.registration("beside", "2026-12-07T23:20:00.000001Z", "2026-12-07T23:20:00.5Z")
        # Registered at 23:50, its lines published in the next day's file at 00:10.
        late = unit_lines("late", "2026-12-07T23:50:00.000001Z", ["2026-12-07T23:50:01.000000Z"])
        issue.registration("late", "2026-12-07T23:50:00.000001Z", "2026-12-07T23:50:00.5Z")
        issue.add("fork-route-journal-2026-12-08.jsonl", [("2026-12-08T00:10:00Z", journal(late))])
        manifests = {}
        for launch in LAUNCHES:
            with self.subTest(launch=launch):
                # The reading's last hour ends at 24:00.
                out, m = self.collect_as(launch, issue, "2026-12-07T23:00:00Z", "2026-12-08T00:00:00Z")
                self.assertEqual([f["day"] for f in m["files"]], ["2026-12-07", "2026-12-08"])
                self.assert_newest(issue, out, m)
                self.assertEqual([g["unit_id"] for g in m["registrations"]], ["before", "beside", "late"])
                self.assert_whole(out, m, late)
                manifests[launch] = m
        self.assertEqual(manifests.get("operator"), manifests.get("controller"))

    def test_cj11_publication_two_days_late(self):
        issue = Issue()
        before = unit_lines("before", "2026-12-07T23:10:00.000001Z", ["2026-12-07T23:10:01.000000Z"])
        issue.day("2026-12-07", before)
        issue.registration("before", "2026-12-07T23:10:00.000001Z", "2026-12-07T23:10:00.5Z")
        # Registered at 23:50 on the reading's last day, its lines published at 01:00 two UTC days later.
        late = unit_lines("late", "2026-12-07T23:50:00.000001Z", ["2026-12-07T23:50:01.000000Z"])
        issue.registration("late", "2026-12-07T23:50:00.000001Z", "2026-12-07T23:50:00.5Z")
        # Units started after the window: one of the day between, and one in the late day's file.
        between = unit_lines("between", "2026-12-08T10:00:00.000001Z", ["2026-12-08T10:00:01.000000Z"])
        issue.day("2026-12-08", between)
        issue.registration("between", "2026-12-08T10:00:00.000001Z", "2026-12-08T10:00:00.5Z")
        after = unit_lines("after", "2026-12-09T00:30:00.000001Z", ["2026-12-09T00:30:01.000000Z"])
        issue.registration("after", "2026-12-09T00:30:00.000001Z", "2026-12-09T00:30:00.5Z")
        issue.add("fork-route-journal-2026-12-09.jsonl", [("2026-12-09T00:31:00Z", journal(after)),
                                                          ("2026-12-09T01:00:00Z", journal(after, late))])
        manifests = {}
        for launch in LAUNCHES:
            with self.subTest(launch=launch):
                out, m = self.collect_as(launch, issue, "2026-12-07T23:00:00Z", "2026-12-08T00:00:00Z")
                self.assertEqual([f["day"] for f in m["files"]], ["2026-12-07", "2026-12-08", "2026-12-09"])
                self.assert_newest(issue, out, m)
                self.assert_whole(out, m, late)
                # The later units reach the reader only as day-file lines at their own recorded times,
                # after the window: their registrations, published after its last hour, are not taken.
                self.assertEqual([g["unit_id"] for g in m["registrations"]], ["before", "late"])
                manifests[launch] = m
        self.assertEqual(manifests.get("operator"), manifests.get("controller"))


if __name__ == "__main__":
    unittest.main(verbosity=2)
