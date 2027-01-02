import csv
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


RUNNER = Path(__file__).with_name("check_proofs.py")
HEADER = "check_sha256 runner target test subtests role fault_id patch".split()
DIGEST = "a" * 64
PASS = "=== RUN   TestProof\n--- PASS: TestProof (0.00s)\nPASS\n"
FAIL = "\x16=== RUN   TestProof\n\x0f    graph_test.go:23: expected both reviewers\x0e\n\x16--- FAIL: TestProof (0.00s)\n\x16FAIL\n"
AFTER_CHECK = ("wrapper.sh: the inner passed, and its check packages/envoy/scripts/database_skips_check failed (status 1) "
               "over /sandbox/bazel-out/k8-fastbuild/testlogs/graph/graph_test/test.outputs/inner.log\n")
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


class RunnerTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.repo = self.root / "repo"
        self.repo.mkdir()
        self.maps = self.root / "maps"
        self.maps.mkdir()
        self.env = os.environ | {
            "PATH": f"{self.root}:{os.environ['PATH']}",
            "GIT_AUTHOR_NAME": "Fixture", "GIT_AUTHOR_EMAIL": "fixture@example.org",
            "GIT_COMMITTER_NAME": "Fixture", "GIT_COMMITTER_EMAIL": "fixture@example.org",
            "GITHUB_REPOSITORY": "fixture/repo", "GITHUB_RUN_ID": "123",
            "GITHUB_JOB": "proof", "GITHUB_RUN_ATTEMPT": "2",
        }
        self.git("init", "-q")
        (self.repo / "graph").write_text("original\n")
        (self.repo / "change.patch").write_text(PATCH)
        self.git("add", "graph", "change.patch")
        self.git("commit", "-qm", "fixture")
        self.head = self.git("rev-parse", "HEAD")
        executable = self.root / "bazel"
        executable.write_text(FAKE_BAZEL)
        executable.chmod(0o755)
        self.output("base", "PASSED", PASS)
        self.output("fault", "FAILED", FAIL, 3)

    def git(self, *args):
        return subprocess.check_output(["git", *args], cwd=self.repo, env=self.env, text=True).strip()

    def output(self, kind, status, log, code=0, xml="<testsuite/>", planted=None):
        (self.root / kind).write_text(json.dumps([status, log, xml, code, planted or {}]))

    def row(self, role="treatment", *, runner="bazel", test="TestProof", subtests="", patch="change.patch"):
        return [DIGEST, runner, "//graph:graph_test", test, subtests, role,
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

    def test_a_wrapper_line_in_the_log_never_passes_a_red_target(self):
        named = "=== RUN   TestProof\n--- PASS: TestProof (0.00s)\n"
        planted = {
            "after-check failed": (named + "PASS\ndatabase-skips-check: usage\n" + AFTER_CHECK, {}, "TARGET_RED"),
            "line written by the test": (named + "PASS\nTestMain: failed after a passed case\n" + AFTER_CHECK, {}, "TARGET_RED"),
            "no case": ("testing: warning: no tests to run\nPASS\n" + AFTER_CHECK, {}, "ABSENT"),
            "failing inner": (named + "=== RUN   TestOther\n--- FAIL: TestOther (0.00s)\nFAIL\n" + AFTER_CHECK, {}, "TARGET_RED"),
            "crash": (named + "PASS\npanic: close of closed channel\n" + AFTER_CHECK, {}, "TARGET_RED"),
            "incomplete": (named + "PASS\n" + AFTER_CHECK, {"finished": 1}, "TREATMENT_RED"),
        }
        self.proof()
        for name, (log, fields, reason) in planted.items():
            with self.subTest(name):
                self.output("base", "FAILED", log, 3, planted=fields)
                self.verify(reason, "absent" if reason == "ABSENT" else "failed")

    def test_unmapped(self):
        self.verify("UNMAPPED", "absent")

    def test_absent_ignores_prefix_matches_and_a_pass_without_run(self):
        self.proof()
        self.output("base", "PASSED", PASS.replace("TestProof", "TestProofOther") + "--- PASS: TestProof (0.00s)\n")
        self.verify("ABSENT", "absent")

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

    def test_control_crash_after_assertion_does_not_qualify(self):
        self.proof()
        for crash in ("panic: unexpected crash\n", "fatal error: unexpected fault\n",
                      "signal: killed\n", "panic: test timed out after 1s\n"):
            with self.subTest(crash):
                self.output("fault", "FAILED", FAIL + crash, 3)
                self.verify("CONTROL_CRASH")

    def test_control_without_package_end_is_a_crash(self):
        self.proof()
        self.output("fault", "FAILED", FAIL.removesuffix("\x16FAIL\n"), 3)
        self.verify("CONTROL_CRASH")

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
        self.verify("ABSENT", "absent")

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

    def test_control_cannot_borrow_another_subtests_assertion(self):
        self.selected_proof()
        log = (GO_HEAD + GO_SIBLING).replace(
            "\x0f    proof_test.go:11: selected subtest failed for another reason\x0e\n", "")
        self.output("fault", "FAILED", log, 3)
        receipt = self.verify("CONTROL_NO_OWN_FAILURE")
        self.assertNotIn("TestProof/sibling", receipt["detail"])
        self.assertIsNone(receipt["faults"][0]["first_failing_line"])

    def expect(self, pattern):
        (self.repo / "change.patch").write_text(PATCH.replace(PATCH.splitlines()[1], f"Expect: {pattern}"))
        self.git("commit", "-qam", "expect")
        self.head = self.git("rev-parse", "HEAD")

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

    def test_control_refuses_text_outside_a_whole_message_of_the_case(self):
        self.selected_proof()
        reasons = dict.fromkeys(("log", "stdout", "escapedlog", "unclosed", "stdout-in-message"),
                                "CONTROL_NO_OWN_FAILURE")
        reasons["sibling"] = "CONTROL_WRONG_FAILURE"
        for fixture, reason in reasons.items():
            with self.subTest(fixture):
                self.output("fault", "FAILED", GO_MESSAGES[fixture], 3)
                receipt = self.verify(reason)
                self.assertIsNone(receipt["faults"][0]["expect_line"])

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
        self.proof(test="review > completes")
        xml = '<testsuite name="review"><testcase classname="src/review.test.ts" name="completes">{}</testcase></testsuite>'
        self.output("base", "PASSED", "", xml=xml.format(""))
        for finding in ('<failure message="signal: killed"/>', '<error message="runtime stopped"/>'):
            with self.subTest(finding):
                self.output("fault", "FAILED", "", 3, xml=xml.format(finding))
                self.verify("CONTROL_CRASH")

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
            self.output("fault", "FAILED", "", 3, xml=unproved)
            self.verify("CONTROL_NO_OWN_FAILURE")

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
                         [{"check": "example", "probe": ""}, {"check": "", "probe": "unfinished", "part": 1, "parts": 1}])
        self.assertIn("no-runner", main.stderr)
        excluded = self.invoke("plan", "--event", "pull_request", "--branch", "infra-3570/unlisted")
        self.assertEqual(json.loads(excluded.stdout)["include"], [])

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

    def test_packed_job_does_not_count_a_cached_result(self):
        self.map(self.row(subtests="-"), check="example")
        self.output("base", "PASSED", PASS, planted={"result": {"executionInfo": {"cachedRemotely": True}}})
        out = self.root / "out"
        run = self.invoke("probe", "--checks", "example", "--part", "1", "--parts", "1", "--out", str(out))
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        receipt = json.loads((out / "unfinished-1.json").read_text())
        self.assertEqual((receipt["outcome"], receipt["counts"]["cached"], receipt["counts"]["pass"]), ("absent", 1, 0))
        self.assertEqual([target["reason"] for target in receipt["red_targets"]], ["CACHED_RESULT"])


if __name__ == "__main__":
    unittest.main()
