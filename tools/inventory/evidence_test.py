"""Controls for the evidence readers."""

import json
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory

from inventory import compare, evidence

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


ONE_CASE = '<?xml version="1.0"?><testsuites><testsuite name="p"><testcase name="TestA"/></testsuite></testsuites>'

BUN_TARGET_REPORT = """<?xml version="1.0"?>
<testsuites name="bun test" tests="1">
  <testsuite name="x.test.ts">
    <testcase name="adds" file="x.test.ts" line="4" time="0.1"/>
  </testsuite>
</testsuites>
"""


def started(uuid="inv-1"):
    return {"id": {"started": {}}, "started": {"uuid": uuid}}


def metadata(commit):
    return {"id": {"buildMetadata": {}}, "buildMetadata": {"metadata": {"COMMIT_SHA": commit}}}


def result(label, *, locally=False, remotely=False, status="PASSED", shard=1, attempt=1,
           uri="file:///dev/null"):
    return {
        "id": {"testResult": {"label": label, "run": "1", "shard": str(shard),
                              "attempt": str(attempt)}},
        "testResult": {"status": status, "cachedLocally": locally,
                       "executionInfo": {"cachedRemotely": remotely},
                       "testActionOutput": [{"name": "test.xml", "uri": uri}]},
    }


def summary(label, status="PASSED"):
    return {"id": {"testSummary": {"label": label}}, "testSummary": {"overallStatus": status}}


def events(path, *given):
    path.write_text("".join(json.dumps(event) + "\n" for event in given))
    return path


def staged(root, label, text, where="test.xml"):
    package, name = label[2:].split(":")
    directory = (root / package / name / where).parent
    directory.mkdir(parents=True, exist_ok=True)
    (root / package / name / where).write_text(text)
    return f"file:///execroot/bazel-out/k8-fastbuild/testlogs/{package}/{name}/{where}"


def one_target_inventory(label, name):
    return {"schema": "legion.inventory.v1", "commit": "c0ffee", "status": "complete",
            "unknown": [], "targets": [
                {"label": label, "runner": "go", "status": "complete", "unknown": [],
                 "tests": [{"name": name, "kind": "top", "evidence": ["run"]}]}]}


CONFIGURATION = "bazel test --config=ci --nocache_test_results"


class BuildEventTests(unittest.TestCase):
    def test_reads_the_invocation_the_commit_and_each_cache_hit(self):
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(), metadata("c0ffee"),
                          result("//p:one"), result("@@//p:two", remotely=True),
                          summary("//p:one"))
            read = evidence.read_bep(path)
        self.assertEqual(read["invocation"], "inv-1")
        self.assertEqual(read["commit"], "c0ffee")
        self.assertEqual(read["summaries"], {"//p:one": "PASSED"})
        self.assertEqual([(row["label"], row["cached"]) for row in read["results"]],
                         [("//p:one", False), ("//p:two", True)])


class OptionTests(unittest.TestCase):
    """A run's own events record the options Bazel parsed, so what left tests out by name is
    read from the run rather than taken from what its caller says about it."""

    def options(self, *words):
        return {"id": {"optionsParsed": {}}, "optionsParsed": {"cmdLine": list(words)}}

    def test_reads_the_options_of_the_run(self):
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(),
                          self.options("--test_arg=-test.skip=^TestA$", "--cache_test_results=0",
                                       "--remote_header=secret", "--test_filter=TestB"),
                          result("//p:one"), summary("//p:one"))
            read = evidence.read_bep(path)
        self.assertEqual(read["options"], ["--test_arg=-test.skip=^TestA$",
                                           "--cache_test_results=0", "--test_filter=TestB"])

    def test_a_run_whose_events_record_no_option_has_none(self):
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(), result("//p:one"),
                          summary("//p:one"))
            self.assertIsNone(evidence.read_bep(path)["options"])


class ObserveTests(unittest.TestCase):
    def scene(self, temp, *given, invocation="inv-1"):
        """The tree as the gatherer leaves it: the reports, and the run that wrote them."""
        root = Path(temp)
        testlogs = root / "testlogs"
        testlogs.mkdir()
        if invocation is not None:
            (testlogs / evidence.INVOCATION).write_text(invocation + "\n")
        return events(root / "bep.json", started(), *given), testlogs

    def observe(self, path, testlogs, **named):
        """The run as the collector observes it: its commit, its configuration and its role."""
        named.setdefault("commit", "c0ffee")
        named.setdefault("configuration", CONFIGURATION)
        named.setdefault("role", "under-test")
        return evidence.observe(path, testlogs, **named)

    def separate_reference(self, document):
        """The same observations read as a second, separate reference run."""
        held = json.loads(json.dumps(document))
        held["run"] = f"{document['run']}-reference"
        held["role"] = "reference"
        return held

    def test_a_cache_hit_reaches_the_comparison_as_a_cached_result(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp, result("//p:t", locally=True), summary("//p:t"))
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = events(path, started(), result("//p:t", locally=True, uri=uri),
                          summary("//p:t"))
            document = self.observe(path, testlogs)
        target, = document["targets"]
        self.assertTrue(target["cached"])
        self.assertEqual(document["unknown"], [])
        inventory = one_target_inventory("//p:t", "TestA")
        reference = self.separate_reference(document)
        reference["targets"][0]["cached"] = False
        verdict = compare.compare(inventory, [document], require_uncached=True,
                                  references=[reference])
        self.assertEqual(verdict["verdict"], "incomplete")
        self.assertIn("cached-result", {finding["kind"] for finding in verdict["findings"]})
        allowed = compare.compare(inventory, [document], require_uncached=False,
                                  references=[reference])
        self.assertEqual(allowed["verdict"], "pass")

    def test_a_fresh_run_reaches_the_comparison_as_a_pass(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = events(path, started(), result("//p:t", uri=uri), summary("//p:t"))
            document = self.observe(path, testlogs)
        self.assertFalse(document["targets"][0]["cached"])
        verdict = compare.compare(one_target_inventory("//p:t", "TestA"), [document],
                                  require_uncached=True,
                                  references=[self.separate_reference(document)])
        self.assertEqual(verdict["verdict"], "pass")

    def test_each_result_names_the_test_action_that_reported_it(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE, where="shard_2_of_4/test.xml")
            path = events(path, started(), result("//p:t", shard=2, attempt=3, uri=uri),
                          summary("//p:t"))
            document = self.observe(path, testlogs)
        self.assertEqual(document["unknown"], [])
        row, = document["targets"][0]["tests"]
        self.assertEqual(row["attempt"], {"run": 1, "shard": 2, "attempt": 3})

    def test_a_report_no_test_action_claims_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            staged(testlogs, "//p:t", ONE_CASE)
            path = events(path, started(),
                          result("//p:t", uri="file:///elsewhere/other/test.xml"),
                          summary("//p:t"))
            document = self.observe(path, testlogs)
        self.assertEqual(document["targets"][0]["tests"], [])
        self.assertTrue(any("no result of this run" in line for line in document["unknown"]))

    def test_a_retry_reads_the_report_of_each_attempt(self):
        """Bazel leaves the last attempt as test.xml and the earlier ones under test_attempts,
        and a comparison that judges the last of a shard needs every attempt before it read."""
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            last = staged(testlogs, "//p:t", ONE_CASE)
            first = staged(testlogs, "//p:t", ONE_CASE, where="test_attempts/attempt_1.xml")
            path = events(path, started(), result("//p:t", attempt=1, uri=first),
                          result("//p:t", attempt=2, uri=last), summary("//p:t"))
            document = self.observe(path, testlogs)
        self.assertEqual(document["unknown"], [])
        self.assertEqual([row["attempt"]["attempt"] for row in document["targets"][0]["tests"]],
                         [2, 1])

    def test_a_test_action_whose_report_this_tree_does_not_hold_is_unknown(self):
        """A run's events name an attempt whose report was never gathered: what that attempt ran
        is unread, and an observation that said nothing would read as a clean one."""
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            last = staged(testlogs, "//p:t", ONE_CASE)
            path = events(path, started(),
                          result("//p:t", attempt=1,
                                 uri="file:///x/testlogs/p/t/test_attempts/attempt_1.xml"),
                          result("//p:t", attempt=2, uri=last), summary("//p:t"))
            document = self.observe(path, testlogs)
        self.assertEqual([row["attempt"]["attempt"] for row in document["targets"][0]["tests"]], [2])
        line, = document["unknown"]
        self.assertIn("run 1 shard 1 attempt 1", line)
        self.assertIn("attempt_1.xml", line)

    def test_a_tree_that_names_another_run_is_unknown(self):
        """A report is matched by the path the run wrote it to, so another run's tree, laid out
        the same way, matches as well. The run the gatherer recorded ties the two together."""
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp, invocation="another-run")
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = events(path, started(), result("//p:t", uri=uri), summary("//p:t"))
            document = self.observe(path, testlogs)
        line, = [line for line in document["unknown"] if "test-logs tree" in line]
        self.assertIn("another-run", line)
        self.assertIn("inv-1", line)

    def test_a_tree_that_names_no_run_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp, invocation=None)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = events(path, started(), result("//p:t", uri=uri), summary("//p:t"))
            document = self.observe(path, testlogs)
        self.assertTrue(any("names no run" in line for line in document["unknown"]))

    def test_the_run_names_its_commit_its_configuration_and_its_role(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = events(path, started(), result("//p:t", uri=uri), summary("//p:t"))
            document = self.observe(path, testlogs, commit="abc123", role="reference")
        self.assertEqual(document["commit"], "abc123")
        self.assertEqual(document["configuration"], CONFIGURATION)
        self.assertEqual(document["role"], "reference")
        self.assertEqual(document["unknown"], [])

    def test_a_run_that_names_no_role_or_configuration_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = events(path, started(), result("//p:t", uri=uri), summary("//p:t"))
            document = evidence.observe(path, testlogs, commit="abc123")
        self.assertTrue(any("role" in line for line in document["unknown"]))
        self.assertTrue(any("configuration" in line for line in document["unknown"]))

    def test_a_commit_the_events_contradict_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = events(path, started(), metadata("eventcommit"), result("//p:t", uri=uri),
                          summary("//p:t"))
            document = self.observe(path, testlogs, commit="askedcommit")
        self.assertTrue(any("eventcommit" in line and "askedcommit" in line
                            for line in document["unknown"]))

    def test_a_run_that_names_no_commit_at_all_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = events(path, started(), result("//p:t", uri=uri), summary("//p:t"))
            document = self.observe(path, testlogs, commit=None)
        self.assertIsNone(document["commit"])
        self.assertTrue(any("name a commit" in line for line in document["unknown"]))

    def test_a_build_event_file_naming_no_test_action_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            document = self.observe(path, testlogs)
        self.assertEqual(document["targets"], [])
        self.assertTrue(any("names no test action" in line for line in document["unknown"]))

    def test_a_target_whose_report_is_absent_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp, result("//p:t"), summary("//p:t"))
            document = self.observe(path, testlogs)
        self.assertEqual(document["targets"][0]["tests"], [])
        self.assertTrue(any("//p:t" in line and "no report" in line
                            for line in document["unknown"]))

    def test_a_bun_report_is_read_in_the_targets_own_directory(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//c:bun_test", BUN_TARGET_REPORT)
            path = events(path, started(), result("//c:bun_test", uri=uri),
                          summary("//c:bun_test"))
            document = self.observe(path, testlogs,
                                    bun_directories={"//c:bun_test": "packages/contracts"})
        self.assertEqual(document["unknown"], [])
        self.assertEqual([row["name"] for row in document["targets"][0]["tests"]],
                         ['["packages/contracts/x.test.ts","adds"]'])

    def test_a_bun_report_whose_directory_is_unknown_names_the_target(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//c:bun_test", BUN_TARGET_REPORT)
            path = events(path, started(), result("//c:bun_test", uri=uri),
                          summary("//c:bun_test"))
            document = self.observe(path, testlogs, bun_directories={})
        self.assertEqual(document["targets"][0]["tests"], [])
        self.assertTrue(any("//c:bun_test" in line and "directory" in line
                            for line in document["unknown"]))


if __name__ == "__main__":
    unittest.main()
