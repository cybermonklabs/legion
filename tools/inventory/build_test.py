"""Controls for the inventory builder, over small file fixtures."""

import json
import subprocess
import os
import re
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import mock
from xml.sax.saxutils import quoteattr

from inventory import build, evidence
from inventory.testrun import GATHERED_WITH, Run, bazel_report, go_report


def write(path, text):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)


# Bazel's report of a test that failed and wrote none, as two real runs left it: one of
# `//packages/dispatch:e2e_multiprocess_dashboard_12`, killed at its 60 seconds with 12 cases to
# report, and one of `//bazel/go:check_go_work_sum`, which is one case and failed.
DASHBOARD = "packages/dispatch/e2e_multiprocess_dashboard_12"
WORK_SUM = "bazel/go/check_go_work_sum"
TIMED_OUT = bazel_report(DASHBOARD, code=142, seconds=60)
ONE_CASE_FAILED = bazel_report(WORK_SUM, code=1, seconds=32)

TEST_WROTE = """<testsuites>
	<testsuite errors="0" failures="0" skipped="0" tests="2" time="12.782" name="github.com/sjawhar/legion/daemon/internal/daemon.TestComposedWorkflowsLive" timestamp="2026-12-26T21:01:03.281Z">
		<testcase classname="daemon" name="TestComposedWorkflowsLive" time="12.780"></testcase>
		<testcase classname="daemon" name="TestComposedWorkflowsLive/readers" time="12.780"></testcase>
	</testsuite>
</testsuites>
"""


BUN_XML = """<?xml version="1.0"?>
<testsuites name="bun test" tests="2">
  <testsuite name="b/x.test.ts">
    <testcase name="adds" file="b/x.test.ts" line="4" time="0.1"/>
    <testsuite name="a group">
      <testcase name="nested" file="b/x.test.ts" line="7" time="0.2"/>
    </testsuite>
  </testsuite>
</testsuites>
"""

BUN_SKIPPED_XML = """<?xml version="1.0"?>
<testsuites name="bun test" tests="1">
  <testsuite name="b/x.test.ts">
    <testcase name="adds" file="b/x.test.ts" line="4" time="0.1"><skipped/></testcase>
  </testsuite>
</testsuites>
"""


def bun_xml(cases):
    """A Bun JUnit report, as the runner writes one: a suite for each file, and each case naming
    the file it is in, relative to the runner's own directory."""
    suites = ""
    for file, names in cases:
        body = "".join(f"<testcase name={quoteattr(name)} file={quoteattr(file)} line=\"4\""
                       " time=\"0.1\"/>" for name in names)
        suites += f"<testsuite name={quoteattr(file)}>{body}</testsuite>"
    return f'<?xml version="1.0"?><testsuites name="bun test">{suites}</testsuites>'


CONTRACTS = "//packages/contracts:bun_test"
CONTRACTS_DIRECTORY = "packages/contracts"
COMPUTED_SOURCE = "packages/contracts/src/dispatch-api-sessions.test.ts"
STATIC_SOURCE = "packages/contracts/src/sha256.test.ts"
STATIC_CASE_NAME = "digests every length as node:crypto's SHA-256 does"
COMPUTED_CASE_NAMES = ("HTTP Stop no-answer response: cause is not text",
                       "HTTP Stop no-answer response: no responder")

# `casecap.bun_timeouts.parse_sources` wrote these rows; `BunRowsContractTests` holds them to it.
# The text the parser reads for each. It is no copy to keep: the files of these names may change.
CONTRACTS_SOURCES = {
    COMPUTED_SOURCE: """import { expect, test } from "bun:test";

import noAnswer from "../fixtures/agent-interrupt-no-answer.json";
import { AgentInterruptNoAnswerResponseSchema } from "./dispatch-api";

for (const { name, valid, value } of noAnswer) {
  test(`HTTP Stop no-answer response: ${name}`, () => {
    expect(AgentInterruptNoAnswerResponseSchema.safeParse(value).success).toBe(valid);
  });
}
""",
    STATIC_SOURCE: """import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { sha256Hex } from "./sha256";

test("digests every length as node:crypto's SHA-256 does", () => {
  expect(sha256Hex(new Uint8Array())).toBe(createHash("sha256").digest("hex"));
});
""",
}
CONTRACTS_BUN_ROWS = {
    COMPUTED_SOURCE: {
        "calls": [
            {
                "computed": True,
                "id": [
                    COMPUTED_SOURCE,
                    "`HTTP Stop no-answer response: ${name}`"
                ],
                "key": "[\"`HTTP Stop no-answer response: ${name}`\",1]",
                "kind": "row",
                "line": 7,
                "literal": None,
                "map": None,
                "order": 232,
                "plain": False,
                "preloadMode": None,
                "raw": None,
                "rawText": None,
                "resolved": None,
                "table": False,
                "text": "a6ada4a4d786f7dafd9ea1e150627f682718d54ad2abe82484eca0a46de9d3f4"
            }
        ],
        "computedNames": True,
        "helpers": {
            "exports": {},
            "functions": {},
            "sites": [],
            "stars": []
        },
        "problems": [],
        "setterValue": False,
        "staticRows": []
    },
    STATIC_SOURCE: {
        "calls": [
            {
                "computed": False,
                "id": [
                    STATIC_SOURCE,
                    "digests every length as node:crypto's SHA-256 does"
                ],
                "key": "[\"digests every length as node:crypto's SHA-256 does\",1]",
                "kind": "row",
                "line": 5,
                "literal": None,
                "map": None,
                "order": 122,
                "plain": True,
                "preloadMode": None,
                "raw": None,
                "rawText": None,
                "resolved": None,
                "table": False,
                "text": "b6a6a22d3d9f317c7548470698a010297b4f807da7774ccbe903931f8e68691a"
            }
        ],
        "computedNames": False,
        "helpers": {
            "exports": {},
            "functions": {},
            "sites": [],
            "stars": []
        },
        "problems": [],
        "setterValue": False,
        "staticRows": [
            [
                STATIC_SOURCE,
                "digests every length as node:crypto's SHA-256 does"
            ]
        ]
    }
}

BINARY = "//p:api_inner"
DECLARED = ["TestA", "TestB", "TestC", "TestD"]


def variant(**kw):
    base = {"Label": "//p:api_test", "Files": ["p/a_test.go"], "Tags": [], "Arch": "amd64",
            "Run": "", "Skip": "", "ExactTag": "", "Shard": 0, "Shards": 1, "Race": True}
    base.update(kw)
    return base


def cases_answer(label, subtests=(), computed=(), skips=(), files=("p/a_test.go",)):
    return {"Label": label, "Files": list(files), "Subtests": list(subtests),
            "Computed": list(computed), "Skips": list(skips), "Unknown": []}


def subtest(name, test, file="p/a_test.go", line=1, path=None):
    return {"Name": name, "Test": test, "File": file, "Line": line,
            "Path": path or name.split("/")[1:], "Ambiguous": False}


def census_answer(label, names, *, filtered=DECLARED, other_shard=()):
    """One answer in the shape `bazel/casecap/census` writes: the tests the target runs, and each
    other test of its sources with the reason it does not, here a filter for those of `filtered`
    and the shard for those of `other_shard`. `CensusContractTests` holds this shape to the
    producer's own output, so a fixture written here cannot outlive the contract."""
    return {"Label": label, "Names": list(names), "Absent": [
        {"Name": name, "OtherShard": name in other_shard,
         "Reason": "it is in another shard" if name in other_shard else "-test.run does not match it"}
        for name in dict.fromkeys([*filtered, *other_shard]) if name not in names]}


def run_real_census(root, requests):
    """The answers the real census binary writes for these requests. The binary comes from
    LEGION_INVENTORY_CENSUS where a Bazel target supplies it, else `go run` over its source.
    Where neither can run, the caller is told so and the test fails: a fixture that silently
    stood in for the producer is the fault this helper exists to prevent."""
    census = os.environ.get("LEGION_INVENTORY_CENSUS")
    command = [census] if census else [
        "go", "run", "./bazel/casecap/census/main.go"]
    text = "".join(json.dumps(request, sort_keys=True) + "\n" for request in requests)
    result = subprocess.run(command, input=text, capture_output=True, text=True, cwd=root,
                            env={**os.environ, "GOWORK": "off", "GO111MODULE": "off"})
    if result.returncode != 0:
        raise AssertionError(
            f"the census producer could not be run ({' '.join(command)}): {result.stderr[-400:]}")
    return [json.loads(line) for line in result.stdout.splitlines() if line.strip()]


def skip_row(test, name, environment=(), expression="", file="p/a_test.go", line=3):
    return {"Test": test, "Name": name, "File": file, "Line": line, "Expression": expression,
            "Environment": list(environment), "EnvironmentExpressions": []}


def declared_row(test, import_path, runs_when, configuration=(), line=7, runs_in=()):
    return {"test": test, "import_path": import_path, "runs_when": runs_when,
            "configuration": list(configuration), "runs_in": list(runs_in), "line": line}


class Scene:
    """One run's gathered evidence, laid out as collect.sh lays it out: the lists, the events and
    the reports of the run, and the invocation of the run that wrote them, which the inventory
    records as what its names were derived from."""

    RUN = "gather-invocation"

    def __init__(self, temp):
        self.root = Path(temp)
        self.lists = self.root / "lists"
        self.shard_lists = self.root / "shard-lists"
        self.run_lists = self.root / "run-lists"
        self.testlogs = self.root / "testlogs"
        for directory in (self.lists, self.shard_lists, self.run_lists):
            directory.mkdir()
        self.bep = self.root / "bep.json"
        self.run = Run(self.RUN)
        self.run.write(self.root)

    def list_of(self, label, names):
        write(self.lists / f"{evidence.mangle(label)}.txt", "\n".join(names) + "\n")

    def shard_of(self, label, names):
        write(self.shard_lists / f"{evidence.mangle(label)}.txt", "\n".join(names) + "\n")

    def run_list_of(self, label, names):
        write(self.run_lists / f"{evidence.mangle(label)}.txt", "\n".join(names) + "\n")

    def run_shard_of(self, label, names):
        write(self.run_lists / f"{evidence.mangle(label)}.shard.txt", "\n".join(names) + "\n")

    def report(self, label, xml, **action):
        """One test action of the run and the report it left (`testrun.Run.add`)."""
        self.run.add(label, xml, **action)
        self.run.write(self.root)

    def build(self, plan_doc, *, census, cases, bun_rows=None, skips=None, skips_path="skips.sh",
              hand=(), commit="c0ffee", labels=None, unreadable=()):
        # A plan the planner wrote always says what a target selection narrowed it by and which
        # tests no full run selects; the plan that says neither has its own control in
        # WholeInventoryTests. It says as well which commit its rule graph is of.
        plan_doc = {"restricted": [], "excluded": [], "commit": commit, **plan_doc}
        return build.build(
            plan_doc, census=list(census), cases=list(cases),
            bun_rows=bun_rows or {}, lists_dir=self.lists, shard_lists_dir=self.shard_lists,
            run_lists_dir=self.run_lists, testlogs_dir=self.testlogs, skips=skips,
            skips_path=skips_path, hand=list(hand), commit=commit, labels=labels,
            unreadable=unreadable, bep=self.bep)


def targets_by_label(document):
    return {target["label"]: target for target in document["targets"]}


def tests_by_name(target):
    return {test["name"]: test for test in target["tests"]}


class LabelMapTests(unittest.TestCase):
    """The per-target evidence directories are keyed by a mangled label, so two labels that
    mangle alike would read one another's lists and reports."""

    def plan_of(self, *labels):
        return {"schema": "legion.inventory.plan.v1", "excluded": [], "unknown": [], "targets": [
            {"label": label, "runner": "go", "binary": BINARY,
             "variant": variant(Label=label), "unknown": []} for label in labels]}

    def test_two_labels_that_mangle_alike_are_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            document = scene.build(self.plan_of("//p:a_test", "//p_a:test"),
                                   census=[census_answer("//p:a_test", ["TestA"]),
                                           census_answer("//p_a:test", ["TestA"])], cases=[])
        self.assertEqual(document["status"], "unknown")
        self.assertIn("the labels //p:a_test, //p_a:test share the on-disk name __p_a_test",
                      document["unknown"])

    def test_a_map_that_binds_a_name_to_another_label_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            path = scene.root / "labels.tsv"
            write(path, "__p_a_test\t//other:a_test\n")
            document = scene.build(self.plan_of("//p:a_test"), cases=[],
                                   census=[census_answer("//p:a_test", ["TestA"])],
                                   labels=str(path))
        self.assertEqual(document["status"], "unknown")
        self.assertIn("the labels map binds __p_a_test to //other:a_test, not //p:a_test",
                      document["unknown"])

    def test_a_map_that_agrees_adds_no_finding(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            path = scene.root / "labels.tsv"
            write(path, "__p_a_test\t//p:a_test\n")
            scene.list_of("//p:a_test", ["TestA"])
            scene.report("//p:a_test", go_report([("TestA", "pass")]))
            document = scene.build(self.plan_of("//p:a_test"),
                                   census=[census_answer("//p:a_test", ["TestA"])],
                                   cases=[cases_answer("//p:a_test")], labels=str(path))
        self.assertEqual(document["unknown"], [])
        self.assertEqual(document["status"], "complete")

class PositiveControlTests(unittest.TestCase):
    def test_sharded_go_part_and_bun_build_complete(self):
        plan_doc = {"schema": "legion.inventory.plan.v1", "excluded": [], "unknown": [], "targets": [
            {"label": "//p:api_test", "runner": "go", "binary": BINARY,
             "variant": variant(Skip="^Test(A|B)$", Shard=0, Shards=2), "unknown": []},
            {"label": "//p:api_part_test", "runner": "go", "binary": BINARY,
             "variant": variant(Label="//p:api_part_test", Run="^TestD$"), "unknown": []},
            {"label": "//b:bun_test", "runner": "bun",
             "bun": {"directory": "", "files": ["b/x.test.ts"]}, "unknown": []},
        ]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.list_of("//p:api_part_test", DECLARED)
            scene.shard_of("//p:api_test", ["TestA", "TestC"])
            scene.report("//p:api_test", go_report([("TestC", "pass"), ("TestC/sub1", "pass")]))
            scene.report("//p:api_part_test", go_report([("TestD", "pass")]))
            scene.report("//b:bun_test", BUN_XML)
            document = scene.build(
                plan_doc,
                census=[census_answer("//p:api_test", ["TestC"], other_shard=["TestB", "TestD"]),
                        census_answer("//p:api_part_test", ["TestD"])],
                cases=[
                    cases_answer("//p:api_test", subtests=[
                        subtest("TestC/sub1", "TestC", line=10),
                        subtest("TestA/x", "TestA", line=5),
                        subtest("TestD/y", "TestD", line=20)]),
                    cases_answer("//p:api_part_test"),
                ],
                bun_rows={"b/x.test.ts": {"staticRows": [
                    ["b/x.test.ts", "adds"], ["b/x.test.ts", "a group", "nested"]]}},
            )
        self.assertEqual(document["status"], "complete")
        api = targets_by_label(document)["//p:api_test"]
        self.assertEqual([t["name"] for t in api["tests"]], ["TestC", "TestC/sub1"])
        self.assertEqual(tests_by_name(api)["TestC"]["evidence"], ["list", "run", "source"])
        self.assertEqual(tests_by_name(api)["TestC/sub1"]["evidence"], ["run", "source"])
        absent = {item["name"]: item["reason"] for item in api["absent"]}
        self.assertIn("-test.run does not match it", absent["TestA/x"])
        self.assertIn("another shard", absent["TestD/y"])
        part = targets_by_label(document)["//p:api_part_test"]
        self.assertEqual([t["name"] for t in part["tests"]], ["TestD"])
        bun = targets_by_label(document)["//b:bun_test"]
        self.assertEqual([t["name"] for t in bun["tests"]], [
            '["b/x.test.ts","a group","nested"]', '["b/x.test.ts","adds"]'])


class ShardReadingTests(unittest.TestCase):
    def test_shard_list_disagreeing_with_positional_is_a_finding(self):
        plan_doc = {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(Shard=0, Shards=2), "unknown": []}]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.shard_of("//p:api_test", ["TestA", "TestD"])
            scene.report("//p:api_test", go_report([("TestA", "pass"), ("TestD", "pass")]))
            document = scene.build(plan_doc, cases=[cases_answer("//p:api_test")], census=[
                census_answer("//p:api_test", ["TestA", "TestC"], other_shard=["TestB", "TestD"])])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        line, = [line for line in target["unknown"] if "disagrees with the positional" in line]
        self.assertIn("only in the list: ['TestD']; only in the census: ['TestC']", line)


class CensusSelectionTests(unittest.TestCase):
    """The census's own reading of which tests of a binary a target runs, with its reason for each
    of the others, by the producer itself. `build` reads neither filter, shard nor tag again."""

    REPO = Path(__file__).resolve().parents[2]
    CENSUS = ["tools/inventory/cases/testdata/census/a_test.go"]
    TAGGED = ["tools/inventory/cases/testdata/tagged/included_test.go",
              "tools/inventory/cases/testdata/tagged/excluded_test.go"]

    def answer(self, files=None, **named):
        found, = run_real_census(self.REPO, [variant(Files=files or self.CENSUS, **named)])
        return found["Names"], {row["Name"]: row for row in found["Absent"]}

    def test_every_test_of_the_sources_is_run_or_has_its_reason(self):
        everything, absent = self.answer()
        self.assertEqual(absent, {})
        self.assertIn("TestSkip", everything)
        for named in ({"Run": "^(TestSkip|TestConst)$"}, {"Skip": "^TestSkip$"},
                      {"Shard": 1, "Shards": 3}, {"Run": "^TestNone$"}):
            with self.subTest(**named):
                names, absent = self.answer(**named)
                self.assertEqual(sorted([*names, *absent]), sorted(everything))
                self.assertTrue(absent)
                self.assertTrue(all(row["Reason"] for row in absent.values()))

    def test_a_filter_is_read_as_go_reads_it(self):
        """A filter of a subtest runs its parent, and a skip of a subtest leaves its parent."""
        for named, expected in (({"Run": "^(TestSkip|TestConst)$"}, {"TestSkip", "TestConst"}),
                                ({"Run": "^TestSub.*$"}, {"TestSubSkip"}),
                                ({"Run": "^TestConst/only$"}, {"TestConst"})):
            with self.subTest(**named):
                self.assertEqual(set(self.answer(**named)[0]), expected)
        self.assertIn("TestConst", self.answer(Skip="^TestConst/only$")[0])
        self.assertNotIn("TestConst", self.answer(Skip="^TestConst$")[0])

    def test_only_the_tests_of_another_shard_are_marked_so(self):
        names, absent = self.answer(Skip="^TestNested$", Shard=0, Shards=2)
        self.assertFalse(absent["TestNested"]["OtherShard"])
        self.assertTrue(absent["TestConst"]["OtherShard"])
        self.assertIn("TestComputed", names)

    def test_a_tagged_target_runs_the_tests_of_the_files_with_its_tag(self):
        """`wrapper.sh --tagged` runs the tests of the files that carry the tag, and the binary
        lists every test it was compiled with."""
        names, absent = self.answer(self.TAGGED, Tags=["special"], ExactTag="special")
        self.assertEqual(names, ["TestExcluded"])
        self.assertIn('"special"', absent["TestIncluded"]["Reason"])

    def test_a_tagged_target_expects_what_it_runs_and_not_what_its_binary_lists(self):
        label = "//p:tagged_test"
        held = variant(Label=label, Files=self.TAGGED, Tags=["special"], ExactTag="special")
        census = run_real_census(self.REPO, [held])
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of(label, ["TestExcluded", "TestIncluded"])
            scene.report(label, go_report([("TestExcluded", "pass"), ("TestExcluded/y", "pass")]))
            document = scene.build(
                {"targets": [{"label": label, "runner": "go", "binary": BINARY, "variant": held,
                              "unknown": []}]}, census=census,
                cases=[cases_answer(label, files=self.TAGGED,
                                    subtests=[subtest("TestExcluded/y", "TestExcluded"),
                                              subtest("TestIncluded/x", "TestIncluded")])])
        target, = document["targets"]
        self.assertEqual(target["status"], "complete", target["unknown"])
        self.assertEqual(list(tests_by_name(target)), ["TestExcluded", "TestExcluded/y"])
        self.assertEqual([row["name"] for row in target["absent"]], ["TestIncluded/x"])

    def test_a_test_in_the_binary_or_the_census_alone_is_unknown(self):
        for listed, census, said in (
                (DECLARED, census_answer("//p:api_test", ["TestA", "TestB", "TestC"], filtered=()),
                 "the binary declares ['TestD'] and the census of its sources holds none"),
                (DECLARED[:3], census_answer("//p:api_test", DECLARED),
                 "says that the target runs ['TestD'], which the binary does not declare")):
            with self.subTest(said=said), TemporaryDirectory() as temp:
                scene = Scene(temp)
                scene.list_of("//p:api_test", listed)
                scene.report("//p:api_test", go_report([(name, "pass") for name in listed]))
                document = scene.build(
                    {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                  "variant": variant(), "unknown": []}]},
                    census=[census], cases=[cases_answer("//p:api_test")])
            target, = document["targets"]
            line, = target["unknown"]
            self.assertIn(said, line)
            self.assertEqual(list(tests_by_name(target)), listed)


class EvidenceRunTests(unittest.TestCase):
    """The run the inventory is made from is held to the rule a run under test is held to, and to
    one more: it is evidence for the names that a test computes only where it passed. A test that
    failed or was stopped can have named only some of its subtests, and no list holds the others."""

    def built(self, *reports, **action):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            for number, report in enumerate(reports, 1):
                scene.report("//p:api_test", report, run=number, runs=len(reports), **action)
            document = scene.build(
                {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                              "variant": variant(), "unknown": []}]},
                census=[census_answer("//p:api_test", DECLARED)],
                cases=[cases_answer("//p:api_test")])
        return targets_by_label(document)["//p:api_test"]

    def whole(self, **changed):
        return go_report([(name, changed.get(name, "pass")) for name in DECLARED
                          if changed.get(name, "pass") is not None])

    def test_a_run_that_passed_every_test_is_complete(self):
        target = self.built(self.whole())
        self.assertEqual(target["status"], "complete", target["unknown"])

    def test_a_test_that_failed_leaves_the_target_unknown(self):
        """`t.Fatal` in its set-up ends a test before it names one of its subtests, and the scan
        of the sources need not see that it names any."""
        line, = self.built(self.whole(TestB="fail"))["unknown"]
        self.assertIn("//p:api_test: run 1 shard 1 attempt 1 ended FAILED (TestB), so it can have "
                      "stopped before it named each test that it computes", line)

    def test_a_failure_of_an_attempt_that_was_run_again_and_passed_is_none(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", self.whole(TestB="fail"), attempt=1, attempts=2)
            scene.report("//p:api_test", self.whole(), attempt=2, attempts=2)
            document = scene.build(
                {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                              "variant": variant(), "unknown": []}]},
                census=[census_answer("//p:api_test", DECLARED)],
                cases=[cases_answer("//p:api_test")])
        target, = document["targets"]
        self.assertEqual(target["status"], "complete", target["unknown"])

    def test_a_declared_test_the_run_did_not_end_leaves_the_target_unknown(self):
        """The run died in TestC, so TestD never started: the report holds nothing of it."""
        for state in ("unfinished", "panic"):
            with self.subTest(state=state):
                unknown = self.built(self.whole(TestC=state, TestD=None))["unknown"]
                self.assertEqual(len(unknown), 3, unknown)
                self.assertIn("attempt 1 ended FAILED (TestC)", unknown[0])
                self.assertIn("TestC: run 1 of the evidence started", unknown[1])
                self.assertIn("TestD: run 1 of the evidence reports no result of it", unknown[2])

    def test_each_run_number_of_the_evidence_is_held_to_every_test(self):
        line, = self.built(self.whole(), self.whole(TestB=None))["unknown"]
        self.assertIn("TestB: run 2 of the evidence reports no result of it", line)

    def test_an_action_that_was_stopped_leaves_the_target_unknown(self):
        """The report names an end of every test, and the run was stopped all the same."""
        for line in self.built(self.whole(), status="TIMEOUT")["unknown"]:
            self.assertIn("run 1 shard 1 attempt 1 ended TIMEOUT", line)


class ComputedTests(unittest.TestCase):
    def test_a_listed_computed_name_is_expected_with_hand_evidence(self):
        plan_doc = {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(Run="^TestC$"), "unknown": []}]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_report([("TestC", "pass")]))
            document = scene.build(
                plan_doc, census=[census_answer("//p:api_test", ["TestC"])],
                cases=[cases_answer("//p:api_test", computed=[
                    {"Test": "TestC", "Path": [], "Expression": "row.name",
                     "File": "p/a_test.go", "Line": 42}])],
                hand=[{"target": "//p:api_test", "case": "TestC/dynamic", "reason": "runtime row"}])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["computed"], [
            {"site": "p/a_test.go:42", "test": "TestC", "expression": "row.name", "listed": True}])
        self.assertEqual(tests_by_name(target)["TestC/dynamic"]["evidence"], ["hand"])


class HandListTests(unittest.TestCase):
    """The hand-written list names what the enumeration cannot. A row is still held to the
    binary's own listing: a top-level name that listing does not hold is a row of another
    target, or of a test that is gone, and an expected test nothing but the row itself names."""

    def plan_doc(self):
        return {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                             "variant": variant(Run="^TestC$"), "unknown": []}]}

    def built(self, case, *reported):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_report([("TestC", "pass"),
                                                 *((name, "pass") for name in reported)]))
            return scene.build(
                self.plan_doc(), census=[census_answer("//p:api_test", ["TestC"])],
                cases=[cases_answer("//p:api_test")],
                hand=[{"target": "//p:api_test", "case": case, "reason": "a computed name"}])

    def test_a_row_naming_a_test_the_binary_does_not_list_is_unknown(self):
        document = self.built("TestGone")
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        line, = [line for line in target["unknown"] if "TestGone" in line]
        self.assertIn("no test this target runs by its binary's own listing", line)

    def test_a_row_of_a_subtest_the_run_ended_is_no_finding(self):
        document = self.built("TestC/dynamic", "TestC/dynamic")
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["unknown"], [])
        self.assertEqual(tests_by_name(target)["TestC/dynamic"]["evidence"], ["run", "hand"])

    def test_a_row_of_a_subtest_the_run_did_not_report_is_unknown(self):
        """The row is an expected test, and an expected test the evidence run did not end leaves
        its target UNKNOWN, whatever named it."""
        document = self.built("TestC/dynamic")
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(tests_by_name(target)["TestC/dynamic"]["evidence"], ["hand"])
        line, = target["unknown"]
        self.assertIn("TestC/dynamic: run 1 of the evidence reports no result of it", line)


class CasesAnswerTests(unittest.TestCase):
    """The static scan of the sources says what it could not read, item by item, and the target
    it is of carries those items: a scan that read nothing of a file and a scan that found no
    case in it write the same empty list of subtests."""

    def test_what_the_case_scan_could_not_read_reaches_the_target(self):
        plan_doc = {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(Run="^TestC$"), "unknown": []}]}
        answer = {**cases_answer("//p:api_test"),
                  "Unknown": ["//p:api_test: p/a_test.go: the file could not be parsed"]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_report([("TestC", "pass")]))
            document = scene.build(plan_doc, census=[census_answer("//p:api_test", ["TestC"])],
                                   cases=[answer])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertIn("//p:api_test: p/a_test.go: the file could not be parsed",
                      target["unknown"])


class ListFileTests(unittest.TestCase):
    """A list file that is there and holds no name is not an absent one: something wrote it and
    enumerated nothing, which is the empty answer that reads as a clean one."""

    def test_a_list_file_that_holds_no_name_is_named(self):
        plan_doc = {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(), "unknown": []}]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            write(scene.lists / f"{evidence.mangle('//p:api_test')}.txt", "\n  \n")
            scene.run_list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_report([("TestA", "pass")]))
            document = scene.build(plan_doc, census=[census_answer("//p:api_test", DECLARED)],
                                   cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        line, = [line for line in target["unknown"] if "-test.list" in line and "names no" in line]
        self.assertIn("__p_api_test.txt", line)


class ConditionalTests(unittest.TestCase):
    """A test the evidence run skipped. Its declaration gives the configuration that runs it and
    ends nothing: the target is complete only where the target the declaration names ended the
    test in the same run, since the subtests of a test that never ran are in no list."""

    OTHER = "//p:api_other_test"

    def _plan(self, *labels):
        return {"targets": [{"label": label, "runner": "go", "binary": BINARY,
                             "variant": variant(Label=label, Run="^TestC$"), "unknown": []}
                            for label in labels or ["//p:api_test"]]}

    def declared(self, *, runs_in=(), other=None, cached=False):
        """The target of a run that skipped TestC, declared with these targets that run it, beside
        the other target, whose own result of TestC is `other`."""
        results = {"//p:api_test": "skip", **({self.OTHER: other} if other else {})}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            for label, result in results.items():
                scene.list_of(label, DECLARED)
                scene.report(label, go_report([("TestC", result)]),
                             cached=cached and label == self.OTHER)
            document = scene.build(
                self._plan(*results),
                census=[census_answer(label, ["TestC"]) for label in results],
                cases=[cases_answer(label) for label in results], skips_path="s.sh",
                skips=[declared_row("TestC", "github.com/sjawhar/legion/p",
                                    "needs DISPATCH_X set", ["DISPATCH_X"], runs_in=runs_in)])
        return targets_by_label(document)["//p:api_test"]

    def test_a_declared_skip_gives_the_configuration_and_leaves_the_target_unknown(self):
        target = self.declared()
        condition = tests_by_name(target)["TestC"]["conditional"]
        self.assertEqual(condition["configuration"], ["DISPATCH_X"])
        self.assertIn("run:skipped", condition["evidence"])
        self.assertIn("declared:s.sh:7", condition["evidence"])
        line, = target["unknown"]
        self.assertIn("TestC: run 1 of the evidence skipped it (it needs DISPATCH_X), and its "
                      "declaration names no target that runs it", line)

    def test_a_skip_the_named_target_ended_leaves_the_target_complete(self):
        target = self.declared(runs_in=[self.OTHER], other="pass")
        self.assertEqual(target["status"], "complete", target["unknown"])
        self.assertEqual(tests_by_name(target)["TestC"]["conditional"]["runs_in"], [self.OTHER])

    def test_a_cached_result_of_the_named_target_answers_no_skip(self):
        for cached, unknown in ((False, False), (True, True)):
            with self.subTest(cached=cached):
                target = self.declared(runs_in=[self.OTHER], other="pass", cached=cached)
                self.assertEqual(bool([line for line in target["unknown"]
                                       if "did not end it" in line]), unknown, target["unknown"])

    def test_a_skip_the_named_target_did_not_end_leaves_the_target_unknown(self):
        for other in ("skip", "panic", None):
            with self.subTest(other=other):
                line, = self.declared(runs_in=[self.OTHER], other=other)["unknown"]
                self.assertIn(f"{self.OTHER}, which its declaration names, did not end it", line)

    def test_a_skip_with_no_configuration_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_report([("TestC", "skip")]))
            document = scene.build(self._plan(),
                                   census=[census_answer("//p:api_test", ["TestC"])],
                                   cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("no configuration" in line for line in target["unknown"]))


class UnknownTests(unittest.TestCase):
    def test_a_list_whose_every_name_the_filters_remove_leaves_no_expected_test(self):
        """The rule under control is the target's own: `complete` needs a test, not only an
        empty `unknown`. The binary lists tests and the run reported one, so nothing else here
        is unknown."""
        plan_doc = {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(Run="^TestZ$"), "unknown": []}]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_report([("TestC", "pass")]))
            document = scene.build(plan_doc, census=[census_answer("//p:api_test", [])],
                                   cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["unknown"], [])
        self.assertEqual(target["tests"], [])
        self.assertEqual(target["status"], "unknown")
        self.assertEqual(document["status"], "unknown")

    def test_a_go_target_whose_run_ended_before_its_report_is_unknown(self):
        """The binary's own listing names its tests, and only the run names their subtests."""
        plan_doc = {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(), "unknown": []}]}
        for report, status in ((go_report([(name, "pass") for name in DECLARED]), "complete"),
                               (bazel_report("p/api_test", code=142, seconds=60),
                                "unknown")):
            with self.subTest(status=status), TemporaryDirectory() as temp:
                scene = Scene(temp)
                scene.list_of("//p:api_test", DECLARED)
                scene.report("//p:api_test", report)
                document = scene.build(plan_doc, census=[census_answer("//p:api_test", DECLARED)],
                                       cases=[cases_answer("//p:api_test")])
            target = targets_by_label(document)["//p:api_test"]
            self.assertEqual(target["status"], status, target["unknown"])
            self.assertEqual([line for line in target["unknown"]
                              if "wrote no report" in line or "ended FAILED" in line],
                             target["unknown"])

    def test_the_status_rule_needs_a_test_as_well_as_no_unknown_item(self):
        """Every runner's target takes its status from this one rule, the merged go+bun one
        too, so a reader of a complete target knows it names an expected test."""
        self.assertEqual(build.target_status([], []), "unknown")
        self.assertEqual(build.target_status([{"name": "TestA"}], ["a line"]), "unknown")
        self.assertEqual(build.target_status([{"name": "TestA"}], []), "complete")

    def test_an_inventory_with_no_target_is_unknown(self):
        document = build.build({"targets": []}, census=[], cases=[], bun_rows={},
                               lists_dir=None, shard_lists_dir=None, run_lists_dir=None,
                               testlogs_dir=None, skips=None, skips_path="s", hand=[], commit="c")
        self.assertEqual(document["status"], "unknown")
        self.assertTrue(any("no target" in line for line in document["unknown"]))


class CensusAttributionTests(unittest.TestCase):
    """Each census answer carries the label it is of, so the order it arrives in cannot give one
    target another target's expected tests."""

    def plan_of(self, *labels):
        return {"targets": [{"label": label, "runner": "go", "binary": BINARY,
                             "variant": variant(Label=label), "unknown": []} for label in labels]}

    def scene_of(self, scene):
        for label, names in (("//p:one_test", ["TestA"]), ("//p:two_test", ["TestB"])):
            scene.list_of(label, names)
            scene.report(label, go_report([(names[0], "pass")]))

    def test_answers_that_arrive_in_the_other_order_keep_their_own_target(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            self.scene_of(scene)
            document = scene.build(
                self.plan_of("//p:one_test", "//p:two_test"),
                census=[census_answer("//p:two_test", ["TestB"]),
                        census_answer("//p:one_test", ["TestA"])],
                cases=[cases_answer("//p:one_test"), cases_answer("//p:two_test")])
        targets = targets_by_label(document)
        self.assertEqual(document["status"], "complete")
        self.assertEqual(tests_by_name(targets["//p:one_test"])["TestA"]["evidence"],
                         ["list", "run", "source"])
        self.assertEqual(tests_by_name(targets["//p:two_test"])["TestB"]["evidence"],
                         ["list", "run", "source"])

    def test_an_answer_for_a_target_the_plan_does_not_name_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            self.scene_of(scene)
            document = scene.build(
                self.plan_of("//p:one_test"),
                census=[census_answer("//p:other_test", ["TestA"])],
                cases=[cases_answer("//p:one_test")])
        self.assertEqual(document["status"], "unknown")
        self.assertTrue(any("//p:other_test" in line for line in document["unknown"]))


class ShardMembershipTests(unittest.TestCase):
    """collect.sh measures a shard's membership by running the binary as that shard. Where that
    measurement is absent the positional reading is a guess, and a guess is UNKNOWN."""

    def plan_doc(self):
        return {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                             "variant": variant(Shard=0, Shards=2), "unknown": []}]}

    def test_a_shard_with_no_measured_membership_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_report([("TestA", "pass"), ("TestC", "pass")]))
            document = scene.build(self.plan_doc(),
                                   census=[census_answer("//p:api_test", ["TestA", "TestC"],
                                                         other_shard=["TestB", "TestD"])],
                                   cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("positional" in line and "//p:api_test" in line
                            for line in target["unknown"]))

    def test_a_measured_shard_is_complete(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.shard_of("//p:api_test", ["TestA", "TestC"])
            scene.report("//p:api_test", go_report([("TestA", "pass"), ("TestC", "pass")]))
            document = scene.build(self.plan_doc(),
                                   census=[census_answer("//p:api_test", ["TestA", "TestC"],
                                                         other_shard=["TestB", "TestD"])],
                                   cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["unknown"], [])
        self.assertEqual(target["status"], "complete")


class DeclaredRouteTests(unittest.TestCase):
    """A target's declared names reach the inventory by two routes: the unchanged binary's own
    `-test.list`, which the collector runs, and the list the run left, which the runner under
    test writes. The entry says which route its names came from, and the two disagreeing is a
    finding about the runner."""

    def plan_doc(self):
        return {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                             "variant": variant(), "unknown": []}]}

    def build_with(self, scene, reported):
        scene.report("//p:api_test", go_report([(name, "pass") for name in reported]))
        return scene.build(self.plan_doc(), census=[census_answer("//p:api_test", reported)],
                           cases=[cases_answer("//p:api_test")])

    def test_two_routes_that_agree_record_the_binary_route_and_its_confirmation(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.run_list_of("//p:api_test", DECLARED)
            document = self.build_with(scene, DECLARED)
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["unknown"], [])
        self.assertEqual(target["status"], "complete")
        self.assertEqual(target["routes"],
                         {"declared": {"route": "binary", "confirmed": True, "absent": []}})

    def test_two_routes_that_disagree_are_unknown_and_name_both_sides(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.run_list_of("//p:api_test", ["TestA", "TestB", "TestC", "TestE"])
            document = self.build_with(scene, DECLARED)
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertEqual(target["routes"]["declared"],
                         {"route": "binary", "confirmed": False, "absent": []})
        line, = [line for line in target["unknown"] if "two routes" in line]
        self.assertEqual(
            line,
            "//p:api_test: the two routes to its declared tests disagree "
            "(only in the binary's own listing: ['TestD']; "
            "only in the lists the run left: ['TestE'])")

    def test_the_binary_route_alone_is_recorded_with_the_other_absent(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            document = self.build_with(scene, DECLARED)
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "complete", target["unknown"])
        self.assertEqual(target["routes"]["declared"],
                         {"route": "binary", "confirmed": False, "absent": ["runner"]})
        self.assertEqual([test["name"] for test in target["tests"]], DECLARED)

    def test_the_runner_route_alone_is_unknown_and_names_the_route(self):
        """The lists the run left are the runner's own account of what it declared, and the
        runner is what the check is about. With the unchanged binary's listing absent, nothing
        that the runner did not write names those tests, so the target is UNKNOWN and the
        enumerated names stay compared."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.run_list_of("//p:api_test", ["TestA", "TestC"])
            document = self.build_with(scene, ["TestA", "TestC"])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertEqual(target["routes"]["declared"],
                         {"route": "runner", "confirmed": False, "absent": ["binary"]})
        self.assertEqual([test["name"] for test in target["tests"]], ["TestA", "TestC"])
        line, = [line for line in target["unknown"] if "the only route" in line]
        self.assertEqual(
            line,
            "//p:api_test: the only route to its declared tests is the lists the run left, "
            "which the runner under test writes: the unchanged binary's own listing is absent, "
            "so nothing the runner did not write names them")

    def test_a_target_with_no_shards_records_no_shard_pair(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            document = self.build_with(scene, DECLARED)
        self.assertEqual(list(targets_by_label(document)["//p:api_test"]["routes"]), ["declared"])


class ShardRouteTests(unittest.TestCase):
    """The shard membership has the same two routes: the binary run as that shard, and the shard
    list the run left."""

    MEMBERS = ["TestA", "TestC"]

    def plan_doc(self):
        return {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                             "variant": variant(Shard=0, Shards=2), "unknown": []}]}

    def build_with(self, scene):
        scene.list_of("//p:api_test", DECLARED)
        scene.report("//p:api_test", go_report([(name, "pass") for name in self.MEMBERS]))
        return scene.build(self.plan_doc(), cases=[cases_answer("//p:api_test")], census=[
            census_answer("//p:api_test", self.MEMBERS, other_shard=["TestB", "TestD"])])

    def test_two_routes_that_agree_record_the_binary_route_and_its_confirmation(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.shard_of("//p:api_test", self.MEMBERS)
            scene.run_shard_of("//p:api_test", self.MEMBERS)
            document = self.build_with(scene)
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["unknown"], [])
        self.assertEqual(target["status"], "complete")
        self.assertEqual(target["routes"]["shard"],
                         {"route": "binary", "confirmed": True, "absent": []})

    def test_two_routes_that_disagree_are_unknown_and_name_both_sides(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.shard_of("//p:api_test", self.MEMBERS)
            scene.run_shard_of("//p:api_test", ["TestA", "TestB"])
            document = self.build_with(scene)
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertEqual(target["routes"]["shard"],
                         {"route": "binary", "confirmed": False, "absent": []})
        line, = [line for line in target["unknown"] if "two routes" in line]
        self.assertEqual(
            line,
            "//p:api_test: the two routes to its shard membership disagree "
            "(only in the binary's own listing: ['TestC']; "
            "only in the lists the run left: ['TestB'])")

    def test_the_runner_route_alone_is_unknown_and_names_the_route(self):
        """The same rule for the shard membership: a shard whose membership only the runner
        under test measured is no membership the check can hold it to."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.run_shard_of("//p:api_test", self.MEMBERS)
            document = self.build_with(scene)
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertEqual(target["routes"]["shard"],
                         {"route": "runner", "confirmed": False, "absent": ["binary"]})
        self.assertTrue(any("the only route to its shard membership" in line
                            for line in target["unknown"]), target["unknown"])

    def test_neither_route_leaves_the_membership_to_the_positional_reading(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            document = self.build_with(scene)
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertEqual(target["routes"]["shard"],
                         {"route": None, "confirmed": False, "absent": ["binary", "runner"]})
        self.assertTrue(any("positional" in line for line in target["unknown"]))


class DeclaredPackageTests(unittest.TestCase):
    """A declared row belongs to its own Go package: the row's import path, less the module
    prefix, must be the target's Bazel package."""

    def plan_of(self, label):
        return {"targets": [{"label": label, "runner": "go", "binary": BINARY,
                             "variant": variant(Label=label, Run="^TestC$"), "unknown": []}]}

    def build_with(self, label, rows):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of(label, DECLARED)
            scene.report(label, go_report([("TestC", "skip")]))
            return scene.build(self.plan_of(label),
                               census=[census_answer(label, ["TestC"])],
                               cases=[cases_answer(label)], skips=rows, skips_path="s.sh")

    def test_a_row_of_another_package_does_not_excuse_this_skip(self):
        label = "//packages/envoy/internal/dispatch/api:api_test"
        document = self.build_with(label, [declared_row(
            "TestC", "github.com/sjawhar/envoy/totally/unrelated", "needs DISPATCH_X",
            ["DISPATCH_X"])])
        target = targets_by_label(document)[label]
        self.assertNotIn("conditional", tests_by_name(target)["TestC"])
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("no configuration" in line for line in target["unknown"]))

    def test_each_target_of_the_package_matches_its_own_row(self):
        rows = [declared_row("TestC", "github.com/sjawhar/envoy/internal/dispatch/api",
                             "needs DISPATCH_X", ["DISPATCH_X"])]
        for name in ("api_test", "api_norace_test"):
            label = f"//packages/envoy/internal/dispatch/api:{name}"
            document = self.build_with(label, rows)
            target = targets_by_label(document)[label]
            self.assertEqual(tests_by_name(target)["TestC"]["conditional"]["configuration"],
                             ["DISPATCH_X"])
            self.assertFalse(any("no configuration" in line for line in target["unknown"]))

    def test_a_row_of_the_module_root_matches_its_own_package(self):
        document = self.build_with("//packages/envoy:envoy_test", [declared_row(
            "TestC", "github.com/sjawhar/envoy", "needs DISPATCH_X", ["DISPATCH_X"])])
        target = targets_by_label(document)["//packages/envoy:envoy_test"]
        self.assertEqual(tests_by_name(target)["TestC"]["conditional"]["configuration"],
                         ["DISPATCH_X"])


class ConfigurationTests(unittest.TestCase):
    """A conditional must name the configuration that makes the test run: a conditional with
    none would license a skip no run can turn into a pass."""

    def plan_doc(self, run="^TestC$"):
        return {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                             "variant": variant(Run=run), "unknown": []}]}

    def build_with(self, *, skips=None, cases=None, report=(("TestC", "skip"),)):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_report(list(report)))
            return scene.build(self.plan_doc(),
                               census=[census_answer("//p:api_test", ["TestC"])],
                               cases=[cases or cases_answer("//p:api_test")],
                               skips=skips, skips_path="s.sh")

    def test_a_source_skip_that_names_nothing_gives_no_conditional(self):
        document = self.build_with(cases=cases_answer("//p:api_test", skips=[
            skip_row("TestC", "TestC", expression='databaseURL == ""')]))
        target = targets_by_label(document)["//p:api_test"]
        self.assertNotIn("conditional", tests_by_name(target)["TestC"])
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("no configuration" in line for line in target["unknown"]))

    def test_a_source_skip_that_names_a_variable_is_conditional(self):
        document = self.build_with(cases=cases_answer("//p:api_test", skips=[
            skip_row("TestC", "TestC", environment=["DISPATCH_X"],
                     expression='os.Getenv("DISPATCH_X") == ""')]))
        target = targets_by_label(document)["//p:api_test"]
        condition = tests_by_name(target)["TestC"]["conditional"]
        self.assertEqual(condition["configuration"], ["DISPATCH_X"])
        self.assertIn("source:p/a_test.go:3", condition["evidence"])

    def test_a_declared_reason_that_names_an_input_is_its_configuration(self):
        reason = "needs testdata/drill, a recorded staging drill the repository does not hold"
        document = self.build_with(skips=[declared_row(
            "TestC", "github.com/sjawhar/legion/p", reason)])
        target = targets_by_label(document)["//p:api_test"]
        condition = tests_by_name(target)["TestC"]["conditional"]
        self.assertEqual(condition["configuration"], [reason])
        self.assertEqual(condition["runs_when"], reason)


class SubtestSkipTests(unittest.TestCase):
    """A subtest the run reported as skipped is judged as a top-level test is: it is UNKNOWN and
    named, with its configuration where the sources give one."""

    def plan_doc(self):
        return {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                             "variant": variant(Run="^TestC$"), "unknown": []}]}

    def build_with(self, skips):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_report([("TestC", "pass"), ("TestC/sub", "skip")]))
            return scene.build(
                self.plan_doc(), census=[census_answer("//p:api_test", ["TestC"])],
                cases=[cases_answer("//p:api_test",
                                    subtests=[subtest("TestC/sub", "TestC", line=10)],
                                    skips=skips)])

    def test_a_skipped_subtest_with_a_configuration_is_conditional(self):
        document = self.build_with([skip_row("TestC", "TestC/sub", environment=["DISPATCH_X"],
                                             expression='os.Getenv("DISPATCH_X") == ""')])
        target = targets_by_label(document)["//p:api_test"]
        self.assertNotIn("conditional", tests_by_name(target)["TestC"])
        self.assertEqual(tests_by_name(target)["TestC/sub"]["conditional"]["configuration"],
                         ["DISPATCH_X"])

    def test_a_skipped_subtest_with_no_configuration_is_unknown(self):
        document = self.build_with([])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("TestC/sub" in line for line in target["unknown"]))


class BunConditionalTests(unittest.TestCase):
    def plan_doc(self):
        return {"targets": [{"label": "//b:bun_test", "runner": "bun", "unknown": [],
                             "bun": {"directory": "", "files": ["b/x.test.ts"]}}]}

    def build_with(self, skips):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//b:bun_test", BUN_SKIPPED_XML)
            return scene.build(self.plan_doc(), census=[], cases=[], skips=skips,
                               skips_path="s.sh",
                               bun_rows={"b/x.test.ts": {"staticRows": [["b/x.test.ts", "adds"]]}})

    def test_a_skipped_case_nothing_declares_is_unknown(self):
        document = self.build_with(None)
        target = targets_by_label(document)["//b:bun_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("adds" in line for line in target["unknown"]))

    def test_a_declared_skip_of_the_case_gives_its_configuration(self):
        document = self.build_with([declared_row('["b/x.test.ts","adds"]', "b",
                                                 "needs CONTRACTS_SERVER", ["CONTRACTS_SERVER"])])
        target = targets_by_label(document)["//b:bun_test"]
        condition = tests_by_name(target)['["b/x.test.ts","adds"]']["conditional"]
        self.assertEqual(condition["configuration"], ["CONTRACTS_SERVER"])
        self.assertIn("declared:s.sh:7", condition["evidence"])


class BunLoadTests(unittest.TestCase):
    """A Bun file names its cases while it loads. The reports are the ones Bun 1.4.4 wrote for
    files that did not finish: nothing of a file that throws at its top or cannot import, and the
    other cases of a file whose `describe` callback throws. Each time Bun exits 1, which another
    test's failure explains as well, so nothing but a passing run says that every file loaded."""

    FILES = ("b/whole.test.ts", "b/other.test.ts")

    def built(self, *cases, status=None, rows=None):
        """The target of a run that reported these (file, case, result) rows."""
        report = '<?xml version="1.0"?><testsuites name="bun test"><testsuite name="x">' + "".join(
            f'<testcase name="{name}" file="{file}" line="4">'
            f'{"<failure/>" if result == "fail" else ""}</testcase>'
            for file, name, result in cases) + "</testsuite></testsuites>"
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//b:bun_test", report, status=status)
            document = scene.build(
                {"targets": [{"label": "//b:bun_test", "runner": "bun", "unknown": [],
                              "bun": {"directory": "", "files": list(self.FILES)}}]},
                census=[], cases=[],
                bun_rows={**{file: {"staticRows": [], "computedNames": True}
                             for file in self.FILES}, **(rows or {})})
        return document["targets"][0]

    def test_a_run_that_passed_and_reports_each_file_is_complete(self):
        target = self.built((self.FILES[0], "one", "pass"), (self.FILES[1], "two", "pass"))
        self.assertEqual(target["status"], "complete", target["unknown"])

    def test_a_file_the_report_holds_nothing_of_is_unknown_and_named(self):
        """Whatever else the run says: Bun passes a file that computed no case at all."""
        for status in (None, "FAILED"):
            with self.subTest(status=status):
                target = self.built((self.FILES[0], "one", "pass"), status=status)
                self.assertTrue([line for line in target["unknown"] if
                                 f"{self.FILES[1]}: run 1 of the evidence reports no case" in line])

    def test_a_file_whose_scan_names_no_case_is_held_to_the_report_as_well(self):
        """It takes its cases from a module it imports, so nothing but the run names them."""
        for row, unknown in (({"staticRows": [], "computedNames": False}, True),
                             ({"staticRows": [[self.FILES[1], "two"]], "computedNames": False},
                              False)):
            with self.subTest(row=row):
                target = self.built((self.FILES[0], "one", "pass"), rows={self.FILES[1]: row})
                self.assertEqual(any("reports no case of it, so nothing says which cases it "
                                     "computes" in line for line in target["unknown"]), unknown)

    def test_a_file_the_plan_does_not_hold_is_unknown_and_named(self):
        """Bun ran it, so the plan's reading of the command or of the rule is wrong, and the
        source of a file that the plan leaves out is scanned for no case."""
        target = self.built((self.FILES[0], "one", "pass"), (self.FILES[1], "two", "pass"),
                            ("b/unplanned.test.ts", "three", "pass"))
        line, = target["unknown"]
        self.assertIn("b/unplanned.test.ts: run 1 of the evidence reports cases of it, and the plan "
                      "does not hold it", line)

    def test_a_file_that_loaded_in_part_is_unknown_though_another_test_explains_the_failure(self):
        """Both files are in the report, and one of them lacks the cases of its group."""
        target = self.built((self.FILES[0], "one", "fail"), (self.FILES[1], "beside", "pass"))
        self.assertEqual(target["status"], "unknown")
        self.assertIn("ended FAILED", target["unknown"][0])


class BunFilterTests(unittest.TestCase):
    """A Bun target whose own command holds `-t`. Bun reports each case the pattern leaves out as
    skipped, so such a target expects the others alone, as a Go target with a `-test.run` does.
    The reading of the pattern is held to the run, and the targets that split a file to each
    other."""

    FILE = "b/x.test.ts"
    CASES = {("adds",): "adds", ("a group", "adds"): "a group adds", ("a group", "ends"): "a group ends"}

    def report(self, skipped):
        def case(parts):
            inner = "<skipped/>" if parts in skipped else ""
            return f'<testcase name="{parts[-1]}" file="{self.FILE}" line="4">{inner}</testcase>'
        return ('<?xml version="1.0"?><testsuites name="bun test"><testsuite name="x">'
                + case(("adds",)) + '<testsuite name="a group">' + case(("a group", "adds"))
                + case(("a group", "ends")) + "</testsuite></testsuite></testsuites>")

    def built(self, **patterns):
        """The targets of a run in which Bun left out what each pattern does not match, except
        where a target's own `reported` says which it skipped."""
        entries, targets = [], {}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            for name, given in patterns.items():
                pattern, skipped = given if isinstance(given, tuple) else (given, None)
                if skipped is None:
                    skipped = {parts for parts, text in self.CASES.items()
                               if pattern and not re.search(pattern, text)}
                label = f"//b:{name}"
                scene.report(label, self.report(skipped))
                entries.append({"label": label, "runner": "bun", "unknown": [], "bun": {
                    "directory": "", "files": [self.FILE], "filter": pattern}})
            document = scene.build({"targets": entries}, census=[], cases=[],
                                   bun_rows={self.FILE: {"staticRows": []}})
        for target in document["targets"]:
            targets[target["label"].removeprefix("//b:")] = target
        return targets

    def named(self, *parts):
        return evidence.bun_case_id([self.FILE, *parts])

    def test_two_targets_that_split_a_file_expect_their_own_cases(self):
        targets = self.built(first="^a group ", second="^(?!a group )")
        self.assertEqual([target["unknown"] for target in targets.values()], [[], []])
        self.assertEqual([target["status"] for target in targets.values()], ["complete"] * 2)
        self.assertEqual(list(tests_by_name(targets["first"])),
                         [self.named("a group", "adds"), self.named("a group", "ends")])
        self.assertEqual(list(tests_by_name(targets["second"])), [self.named("adds")])
        row, = targets["first"]["absent"]
        self.assertEqual((row["name"], row["filter"]), (self.named("adds"), "^a group "))
        self.assertIn("-t ^a group  does not match it", row["reason"])

    def test_a_case_that_no_pattern_takes_is_unknown_in_each_target(self):
        """`a group ends` is in the gap between the two patterns, so no target runs it."""
        targets = self.built(first="^a group adds", second="^adds")
        for target in targets.values():
            line, = target["unknown"]
            self.assertIn(self.named("a group", "ends"), line)
            self.assertIn("no target of the inventory expects it", line)
            self.assertEqual(target["status"], "unknown")

    def test_a_case_the_pattern_leaves_out_and_the_run_ended_is_unknown(self):
        """The run did not do what the pattern was read to say."""
        targets = self.built(first=("^a group ", set()), second="^(?!a group )")
        line, = targets["first"]["unknown"]
        self.assertIn(f"{self.named('adds')}: the evidence run ended it", line)

    def test_a_case_the_pattern_takes_and_the_run_skipped_is_unknown(self):
        targets = self.built(first=("^a group ", {("adds",), ("a group", "ends")}),
                             second="^(?!a group )")
        line, = targets["first"]["unknown"]
        self.assertIn(f"{self.named('a group', 'ends')}: run 1 of the evidence reported it "
                      "skipped", line)

    def test_a_pattern_that_cannot_be_read_is_named_and_leaves_no_case_out(self):
        targets = self.built(first=("(", set()))
        line, = targets["first"]["unknown"]
        self.assertIn("its name filter '(' cannot be read", line)
        self.assertEqual(len(targets["first"]["tests"]), 3)


class BunComputedNameTests(unittest.TestCase):
    """A Bun file whose test name the code computes is the ignorance `_go_target` records as a
    `computed` row: the file is named with its site, and the cases the run enumerated stay
    comparable. `CONTRACTS_BUN_ROWS` is the parser's own answer for these two sources, one of
    each class, so the two classes here are the ones the real target holds."""

    def plan_doc(self, files):
        return {"targets": [{"label": CONTRACTS, "runner": "bun", "unknown": [],
                             "bun": {"directory": CONTRACTS_DIRECTORY, "files": list(files)}}]}

    def run_cases(self):
        return [(COMPUTED_SOURCE.removeprefix(CONTRACTS_DIRECTORY + "/"), COMPUTED_CASE_NAMES),
                (STATIC_SOURCE.removeprefix(CONTRACTS_DIRECTORY + "/"), [STATIC_CASE_NAME])]

    def build_with(self, *, rows=None, hand=()):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report(CONTRACTS, bun_xml(self.run_cases()))
            document = scene.build(
                self.plan_doc([COMPUTED_SOURCE, STATIC_SOURCE]), census=[], cases=[],
                bun_rows=CONTRACTS_BUN_ROWS if rows is None else rows, hand=hand)
        return targets_by_label(document)[CONTRACTS]

    def test_the_file_is_a_computed_row_and_the_target_stays_complete(self):
        target = self.build_with()
        self.assertEqual(target["unknown"], [])
        self.assertEqual(target["status"], "complete")
        self.assertEqual(target["computed"], [{"site": COMPUTED_SOURCE, "test": None,
                                               "expression": "a computed Bun test name",
                                               "listed": False}])

    def test_the_cases_the_run_enumerated_stay_comparable(self):
        target = self.build_with()
        computed = evidence.bun_case_id([COMPUTED_SOURCE, COMPUTED_CASE_NAMES[0]])
        static = evidence.bun_case_id([STATIC_SOURCE, STATIC_CASE_NAME])
        self.assertEqual(tests_by_name(target)[computed]["evidence"], ["run"])
        self.assertEqual(tests_by_name(target)[static]["evidence"], ["run", "source"])
        self.assertEqual(len(target["tests"]), len(COMPUTED_CASE_NAMES) + 1)

    def test_a_hand_row_of_that_file_marks_its_computed_row_listed(self):
        case = evidence.bun_case_id([COMPUTED_SOURCE, COMPUTED_CASE_NAMES[0]])
        target = self.build_with(hand=[{"target": CONTRACTS, "case": case,
                                        "reason": "the name holds the responder"}])
        self.assertEqual([row["listed"] for row in target["computed"]], [True])
        self.assertEqual(tests_by_name(target)[case]["evidence"], ["run", "hand"])

    def test_a_hand_row_of_another_file_leaves_the_computed_row_unlisted(self):
        case = evidence.bun_case_id([STATIC_SOURCE, STATIC_CASE_NAME])
        target = self.build_with(hand=[{"target": CONTRACTS, "case": case,
                                        "reason": "a row of the file that needs none"}])
        self.assertEqual([row["listed"] for row in target["computed"]], [False])

    def test_the_literal_names_of_a_computed_name_file_are_expected_tests(self):
        """A file that registers one name the code computes still names the others literally.
        Leaving those out is what the verification forbids: a computed name is left out, not
        every literal name beside it."""
        rows = {
            COMPUTED_SOURCE: dict(CONTRACTS_BUN_ROWS[COMPUTED_SOURCE],
                                  staticRows=[[COMPUTED_SOURCE, "a name the file does write"]]),
            STATIC_SOURCE: CONTRACTS_BUN_ROWS[STATIC_SOURCE],
        }
        target = self.build_with(rows=rows)
        literal = evidence.bun_case_id([COMPUTED_SOURCE, "a name the file does write"])
        self.assertIn(literal, [test["name"] for test in target["tests"]])
        row, = [test for test in target["tests"] if test["name"] == literal]
        self.assertEqual(row["evidence"], ["source"])
        self.assertEqual([entry["site"] for entry in target["computed"]], [COMPUTED_SOURCE])
        line, = target["unknown"]
        self.assertIn(f"{literal}: run 1 of the evidence reports no result of it", line)

    def test_a_file_the_scan_gave_no_row_for_is_unknown(self):
        """A source that was never read is not the same ignorance as a computed name: nothing
        says what that file registers, so the target is UNKNOWN and the file is named."""
        target = self.build_with(rows={STATIC_SOURCE: CONTRACTS_BUN_ROWS[STATIC_SOURCE]})
        self.assertEqual(target["status"], "unknown")
        self.assertEqual(target["unknown"],
                         [f"{CONTRACTS}: {COMPUTED_SOURCE}: no scan of the source, "
                          "so it names no case"])
        self.assertEqual(target["computed"], [])


class BunRowsContractTests(unittest.TestCase):
    """`build` reads the rows `casecap.bun_timeouts.parse_sources` writes, and the fixture above
    is that parser's own answer for the two texts of `CONTRACTS_SOURCES`. This case
    runs the parser again and holds the fixture to it, since a hand-written shape cannot witness
    a contract between two components.

    The parser needs the repository's pinned TypeScript compiler. Bazel declares it a runfile of
    this test and names it in `BUN_TIMEOUT_TYPESCRIPT_RUNFILE`, as it does for casecap's own
    test; outside Bazel `BUN_TIMEOUT_TYPESCRIPT` or the checkout's `node_modules` gives it."""

    REPO = Path(__file__).resolve().parents[2]

    def compiler(self):
        """The compiler that the environment or the checkout gives. It is never none: a skip for
        want of it once hid a failure of this test until ci ran it."""
        runfile = os.environ.get("BUN_TIMEOUT_TYPESCRIPT_RUNFILE")
        if runfile is not None:
            found = Path(os.environ.get("TEST_SRCDIR", ""), runfile)
        elif "BUN_TIMEOUT_TYPESCRIPT" in os.environ:
            found = Path(os.environ["BUN_TIMEOUT_TYPESCRIPT"])
        else:
            found = self.REPO / "node_modules/typescript/lib/typescript.js"
        if not found.is_file():
            self.fail(f"{found} is no file, and this test needs the pinned TypeScript compiler: run "
                      "it under Bazel, run `bun install`, or name one in BUN_TIMEOUT_TYPESCRIPT")
        return found

    def test_the_fixture_is_the_answer_the_parser_writes(self):
        sources = {path: [path, text] for path, text in CONTRACTS_SOURCES.items()}
        from casecap import bun_timeouts
        self.assertEqual(bun_timeouts.parse_sources(sources, self.compiler()), CONTRACTS_BUN_ROWS)

    def test_a_compiler_that_is_not_there_fails_the_case_and_skips_nothing(self):
        for environment in ({"TEST_SRCDIR": "/none", "BUN_TIMEOUT_TYPESCRIPT_RUNFILE": "ts.js"},
                            {"BUN_TIMEOUT_TYPESCRIPT": "/none/ts.js"}, {}):
            with self.subTest(environment=environment), TemporaryDirectory() as temp, \
                    mock.patch.dict(os.environ, environment, clear=True), \
                    mock.patch.object(BunRowsContractTests, "REPO", Path(temp)):
                case = BunRowsContractTests("test_the_fixture_is_the_answer_the_parser_writes")
                result = case.run(unittest.TestResult())
                self.assertEqual((result.skipped, result.errors), ([], []))
                (_, said), = result.failures
                self.assertIn("ts.js" if environment else "typescript.js", said)


class HarnessTargetTests(unittest.TestCase):
    """A target whose runner enumerates no case of its own, read by the writer of its report.

    The two reports are cut from reports real runs left: Bazel's own, which it writes where the
    test wrote none, and one a test wrote.
    """

    def plan_doc(self, *, executable="p/shell_test", shards=0):
        return {"targets": [{"label": "//p:shell_test", "runner": "target", "unknown": [],
                             "executable": executable, "shards": shards}]}

    def built(self, scene, **named):
        document = scene.build(self.plan_doc(**named), census=[], cases=[])
        return targets_by_label(document)["//p:shell_test"]

    def test_the_case_of_bazels_own_report_is_the_file_bazel_ran(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", bazel_report("p/shell_test"))
            target = self.built(scene)
        self.assertEqual(target["status"], "complete", target["unknown"])
        self.assertEqual(target["writer"], "bazel")
        self.assertEqual(target["tests"], [{"name": "p/shell_test", "kind": "target",
                                            "evidence": ["graph", "run"]}])

    def test_a_case_of_bazels_own_report_that_is_another_name_is_unknown(self):
        """The name comes from the graph and the report must hold it: a report that holds another
        name is no report of the file Bazel runs for this target."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", bazel_report("p/other_test"))
            target = self.built(scene)
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("name its cases differently" in line for line in target["unknown"]),
                        target["unknown"])

    def test_a_harness_target_whose_file_nothing_names_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", bazel_report("p/shell_test"))
            target = self.built(scene, executable=None)
        self.assertEqual(target["status"], "unknown")
        self.assertEqual(target["tests"], [])
        self.assertTrue(any("nothing names the file Bazel runs" in line
                            for line in target["unknown"]), target["unknown"])

    def test_the_cases_of_a_report_the_test_wrote_come_from_the_run_that_executed_it(self):
        """Nothing but a run that executed them names these cases, and this run is the evidence
        run, which `compare` refuses where it is the run under test."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", TEST_WROTE)
            target = self.built(scene)
        self.assertEqual(target["status"], "complete", target["unknown"])
        self.assertEqual(target["writer"], "test")
        self.assertEqual([test["name"] for test in target["tests"]],
                         ["TestComposedWorkflowsLive", "TestComposedWorkflowsLive/readers"])

    def test_a_sharded_target_expects_the_case_of_each_shard(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            for number in (1, 2):
                scene.report("//p:shell_test", shard=number, shards=2, xml=bazel_report(f"p/shell_test_shard_{number}/2"))
            target = self.built(scene, shards=2)
        self.assertEqual(target["status"], "complete", target["unknown"])
        self.assertEqual([test["name"] for test in target["tests"]],
                         ["p/shell_test_shard_1/2", "p/shell_test_shard_2/2"])

    def test_a_shard_whose_report_is_missing_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", shard=1, shards=2, xml=bazel_report("p/shell_test_shard_1/2"))
            target = self.built(scene, shards=2)
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("p/shell_test_shard_2/2" in line for line in target["unknown"]),
                        target["unknown"])

    def test_reports_of_two_writers_in_one_tree_are_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", shard=1, shards=2, xml=bazel_report("p/shell_test_shard_1/2"))
            scene.report("//p:shell_test", shard=2, shards=2, xml=TEST_WROTE)
            target = self.built(scene, shards=2)
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("the test wrote others" in line for line in target["unknown"]),
                        target["unknown"])

    def test_a_failure_bazel_wrote_says_nothing_of_the_target(self):
        """The two reports have one shape, and only one of the two targets is one case."""
        for executable, report in ((DASHBOARD, TIMED_OUT), (WORK_SUM, ONE_CASE_FAILED)):
            with self.subTest(executable=executable), TemporaryDirectory() as temp:
                scene = Scene(temp)
                scene.report("//p:shell_test", report)
                target = self.built(scene, executable=executable)
            self.assertEqual(target["status"], "unknown")
            self.assertEqual(target["tests"], [])
            self.assertIsNone(target["writer"])
            stopped, line = target["unknown"]
            self.assertIn("run 1 shard 1 attempt 1 ended FAILED", stopped)
            self.assertIn("//p:shell_test: its test failed and wrote no report", line)

    def test_a_shard_that_ended_before_its_report_leaves_the_target_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", shard=1, shards=2, xml=bazel_report("p/shell_test_shard_1/2"))
            scene.report("//p:shell_test", shard=2, shards=2, xml=bazel_report("p/shell_test_shard_2/2", code=142, seconds=60))
            target = self.built(scene, shards=2)
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("wrote no report" in line for line in target["unknown"]),
                        target["unknown"])

    def test_a_later_attempt_that_passed_names_the_case(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", ONE_CASE_FAILED, attempt=1, attempts=2)
            scene.report("//p:shell_test", bazel_report(WORK_SUM), attempt=2, attempts=2)
            target = self.built(scene, executable=WORK_SUM)
        self.assertEqual(target["status"], "complete", target["unknown"])
        self.assertEqual([test["name"] for test in target["tests"]], [WORK_SUM])

    def test_a_declared_skip_whose_name_holds_spaces_gives_its_configuration(self):
        name = "[chromium] a pause asks once"
        report = TEST_WROTE.replace('name="TestComposedWorkflowsLive" time="12.780">',
                                    f'name="{name}" time="12.780"><skipped/>')
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", report)
            write(scene.root / "skips.sh", "EXPECTED_SKIPS='" + json.dumps(
                ["p", name, "needs DISPATCH_X"]) + "'\n")
            document = scene.build(
                self.plan_doc(), census=[], cases=[],
                skips=evidence.read_declared_skips(scene.root / "skips.sh"))
        target = targets_by_label(document)["//p:shell_test"]
        self.assertEqual(tests_by_name(target)[name]["conditional"]["configuration"],
                         ["DISPATCH_X"])

    def test_a_harness_target_whose_report_cannot_be_read_expects_nothing(self):
        """The report is the only evidence the target ran, so one that cannot be read leaves no
        expected test: a target row written anyway would be an expectation with nothing behind
        it."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", "<?xml version=\"1.0\"?><notatestsuites/>")
            target = self.built(scene)
        self.assertEqual(target["tests"], [])
        self.assertEqual(target["status"], "unknown")

    def test_a_harness_target_with_no_report_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            target = self.built(scene)
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("//p:shell_test" in line for line in target["unknown"]))


class CensusContractTests(unittest.TestCase):
    """`build` reads the census by label. The fixtures of this file are written by hand, and a
    hand-written fixture cannot witness a contract between two components: when the producer's
    shape moved and these fixtures did not, every suite stayed green and every real run crashed.
    These cases take the fixture from the producer itself."""

    REPO = Path(__file__).resolve().parents[2]
    FILES = ["tools/inventory/cases/testdata/census/a_test.go"]

    def request(self, label, files):
        return {"Label": label, "Files": list(files), "Tags": [], "Arch": "amd64", "Run": "",
                "Skip": "", "ExactTag": "", "Shard": 0, "Shards": 1, "Race": False}

    def test_the_hand_written_answer_has_the_shape_the_producer_writes(self):
        real, = run_real_census(self.REPO, [self.request("//p:api_test", self.FILES)])
        self.assertEqual(sorted(real), sorted(census_answer("//p:api_test", [])))
        self.assertEqual(real["Label"], "//p:api_test")
        self.assertIsInstance(real["Names"], list)

    def test_build_reads_the_answer_the_producer_wrote(self):
        real, = run_real_census(self.REPO, [self.request("//p:api_test", self.FILES)])
        self.assertIn("TestSkip", real["Names"])
        plan_doc = {"schema": "legion.inventory.plan.v1", "excluded": [], "unknown": [],
                    "targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(Files=self.FILES), "unknown": []}]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", ["TestSkip"])
            scene.report("//p:api_test", go_report([("TestSkip", "pass")]))
            document = scene.build(plan_doc, census=[real],
                                   cases=[cases_answer("//p:api_test", files=self.FILES)])
        target, = document["targets"]
        self.assertIn("source", tests_by_name(target)["TestSkip"]["evidence"])


class WholeInventoryTests(unittest.TestCase):
    """What the inventory is of: every public test target, or a selection of them, and the run
    whose reports its names were derived from. `collect.sh` passes `--target` for every label it
    is given, so every inventory it writes covers a selection, and a file that does not say so
    reads as a list of the whole repository."""

    def plan_doc(self, **named):
        return {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                             "variant": variant(), "unknown": []}], **named}

    def reported(self, scene):
        scene.list_of("//p:api_test", DECLARED)
        scene.report("//p:api_test", go_report([(name, "pass") for name in DECLARED]))

    def built(self, scene, plan_doc, **named):
        self.reported(scene)
        return self.build_with(scene, plan_doc, **named)

    def build_with(self, scene, plan_doc, **named):
        return scene.build(plan_doc, census=[census_answer("//p:api_test", DECLARED)],
                           cases=[cases_answer("//p:api_test")], **named)

    def test_the_inventory_carries_the_targets_a_selection_left_out(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            document = self.built(scene, self.plan_doc(restricted=["//x:a_test"]))
        self.assertEqual(document["restricted"], ["//x:a_test"])
        self.assertEqual(document["status"], "complete", document["unknown"])

    def test_a_plan_that_does_not_say_whether_a_selection_narrowed_it_is_unknown(self):
        """Through `build` itself: the scene gives a plan the planner wrote, which always says."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_report([(name, "pass") for name in DECLARED]))
            document = build.build(
                {**self.plan_doc(excluded=[]), "commit": "c0ffee"},
                census=[census_answer("//p:api_test", DECLARED)],
                cases=[cases_answer("//p:api_test")], bun_rows={}, lists_dir=scene.lists,
                shard_lists_dir=scene.shard_lists, run_lists_dir=scene.run_lists,
                testlogs_dir=scene.testlogs, skips=None, skips_path="s.sh", hand=[],
                commit="c0ffee", unreadable=[], bep=scene.bep)
        self.assertEqual(document["status"], "unknown")
        self.assertIsNone(document["restricted"])
        self.assertTrue(any("selection of them" in line for line in document["unknown"]),
                        document["unknown"])

    def test_a_plan_that_does_not_say_which_tests_no_full_run_selects_is_unknown(self):
        """The exclusions are the inventory's account of the targets it holds no list for, so a
        plan that names none leaves a target the comparison cannot place."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_report([(name, "pass") for name in DECLARED]))
            document = build.build(
                {**self.plan_doc(restricted=[]), "commit": "c0ffee"},
                census=[census_answer("//p:api_test", DECLARED)],
                cases=[cases_answer("//p:api_test")], bun_rows={}, lists_dir=scene.lists,
                shard_lists_dir=scene.shard_lists, run_lists_dir=scene.run_lists,
                testlogs_dir=scene.testlogs, skips=None, skips_path="s.sh", hand=[],
                commit="c0ffee", unreadable=[], bep=scene.bep)
        self.assertEqual(document["status"], "unknown")
        self.assertIsNone(document["excluded"])
        self.assertTrue(any("no full run selects" in line for line in document["unknown"]),
                        document["unknown"])

    def test_an_inventory_built_without_the_gatherers_notes_says_so(self):
        """A gathering that reported UNKNOWN and a gatherer nobody asked are otherwise one
        document, so the file records which of the two it is."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            document = self.built(scene, self.plan_doc(restricted=[]), unreadable=None)
        self.assertEqual(document["status"], "unknown")
        self.assertIsNone(document["unreadable"])
        self.assertTrue(any("the gatherer of this evidence" in line
                            for line in document["unknown"]), document["unknown"])

    def test_the_inventory_names_the_run_its_evidence_came_from(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            document = self.built(scene, self.plan_doc(restricted=[]))
        self.assertEqual(document["evidence_run"]["invocation"], Scene.RUN)
        self.assertEqual(document["evidence_run"]["option_words"], len(GATHERED_WITH))
        self.assertEqual(document["status"], "complete", document["unknown"])

    def test_an_inventory_built_from_no_build_event_file_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.bep = None
            document = self.built(scene, self.plan_doc(restricted=[]))
        self.assertIsNone(document["evidence_run"])
        self.assertTrue(any("which run the inventory is made from" in line
                            for line in document["unknown"]), document["unknown"])

    def test_a_gathering_run_that_left_tests_out_by_name_is_unknown(self):
        """The inventory's subtests are the ones that run reported. A gathering run that ran
        with a filter reported fewer, and the list it wrote is short by exactly what nothing
        else would notice."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.run.words = (*GATHERED_WITH, "--test_arg=-test.run=^TestA$")
            document = self.built(scene, self.plan_doc(restricted=[]))
        self.assertEqual(document["status"], "unknown")
        self.assertTrue(any("-test.run" in line for line in document["unknown"]),
                        document["unknown"])

    def test_a_tree_of_reports_that_names_another_run_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            write(scene.root / "another/testlogs" / evidence.INVOCATION, "another-run\n")
            self.reported(scene)
            for path in (scene.testlogs / "p").rglob("test.xml"):
                write(scene.root / "another/testlogs" / path.relative_to(scene.testlogs),
                      path.read_text())
            scene.testlogs = scene.root / "another/testlogs"
            document = self.build_with(scene, self.plan_doc(restricted=[]))
        self.assertEqual(document["status"], "unknown")
        self.assertTrue(any("was written by the run another-run" in line
                            for line in document["unknown"]), document["unknown"])

    def test_what_the_gatherer_could_not_read_reaches_the_inventory(self):
        """`collect.sh` writes every item it could not read to `unknown.txt` and signals it by
        its exit code alone. A judgement over the saved files reads that gathering as one that
        found everything unless the inventory carries the items."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            document = self.built(scene, self.plan_doc(restricted=[]),
                                  unreadable=["//p:other_test: -test.list failed"])
        self.assertEqual(document["status"], "unknown")
        self.assertIn("//p:other_test: -test.list failed", document["unknown"])

    def test_what_the_plan_could_not_read_reaches_the_inventory(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            document = self.built(
                scene, self.plan_doc(restricted=[], unknown=["//x:y: --target names no rule"]))
        self.assertEqual(document["status"], "unknown")
        self.assertIn("//x:y: --target names no rule", document["unknown"])

if __name__ == "__main__":
    unittest.main()
