#!/usr/bin/env python3
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SCRIPT = Path(os.environ.get("SUMMARIZE_SH", Path(__file__).with_name("summarize.sh"))).resolve()
HEAD = "a" * 40
TEST = "TestTheCountCapCountsOnlyRowsItsReaderMayRead"
PACKAGE = "packages/envoy/internal/dispatch/api"
PADDING = ("ordinary log output " + "x" * 1000 + "\n") * 4096
CLONE = (
    "    fixture_test.go:42: storetest: "
    "dispatch_test_run_0123456789abcdef_0123456789abcdef cloned from "
    "dispatch_template_run_0123456789abcdef_fedcba9876543210 in 69ms\n"
)
SHARED_CLONE = CLONE.replace(
    "dispatch_template_run_0123456789abcdef_fedcba9876543210",
    "dispatch_shared_v1_0123456789abcdef_0123456789ab",
)
EMPTY = (
    "database_skips=UNKNOWN\n"
    f"database-skips.sh: the report /tmp/offline holds no test of github.com/sjawhar/envoy/internal/dispatch/api that passed or failed, so no skip was counted\n"
    "wrapper.sh: the inner passed, and its check packages/envoy/scripts/database_skips_check failed (status 1) over /tmp/offline/inner.log\n"
)


class SummaryTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="a49-summary-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.out = self.root / "out"
        self.names = self.root / "names.tsv"
        self.names.write_text(f"{TEST}\toffline fixture\n")
        self.write("targets.txt", f"//{PACKAGE}:api_test\n//{PACKAGE}:api_test_shard_2\n")
        self.write("deal/api_test_shards_test/test.log", f"shard-partition-check: deal 1 {TEST}\n")
        self.write("steps.tsv", "deal\texit 0\npositive\texit 0\n")
        self.write("command.txt", "offline collector fixture\n")
        self.write("positive/api_test/test.outputs/shard-tests.txt", TEST + "\n")
        self.write("positive/api_test/test.log", self.passing() + PADDING)
        self.write("positive/api_test_shard_2/test.outputs/shard-tests.txt", "TestUnselected\n")
        self.write("positive/api_test_shard_2/test.log", EMPTY + PADDING)
        self.statuses()

    def write(self, relative, text):
        path = self.out / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        return path

    def passing(self):
        return f"\x16=== RUN   {TEST}\r\n{CLONE}\x16--- PASS: {TEST} (0.01s)\r\nPASS\n"

    def statuses(self, first="PASSED", second="FAILED"):
        self.write("positive.log", f"//{PACKAGE}:api_test {first} in 0.1s\n//{PACKAGE}:api_test_shard_2 {second} in 0.1s\n")

    def summarize(self, controls=None, env=None):
        command = ["bash", str(SCRIPT), str(self.out), HEAD, str(self.names)]
        if controls is not None:
            command.append(str(controls))
        result = subprocess.run(command, text=True, capture_output=True, env=env, timeout=20)
        summary = (self.out / "summary.md").read_text()
        return result, summary

    def control(self, body):
        controls = self.root / "controls.tsv"
        controls.write_text(f"fixture.patch\toffline control\tthe prescribed assertion\t{TEST}\t_test[.]go:[0-9]+: expected witness$\n")
        (self.root / "fixture.patch").write_text("diff --git a/fixture b/fixture\n")
        self.write("control-fixture/api_test/test.log", body)
        self.write("control-fixture.log", f"//{PACKAGE}:api_test FAILED in 0.1s\n")
        return controls

    def test_full_pipeline_drain_failure_rejects_an_existing_own_pass(self):
        binary = self.root / "bin"
        binary.mkdir()
        consumer = binary / "awk"
        consumer.write_text(
            "#!/usr/bin/env bash\n"
            "if [[ ${1:-} == -v && ${2:-} == n=0 ]]; then\n"
            f"  {shutil.which('awk')} \"$@\"\n"
            "  printf 'offline drain failure\\n' >&2\n"
            "  exit 23\n"
            "fi\n"
            f"exec {shutil.which('awk')} \"$@\"\n"
        )
        consumer.chmod(0o700)
        env = dict(os.environ, PATH=str(binary) + os.pathsep + os.environ["PATH"])
        result, summary = self.summarize(env=env)
        self.assertEqual(result.returncode, 1, result.stderr + summary)
        self.assertIn("offline drain failure", result.stderr)
        self.assertIn("Verdict: FAIL:", summary)

    def test_long_logs_keep_the_own_pass_and_empty_shard_reason(self):
        result, summary = self.summarize()
        self.assertEqual(result.returncode, 0, result.stderr + summary)
        self.assertIn(f"| api_test | PASSED | `--- PASS: {TEST} (0.01s)` | yes |", summary)
        self.assertIn("holds no test of github.com/sjawhar/envoy/internal/dispatch/api that passed or failed", summary)
        self.assertNotIn("see its log", summary)

    def test_own_pass_status_census_and_deal_must_agree(self):
        cases = (
            ("missing pass", self.passing().replace(f"--- PASS: {TEST} ", "--- PASS: TestOther "), "PASSED", TEST + "\n", 1),
            ("failed target", self.passing(), "FAILED", TEST + "\n", 1),
            ("missing census entry", self.passing(), "PASSED", "TestOther\n", 1),
            ("wrong dealt shard", self.passing(), "PASSED", TEST + "\n", 2),
            ("genuine test failure", f"=== RUN   {TEST}\n\x0f    fixture_test.go:42: wrong answer\x0e\n--- FAIL: {TEST} (0.01s)\nFAIL\n", "FAILED", TEST + "\n", 1),
        )
        for label, log, status, census, dealt in cases:
            with self.subTest(label=label):
                self.write("positive/api_test/test.log", log + PADDING)
                self.write("positive/api_test/test.outputs/shard-tests.txt", census)
                self.write("deal/api_test_shards_test/test.log", f"shard-partition-check: deal {dealt} {TEST}\n")
                self.statuses(first=status)
                result, summary = self.summarize()
                self.assertEqual(result.returncode, 1, result.stderr + summary)
                self.assertIn("Verdict: FAIL:", summary)

    def test_another_target_cannot_supply_a_second_own_pass(self):
        self.write("positive/api_test_shard_2/test.log", self.passing() + PADDING)
        self.statuses(second="PASSED")
        result, summary = self.summarize()
        self.assertEqual(result.returncode, 1, result.stderr + summary)
        self.assertIn("Its --- PASS line is in 2 targets.", summary)

    def test_target_failures_precede_ordinary_source_diagnostics(self):
        failures = (
            f"//{PACKAGE}:api_test: [\"{TEST}\"] took 77.411415406 s; cap 60 s (default)",
            "panic: test timed out after 1m0s",
            "database_skips=1",
            "wrapper.sh: the inner failed (status 7)",
            f"--- SKIP: {TEST}/child (0.00s)",
            "ERROR: target failed to build",
        )
        ordinary = "    fixture_test.go:10: ordinary successful diagnostic\n" * 8
        for failure in failures:
            with self.subTest(failure=failure):
                self.write("positive/api_test/test.log", f"{CLONE * 6}{SHARED_CLONE}{ordinary}{self.passing()}{failure}\n{PADDING}")
                self.statuses(first="FAILED")
                result, summary = self.summarize()
                self.assertEqual(result.returncode, 1, result.stderr + summary)
                self.assertIn("target: " + failure, summary)
                self.assertLess(summary.index("target: " + failure), summary.index("diagnostic: fixture_test.go:10:"))
                self.assertNotIn("cloned from", summary)

    def test_framed_assertions_are_not_clone_diagnostics(self):
        for assertion in (
            "    fixture_test.go:42: barrier failed",
            "    fixture_test.go:42: shutdown failed",
            CLONE.rstrip("\n"),
            SHARED_CLONE.rstrip("\n"),
        ):
            with self.subTest(assertion=assertion):
                self.write("positive/api_test/test.log", f"{CLONE * 6}{SHARED_CLONE}=== RUN   {TEST}\n\x0f{assertion}\x0e\n--- FAIL: {TEST} (0.01s)\n{PADDING}")
                self.statuses(first="FAILED")
                result, summary = self.summarize()
                self.assertEqual(result.returncode, 1, result.stderr + summary)
                self.assertIn("Go assertion: " + assertion.strip(), summary)
                self.assertNotIn("diagnostic: fixture_test.go:42: storetest:", summary)

    def test_unrecognized_clone_like_error_is_not_hidden(self):
        failure = CLONE.rstrip("\n") + " but cleanup failed"
        self.write("positive/api_test/test.log", CLONE * 6 + failure + "\n" + self.passing())
        self.statuses(first="FAILED")
        result, summary = self.summarize()
        self.assertEqual(result.returncode, 1, result.stderr + summary)
        self.assertIn(failure.strip(), summary)

    def test_empty_census_cannot_hide_a_genuine_failure_in_a_long_log(self):
        self.write("positive/api_test_shard_2/test.log", f"--- FAIL: TestUnselected (0.01s)\n{PADDING}")
        result, summary = self.summarize()
        self.assertEqual(result.returncode, 1, result.stderr + summary)
        self.assertIn("Targets that failed otherwise:", summary)

    def test_long_control_logs_keep_the_own_failure_and_witness(self):
        controls = self.control(f"=== RUN   {TEST}\n\x0f    fixture_test.go:42: expected witness\x0e\n--- FAIL: {TEST} (0.01s)\n{PADDING}")
        result, summary = self.summarize(controls)
        self.assertEqual(result.returncode, 0, result.stderr + summary)
        self.assertIn(": FAIL; fails on the prescribed assertion: yes", summary)

    def test_control_requires_its_own_failure_and_its_own_witness(self):
        cases = (
            f"=== RUN   {TEST}\n    fixture_test.go:42: expected witness\n--- PASS: {TEST} (0.01s)\n",
            f"=== RUN   {TEST}\n--- FAIL: {TEST} (0.01s)\n=== RUN   TestOther\n    fixture_test.go:42: expected witness\n",
            f"=== RUN   {TEST}\n    fixture_test.go:42: expected witness\nwrapper.sh: the inner failed (status 7)\n",
        )
        for body in cases:
            with self.subTest(body=body):
                result, summary = self.summarize(self.control(body + PADDING))
                self.assertEqual(result.returncode, 1, result.stderr + summary)
                self.assertIn("fails on the prescribed assertion: no", summary)

    def test_empty_census_cannot_hide_a_wrapper_or_runtime_failure(self):
        for failure in (
            "wrapper.sh: the inner failed (status 7)",
            "panic: test timed out after 1m0s",
            "case cap: TestUnselected exceeded its allowance",
            "    fixture_test.go:42: barrier failed",
            "    fixture_test.go:42: shutdown failed",
        ):
            with self.subTest(failure=failure):
                self.write("positive/api_test_shard_2/test.log", EMPTY + failure + "\n" + PADDING)
                result, summary = self.summarize()
                self.assertEqual(result.returncode, 1, result.stderr + summary)
                self.assertIn("Targets that failed otherwise:", summary)
                self.assertIn(failure.strip(), summary)

    def test_empty_census_needs_its_own_no_completed_test_diagnostic(self):
        self.write("positive/api_test_shard_2/test.log", "wrapper.sh: the inner failed (status 7)\n" + PADDING)
        result, summary = self.summarize()
        self.assertEqual(result.returncode, 1, result.stderr + summary)
        self.assertIn("Targets that failed otherwise:", summary)

    def test_reader_failure_is_not_a_successful_pass_scan(self):
        binary = self.root / "bin"
        binary.mkdir()
        reader = binary / "tr"
        reader.write_text(f'#!/usr/bin/env bash\n{shutil.which("tr")} "$@"\nprintf "offline reader failure\\n" >&2\nexit 23\n')
        reader.chmod(0o700)
        env = dict(os.environ, PATH=str(binary) + os.pathsep + os.environ["PATH"])
        result, summary = self.summarize(env=env)
        self.assertEqual(result.returncode, 1, result.stderr + summary)
        self.assertIn("offline reader failure", result.stderr)
        self.assertIn("Verdict: FAIL:", summary)


if __name__ == "__main__":
    unittest.main()
