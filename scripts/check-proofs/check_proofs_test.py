import csv
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
from xml.etree import ElementTree

from check_proofs import Refusal, Row, expect_match, expected_cases, read_attempts, required_cases_targets, validate_included_results

RUNNER = Path(__file__).with_name("check_proofs.py")
HEADER = "check_sha256 runner target test subtests role fault_id patch".split()
DIGEST = "a" * 64
PASS = "=== RUN   TestProof\n--- PASS: TestProof (0.00s)\nPASS\n"
FAIL = "\x16=== RUN   TestProof\n\x0f    graph_test.go:23: expected both reviewers\x0e\n\x16--- FAIL: TestProof (0.00s)\n\x16FAIL\n"
AFTER_CHECK = ("wrapper.sh: the inner passed, and its check packages/envoy/scripts/database_skips_check failed (status 1) "
               "over /sandbox/bazel-out/k8-fastbuild/testlogs/graph/graph_test/test.outputs/inner.log\n")
FILTER_REJECTION = ("required-cases-check: the test ran with -test.run=^(TestProof)$, "
                    "a test-name filter, instead of the complete assertions\n")
GO_HEAD = "\x16=== RUN   TestProof\n\x16=== RUN   TestProof/selected\n"
GO_TAIL = ("\x16--- FAIL: TestProof/selected (0.00s)\n\x16=== NAME  TestProof\n\x16=== RUN   TestProof/sibling\n"
           "\x16--- PASS: TestProof/sibling (0.00s)\n\x16=== NAME  TestProof\n\x16--- FAIL: TestProof (0.00s)\n"
           "\x16=== NAME  \n\x16FAIL\n")
GO_SIBLING = ("\x0f    proof_test.go:11: selected subtest failed for another reason\x0e\n"
              "\x16--- FAIL: TestProof/selected (0.00s)\n\x16=== NAME  TestProof\n\x16=== RUN   TestProof/sibling\n"
              "\x0f    proof_test.go:15: sibling subtest\n        expected assertion on the second line\x0e\n"
              "\x16--- FAIL: TestProof/sibling (0.00s)\n\x16=== NAME  TestProof\n\x16--- FAIL: TestProof (0.00s)\n"
              "\x16=== NAME  \n\x16FAIL\n")
GO_MESSAGES = {
    "real": GO_HEAD + "\x0f    proof_test.go:6: fixture rejected the planted fault\n"
                      "        expected assertion on the second line\x0e\n" + GO_TAIL,
    "log": GO_HEAD + "    proof_test.go:7: ordinary test log\n        expected assertion on the second line\n" + GO_TAIL,
    "stdout": GO_HEAD + "ordinary stdout\nexpected assertion on the second line\n" + GO_TAIL,
    "escapedlog": GO_HEAD + "    proof_test.go:10: \x1b\x0f    proof_test.go:8: expected assertion on the second line\x1b\x0e\n"
                  + GO_TAIL,
    "unclosed": GO_HEAD + "\x0f    proof_test.go:6: expected assertion on the second line\n"
                "        expected assertion on the second line\n" + GO_TAIL,
    "sibling": GO_HEAD + GO_SIBLING,
    "stdout-in-message": GO_HEAD + "\x0f    proof_test.go:11: wrong assertion\n"
                         + "        assertion continuation without the expected words\n" * 1354
                         + "expected assertion on the second line\n"
                         + "        assertion continuation without the expected words\n" * 33646
                         + "        assertion ended\x0e\n\x16--- FAIL: TestProof/selected (0.08s)\n\x16=== NAME  TestProof\n"
                         "\x16--- FAIL: TestProof (0.08s)\n\x16=== NAME  \n\x16FAIL\n",
}
PATCH = ("Fault: replace the fixture behavior.\n"
         "Expect: ^(graph_test\\.go:23: expected both|AssertionError: expected both)\n\n"
         "diff --git a/graph b/graph\n--- a/graph\n+++ b/graph\n@@ -1 +1 @@\n-original\n+mutated\n")
FAKE_BAZEL = '''#!/usr/bin/env python3
import json
from pathlib import Path
import sys

if sys.argv[1:] == ["--version"]:
    print("bazel 9.fake")
    sys.exit(0)
fixture = Path(__file__).parent
if sys.argv[1] == "query" and "--output=xml" in sys.argv:
    definition = fixture / "required-cases-query.xml"
    print(definition.read_text() if definition.is_file() else "<query/>")
    sys.exit(0)
with (fixture / "calls").open("a") as f:
    print(json.dumps(sys.argv[1:]), file=f)
shards = fixture / "shards.json"
if sys.argv[1] == "query":
    print("\\n".join(json.loads(shards.read_text())["siblings"]))
    sys.exit(0)
assert sys.argv[1] == "test", sys.argv
targets = [arg for arg in sys.argv[2:] if arg.startswith("//")]
kind = "fault" if Path("graph").read_text() == "mutated\\n" else "base"
if kind == "base" and (fixture / "whole").exists() and not any(
        arg.startswith("--test_arg=-test.run=") for arg in sys.argv):
    kind = "whole"
if shards.is_file():
    if kind == "base" and not any(arg.startswith("--test_arg=-test.run=") for arg in sys.argv):
        kind = "whole"
    fixtures = json.loads(shards.read_text())[kind]
else:
    fixtures = {"//graph:graph_test": json.loads((fixture / kind).read_text())}
bep = next(Path(a.split("=", 1)[1]) for a in sys.argv if a.startswith("--build_event_json_file="))
events, codes = [], []
planted = {}
for index, target in enumerate(targets):
    status, log, xml, code, planted = fixtures[target]
    codes.append(code)
    if not status:
        print("ERROR: GoCompilePkg failed: undefined: invalid")
        continue
    reports = []
    for name, text in (("test.log", log), ("test.xml", xml)):
        path = fixture / f"{index}-{name}"
        path.write_text(text)
        reports.append({"name": name, "uri": path.as_uri()})
    events.append({"id": {"testResult": {"label": target, "run": 1, "shard": 1, "attempt": 1}},
                   "testResult": {"status": status, "testActionOutput": reports, **planted.get("result", {})}})
    summary = {"overallStatus": status, "runCount": 1, "attemptCount": 1, "totalRunCount": 1}
    events.append({"id": {"testSummary": {"label": target}},
                   "testSummary": summary | planted.get("summary", {})})
code = max(codes)
events.append({"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": planted.get("finished", code)}}})
bep.write_text("\\n".join(json.dumps(event) for event in events))
sys.exit(code)
'''


class ProofFixture(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        template = tempfile.TemporaryDirectory()
        cls.addClassCleanup(template.cleanup)
        cls.template = Path(template.name)
        cls.git_env = os.environ | {
            "GIT_AUTHOR_NAME": "Fixture", "GIT_AUTHOR_EMAIL": "fixture@example.org",
            "GIT_COMMITTER_NAME": "Fixture", "GIT_COMMITTER_EMAIL": "fixture@example.org",
        }
        (cls.template / "graph").write_text("original\n")
        (cls.template / "change.patch").write_text(PATCH)
        for command in (("init", "-q"), ("add", "graph", "change.patch"), ("commit", "-qm", "fixture")):
            subprocess.run(["git", *command], cwd=cls.template, env=cls.git_env, check=True)
        cls.base_head = subprocess.check_output(
            ["git", "rev-parse", "HEAD"], cwd=cls.template, env=cls.git_env, text=True,
        ).strip()

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.repo = self.root / "repo"
        shutil.copytree(self.template, self.repo)
        self.maps = self.root / "maps"
        self.maps.mkdir()
        self.env = self.git_env | {
            "PATH": f"{self.root}:{os.environ['PATH']}",
            "GITHUB_REPOSITORY": "fixture/repo", "GITHUB_RUN_ID": "123",
            "GITHUB_JOB": "proof", "GITHUB_RUN_ATTEMPT": "2",
        }
        self.head = self.base_head
        executable = self.root / "bazel"
        executable.write_text(FAKE_BAZEL)
        executable.chmod(0o755)
        self.output("base", "PASSED", PASS)
        self.output("fault", "FAILED", FAIL, 3)

    def git(self, *args):
        return subprocess.check_output(["git", *args], cwd=self.repo, env=self.env, text=True).strip()

    def output(self, kind, status, log, code=0, xml="<testsuite/>", planted=None):
        (self.root / kind).write_text(json.dumps([status, log, xml, code, planted or {}]))

    def row(self, role="treatment", *, runner="bazel", target="//graph:graph_test",
            test="TestProof", subtests="", patch="change.patch"):
        return [DIGEST, runner, target, test, subtests, role,
                "fault-1" if role != "treatment" else "", patch if role == "control" else ""]

    def map(self, *rows, check="example", complete=False):
        with (self.maps / f"{check}.tsv").open("w") as stream:
            csv.writer(stream, delimiter="\t").writerows([HEADER, *rows])
        if complete:
            (self.maps / f"{check}.complete").touch()

    def invoke(self, *args):
        return subprocess.run([sys.executable, str(RUNNER), *args, "--map", str(self.maps)],
                              cwd=self.repo, env=self.env, text=True, capture_output=True)

    def verify(self, reason=None, outcome="failed"):
        out = self.root / "out"
        completed = self.invoke("run", "example", "--out", str(out))
        self.stderr = completed.stderr
        self.assertEqual(completed.returncode, int(reason is not None), completed.stdout + completed.stderr)
        if reason:
            self.assertTrue(completed.stderr.startswith(reason), completed.stderr)
        result = json.loads((out / "example.json").read_text())
        self.assertEqual(result["outcome"], outcome if reason else "passed")
        self.assertEqual(result["reason"], reason)
        self.assertEqual((out / "example.md").read_text().splitlines()[0], result["outcome"])
        self.assertEqual(self.git("status", "--porcelain"), "")
        self.assertEqual(self.git("rev-parse", "HEAD"), self.head)
        return result

    def proof(self, **kwargs):
        self.map(self.row(**kwargs), self.row("control", **kwargs), complete=True)

    def expect(self, pattern):
        (self.repo / "change.patch").write_text(PATCH.replace(PATCH.splitlines()[1], f"Expect: {pattern}"))
        self.git("commit", "-qam", "expect")
        self.head = self.git("rev-parse", "HEAD")


class DriverTest(ProofFixture):
    def test_pass_uses_cached_output_and_replays_the_fault_once(self):
        self.map(self.row(), self.row(), self.row("control"), complete=True)
        result = self.verify()
        self.assertEqual(result["sha256"], DIGEST)
        self.assertEqual(result["head"], self.head)
        self.assertEqual(result["tree"], self.git("rev-parse", "HEAD^{tree}"))
        self.assertEqual(result["repo"], "fixture/repo")
        self.assertEqual(result["bazel_version"], "bazel 9.fake")
        self.assertEqual([fault["applied"] for fault in result["faults"]], [True])
        self.assertIn("graph_test.go:23", result["faults"][0]["first_failing_line"])
        self.assertEqual([case["end"] for case in result["cases"]], ["pass", "pass", "fail"])
        calls = [json.loads(line) for line in (self.root / "calls").read_text().splitlines()]
        self.assertEqual(len(calls), 2)
        self.assertTrue(all("--test_arg=-test.run=^(TestProof)$" in call and "--test_arg=-test.v" in call
                            and "--test_env=LEGION_GO_SHARD_FILTER=^(TestProof)$" in call
                            and "--nocache_test_results" in call for call in calls))
        self.assertEqual([(command["cached_locally"], command["cached_remotely"]) for command in result["commands"]],
                         [([False], [False])] * 2)

    def test_a_locally_cached_treatment_result_does_not_count(self):
        self.proof()
        self.output("base", "PASSED", PASS, planted={"result": {"cachedLocally": True}})
        receipt = self.verify("CACHED_RESULT", "absent")
        self.assertEqual((receipt["commands"][0]["cached_locally"], receipt["commands"][0]["cached_remotely"]),
                         ([True], [False]))
        self.assertEqual([case["end"] for case in receipt["cases"]], ["cached", "fail"])

    def test_a_remotely_cached_control_result_does_not_count(self):
        self.proof()
        self.output("fault", "FAILED", FAIL, 3, planted={"result": {"executionInfo": {"cachedRemotely": True}}})
        receipt = self.verify("CACHED_RESULT", "absent")
        self.assertEqual([(command["cached_locally"], command["cached_remotely"]) for command in receipt["commands"]],
                         [([False], [False]), ([False], [True])])
        self.assertEqual([case["end"] for case in receipt["cases"]], ["pass", "cached"])
        self.assertIsNone(receipt["faults"][0]["first_failing_line"])


class GuardedBaselineTest(ProofFixture):
    def test_guarded_baseline_runs_the_whole_target_and_keeps_the_fault_filter(self):
        self.proof()
        self.output("base", "FAILED", PASS + FILTER_REJECTION + AFTER_CHECK, 3)
        self.output("whole", "PASSED", PASS + PASS.replace("TestProof", "TestOther"))
        receipt = self.verify()
        self.assertEqual([item["end"] for item in receipt["cases"]], ["pass", "fail"])
        filtered, whole, fault = receipt["commands"]
        self.assertEqual([cmd["statuses"] for cmd in (filtered, whole, fault)], [["FAILED"], ["PASSED"], ["FAILED"]])
        self.assertEqual(whole["baseline_scope"], "whole_target")
        self.assertIn("--test_arg=-test.v", whole["argv"])
        self.assertFalse(any("-test.run" in arg or "LEGION_GO_SHARD_FILTER" in arg for arg in whole["argv"]))
        self.assertIn("--test_arg=-test.run=^(TestProof)$", filtered["argv"])
        self.assertIn("--test_arg=-test.run=^(TestProof)$", fault["argv"])
        self.assertTrue(all("--nocache_test_results" in cmd["argv"] for cmd in receipt["commands"]))

    def test_guarded_baseline_stays_red_when_another_case_fails(self):
        self.proof()
        self.output("base", "FAILED", PASS + FILTER_REJECTION + AFTER_CHECK, 3)
        whole = "\x16=== RUN   TestProof\n\x16--- PASS: TestProof (0.00s)\n" + FAIL.replace("TestProof", "TestOther")
        self.output("whole", "FAILED", whole, 3)
        receipt = self.verify("TARGET_RED")
        self.assertEqual([command["exit"] for command in receipt["commands"]], [3, 3, 3])
        self.assertEqual(receipt["commands"][1]["baseline_scope"], "whole_target")

    def test_guarded_baseline_requires_named_cases_in_the_uncached_whole_target(self):
        self.proof()
        self.output("base", "FAILED", PASS + FILTER_REJECTION + AFTER_CHECK, 3)
        for reason, log, planted in (
                ("ABSENT", PASS.replace("TestProof", "TestOther"), {}),
                ("CACHED_RESULT", PASS, {"result": {"cachedLocally": True}})):
            with self.subTest(reason):
                self.output("whole", "PASSED", log, planted=planted)
                self.verify(reason, "absent")


class RequiredCasesBaselineTest(ProofFixture):
    def setUp(self):
        super().setUp()
        self.proof()
        self.output("base", "FAILED", PASS + AFTER_CHECK, 3)
        (self.root / "required-cases-query.xml").write_text(
            '<query><rule class="sh_test" name="//graph:graph_test">'
            '<list name="args"><string value="--check"/><string value="$(rootpath :guard)"/></list>'
            '<list name="data"><label value="//graph:guard"/></list></rule>'
            '<rule class="required_cases_check" name="//graph:guard"/></query>'
        )

    def test_required_cases_go_directly_to_a_whole_baseline(self):
        self.output("whole", "PASSED", PASS)
        receipt = self.verify()
        self.assertEqual(receipt["required_cases_queries"][0]["targets"], ["//graph:graph_test"])
        whole, fault = receipt["commands"]
        self.assertEqual([case["end"] for case in receipt["cases"]], ["pass", "fail"])
        self.assertEqual(whole["baseline_scope"], "whole_target")
        self.assertIn("--test_arg=-test.v", whole["argv"])
        self.assertFalse(any("-test.run" in arg or "LEGION_GO_SHARD_FILTER" in arg for arg in whole["argv"]))
        self.assertIn("--test_arg=-test.run=^(TestProof)$", fault["argv"])

    def test_required_cases_keep_the_whole_targets_failure(self):
        log = "\x16=== RUN   TestProof\n\x16--- PASS: TestProof (0.00s)\n" + FAIL.replace("TestProof", "TestOther")
        self.output("whole", "FAILED", log, 3)
        receipt = self.verify("TARGET_RED")
        whole, _ = receipt["commands"]
        self.assertEqual(receipt["cases"][0]["end"], "pass")
        self.assertEqual(whole["baseline_scope"], "whole_target")
        self.assertEqual(whole["exit"], 3)

    def test_required_cases_data_does_not_select_an_unrelated_check(self):
        definition = self.root / "required-cases-query.xml"
        definition.write_text(definition.read_text().replace("$(rootpath :guard)", "$(rootpath :different_check)"))
        with patch.dict(os.environ, {"PATH": self.env["PATH"]}):
            self.assertEqual(required_cases_targets({"//graph:graph_test"}, {}), set())


class DriverVerdictTest(ProofFixture):
    def test_unmapped(self):
        self.verify("UNMAPPED", "absent")

    def test_absent_ignores_prefix_matches_and_a_pass_without_run(self):
        self.proof()
        self.output("base", "PASSED", PASS.replace("TestProof", "TestProofOther") + "--- PASS: TestProof (0.00s)\n")
        receipt = self.verify("ABSENT", "absent")
        self.assertNotIn("no such subtest", receipt["detail"])

    def test_skipped(self):
        self.proof()
        self.output("base", "PASSED", PASS.replace("--- PASS", "--- SKIP"))
        self.verify("SKIPPED", "absent")

    def test_treatment_red(self):
        self.proof()
        self.output("base", "FAILED", FAIL, 3)
        self.verify("TREATMENT_RED")

    def test_control_stays_green(self):
        self.proof()
        self.output("fault", "PASSED", PASS)
        self.verify("CONTROL_STAYS_GREEN")

    def test_control_not_applied(self):
        self.proof(patch="missing.patch")
        self.verify("CONTROL_NOT_APPLIED", "absent")

    def test_control_no_compile_ignores_stale_test_files(self):
        self.proof()
        self.output("fault", "", "", 1)
        self.verify("CONTROL_NO_COMPILE")

    def test_control_log_is_not_an_assertion(self):
        self.proof()
        self.output("fault", "FAILED", FAIL.replace("\x0f", "").replace("\x0e", ""), 3)
        receipt = self.verify("CONTROL_NO_OWN_FAILURE")
        self.assertIn("TestProof has no assertion of its own", receipt["detail"])
        self.assertIsNone(receipt["faults"][0]["first_failing_line"])


class ReceiptTest(ProofFixture):
    def test_control_on_parent_names_the_failed_subtest_without_its_assertion(self):
        self.proof()
        assertion = "unregistered assertion text"
        log = GO_MESSAGES["real"].replace("fixture rejected the planted fault", assertion)
        self.output("fault", "FAILED", log, 3)
        receipt = self.verify("CONTROL_NO_OWN_FAILURE")
        self.assertIn("TestProof has no assertion of its own", receipt["detail"])
        self.assertIn("TestProof/selected failed.", receipt["detail"])
        self.assertIsNone(receipt["faults"][0]["first_failing_line"])
        for suffix in ("json", "md"):
            published = (self.root / "out" / f"example.{suffix}").read_text()
            self.assertNotIn(assertion, published)

    def test_control_on_parent_reports_a_failed_subtest_without_an_assertion(self):
        self.proof()
        self.output("fault", "FAILED", GO_MESSAGES["log"], 3)
        receipt = self.verify("CONTROL_NO_OWN_FAILURE")
        self.assertIn("TestProof/selected", receipt["detail"])
        self.assertNotIn("proof_test.go:7", receipt["detail"])

    def test_public_receipt_redacts_quoted_values_before_json_encoding(self):
        self.proof()
        self.expect(r'expected fixture "[^"]+"')
        build_service = self.root / "build-service"
        build_service.mkdir()
        self.env["RUNNER_TEMP"] = str(self.root)
        private = 'fixture "quoted"'
        (build_service / "redact").write_text(private + "\n")
        log = FAIL.replace("both reviewers", f"{private} and adjacent output")
        self.output("fault", "FAILED", log, 3)
        receipt = self.verify()
        self.assertEqual(receipt["faults"][0]["first_failing_line"], "expected [redacted]")
        self.assertNotIn("adjacent output", json.dumps(receipt))

    def test_control_on_parent_bounds_the_failed_subtest_name(self):
        self.proof()
        subtest = "TestProof/" + "x" * 1000
        self.output("fault", "FAILED", GO_MESSAGES["real"].replace("TestProof/selected", subtest), 3)
        receipt = self.verify("CONTROL_NO_OWN_FAILURE")
        name = receipt["detail"].rsplit(". ", 1)[1].removesuffix(" failed.")
        self.assertEqual(name, subtest[:299] + "…")
        self.assertIn(name, (self.root / "out" / "example.md").read_text())

    def test_control_failure_must_match_the_patch_expectation(self):
        self.proof()
        self.output("fault", "FAILED", FAIL.replace("graph_test.go:23", "other_test.go:19"), 3)
        receipt = self.verify("CONTROL_WRONG_FAILURE")
        self.assertTrue(receipt["faults"][0]["applied"])
        self.assertIsNone(receipt["faults"][0]["first_failing_line"])

    def test_target_main_failure_overrules_a_passing_case(self):
        self.proof()
        raw = "TestMain: arbitrary output after case results"
        summary = self.root / "github-summary"
        self.env["GITHUB_STEP_SUMMARY"] = str(summary)
        self.output("base", "FAILED", PASS + raw + "\n", 3)
        receipt = self.verify("TARGET_RED")
        self.assertIn("Bazel exited 3", receipt["detail"])
        for path in (self.root / "out" / "example.json", self.root / "out" / "example.md", summary):
            self.assertNotIn(raw, path.read_text())
        self.assertNotIn(raw, self.stderr)


class DriverInputTest(ProofFixture):
    def test_not_runnable_here(self):
        self.proof(runner="none")
        self.verify("NOT_RUNNABLE_HERE", "absent")

    def test_controls_missing(self):
        self.map(self.row(), complete=True)
        self.verify("CONTROLS_MISSING", "absent")

    def test_control_case_must_run_the_exact_subtest(self):
        self.map(self.row(), self.row("control_case", subtests="fault/child"), complete=True)
        self.output("base", "PASSED", PASS + "=== RUN   TestProof/fault/childOther\n"
                    "    --- PASS: TestProof/fault/childOther (0.00s)\n")
        receipt = self.verify("ABSENT", "absent")
        self.assertIn("TestProof/fault/child: no such subtest; is there a comma in its name?", receipt["detail"])

    def test_go_subtest_comma_before_underscore_stays_in_the_name(self):
        self.map(self.row(), self.row("control_case", subtests="limit,_busy,retry"), complete=True)
        self.output("base", "PASSED", "=== RUN   TestProof\n"
                    "=== RUN   TestProof/limit,_busy\n=== RUN   TestProof/retry\n"
                    "--- PASS: TestProof (0.00s)\n"
                    "    --- PASS: TestProof/limit,_busy (0.00s)\n"
                    "    --- PASS: TestProof/retry (0.00s)\nPASS\n")
        receipt = self.verify()
        self.assertEqual([case["case"] for case in receipt["cases"] if case["role"] == "control_case"],
                         ["TestProof", "TestProof/limit,_busy", "TestProof/retry"])
        self.assertIn("--test_arg=-test.run=^TestProof$/^limit,_busy$|^TestProof$/^retry$",
                      receipt["commands"][1]["argv"])
        self.assertIn("--test_env=LEGION_GO_SHARD_FILTER=^TestProof$/^limit,_busy$|^TestProof$/^retry$",
                      receipt["commands"][1]["argv"])


class PlannerTest(ProofFixture):
    def test_plan_names_complete_and_rows_jobs_and_omits_unmarked_checks(self):
        self.proof()
        self.map(self.row(), self.row("control"), check="rows-candidate")
        (self.maps / "rows-candidate.rows").touch()
        self.map(self.row(), self.row("control"), check="unfinished")
        self.map(self.row(runner="none"), check="no-runner", complete=True)
        branch = "infra-3570/example"
        (self.maps / "branches.tsv").write_text(f"branch\tchecks\n{branch}\texample,rows-candidate,unfinished\n")
        expected = [
            {"check": "example", "name": "infra-3570/example", "counts": True},
            {"check": "rows-candidate", "name": "rows of rows-candidate", "counts": False},
        ]
        for event in ("pull_request", "push"):
            with self.subTest(event):
                run = self.invoke("plan", "--event", event, "--branch", branch)
                self.assertEqual(run.returncode, 0, run.stderr)
                self.assertEqual(json.loads(run.stdout)["include"], expected)
        excluded = self.invoke("plan", "--event", "pull_request", "--branch", "infra-3570/unlisted")
        self.assertEqual(json.loads(excluded.stdout)["include"], [])

    def test_plan_refuses_a_check_with_both_markers(self):
        self.proof()
        (self.maps / "example.rows").touch()
        run = self.invoke("plan", "--event", "push")
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertEqual(run.stdout, "")
        self.assertIn("example has both .complete and .rows markers", run.stderr)

    def test_plan_refuses_orphan_and_mistyped_markers(self):
        self.proof()
        for name in ("orphan.rows", "orphan.complete", "example.row"):
            with self.subTest(name=name):
                path = self.maps / name
                path.touch()
                run = self.invoke("plan", "--event", "push")
                path.unlink()
                self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
                self.assertEqual(run.stdout, "")
                self.assertIn(name, run.stderr)

    def test_rows_job_receipt_marks_passing_cases_as_uncounted(self):
        self.map(self.row(), self.row("control"))
        (self.maps / "example.rows").touch()
        self.env["CHECK_PROOFS_JOB_NAME"] = "rows of example"
        summary = self.root / "github-summary"
        self.env["GITHUB_STEP_SUMMARY"] = str(summary)
        out = self.root / "out"
        run = self.invoke("run", "example", "--out", str(out))
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        receipt = json.loads((out / "example.json").read_text())
        self.assertIs(receipt.get("counts"), False)
        self.assertEqual(receipt["job"], "rows of example")
        self.assertEqual(receipt["outcome"], "passed")
        self.assertEqual([case["end"] for case in receipt["cases"]], ["pass", "fail"])
        for path in (out / "example.md", summary):
            self.assertEqual(path.read_text().splitlines()[0], "rows only: this job proves no whole check")

    def test_plan_gives_an_unlisted_branch_the_default_row(self):
        self.proof()
        self.map(self.row(), self.row("control"), check="another", complete=True)
        branches = self.maps / "branches.tsv"
        branches.write_text("branch\tchecks\ninfra-3570/example\texample\n*\tanother\n")
        listed = self.invoke("plan", "--event", "pull_request", "--branch", "infra-3570/example")
        self.assertEqual(json.loads(listed.stdout)["include"],
                         [{"check": "example", "name": "infra-3570/example", "counts": True}])
        unlisted = self.invoke("plan", "--event", "pull_request", "--branch", "fix/unlisted")
        self.assertEqual(json.loads(unlisted.stdout)["include"],
                         [{"check": "another", "name": "infra-3570/another", "counts": True}])
        branches.write_text("branch\tchecks\ninfra-3570/example\texample\n")
        unlisted = self.invoke("plan", "--event", "pull_request", "--branch", "fix/unlisted")
        self.assertEqual(json.loads(unlisted.stdout)["include"], [])


class ProbeTest(ProofFixture):
    def test_packed_jobs_group_exact_cases_of_one_target_across_maps(self):
        self.map(self.row(subtests="-"), check="example")
        self.map(self.row(test="TestSecond", subtests="-"), check="another")
        self.output("base", "PASSED", PASS + PASS.replace("TestProof", "TestSecond"))
        out = self.root / "out"
        run = self.invoke("probe", "--checks", "example,another", "--part", "1", "--parts", "1", "--out", str(out))
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        receipt = json.loads((out / "unfinished-1.json").read_text())
        self.assertEqual(receipt["counts"], {"pass": 2, "fail": 0, "skip": 0, "absent": 0, "cached": 0})
        self.assertEqual(len(receipt["commands"]), 1)
        self.assertIn("--test_arg=-test.run=^(TestProof|TestSecond)$", receipt["commands"][0]["argv"])
        self.assertIn("--test_env=LEGION_GO_SHARD_FILTER=^(TestProof|TestSecond)$", receipt["commands"][0]["argv"])

    def test_packed_job_accepts_only_the_whole_baseline_after_a_filter_rejection(self):
        self.map(self.row(), check="example")
        self.output("base", "FAILED", PASS + FILTER_REJECTION + AFTER_CHECK, 3)
        self.output("whole", "PASSED", PASS)
        out = self.root / "out"
        run = self.invoke("probe", "--checks", "example", "--part", "1", "--parts", "1", "--out", str(out))
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        receipt = json.loads((out / "unfinished-1.json").read_text())
        self.assertEqual([command["exit"] for command in receipt["commands"]], [3, 0])
        self.assertEqual(receipt["commands"][1]["baseline_scope"], "whole_target")
        self.assertEqual(receipt["red_targets"], [])

    def test_packed_job_does_not_count_a_cached_result(self):
        self.map(self.row(subtests="-"), check="example")
        self.output("base", "PASSED", PASS, planted={"result": {"executionInfo": {"cachedRemotely": True}}})
        out = self.root / "out"
        run = self.invoke("probe", "--checks", "example", "--part", "1", "--parts", "1", "--out", str(out))
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        receipt = json.loads((out / "unfinished-1.json").read_text())
        self.assertEqual((receipt["outcome"], receipt["counts"]["cached"], receipt["counts"]["pass"]), ("absent", 1, 0))
        self.assertEqual([target["reason"] for target in receipt["red_targets"]], ["CACHED_RESULT"])


class MovedShardFixture(ProofFixture):
    mapped = "//graph:graph_test_shard_1"
    moved = "//graph:graph_test_shard_2"

    def fixture(self, *, whole_log=PASS, whole_status="PASSED", second_case=False, duplicate=False, unrelated_red=False):
        rows = [self.row(target=self.mapped), self.row("control", target=self.mapped)]
        if second_case:
            rows.append(self.row(test="TestSecond", target=self.mapped))
        self.map(*rows, complete=True)
        empty = ["FAILED", "PASS\n", "", 3, {}]

        def passing(log):
            return ["PASSED", log, "", 0, {}]

        failing = ["FAILED", FAIL, "", 3, {}]
        siblings = [self.mapped, self.moved]
        whole = {self.mapped: empty, self.moved: [whole_status, whole_log, "", 0 if whole_status == "PASSED" else 3, {}]}
        if duplicate or unrelated_red:
            third = "//graph:graph_test_shard_3"
            siblings.append(third)
            whole[third] = passing(PASS) if duplicate else ["FAILED", FAIL.replace("TestProof", "TestOther"), "", 3, {}]
        (self.root / "shards.json").write_text(json.dumps({
            "siblings": siblings,
            "base": whole,
            "whole": whole,
            "fault": {self.mapped: empty, self.moved: failing},
        }))

    def calls(self):
        return [json.loads(line) for line in (self.root / "calls").read_text().splitlines()]


class MovedShardTest(MovedShardFixture):
    def test_relocated_case_is_proved_in_the_new_shard_once(self):
        second = PASS.replace("TestProof", "TestSecond")
        self.fixture(whole_log=PASS + second, second_case=True, unrelated_red=True)
        receipt = self.verify()
        self.assertEqual([row["end"] for row in receipt["cases"]], ["pass", "fail", "pass"])
        self.assertTrue(all(row["mapped_target"] == self.mapped and row["used_target"] == self.moved
                            for row in receipt["cases"]))
        calls = self.calls()
        lookup, = (call for call in calls if "--keep_going" in call)
        self.assertEqual(lookup[1:3], [self.moved, "//graph:graph_test_shard_3"])
        self.assertFalse(any(arg.startswith("--test_filter") or "-test.run" in arg for arg in lookup))
        self.assertEqual(sum(self.moved in call for call in calls if call[0] == "test"), 2)
        self.assertEqual(calls[-2], lookup)
        self.assertEqual(calls[-1][1], self.moved)
        self.assertIn("--test_arg=-test.run=^(TestProof)$", calls[-1])

    def test_deleted_case_remains_absent(self):
        self.fixture(whole_log="PASS\n")
        self.verify("ABSENT", "absent")
        self.assertTrue(any("--keep_going" in call for call in self.calls()))

    def test_a_red_whole_sibling_cannot_supply_a_passing_baseline(self):
        framed_pass = "".join(f"\x16{line}\n" for line in PASS.splitlines())
        self.fixture(whole_log=framed_pass + FAIL.replace("TestProof", "TestOther"), whole_status="FAILED")
        receipt = self.verify("TARGET_RED")
        self.assertEqual(receipt["cases"][0]["end"], "pass")
        self.assertEqual(receipt["cases"][0]["used_target"], self.moved)

    def test_selected_shard_summary_must_agree_with_the_test_action(self):
        self.fixture(unrelated_red=True)
        scenarios = self.root / "shards.json"
        cases = json.loads(scenarios.read_text())
        for summary in ({"overallStatus": "FAILED"}, {"totalRunCount": 2}):
            with self.subTest(summary=summary):
                cases["whole"][self.moved][4] = {"summary": summary}
                scenarios.write_text(json.dumps(cases))
                receipt = self.verify("SHARD_LOOKUP_FAILED")
                self.assertIn(self.moved, receipt["detail"])

    def test_discovery_refuses_the_same_case_in_two_shards(self):
        self.fixture(duplicate=True)
        receipt = self.verify("AMBIGUOUS_CASE", "absent")
        self.assertIn("//graph:graph_test_shard_3", receipt["detail"])
        self.assertIn(self.moved, receipt["detail"])


class SplitShardTest(MovedShardFixture):
    def test_subtests_split_across_two_shards_use_both_whole_baselines_and_fault_runs(self):
        self.fixture()
        rows = (self.row(target=self.mapped, subtests="first,second"),
                self.row("control", target=self.mapped, subtests="first,second"))
        self.map(*rows, complete=True)
        third = "//graph:graph_test_shard_3"
        scenarios = self.root / "shards.json"
        cases = json.loads(scenarios.read_text())
        cases["siblings"].append(third)
        cases["whole"][self.mapped] = ["PASSED", PASS, "", 0, {}]
        for target, subtest in ((self.moved, "first"), (third, "second")):
            start = f"=== RUN   TestProof\n=== RUN   TestProof/{subtest}\n"
            passed = start + f"--- PASS: TestProof/{subtest} (0.00s)\n" + PASS.split("\n", 1)[1]
            failed = (start.replace("===", "\x16===") + "\x0f    graph_test.go:23: expected both reviewers\x0e\n"
                      f"\x16--- FAIL: TestProof/{subtest} (0.00s)\n\x16--- FAIL: TestProof (0.00s)\n\x16FAIL\n")
            cases["whole"][target] = ["PASSED", passed, "", 0, {}]
            cases["fault"][target] = ["FAILED", failed, "", 3, {}]
        scenarios.write_text(json.dumps(cases))
        receipt = self.verify()
        self.assertEqual([(case["case"], case["used_target"], case["end"]) for case in receipt["cases"]], [
            ("TestProof", self.mapped, "pass"),
            ("TestProof/first", self.moved, "pass"),
            ("TestProof/second", third, "pass"),
            ("TestProof/first", self.moved, "fail"),
            ("TestProof/second", third, "fail"),
        ])


class ShardLogTest(MovedShardFixture):
    def test_known_or_discovered_shard_with_incomplete_log_refuses(self):
        third = "//graph:graph_test_shard_3"
        for target, log, extra in (
            (self.mapped, "", {"result": {"testActionOutput": []}}),
            (third, "", {}),
            (third, "=== RUN   TestProof\n", {}),
            (third, "=== RUN   TestProof\nPASS\n", {}),
        ):
            with self.subTest(target=target, log=log, extra=extra):
                self.fixture()
                scenarios = self.root / "shards.json"
                cases = json.loads(scenarios.read_text())
                if target not in cases["siblings"]:
                    cases["siblings"].append(target)
                cases["whole"][target] = ["PASSED", log, "", 0, extra]
                scenarios.write_text(json.dumps(cases))
                receipt = self.verify("SHARD_LOOKUP_FAILED")
                self.assertIn(target, receipt["detail"])


class ParserFixture(ProofFixture):
    def observe(self, log="", *, xml="", finished=3, go=True, run=1, attempt=1):
        files = []
        for name, contents in (("test.log", log), ("test.xml", xml)):
            path = self.root / name
            path.write_text(contents)
            files.append({"name": name, "uri": path.as_uri()})
        target = "//graph:graph_test"
        events = self.root / "events.json"
        events.write_text("\n".join(map(json.dumps, [
            {"id": {"testResult": {"label": target, "run": run, "attempt": attempt}},
             "testResult": {"status": "FAILED", "testActionOutput": files}},
            {"id": {"testSummary": {"label": target}},
             "testSummary": {"overallStatus": "FAILED", "runCount": 1, "attemptCount": 1, "totalRunCount": 1}},
            {"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": finished}}},
        ])))
        return read_attempts(events, target, go, 3)


class ParserTest(ParserFixture):
    def test_go_assertion_preserves_whitespace_before_the_first_word(self):
        observed = self.observe(FAIL.replace("expected both", "\vexpected both"))
        self.assertIsNone(expected_cases(observed, ["TestProof"], control=True, expect=re.compile("expected both")))

    def test_go_expect_cannot_anchor_to_the_end_of_just_the_first_line(self):
        observed = self.observe(GO_MESSAGES["real"])
        expect = re.compile(r"fixture rejected the planted fault\Z")
        self.assertEqual(expected_cases(observed, ["TestProof/selected"], control=True, expect=expect), "CONTROL_WRONG_FAILURE")

    def test_proof_rejects_a_named_case_from_an_extra_run_or_attempt(self):
        for run, attempt in ((1, 2), (2, 1)):
            with self.subTest(run=run, attempt=attempt):
                observed = self.observe(FAIL, run=run, attempt=attempt)
                self.assertEqual(expected_cases(observed, ["TestProof"], control=True), "UNEXPECTED_ATTEMPT")

    def test_bun_bare_name_in_two_suites_requires_qualification(self):
        xml = ('<testsuites><testsuite name="first"><testcase name="completes"/></testsuite>'
               '<testsuite name="second"><testcase name="completes">'
               '<failure type="AssertionError">AssertionError: example</failure></testcase></testsuite></testsuites>')
        observed = self.observe(xml=xml, go=False)
        self.assertEqual(expected_cases(observed, ["completes"], control=True), "ABSENT")
        self.assertIsNone(expected_cases(observed, ["second > completes"], control=True))

    def test_bun_bare_name_cannot_match_a_case_in_a_suite(self):
        self.proof(test="named")
        self.output("base", "PASSED", "", xml='<testsuite name="intended"><testcase name="named"/></testsuite>')
        xml = ('<testsuite name="unrelated"><testcase name="named">'
               '<failure type="AssertionError" message="AssertionError: expected both"/></testcase></testsuite>')
        self.output("fault", "FAILED", "", 3, xml=xml)
        receipt = self.verify("ABSENT", "absent")
        self.assertIn("intended > named", receipt["detail"])
        self.assertTrue(any("unrelated > named" in issue["detail"] for issue in receipt["issues"]))
        self.output("base", "PASSED", "", xml='<testsuite><testcase name="named"/></testsuite>')
        self.output("fault", "FAILED", "", 3, xml='<testsuite><testcase name="named">'
                    '<failure type="AssertionError" message="AssertionError: expected both"/></testcase></testsuite>')
        self.verify()

    def test_bun_expect_uses_only_the_assertion_text(self):
        xml = ('<testsuite name="review"><testcase name="completes" assertions="1">'
               '<failure type="{kind}" message="{message}">{body}</failure></testcase></testsuite>')
        fixtures = (
            ("AssertionError", "AssertionError: only attribute", "AssertionError: real text", "only attribute"),
            ("AssertionError", "AssertionError: join start", "join end", r"join start\njoin end"),
            ("AssertionError", "AssertionError: real text", "AssertionError: real text\n    at only_stack.ts:1:1", "only_stack"),
            ("Error", "expect(received).toBe(expected)",
             "expect(received).toBe(expected)\nExpected: 2\nReceived: 1\n    at only_stack.ts:1:1", "only_stack"),
        )
        for kind, message, body, pattern in fixtures:
            with self.subTest(kind=kind, pattern=pattern):
                observed = self.observe(xml=xml.format(kind=kind, message=message, body=body), go=False)
                reason = expected_cases(observed, ["review > completes"], control=True, expect=re.compile(pattern))
                self.assertIn(reason, {"CONTROL_NO_OWN_FAILURE", "CONTROL_WRONG_FAILURE"})

    def test_bun_plain_error_with_zero_assertions_is_not_an_assertion(self):
        xml = ('<testsuite name="review"><testcase name="completes" assertions="0">'
               '<failure type="Error" message="plain error">Error: plain error\n'
               'mentions AssertionError\ninnocuous body marker</failure></testcase></testsuite>')
        observed = self.observe(xml=xml, go=False)
        expect = re.compile("innocuous body marker")
        self.assertEqual(expected_cases(observed, ["review > completes"], control=True, expect=expect),
                         "CONTROL_NO_OWN_FAILURE")

    def test_bun_plain_error_after_a_passing_assertion_is_not_an_assertion(self):
        xml = ('<testsuite name="review"><testcase name="completes" assertions="1">'
               '<failure type="Error">Error: The worker crashed while reporting an AssertionError\n'
               'expected worker result marker</failure></testcase></testsuite>')
        observed = self.observe(xml=xml, go=False)
        expect = re.compile("expected worker result marker")
        self.assertEqual(expected_cases(observed, ["review > completes"], control=True, expect=expect),
                         "CONTROL_NO_OWN_FAILURE")

    def test_a_wrapper_line_in_the_log_never_passes_a_red_target(self):
        named = "=== RUN   TestProof\n--- PASS: TestProof (0.00s)\n"
        observations = {
            "after-check failed": (named + "PASS\ndatabase-skips-check: usage\n" + AFTER_CHECK, 3, "TARGET_RED"),
            "line written by the test": (named + "PASS\nTestMain: failed after a passed case\n" + AFTER_CHECK, 3, "TARGET_RED"),
            "no case": ("testing: warning: no tests to run\nPASS\n" + AFTER_CHECK, 3, "ABSENT"),
            "failing inner": (named + "=== RUN   TestOther\n--- FAIL: TestOther (0.00s)\nFAIL\n" + AFTER_CHECK, 3, "TARGET_RED"),
            "crash": (named + "PASS\npanic: close of closed channel\n" + AFTER_CHECK, 3, "TARGET_RED"),
            "incomplete": (named + "PASS\n" + AFTER_CHECK, 1, "TREATMENT_RED"),
        }
        for name, (log, finished, reason) in observations.items():
            with self.subTest(name):
                observed = self.observe(log, finished=finished)
                self.assertEqual(expected_cases(observed, ["TestProof"], control=False), reason)


class GoAssertionTest(ParserFixture):
    def test_control_crash_after_assertion_does_not_qualify(self):
        for crash in ("panic: unexpected crash\n", "fatal error: unexpected fault\n",
                      "signal: killed\n", "panic: test timed out after 1s\n"):
            with self.subTest(crash):
                observed = self.observe(FAIL + crash)
                self.assertEqual(expected_cases(observed, ["TestProof"], control=True), "CONTROL_CRASH")

    def test_control_without_package_end_is_a_crash(self):
        observed = self.observe(FAIL.removesuffix("\x16FAIL\n"))
        self.assertEqual(expected_cases(observed, ["TestProof"], control=True), "CONTROL_CRASH")

    def test_control_cannot_borrow_another_subtests_assertion(self):
        self.selected_proof()
        log = (GO_HEAD + GO_SIBLING).replace(
            "\x0f    proof_test.go:11: selected subtest failed for another reason\x0e\n", "")
        self.output("fault", "FAILED", log, 3)
        receipt = self.verify("CONTROL_NO_OWN_FAILURE")
        self.assertNotIn("TestProof/sibling", receipt["detail"])
        self.assertIsNone(receipt["faults"][0]["first_failing_line"])

    def selected_proof(self):
        self.proof(subtests="selected")
        self.expect("expected assertion on the second line")
        self.output("base", "PASSED", "=== RUN   TestProof\n=== RUN   TestProof/selected\n--- PASS: TestProof (0.00s)\n"
                    "    --- PASS: TestProof/selected (0.00s)\nPASS\n")

    def test_control_expect_reads_the_whole_go_message(self):
        self.selected_proof()
        self.output("fault", "FAILED", GO_MESSAGES["real"], 3)
        receipt = self.verify()
        self.assertEqual(receipt["faults"][0]["first_failing_line"], "expected assertion on the second line")
        summary = (self.root / "out" / "example.md").read_text()
        self.assertIn("      expected assertion on the second line\n", summary)

    def test_go_control_can_start_with_an_empty_diagnostic_location(self):
        self.selected_proof()
        log = (GO_HEAD + "\x0f    proof_test.go:6: \n        \tError: unrelated explanation\n"
               "        \tMessages:\t expected assertion on the second line\x0e\n" + GO_TAIL)
        self.output("fault", "FAILED", log, 3)
        receipt = self.verify()
        self.assertEqual(receipt["faults"][0]["first_failing_line"], "expected assertion on the second line")
        observed = self.observe(log + "panic: unexpected crash\n")
        expect = re.compile("expected assertion on the second line")
        self.assertEqual(expected_cases(observed, ["TestProof/selected"], control=True, expect=expect), "CONTROL_CRASH")

    def test_go_control_empty_diagnostic_requires_a_nonblank_continuation_in_its_frame(self):
        empty = "\x0f    proof_test.go:6: "
        shapes = (
            empty + "\x0e\n",
            empty + "\n        \t\x0e\n",
            empty + "\x0e\n        expected assertion on the second line\n",
            empty + "\n        expected assertion on the second line\n",
        )
        for text in shapes:
            with self.subTest(text=text):
                observed = self.observe(GO_HEAD + text + GO_TAIL)
                self.assertEqual(expected_cases(observed, ["TestProof/selected"], control=True), "CONTROL_NO_OWN_FAILURE")
                self.assertEqual(observed.cases["TestProof/selected"], ("fail", ()))

    def test_go_control_empty_diagnostic_cannot_borrow_a_siblings_continuation(self):
        self.selected_proof()
        log = GO_HEAD + GO_SIBLING.replace(
            "\x0f    proof_test.go:11: selected subtest failed for another reason\x0e",
            "\x0f    proof_test.go:11: \x0e").replace("15: sibling subtest", "15: ")
        self.output("fault", "FAILED", log, 3)
        receipt = self.verify("CONTROL_NO_OWN_FAILURE")
        self.assertIsNone(receipt["faults"][0]["first_failing_line"])

    def test_control_refuses_text_outside_a_whole_message_of_the_case(self):
        reasons = dict.fromkeys(("log", "stdout", "escapedlog", "unclosed", "stdout-in-message"),
                                "CONTROL_NO_OWN_FAILURE")
        reasons["sibling"] = "CONTROL_WRONG_FAILURE"
        expect = re.compile("expected assertion on the second line")
        case = "TestProof/selected"
        for fixture, reason in reasons.items():
            with self.subTest(fixture):
                observed = self.observe(GO_MESSAGES[fixture])
                self.assertEqual(expected_cases(observed, [case], control=True, expect=expect), reason)
                self.assertIsNone(expect_match(observed.cases[case][1], expect))


class BunReportTest(ParserFixture):
    def test_bun_uses_junit_and_matches_full_case_name(self):
        self.proof(test="review > completes")
        base = '<testsuite name="review"><testcase classname="src/review.test.ts" name="completes"/></testsuite>'
        fault = ('<testsuite name="review"><testcase classname="src/review.test.ts" name="completes">'
                 '<failure type="AssertionError" message="AssertionError: expected both"/></testcase></testsuite>')
        self.output("base", "PASSED", "", xml=base)
        self.output("fault", "FAILED", "", 3, xml=fault)
        self.verify()

    def test_bun_keeps_comma_space_inside_a_subtest_title(self):
        suite = "dispatch task start: launcher requests"
        title = "the command asks the launcher only who the agent is, and asks it for no permission"
        sibling = "reports a refused request"
        subtests = f"{title},{sibling}"
        file = "launcher.test.ts"
        qualified = f"{file} > {suite}"
        self.map(self.row(test=qualified, subtests=subtests),
                 self.row("control_case", test=qualified, subtests=subtests), complete=True)
        xml = (f'<testsuites><testsuite name="{file}" file="{file}">'
               f'<testsuite name="{suite}" file="{file}">'
               f'<testcase name="{title}" file="{file}"/>'
               f'<testcase name="{sibling}" file="{file}"/>'
               '</testsuite></testsuite></testsuites>')
        self.output("base", "PASSED", "", xml=xml)
        receipt = self.verify()
        self.assertEqual([case["case"] for case in receipt["cases"]],
                         [f"{qualified} > {title}", f"{qualified} > {sibling}"] * 2)

    def test_red_bun_target_names_its_first_failed_case(self):
        self.proof(test="review > completes")
        xml = ('<testsuite name="review"><testcase name="completes"/>'
               '<testcase name="fails first"><failure message="unregistered log text"/></testcase>'
               '<testcase name="fails next"><failure/></testcase></testsuite>')
        fault = ('<testsuite name="review"><testcase name="completes">'
                 '<failure type="AssertionError" message="AssertionError: expected both"/></testcase></testsuite>')
        self.output("base", "FAILED", 'exec ${PAGER:-/usr/bin/less} "$0" || exit 1\n', 3, xml=xml)
        self.output("fault", "FAILED", "", 3, xml=fault)
        receipt = self.verify("TARGET_RED")
        self.assertEqual(receipt["commands"][0]["diagnostic"], "Bun case failed: review > fails first")
        self.assertIn("review > fails first", receipt["detail"])

    def test_control_crash_reported_only_by_bun_junit_does_not_qualify(self):
        xml = '<testsuite name="review"><testcase classname="src/review.test.ts" name="completes">{}</testcase></testsuite>'
        for finding in ('<failure message="signal: killed"/>', '<error message="runtime stopped"/>'):
            with self.subTest(finding):
                observed = self.observe(xml=xml.format(finding), go=False)
                self.assertEqual(expected_cases(observed, ["review > completes"], control=True), "CONTROL_CRASH")


class BunAssertionTest(ParserFixture):
    def test_bun_untyped_failure_needs_a_matcher_header_on_its_first_nonblank_line(self):
        name = "review.test.ts > completes"
        report = ('<testsuites name="bun test"><testsuite name="review.test.ts" file="review.test.ts">'
                  '<testcase name="completes" file="review.test.ts" assertions="1">'
                  '<failure type="Error">{}</failure></testcase></testsuite></testsuites>')
        expect = re.compile("Expected: 2")
        for header in ("expect(received).toBe(expected)", "error: expect(received).toBe(expected)"):
            observed = self.observe(xml=report.format(f"\n\n{header}\nExpected: 2\nReceived: 1"), go=False)
            self.assertIsNone(expected_cases(observed, [name], control=True, expect=expect))
            observed = self.observe(xml=report.format(f"ordinary error\n{header}\nExpected: 2\nReceived: 1"), go=False)
            self.assertEqual(expected_cases(observed, [name], control=True, expect=expect), "CONTROL_NO_OWN_FAILURE")
        diff = "Error: custom label\n\n- Expected - 1\n+ Received + 0"
        observed = self.observe(xml=report.format(diff), go=False)
        self.assertEqual(expected_cases(observed, [name], control=True), "CONTROL_NO_OWN_FAILURE")

    def test_bun_control_matches_body_only_expectations(self):
        self.proof(test="review > completes")
        self.expect("both reviewers")
        matchers = (
            (".toThrow(expected)", 'Expected substring: "both reviewers"',
             'Received message: "only one reviewer"'),
            (".toEqual(expected)", '-   "notice": "both reviewers",',
             '+   "notice": "only one reviewer",'),
        )
        self.output("base", "PASSED", "", xml='<testsuite name="review"><testcase name="completes"/></testsuite>')
        for matcher, expected, received in matchers:
            with self.subTest(matcher):
                root = ElementTree.Element("testsuite", name="review")
                case = ElementTree.SubElement(root, "testcase", name="completes", assertions="1")
                header = f"expect(received){matcher}"
                message = f"{header}\n\n{expected}\n{received}\n"
                failure = ElementTree.SubElement(case, "failure", type="AssertionError", message=message)
                failure.text = f"AssertionError: {message}\n    at review.test.ts:11:5\n"
                self.output("fault", "FAILED", "", 3, xml=ElementTree.tostring(root, encoding="unicode"))
                receipt = self.verify()
                self.assertEqual(receipt["faults"][0]["first_failing_line"], "both reviewers")
                for suffix in ("json", "md"):
                    published = (self.root / "out" / f"example.{suffix}").read_text()
                    self.assertNotIn("only one reviewer", published)
                    self.assertNotIn("at review.test.ts", published)

    def test_bun_control_keeps_the_first_failure_of_the_exact_case(self):
        self.proof(test="review > completes")
        self.expect("both reviewers")
        self.output("base", "PASSED", "", xml='<testsuite name="review"><testcase name="completes"/></testsuite>')
        wrong = '<failure type="AssertionError">AssertionError: wrong assertion\n\nDetails: something else</failure>'
        matching = '<failure type="AssertionError">AssertionError: fixture assertion\n\nExpected: both reviewers</failure>'
        for subsequent, sibling in ((matching, ""), ("", matching)):
            with self.subTest(subsequent=bool(subsequent)):
                xml = (f'<testsuite name="review"><testcase name="completes">{wrong}{subsequent}</testcase>'
                       f'<testcase name="completes later">{sibling}</testcase></testsuite>')
                self.output("fault", "FAILED", "", 3, xml=xml)
                receipt = self.verify("CONTROL_WRONG_FAILURE")
                self.assertIsNone(receipt["faults"][0]["first_failing_line"])

    def test_bun_control_crash_in_an_assertion_body_does_not_qualify(self):
        self.proof(test="review > completes")
        self.expect("both reviewers")
        self.output("base", "PASSED", "", xml='<testsuite name="review"><testcase name="completes"/></testsuite>')
        xml = ('<testsuite name="review"><testcase name="completes">'
               '<failure>AssertionError: fixture assertion\n\nExpected: both reviewers\nsignal: killed</failure>'
               '</testcase></testsuite>')
        self.output("fault", "FAILED", "", 3, xml=xml)
        self.verify("CONTROL_CRASH")


class IncludedProceduresTest(unittest.TestCase):
    def collection(self):
        head = "1" * 40
        digest = "2" * 64
        names = ("TestFirstMerge", "TestSecondMerge", "TestTwoMerges")
        mapped = {
            "production": [Row(DIGEST, "bazel", "//graph:graph_test", "TestProof", "", "treatment", "", ""),
                           Row(DIGEST, "bazel", "//graph:graph_test", "TestProof", "", "control", "fault-1", "fault.patch")],
            "records": [Row(digest, "bazel", "//graph:graph_test", name, "", "treatment", "", "") for name in names],
        }
        observations = {
            "production": {
                "head": head, "sha256": DIGEST, "rows": 2,
                "cases": [self.case("TestProof"), self.case("TestProof", fault=True)],
                "faults": [{"kind": "control", "id": "fault-1", "patch": "fault.patch", "applied": True,
                            "first_failing_line": "graph_test.go:23: rejected fixture"}],
            },
            "records": {"head": head, "sha256": digest, "rows": 3, "cases": [self.case(name) for name in names], "faults": []},
        }
        return head, mapped, observations

    def case(self, name, *, fault=False):
        return {"role": "control" if fault else "treatment", "fault_id": "fault-1" if fault else "",
                "target": "//graph:graph_test", "phase": "fault" if fault else "baseline",
                "case": name, "end": "fail" if fault else "pass"}

    def assert_rejected(self, head, mapped, observations, check):
        with self.assertRaises(Refusal) as failure:
            validate_included_results(mapped, observations, head)
        self.assertIn(check, str(failure.exception))

    def test_rejects_an_omitted_procedure(self):
        head, mapped, observations = self.collection()
        del observations["production"]
        self.assert_rejected(head, mapped, observations, "production")

    def assert_missing_row_rejected(self, name):
        head, mapped, observations = self.collection()
        cases = observations["records"]["cases"]
        cases.remove(self.case(name))
        self.assert_rejected(head, mapped, observations, "records")

    def test_rejects_a_missing_row_in_the_first_merge_order(self):
        self.assert_missing_row_rejected("TestFirstMerge")

    def test_rejects_a_missing_row_in_the_second_merge_order(self):
        self.assert_missing_row_rejected("TestSecondMerge")

    def test_rejects_a_missing_row_when_two_merges_are_requested(self):
        self.assert_missing_row_rejected("TestTwoMerges")

    def test_rejects_a_procedure_result_from_another_revision(self):
        head, mapped, observations = self.collection()
        observations["production"]["head"] = "3" * 40
        self.assert_rejected(head, mapped, observations, "production")

    def test_rejects_a_procedure_result_from_another_definition(self):
        head, mapped, observations = self.collection()
        observations["records"]["sha256"] = "4" * 64
        self.assert_rejected(head, mapped, observations, "records")

    def test_accepts_the_complete_procedure_collection(self):
        head, mapped, observations = self.collection()
        validate_included_results(mapped, observations, head)


class IncludedProceduresDriverTest(ProofFixture):
    def test_proof_runs_and_records_the_included_procedure(self):
        self.proof()
        self.map(self.row(), self.row("control"), check="production", complete=True)
        (self.maps / "includes.tsv").write_text("example\tproduction\n")
        receipt = self.verify()
        included = receipt["included_checks"]["production"]
        self.assertEqual((included["rows"], included["head"], included["sha256"]), (2, self.head, DIGEST))
        self.assertEqual([case["end"] for case in included["cases"]], ["pass", "fail"])
        self.assertTrue(included["faults"][0]["applied"])
        self.assertEqual(len(receipt["commands"]), 4)

    def test_plan_and_proof_refuse_an_incomplete_included_map(self):
        self.proof()
        self.map(self.row(), self.row("control"), check="production")
        (self.maps / "includes.tsv").write_text("example\tproduction\n")
        plan = self.invoke("plan", "--event", "workflow_dispatch", "--checks", "example")
        self.assertEqual(plan.returncode, 0, plan.stderr)
        self.assertEqual(json.loads(plan.stdout), {"include": []})
        self.assertIn("production", plan.stderr)
        receipt = self.verify("UNMAPPED", "absent")
        self.assertFalse(receipt["commands"])


class IncludedProceduresMapFixture(ProofFixture):
    checks = ("v-merge", "v-merge-ordinary")
    procedures = ("v-production", "v-done-tasks", "v-defect-beside-run", "v-records-combined")

    def setUp(self):
        super().setUp()
        for check in (*self.checks, *self.procedures):
            self.map(self.row(), self.row("control"), check=check, complete=True)

    def plan_merges(self):
        plan = self.invoke("plan", "--event", "workflow_dispatch", "--checks", ",".join(self.checks))
        self.assertEqual(plan.returncode, 0, plan.stderr)
        return plan

    def assert_refused(self):
        plan = self.plan_merges()
        self.assertEqual(json.loads(plan.stdout), {"include": []})
        for check in self.checks:
            self.assertIn(check, plan.stderr)
            out = self.root / "out"
            result = self.invoke("run", check, "--out", str(out))
            self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
            receipt = json.loads((out / f"{check}.json").read_text())
            self.assertEqual(receipt["reason"], "UNMAPPED")
            self.assertFalse(receipt["commands"])


class MissingInclusionsFileTest(IncludedProceduresMapFixture):
    def test_merge_jobs_refuse_a_missing_inclusions_file(self):
        self.assert_refused()


class MissingInclusionsEntryTest(IncludedProceduresMapFixture):
    def test_merge_jobs_refuse_missing_inclusions_entries(self):
        (self.maps / "includes.tsv").write_text("example\tv-production\n")
        self.assert_refused()


class ShortenedInclusionsTest(IncludedProceduresMapFixture):
    def test_merge_jobs_require_all_four_procedures_in_the_map(self):
        path = self.maps / "includes.tsv"
        path.write_text("".join(f"{check}\tv-production\n" for check in self.checks))
        self.assert_refused()
        path.write_text("".join(f"{check}\t{','.join(self.procedures)}\n" for check in self.checks))
        self.assertEqual([job["name"] for job in json.loads(self.plan_merges().stdout)["include"]],
                         [f"infra-3570/{check}" for check in self.checks])


class IncludedProceduresResult(unittest.TextTestResult):
    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self.xml = ElementTree.Element("testsuite", name=IncludedProceduresTest.__name__)

    def addSuccess(self, test):
        super().addSuccess(test)
        ElementTree.SubElement(self.xml, "testcase", name=test.id().rsplit(".", 1)[1])


if __name__ == "__main__":
    if output := os.environ.get("XML_OUTPUT_FILE"):
        runner = unittest.TextTestRunner(verbosity=2, resultclass=IncludedProceduresResult)
        result = unittest.main(testRunner=runner, exit=False).result
        ElementTree.ElementTree(result.xml).write(output, encoding="utf-8")
        sys.exit(not result.wasSuccessful())
    unittest.main()
