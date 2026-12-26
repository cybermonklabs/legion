"""Controls for the evidence readers."""

import unittest
from pathlib import Path
from tempfile import TemporaryDirectory

from inventory import evidence

ROOT = Path(__file__).resolve().parents[2]
DATABASE_SKIPS = ROOT / "packages/envoy/scripts/database-skips.sh"

GO_REPORT = """<?xml version="1.0"?>
<testsuites>
  <testsuite name="pkg">
    <testcase name="TestA"/>
    <testcase name="TestB"><failure/></testcase>
    <testcase name="TestC"><skipped/></testcase>
    <testcase name="TestA/sub one"/>
  </testsuite>
</testsuites>
"""

BUN_REPORT = """<?xml version="1.0"?>
<testsuites name="bun test" tests="3">
  <testsuite name="x.test.ts">
    <testcase name="adds" file="x.test.ts" line="4" time="0.1"/>
    <testsuite name="a group">
      <testcase name="nested" file="x.test.ts" line="7" time="0.2"/>
    </testsuite>
    <testcase name="(unnamed)" file="" time="0"><skipped/></testcase>
  </testsuite>
</testsuites>
"""


class ListTests(unittest.TestCase):
    def test_reads_each_name(self):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "list.txt"
            path.write_text("TestA\nTestB\n\n")
            self.assertEqual(evidence.read_list(path), ["TestA", "TestB"])

    def test_empty_list_is_unknown(self):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "list.txt"
            path.write_text("\n  \n")
            with self.assertRaises(evidence.Incomplete):
                evidence.read_list(path)


class ReportPathTests(unittest.TestCase):
    def test_finds_the_report_in_the_bazel_testlogs_tree(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            (root / "p/n").mkdir(parents=True)
            (root / "p/n/test.xml").write_text(GO_REPORT)
            self.assertEqual(evidence.report_paths(root, "//p:n"), [root / "p/n/test.xml"])

    def test_finds_every_shard_report_of_a_bazel_sharded_target(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            for shard in ("shard_1_of_2", "shard_2_of_2"):
                (root / "p/n" / shard).mkdir(parents=True)
                (root / "p/n" / shard / "test.xml").write_text(GO_REPORT)
            self.assertEqual(evidence.report_paths(root, "//p:n"), [
                root / "p/n/shard_1_of_2/test.xml",
                root / "p/n/shard_2_of_2/test.xml",
            ])

    def test_finds_the_flat_mangled_report(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            (root / f"{evidence.mangle('//p:n')}.txt").write_text(GO_REPORT)
            self.assertEqual(evidence.report_paths(root, "//p:n"), [root / "__p_n.txt"])

    def test_no_report_is_no_path(self):
        with TemporaryDirectory() as temp:
            self.assertEqual(evidence.report_paths(Path(temp), "//p:n"), [])


class GoReportTests(unittest.TestCase):
    def test_reads_pass_fail_skip_and_subtests(self):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "report.xml"
            path.write_text(GO_REPORT)
            self.assertEqual(evidence.read_go_report(path), [
                ("TestA", "pass"),
                ("TestB", "fail"),
                ("TestC", "skip"),
                ("TestA/sub one", "pass"),
            ])

    def test_empty_report_is_unknown(self):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "report.xml"
            path.write_text('<?xml version="1.0"?><testsuites></testsuites>')
            with self.assertRaises(evidence.Incomplete):
                evidence.read_go_report(path)


class BunReportTests(unittest.TestCase):
    def test_builds_identity_and_drops_the_unnamed_hook(self):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "bun.xml"
            path.write_text(BUN_REPORT)
            self.assertEqual(evidence.read_bun_report(path, "packages/contracts"), [
                ('["packages/contracts/x.test.ts","adds"]', "pass"),
                ('["packages/contracts/x.test.ts","a group","nested"]', "pass"),
            ])

    def test_root_directory_leaves_the_file_path(self):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "bun.xml"
            path.write_text(BUN_REPORT)
            self.assertEqual(evidence.read_bun_report(path, "")[0][0], '["x.test.ts","adds"]')


class EnvTokenTests(unittest.TestCase):
    def test_keeps_variables_and_drops_prose_words(self):
        prose = "is a service level only the timing lane reads (benchtime.Timing, DISPATCH_BENCH_TIMING), which CI leaves unset"
        self.assertEqual(evidence.env_tokens(prose), ["DISPATCH_BENCH_TIMING"])

    def test_drops_the_value_after_equals(self):
        self.assertEqual(evidence.env_tokens("run only with DISPATCH_APPEND_COST=1"), ["DISPATCH_APPEND_COST"])


class DeclaredSkipTests(unittest.TestCase):
    def test_reads_the_real_database_skips(self):
        rows = {(row["test"], row["import_path"]): row for row in evidence.read_declared_skips(DATABASE_SKIPS)}
        timing = rows[("TestPrioritiesReadTimeOnTheClock", "github.com/sjawhar/envoy/internal/dispatch/api")]
        self.assertEqual(timing["configuration"], ["DISPATCH_BENCH_TIMING"])
        self.assertEqual(timing["line"], 12)
        counted = rows[("TestCountedWorkOfOneWalkOfTheList", "github.com/sjawhar/envoy/internal/dispatch/api")]
        self.assertEqual(counted["configuration"], ["DISPATCH_COUNTED_WALK"])

    def test_missing_assignment_is_unknown(self):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "skips.sh"
            path.write_text("#!/usr/bin/env bash\necho nothing\n")
            with self.assertRaises(evidence.Incomplete):
                evidence.read_declared_skips(path)


if __name__ == "__main__":
    unittest.main()
