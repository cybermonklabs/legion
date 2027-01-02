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
status, log, xml, code = json.loads((fixture / kind).read_text())
bep = next(Path(a.split("=", 1)[1]) for a in sys.argv if a.startswith("--build_event_json_file="))
if status:
    (fixture / "test.log").write_text(log)
    (fixture / "test.xml").write_text(xml)
    files = [{"name": name, "uri": (fixture / name).as_uri()} for name in ["test.log", "test.xml"]]
    events = [{"id": {"testResult": {"label": "//graph:graph_test", "run": 1, "shard": 1, "attempt": 1}},
               "testResult": {"status": status, "cachedLocally": kind == "base", "testActionOutput": files}}]
else:
    print("ERROR: GoCompilePkg failed: undefined: invalid")
    events = []
events.append({"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": code}}})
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

    def output(self, kind, status, log, code=0, xml="<testsuite/>"):
        (self.root / kind).write_text(json.dumps([status, log, xml, code]))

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
        self.assertTrue(all("--test_arg=-test.run=^TestProof$" in call and "--test_arg=-test.v" in call for call in calls))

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
        self.output("fault", "FAILED", FAIL + "panic: unexpected crash\n", 3)
        self.verify("CONTROL_CRASH")

    def test_control_log_is_not_an_assertion(self):
        self.proof()
        self.output("fault", "FAILED", FAIL.replace("\x0f", "").replace("\x0e", ""), 3)
        self.verify("CONTROL_CRASH")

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

    def test_control_cannot_borrow_another_subtests_assertion(self):
        self.proof(subtests="fault")
        base = "=== RUN   TestProof\n=== RUN   TestProof/fault\n--- PASS: TestProof (0.00s)\n    --- PASS: TestProof/fault (0.00s)\n"
        other = "=== RUN   TestProof/other\n    graph_test.go:23: unrelated failure\n"
        self.output("base", "PASSED", base + "PASS\n")
        self.output("fault", "FAILED", base.replace("--- PASS", "--- FAIL") + other + "FAIL\n", 3)
        self.verify("CONTROL_CRASH")

    def test_bun_uses_junit_and_matches_full_case_name(self):
        self.proof(test="review > completes")
        base = '<testsuite name="review"><testcase classname="src/review.test.ts" name="completes"/></testsuite>'
        fault = '<testsuite name="review"><testcase classname="src/review.test.ts" name="completes"><failure message="AssertionError: expected both"/></testcase></testsuite>'
        self.output("base", "PASSED", "", xml=base)
        self.output("fault", "FAILED", "", 3, xml=fault)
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
                         [{"check": "example", "probe": ""}, {"check": "", "probe": "unfinished", "part": 1, "parts": 1}])
        self.assertIn("no-runner", main.stderr)
        excluded = self.invoke("plan", "--event", "pull_request", "--branch", "infra-3570/unlisted")
        self.assertEqual(json.loads(excluded.stdout)["include"], [])

    def test_packed_jobs_group_exact_cases_of_one_target_across_maps(self):
        self.map(self.row(subtests="-"), check="example")
        self.map(self.row(test="TestSecond", subtests="-"), check="another")
        self.output("base", "PASSED", PASS + PASS.replace("TestProof", "TestSecond"))
        out = self.root / "out"
        run = self.invoke("probe", "--checks", "example,another", "--part", "1", "--parts", "1", "--out", str(out))
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        receipt = json.loads((out / "unfinished-1.json").read_text())
        self.assertEqual(receipt["counts"], {"pass": 2, "fail": 0, "skip": 0, "absent": 0})
        self.assertEqual(len(receipt["commands"]), 1)
        self.assertIn("--test_arg=-test.run=^TestProof$|^TestSecond$", receipt["commands"][0]["argv"])


if __name__ == "__main__":
    unittest.main()
