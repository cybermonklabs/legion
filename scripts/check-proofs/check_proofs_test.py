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
from xml.etree import ElementTree

from check_proofs import expect_line, expected_cases, read_attempts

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
assert sys.argv[1:3] == ["test", "//graph:graph_test"], sys.argv
fixture = Path(__file__).parent
with (fixture / "calls").open("a") as f:
    print(json.dumps(sys.argv[1:]), file=f)
kind = "fault" if Path("graph").read_text() == "mutated\\n" else "base"
if kind == "base" and (fixture / "whole").exists() and not any(
        arg.startswith("--test_arg=-test.run=") for arg in sys.argv):
    kind = "whole"
status, log, xml, code, planted = json.loads((fixture / kind).read_text())
bep = next(Path(a.split("=", 1)[1]) for a in sys.argv if a.startswith("--build_event_json_file="))
if status:
    (fixture / "test.log").write_text(log)
    (fixture / "test.xml").write_text(xml)
    files = [{"name": name, "uri": (fixture / name).as_uri()} for name in ["test.log", "test.xml"]]
    events = [{"id": {"testResult": {"label": "//graph:graph_test", "run": 1, "shard": 1, "attempt": 1}},
               "testResult": {"status": status, "testActionOutput": files, **planted.get("result", {})}}]
else:
    print("ERROR: GoCompilePkg failed: undefined: invalid")
    events = []
events.append({"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": planted.get("finished", code)}}})
bep.write_text("\\n".join(json.dumps(event) for event in events))
sys.exit(code)
'''

FAKE_BUN = r'''#!/usr/bin/env python3
from pathlib import Path
import sys
from xml.etree import ElementTree as xml

assert sys.argv[1:4] == ["test", "./proof.test.ts", "-t"], sys.argv
assert sys.argv[4] == r"^review completes \[pair\]$", sys.argv
report = next(Path(arg.split("=", 1)[1]) for arg in sys.argv if arg.startswith("--reporter-outfile="))
fault = Path("graph").read_text() == "mutated\n"
extra = (Path(__file__).parent / "extra-native-case").exists()
root = xml.Element("testsuites", name="bun test")
file_suite = xml.SubElement(root, "testsuite", name="proof.test.ts", file="proof.test.ts")
suite = xml.SubElement(file_suite, "testsuite", name="review", file="proof.test.ts", line="1")
case = xml.SubElement(suite, "testcase", name="completes [pair]", file="proof.test.ts")
if fault:
    xml.SubElement(case, "failure", type="AssertionError").text = "AssertionError: expected both reviewers"
nearby = xml.SubElement(suite, "testcase", name="completes p", file="proof.test.ts")
if not extra:
    xml.SubElement(nearby, "skipped")
xml.ElementTree(root).write(report, encoding="unicode")
print("Ran 2 tests across 1 file." if extra else "Ran 1 test across 1 file.")
sys.exit(int(fault))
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

    def row(self, role="treatment", *, runner="bazel", test="TestProof", subtests="", patch="change.patch",
            target="//graph:graph_test"):
        return [DIGEST, runner, target, test, subtests, role,
                "fault-1" if role != "treatment" else "", patch if role in {"control", "control_patch"} else ""]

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

    def test_failed_command_receipt_redacts_the_diagnostic_without_publishing_the_log(self):
        self.proof()
        build_service = self.root / "build-service"
        build_service.mkdir()
        self.env["RUNNER_TEMP"] = str(self.root)
        private_host, private_token = 'runner."example".internal', 'fixture-"token"'
        (build_service / "redact").write_text(private_host + "\n")
        (build_service / "token").write_text(private_token + "\n")
        log_only = "unregistered text from the test log"
        diagnostics = f"host={private_host} token={private_token}\n"
        self.output("fault", "FAILED", log_only + "\n" + FAIL + diagnostics, 3)
        receipt = self.verify()
        self.assertEqual(receipt["commands"][1]["diagnostic"], "host=[redacted] token=[redacted]")
        published = (self.root / "out" / "example.json").read_text()
        self.assertNotIn(log_only, published)
        for value in (private_host, private_token):
            self.assertNotIn(json.dumps(value)[1:-1], published)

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
        self.assertIn("other_test.go:19", receipt["faults"][0]["first_failing_line"])

    def test_target_main_failure_overrules_a_passing_case(self):
        self.proof()
        self.output("base", "FAILED", PASS + "TestMain: SQL change was rejected\n", 3)
        receipt = self.verify("TARGET_RED")
        self.assertIn("TestMain: SQL change was rejected", receipt["detail"])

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

    def direct_bun_proof(self):
        executable = self.root / "bun"
        executable.write_text(FAKE_BUN)
        executable.chmod(0o755)
        (self.repo / "proof.test.ts").touch()
        self.git("add", "proof.test.ts")
        self.git("commit", "-qm", "Add the native Bun target")
        self.head = self.git("rev-parse", "HEAD")
        self.proof(runner="bun", target="proof.test.ts", test="review > completes [pair]")

    def test_direct_bun_requires_the_exact_title_and_runs_one_native_case(self):
        self.direct_bun_proof()
        result = self.verify()
        self.assertEqual([command["exit"] for command in result["commands"]], [0, 1])
        self.assertEqual([case["end"] for case in result["cases"]], ["pass", "fail"])
        self.assertEqual(result["faults"][0]["first_failing_line"], "AssertionError: expected both reviewers")

    def test_direct_bun_rejects_a_green_run_with_an_extra_case(self):
        self.direct_bun_proof()
        (self.root / "extra-native-case").touch()
        self.verify("TREATMENT_RED")

    def test_control_patch_alias_resolves_relative_to_the_map(self):
        (self.maps / "map-local.patch").write_text(PATCH)
        self.map(self.row(), self.row("control_patch", patch="map-local.patch"), complete=True)
        self.verify()

    def test_plan_admits_only_complete_maps_and_packs_runnable_treatments(self):
        self.proof()
        self.map(self.row(), self.row("control"), check="unfinished")
        self.map(self.row(runner="none"), check="no-runner", complete=True)
        (self.maps / "branches.tsv").write_text("branch\tchecks\ninfra-3570/example\texample,unfinished\n")
        pr = self.invoke("plan", "--event", "pull_request", "--branch", "infra-3570/example")
        self.assertEqual(pr.returncode, 0, pr.stderr)
        self.assertEqual(json.loads(pr.stdout)["include"], [{"check": "example", "probe": ""}])
        main = self.invoke("plan", "--event", "push")
        self.assertEqual(main.returncode, 0, main.stderr)
        self.assertEqual(json.loads(main.stdout)["include"],
                         [{"check": "", "pack": "example,no-runner,unfinished", "part": 1, "parts": 1}])
        self.assertIn("no-runner", main.stderr)
        excluded = self.invoke("plan", "--event", "pull_request", "--branch", "infra-3570/unlisted")
        self.assertEqual(json.loads(excluded.stdout)["include"], [])

    def test_main_push_without_a_map_plans_no_jobs(self):
        self.maps.rmdir()
        plan = self.invoke("plan", "--event", "push")
        self.assertEqual(plan.returncode, 0, plan.stderr)
        self.assertEqual(json.loads(plan.stdout), {"include": []})

    def test_main_push_names_only_after_merge_checks_and_keeps_the_packs(self):
        for check in ("preflight", "deployed"):
            self.map(self.row(), self.row("control"), check=check, complete=True)
        (self.maps / "after-merge.tsv").write_text("deployed\n")
        plan = self.invoke("plan", "--event", "push")
        self.assertEqual(plan.returncode, 0, plan.stderr)
        self.assertEqual(json.loads(plan.stdout)["include"], [
            {"check": "", "pack": "deployed,preflight", "part": 1, "parts": 1},
            {"check": "deployed", "probe": ""},
        ])
        proof_branch = self.invoke("plan", "--event", "pull_request", "--branch", "infra-3570/check-proofs")
        self.assertEqual(proof_branch.returncode, 0, proof_branch.stderr)
        self.assertEqual(json.loads(proof_branch.stdout)["include"], [
            {"check": "deployed", "probe": ""},
            {"check": "preflight", "probe": ""},
        ])

    def test_plan_gives_an_unlisted_branch_the_default_row(self):
        self.proof()
        self.map(self.row(), self.row("control"), check="another", complete=True)
        branches = self.maps / "branches.tsv"
        branches.write_text("branch\tchecks\ninfra-3570/example\texample\n*\tanother\n")
        listed = self.invoke("plan", "--event", "pull_request", "--branch", "infra-3570/example")
        self.assertEqual(json.loads(listed.stdout)["include"], [{"check": "example", "probe": ""}])
        unlisted = self.invoke("plan", "--event", "pull_request", "--branch", "fix/unlisted")
        self.assertEqual(json.loads(unlisted.stdout)["include"], [{"check": "another", "probe": ""}])
        branches.write_text("branch\tchecks\ninfra-3570/example\texample\n")
        unlisted = self.invoke("plan", "--event", "pull_request", "--branch", "fix/unlisted")
        self.assertEqual(json.loads(unlisted.stdout)["include"], [])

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

    def test_pack_replays_fault_after_an_uncached_whole_target_baseline(self):
        self.proof()
        self.output("base", "FAILED", PASS + FILTER_REJECTION + AFTER_CHECK, 3)
        self.output("whole", "PASSED", PASS)
        out = self.root / "out"
        run = self.invoke("pack", "--checks", "example", "--part", "1", "--parts", "1", "--out", str(out))
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        receipt = json.loads((out / "pack-1.json").read_text())
        check = receipt["checks"]["example"]
        self.assertEqual(check["outcome"], "passed")
        self.assertEqual([case["end"] for case in check["cases"]], ["pass", "fail"])
        self.assertEqual([command["exit"] for command in receipt["commands"]], [3, 0, 3])
        self.assertEqual(receipt["commands"][1]["baseline_scope"], "whole_target")
        self.assertIn("--test_arg=-test.run=^(TestProof)$", receipt["commands"][2]["argv"])

    def test_packed_job_does_not_count_a_cached_result(self):
        self.map(self.row(subtests="-"), check="example")
        self.output("base", "PASSED", PASS, planted={"result": {"executionInfo": {"cachedRemotely": True}}})
        out = self.root / "out"
        run = self.invoke("probe", "--checks", "example", "--part", "1", "--parts", "1", "--out", str(out))
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        receipt = json.loads((out / "unfinished-1.json").read_text())
        self.assertEqual((receipt["outcome"], receipt["counts"]["cached"], receipt["counts"]["pass"]), ("absent", 1, 0))
        self.assertEqual([target["reason"] for target in receipt["red_targets"]], ["CACHED_RESULT"])


class ParserTest(ProofFixture):
    def observe(self, log="", *, xml="", finished=3, go=True):
        files = []
        for name, contents in (("test.log", log), ("test.xml", xml)):
            path = self.root / name
            path.write_text(contents)
            files.append({"name": name, "uri": path.as_uri()})
        target = "//graph:graph_test"
        events = self.root / "events.json"
        events.write_text("\n".join(map(json.dumps, [
            {"id": {"testResult": {"label": target}},
             "testResult": {"status": "FAILED", "testActionOutput": files}},
            {"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": finished}}},
        ])))
        return read_attempts(events, target, go, 3)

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
        self.assertEqual(receipt["faults"][0]["first_failing_line"], "proof_test.go:6: fixture rejected the planted fault")
        self.assertEqual(receipt["faults"][0]["expect_line"], "expected assertion on the second line")
        summary = (self.root / "out" / "example.md").read_text()
        self.assertIn("      expected assertion on the second line\n", summary)

    def test_go_control_can_start_with_an_empty_diagnostic_location(self):
        self.selected_proof()
        log = (GO_HEAD + "\x0f    proof_test.go:6: \n        \tError: unrelated explanation\n"
               "        \tMessages:\t expected assertion on the second line\x0e\n" + GO_TAIL)
        self.output("fault", "FAILED", log, 3)
        receipt = self.verify()
        self.assertEqual(receipt["faults"][0]["first_failing_line"], "proof_test.go:6:")
        self.assertEqual(receipt["faults"][0]["expect_line"], "Messages:\t expected assertion on the second line")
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
                self.assertIsNone(expect_line(observed.cases[case][1], expect))

    def test_bun_uses_junit_and_matches_full_case_name(self):
        self.proof(test="review > completes")
        base = '<testsuite name="review"><testcase classname="src/review.test.ts" name="completes"/></testsuite>'
        fault = '<testsuite name="review"><testcase classname="src/review.test.ts" name="completes"><failure message="AssertionError: expected both"/></testcase></testsuite>'
        self.output("base", "PASSED", "", xml=base)
        self.output("fault", "FAILED", "", 3, xml=fault)
        self.verify()

    def test_bun_keeps_comma_space_inside_a_subtest_title(self):
        suite = "dispatch task start: launcher requests"
        title = "the command asks the launcher only who the agent is, and asks it for no permission"
        sibling = "reports a refused request"
        subtests = f"{title},{sibling}"
        self.map(self.row(test=suite, subtests=subtests),
                 self.row("control_case", test=suite, subtests=subtests), complete=True)
        file = "launcher.test.ts"
        xml = (f'<testsuites><testsuite name="{file}" file="{file}">'
               f'<testsuite name="{suite}" file="{file}">'
               f'<testcase name="{title}" file="{file}"/>'
               f'<testcase name="{sibling}" file="{file}"/>'
               '</testsuite></testsuite></testsuites>')
        self.output("base", "PASSED", "", xml=xml)
        receipt = self.verify()
        self.assertEqual([case["case"] for case in receipt["cases"]],
                         [f"{suite} > {title}", f"{suite} > {sibling}"] * 2)

    def test_red_bun_target_names_its_first_failed_case(self):
        self.proof(test="review > completes")
        xml = ('<testsuite name="review"><testcase name="completes"/>'
               '<testcase name="fails first"><failure message="unregistered log text"/></testcase>'
               '<testcase name="fails next"><failure/></testcase></testsuite>')
        fault = ('<testsuite name="review"><testcase name="completes">'
                 '<failure message="AssertionError: expected both"/></testcase></testsuite>')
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

    def test_bun_control_accepts_a_native_named_matcher_failure(self):
        self.proof(test="completes")
        self.expect("^named task return not counted$")
        report = ('<testsuites name="bun test"><testsuite name="review.test.ts" file="review.test.ts">'
                  '<testcase name="completes" file="review.test.ts" assertions="1">{}</testcase>'
                  '</testsuite></testsuites>')
        label = "named task return not counted"
        diff = "&#10;&#10;-   &quot;own&quot;,&#10;&#10;- Expected  - 1&#10;+ Received  + 0&#10;"
        failure = f'<failure type="Error" message="{label}{diff}">Error: {label}{diff}</failure>'
        self.output("base", "PASSED", "", xml=report.format(""))
        self.output("fault", "FAILED", "", 3, xml=report.format(failure))
        self.assertEqual(self.verify()["faults"][0]["first_failing_line"], label)
        ordinary_error = f'<failure type="Error" message="{label}">Error: {label}</failure>'
        for unproved in (report.format(ordinary_error), report.format(failure).replace('assertions="1"', 'assertions="0"')):
            observed = self.observe(xml=unproved, go=False)
            self.assertEqual(expected_cases(observed, ["completes"], control=True), "CONTROL_NO_OWN_FAILURE")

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
                self.assertEqual(receipt["faults"][0]["first_failing_line"], f"AssertionError: {header}")
                self.assertEqual(receipt["faults"][0]["expect_line"], expected)
                for suffix in ("json", "md"):
                    published = (self.root / "out" / f"example.{suffix}").read_text()
                    self.assertNotIn("only one reviewer", published)
                    self.assertNotIn("at review.test.ts", published)

    def test_bun_control_keeps_the_first_failure_of_the_exact_case(self):
        self.proof(test="review > completes")
        self.expect("both reviewers")
        self.output("base", "PASSED", "", xml='<testsuite name="review"><testcase name="completes"/></testsuite>')
        wrong = "<failure>AssertionError: wrong assertion\n\nDetails: something else</failure>"
        matching = "<failure>AssertionError: fixture assertion\n\nExpected: both reviewers</failure>"
        for subsequent, sibling in ((matching, ""), ("", matching)):
            with self.subTest(subsequent=bool(subsequent)):
                xml = (f'<testsuite name="review"><testcase name="completes">{wrong}{subsequent}</testcase>'
                       f'<testcase name="completes later">{sibling}</testcase></testsuite>')
                self.output("fault", "FAILED", "", 3, xml=xml)
                receipt = self.verify("CONTROL_WRONG_FAILURE")
                self.assertEqual(receipt["faults"][0]["first_failing_line"], "AssertionError: wrong assertion")
                self.assertIsNone(receipt["faults"][0]["expect_line"])

    def test_bun_control_crash_in_an_assertion_body_does_not_qualify(self):
        self.proof(test="review > completes")
        self.expect("both reviewers")
        self.output("base", "PASSED", "", xml='<testsuite name="review"><testcase name="completes"/></testsuite>')
        xml = ('<testsuite name="review"><testcase name="completes">'
               '<failure>AssertionError: fixture assertion\n\nExpected: both reviewers\nsignal: killed</failure>'
               '</testcase></testsuite>')
        self.output("fault", "FAILED", "", 3, xml=xml)
        self.verify("CONTROL_CRASH")


def sharded_cases(test_class):
    cases = list(unittest.defaultTestLoader.loadTestsFromTestCase(test_class))
    index = int(os.environ.get("TEST_SHARD_INDEX", 0))
    count = int(os.environ.get("TEST_TOTAL_SHARDS", 1))
    if not 0 <= index < count:
        raise ValueError(f"Invalid shard {index + 1}/{count}")
    selected = cases[index::count]
    if not selected:
        raise ValueError(f"No {test_class.__name__} cases for shard {index + 1}/{count}")
    if shard_file := os.environ.get("TEST_SHARD_STATUS_FILE"):
        Path(shard_file).touch()
    return unittest.TestSuite(selected)


def driver_tests():
    return sharded_cases(DriverTest)


def parser_tests():
    return sharded_cases(ParserTest)

    def test_main_pack_runs_treatments_once_and_requires_all_controls(self):
        self.proof()
        self.map(self.row(), check="unfinished")
        self.map(self.row(runner="none"), check="unavailable")
        out = self.root / "out"
        run = self.invoke("pack", "--checks", "example,unfinished,unavailable", "--part", "1", "--parts", "1",
                          "--out", str(out))
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        receipt = json.loads((out / "pack-1.json").read_text())
        self.assertEqual(len(receipt["commands"]), 2)
        self.assertEqual(receipt["checks"]["example"]["outcome"], "passed")
        self.assertEqual(receipt["checks"]["unfinished"]["outcome"], "absent")
        self.assertEqual(receipt["checks"]["unavailable"]["reason"], "NOT_RUNNABLE_HERE")
        self.assertEqual([row["end"] for row in receipt["checks"]["example"]["cases"]], ["pass", "fail"])

    def test_main_pack_keeps_target_failure_even_when_its_named_case_passes(self):
        self.proof()
        self.output("base", "FAILED", PASS + "TestMain: SQL change was rejected\n", 3)
        out = self.root / "out"
        run = self.invoke("pack", "--checks", "example", "--part", "1", "--parts", "1", "--out", str(out))
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        receipt = json.loads((out / "pack-1.json").read_text())
        self.assertEqual(receipt["checks"]["example"]["outcome"], "failed")
        self.assertEqual(receipt["checks"]["example"]["first_failing_line"], "TestMain: SQL change was rejected")


if __name__ == "__main__":
    unittest.main()
