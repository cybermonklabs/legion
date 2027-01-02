"""Controls for the evidence readers."""

import json
import os
import subprocess
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory

from inventory import compare, evidence
from inventory.testrun import bazel_report

ROOT = Path(__file__).resolve().parents[2]
DATABASE_SKIPS = ROOT / "packages/envoy/scripts/database-skips.sh"


def declared_by_bash(script):
    trap = 'if [[ -v EXPECTED_SKIPS ]]; then printf %s "$EXPECTED_SKIPS"; exit 0; fi'
    environment = {name: value for name, value in os.environ.items() if name != "EXPECTED_SKIPS"}
    return subprocess.run(["bash", "--noprofile", "--norc", "-c", f"set -T; trap '{trap}' DEBUG; . \"$0\"", script],
                          env=environment, capture_output=True, text=True, check=True).stdout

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


# Every way a test's binary can end inside it, each case cut from the report that the converter of
# rules_go 0.65.0, with this repository's patch, wrote for a real test binary that ended that way.
UNENDED_REPORT = """<testsuites>
	<testsuite errors="0" failures="0" skipped="0" tests="1" time="0.000" name=".TestExit" timestamp="2026-12-27T08:39:38.651Z">
		<testcase classname="." name="TestWhole" time="0.000"></testcase>
		<testcase classname="." name="TestExit" time="">
			<error message="No pass/skip/fail event found for test" type="">=== RUN   TestExit&#xA;</error>
		</testcase>
		<testcase classname="." name="TestGoroutine" time="">
			<error message="No pass/skip/fail event found for test" type="">=== RUN   TestGoroutine&#xA;panic: broken&#xA;&#xA;goroutine 22 [running]:&#xA;</error>
		</testcase>
		<testcase classname="." name="TestTimeout" time="3.000">
			<error message="Interrupted" type="">=== RUN   TestTimeout&#xA;&#x9;&#x9;TestTimeout (3s)&#xA;</error>
		</testcase>
		<testcase classname="." name="TestPanic" time="0.000">
			<failure message="Failed" type="">=== RUN   TestPanic&#xA;--- FAIL: TestPanic (0.00s)&#xA;panic: broken [recovered, repanicked]&#xA;&#xA;goroutine 8 [running]:&#xA;</failure>
		</testcase>
		<testcase classname="." name="TestFail" time="0.000">
			<failure message="Failed" type="">=== RUN   TestFail&#xA;    p_test.go:43: no&#xA;--- FAIL: TestFail (0.00s)&#xA;</failure>
		</testcase>
		<testcase classname="." name="TestLogsPanic" time="0.000">
			<failure message="Failed" type="">=== RUN   TestLogsPanic&#xA;    p_test.go:45: panic: a word in a log line&#xA;    p_test.go:46: no&#xA;--- FAIL: TestLogsPanic (0.00s)&#xA;</failure>
		</testcase>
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

    def test_reads_the_attempts_in_the_order_they_ran(self):
        """`attempt_10` follows `attempt_2`: the names sort the other way round, and a reader of
        the observations takes the order of the rows for the order the attempts ran. A name with
        no number in it is still read, so that a reader refuses it rather than never seeing it."""
        with TemporaryDirectory() as temp:
            root = Path(temp)
            (root / "p/n/test_attempts").mkdir(parents=True)
            (root / "p/n/test.xml").write_text(GO_REPORT)
            (root / "p/n/test_attempts/attempt_last.xml").write_text(GO_REPORT)
            for number in range(1, 11):
                (root / f"p/n/test_attempts/attempt_{number}.xml").write_text(GO_REPORT)
            self.assertEqual([path.name for path in evidence.report_paths(root, "//p:n")],
                             ["test.xml", "attempt_last.xml",
                              *(f"attempt_{number}.xml" for number in range(1, 11))])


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


class UnendedCaseTests(unittest.TestCase):
    """A test its binary ended inside. The converter writes `<error>` for it, also where the
    binary called `os.Exit(0)` and Bazel took the run for a pass. A panic of the test itself gets
    the `<failure>` of a test that failed, and the panic after the test's `--- FAIL:` line tells
    the two apart; a test that failed and only logged the word ended."""

    def test_a_test_the_binary_ended_inside_is_no_pass_and_no_failure(self):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "report.xml"
            path.write_text(UNENDED_REPORT)
            read = dict(evidence.read_go_report(path))
        self.assertEqual(read, {
            "TestWhole": "pass", "TestExit": "unfinished", "TestGoroutine": "unfinished",
            "TestTimeout": "unfinished", "TestPanic": "unfinished", "TestFail": "fail",
            "TestLogsPanic": "fail"})


class BunPathTests(unittest.TestCase):
    """The file of a Bun case is the one the plan and the scan of the sources name, whatever the
    directory Bun ran in."""

    def test_the_path_is_the_one_in_the_repository(self):
        report = ('<?xml version="1.0"?><testsuites name="bun test"><testsuite name="x">'
                  '<testcase name="adds" file="{}" line="4"/></testsuite></testsuites>')
        for directory, file, joined in ((".", "scripts/x.test.ts", "scripts/x.test.ts"),
                                        ("", "p/x.test.ts", "p/x.test.ts"),
                                        ("p", "../q/x.test.ts", "q/x.test.ts"),
                                        ("p", "./x.test.ts", "p/x.test.ts")):
            with self.subTest(directory=directory, file=file), TemporaryDirectory() as temp:
                path = Path(temp) / "test.xml"
                path.write_text(report.format(file))
                self.assertEqual(evidence.read_bun_report(path, directory),
                                 [(evidence.bun_case_id([joined, "adds"]), "pass")])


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
        rows = evidence.read_declared_skips(DATABASE_SKIPS)
        declared = [json.loads(line) for line in declared_by_bash(DATABASE_SKIPS).split("\n") if line.strip()]
        self.assertTrue(declared, f"bash gives {DATABASE_SKIPS} no EXPECTED_SKIPS row")
        self.assertEqual([[row["import_path"], row["test"], row["runs_when"]] for row in rows], declared)
        lines = DATABASE_SKIPS.read_text().split("\n")
        for row in rows:
            text = lines[row["line"] - 1]
            self.assertEqual(json.loads(text[text.index("["):text.rindex("]") + 1]),
                             [row["import_path"], row["test"], row["runs_when"]], row["line"])

    def test_a_reason_names_each_configuration_and_target_once(self):
        reason = "needs A_B and C2, which //a/b:c_test sets, and //d:e beside //a/b:c_test; CI reads neither"
        row, = self.read_table(json.dumps(["p", "TestA", reason]))
        self.assertEqual(row["configuration"], ["A_B", "C2"])
        self.assertEqual(row["runs_in"], ["//a/b:c_test", "//d:e"])
        self.assertEqual(row["runs_when"], reason)

    def test_missing_assignment_is_unknown(self):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "skips.sh"
            path.write_text("#!/usr/bin/env bash\necho nothing\n")
            with self.assertRaises(evidence.Incomplete):
                evidence.read_declared_skips(path)

    def read_table(self, table):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "skips.sh"
            path.write_text(f"#!/usr/bin/env bash\nEXPECTED_SKIPS='{table}'\n")
            return evidence.read_declared_skips(path)

    def test_a_name_with_spaces_and_an_apostrophe_is_read_whole(self):
        """The name is one a saved report of `//packages/dispatch:e2e_multiprocess_dashboard_10`
        holds, cut short."""
        name = "[chromium] residual R-1: a page of this tree's build"
        row, = self.read_table(json.dumps(
            ["packages/dispatch", name, "needs DISPATCH_E2E_BINARY_B"]).replace("'", "\\u0027"))
        self.assertEqual(row["test"], name)
        self.assertEqual(row["import_path"], "packages/dispatch")
        self.assertEqual(row["configuration"], ["DISPATCH_E2E_BINARY_B"])

    def test_a_line_of_another_form_is_unknown_and_named(self):
        held = '["p", "TestA", "needs X_Y"]\n'
        for line in ("p TestA needs X_Y", "p [chromium] a pause asks once",
                     '["p", "[chromium] a pause"]', '["p", "", "needs X_Y"]',
                     '["p", "TestB", ""]', '["p", "TestB", 1]', '["p", "TestB", "a", "b"]',
                     '{"p": 1, "TestB": 2, "a": 3}', '"abc"', '["p", "TestB", "needs'):
            with self.subTest(line=line), self.assertRaises(evidence.Incomplete) as raised:
                self.read_table(held + line)
            self.assertIn(f"skips.sh:3: malformed EXPECTED_SKIPS row {line!r}",
                          str(raised.exception))

    def test_an_apostrophe_a_line_does_not_escape_is_unknown(self):
        """It ends the shell word there, and a list cut short reads as a whole one."""
        with self.assertRaises(evidence.Incomplete) as raised:
            self.read_table('["p", "TestA", "needs the broker\'s URL"]\n["p", "TestB", "needs X_Y"]')
        self.assertIn("skips.sh:2: malformed EXPECTED_SKIPS row", str(raised.exception))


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


def result(label, *, locally=False, remotely=False, status="PASSED", run=1, shard=1, attempt=1,
           uri="file:///dev/null"):
    return {
        "id": {"testResult": {"label": label, "run": str(run), "shard": str(shard),
                              "attempt": str(attempt)}},
        "testResult": {"status": status, "cachedLocally": locally,
                       "executionInfo": {"cachedRemotely": remotely},
                       "testActionOutput": [{"name": "test.xml", "uri": uri}]},
    }


def summary(label, status="PASSED", *, runs=1, shards=1, attempts=1, results=None):
    """Bazel's own count of the target's results. It writes no count of shards for a target it
    does not split."""
    counts = {"overallStatus": status, "runCount": runs, "attemptCount": attempts,
              "totalRunCount": attempts if results is None else results}
    if shards > 1:
        counts["shardCount"] = shards
    return {"id": {"testSummary": {"label": label}}, "testSummary": counts}


def events(path, *given):
    path.write_text("".join(json.dumps(event) + "\n" for event in given))
    return path


def staged(root, label, text, where="test.xml"):
    package, name = label[2:].split(":")
    directory = (root / package / name / where).parent
    directory.mkdir(parents=True, exist_ok=True)
    (root / package / name / where).write_text(text)
    return f"file:///execroot/bazel-out/k8-fastbuild/testlogs/{package}/{name}/{where}"


def one_target_inventory(label, name, evidence_run="gather-invocation"):
    """The inventory as `build` writes it: it says that no target selection narrowed it, what
    the gatherer of its evidence could not read, and which run that evidence came from, which by
    design is a reference run and not the run under test."""
    return {"schema": "legion.inventory.v1", "commit": "c0ffee", "status": "complete",
            "restricted": [], "excluded": [], "unknown": [], "unreadable": [],
            "evidence_run": {"invocation": evidence_run, "options": [], "option_words": 1},
            "targets": [
                {"label": label, "runner": "go", "status": "complete", "unknown": [],
                 "tests": [{"name": name, "kind": "top", "evidence": ["run"]}]}]}


def options(*words):
    """The optionsParsed event, which Bazel writes for every run."""
    return {"id": {"optionsParsed": {}}, "optionsParsed": {"cmdLine": list(words)}}


def canonical(*words):
    """The canonical structured command line, whose command options hold the Starlark build
    settings that `optionsParsed` records nowhere."""
    return {"id": {"structuredCommandLine": {"commandLineLabel": "canonical"}},
            "structuredCommandLine": {
                "commandLineLabel": "canonical",
                "sections": [
                    {"sectionLabel": "startup options", "optionList": {"option": [
                        {"combinedForm": "--ignore_all_rc_files"}]}},
                    {"sectionLabel": "command options", "optionList": {"option": [
                        {"combinedForm": word} for word in words]}},
                    {"sectionLabel": "residual", "chunkList": {"chunk": ["//p:one"]}},
                ]}}


# The command line one real run of this repository recorded, word for word: the build Job
# 20261226T161820Z-cf7dcda96836-d0c2, `bazel test --config=ci //tools/testkeys:testkeys_test`
# at cf7dcda9683, a target that INFRA-9656 later removed. The parsed command line and the
# canonical one together, the four words the parsed one does not hold last: Bazel records a
# Starlark setting in the canonical section alone, and writes two of the options in their other
# spelling there.
REAL_RUN = (
    "--enable_platform_specific_config",
    "--repo_env=BAZEL_DO_NOT_DETECT_CPP_TOOLCHAIN=1",
    "--repo_env=HERMETIC_CC_TOOLCHAIN_CACHE_PREFIX=",
    "--downloader_config=.github/actions/setup-bazel/downloader.cfg",
    "--repository_cache=/work/bazel-repository-cache",
    "--symlink_prefix=/",
    "--nosandbox_default_allow_network",
    "--remote_cache=grpc://127.0.0.1:18902",
    "--noremote_upload_local_results",
    "--remote_download_regex=.*testlogs/.*",
    "--remote_local_fallback",
    "--incompatible_remote_local_fallback_for_remote_cache",
    "--remote_timeout=120s",
    "--remote_max_connections=1",
    "--remote_max_concurrency_per_connection=16",
    "--test_env=PATH",
    "--test_env=LEGION_GH_PATH",
    "--test_env=HOME=",
    "--run_under=//bazel/sh:test_path",
    "--test_output=errors",
    "--experimental_remote_cache_eviction_retries=0",
    "--config=ci",
    "--incompatible_strict_action_env",
    "--verbose_failures",
    "--lockfile_mode=error",
    "--rewind_lost_inputs",
    "--keep_going",
    "--jobs=HOST_CPUS",
    "--local_resources=memory=HOST_RAM*0.5",
    "--test_env=PATH=/__legion_ci__:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
    "--run_under=//bazel/sh:test_path_ci",
    "--experimental_ui_max_stdouterr_bytes=-1",
    "--test_env=GO_TEST_WRAP_TESTV=1",
    "--test_timeout=60,300,900,4200",
    "--test_env=CI",
    "--test_env=GITHUB_ACTIONS",
    "--test_env=LEGION_PLATFORM",
    "--test_env=GOMODCACHE",
    "--test_env=GOCACHE",
    "--test_env=GOPATH",
    "--test_env=GOPROXY",
    "--test_env=GOROOT",
    "--test_env=LEGION_BASE_REQUIRED=1",
    "--cache_test_results=0",
    "--build_metadata=COMMIT_SHA=cf7dcda968369a6d1bf1605a7c8c0a916c2d43db",
    "--build_event_json_file=/work/out/ordinary/bep.json",
    "--nobuild_event_json_file_path_conversion",
    "--test_env=LEGION_BASE_SHA=5e9d58cdce4a7531eb99b9232204b6616491b93f",
    "--nocache_test_results",
    "--remote_upload_local_results=false",
    "--@@rules_go+//go/config:gc_linkopts=[-extldflags, -nostdlib++]",
    "--@@rules_itest+//:allow_configuring_tmpdir=true",
)


# The shape of what a run of this repository's CI configuration parses.
RAN_WITH = ("--cache_test_results=0", "--run_under=//bazel/sh:test_path_ci")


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
        self.assertEqual(read["summaries"], {"//p:one": {
            "status": "PASSED", "runs": 1, "shards": 1, "attempts": 1, "results": 1}})
        self.assertEqual([(row["label"], row["cached"]) for row in read["results"]],
                         [("//p:one", False), ("//p:two", True)])


class OptionTests(unittest.TestCase):
    """A run's own events record the options Bazel parsed, so what left tests out by name is
    read from the run rather than taken from what its caller says about it."""

    def test_reads_the_options_of_the_run(self):
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(),
                          options("--test_arg=-test.skip=^TestA$", "--cache_test_results=0",
                                  "--test_filter=TestB", "--runs_per_test=2",
                                  "--flaky_test_attempts=3",
                                  "--run_under=//bazel/sh:test_path_ci"),
                          result("//p:one"), summary("//p:one"))
            read = evidence.read_bep(path)
        self.assertEqual(read["options"], ["--test_arg=-test.skip=^TestA$",
                                           "--cache_test_results=0", "--test_filter=TestB",
                                           "--runs_per_test=2", "--flaky_test_attempts=3",
                                           "--run_under=//bazel/sh:test_path_ci"])

    def test_disabling_runfile_links_leaves_the_run_readable(self):
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(),
                          options("--nobuild_runfile_links"),
                          canonical("--build_runfile_links=false"),
                          result("//p:one"), summary("//p:one"))
            read = evidence.read_bep(path)
        self.assertEqual((read["options"], read["unread"]), ([], []))

    def test_keeps_the_name_of_a_test_environment_variable_and_drops_its_value(self):
        """A `--test_env=TESTBRIDGE_TEST_ONLY=…` leaves tests out by name, and the value of a
        `--test_env` is where a credential would sit. A variable this repository does not give
        its tests is UNKNOWN by name: nothing says what it makes the test do."""
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(),
                          options("--test_env=TESTBRIDGE_TEST_ONLY=^TestA$",
                                  "--test_env=DISPATCH_TOKEN=s3cret", "--test_env=CI"),
                          result("//p:one"), summary("//p:one"))
            read = evidence.read_bep(path)
        self.assertEqual(read["options"], ["--test_env=TESTBRIDGE_TEST_ONLY",
                                           "--test_env=DISPATCH_TOKEN", "--test_env=CI"])
        line, = [line for line in read["unread"] if "DISPATCH_TOKEN" in line]
        self.assertNotIn("s3cret", line)

    def test_a_run_whose_events_record_no_option_has_none(self):
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(), result("//p:one"),
                          summary("//p:one"))
            self.assertIsNone(evidence.read_bep(path)["options"])

    def test_an_option_the_reader_does_not_know_is_unknown_by_its_flag_alone(self):
        """A reader that keeps the options it knows and drops the rest cannot see a filter
        nobody thought of. Measured in a build Job: `--action_env=TESTBRIDGE_TEST_ONLY=^Test…$`
        takes a real test action from 11 reported tests to 1
        (20261226T161820Z-94e961073be0-8054 against 20261226T161820Z-cf7dcda96836-d0c2), and
        before this the word reached no document at all. An UNKNOWN names the flag and never
        its value, which is where a credential would sit."""
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(),
                          options("--action_env=TESTBRIDGE_TEST_ONLY=^TestA$",
                                  "--an_option_nobody_thought_of=s3cret"),
                          result("//p:one"), summary("//p:one"))
            read = evidence.read_bep(path)
        self.assertEqual(read["options"], ["--action_env=TESTBRIDGE_TEST_ONLY"])
        self.assertEqual(evidence.filters(read["options"]), ["TESTBRIDGE_TEST_ONLY"])
        line, = [line for line in read["unread"] if "nobody_thought_of" in line]
        self.assertIn("--an_option_nobody_thought_of", line)
        self.assertNotIn("s3cret", line)

    def test_a_starlark_setting_the_reader_does_not_know_is_unknown(self):
        """`--@rules_go//go/config:tags` decides which test files compile at all, and the
        parsed command line records no Starlark setting: they are in the canonical structured
        command line alone, which is why both are read."""
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(), options("--config=ci"),
                          canonical("--config=ci", "--@@rules_go+//go/config:tags=e2e",
                                    "--@@rules_itest+//:allow_configuring_tmpdir=true"),
                          result("//p:one"), summary("//p:one"))
            read = evidence.read_bep(path)
        line, = read["unread"]
        self.assertIn("--@@rules_go+//go/config:tags", line)
        self.assertEqual(read["option_words"], 3)

    def test_a_run_whose_events_hold_no_canonical_command_line_leaves_its_settings_unread(self):
        """The parsed command line holds no Starlark setting at all, so a file without the
        canonical one says nothing about which test files were compiled."""
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(), options("--config=ci"),
                          result("//p:one"), summary("//p:one"))
            read = evidence.read_bep(path)
        line, = read["unread"]
        self.assertIn("canonical command line", line)

    def test_the_command_line_of_a_real_run_of_this_repository_holds_no_unknown_option(self):
        """The rule is fail-closed, so a word of this repository's own CI configuration that
        nobody classified would make every real run UNKNOWN. These are the 52 words one real
        run recorded, and the reader knows each."""
        kept, unknown = evidence.read_options(list(REAL_RUN))
        self.assertEqual(unknown, [])
        self.assertIn("--run_under=//bazel/sh:test_path_ci", kept)
        self.assertIn("--test_timeout=60,300,900,4200", kept)
        self.assertIn("--test_env=LEGION_BASE_SHA", kept)
        self.assertEqual(evidence.filters(kept), [])
        self.assertNotIn("--config=ci", kept)

    def test_a_run_whose_events_hold_a_command_line_says_how_many_words_it_read(self):
        """An empty list of options out of no word read is no evidence that the run used no
        filter, and a document that says only `[]` cannot be told from one that read nothing."""
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(), options("--config=ci"),
                          canonical("--config=ci"), result("//p:one"), summary("//p:one"))
            read = evidence.read_bep(path)
            empty = events(Path(temp) / "none.json", started(), result("//p:one"),
                           summary("//p:one"))
            unread = evidence.read_bep(empty)
        self.assertEqual((read["options"], read["option_words"], read["unread"]), ([], 1, []))
        self.assertEqual((unread["options"], unread["option_words"]), (None, None))

    def test_a_canonical_command_line_is_read_where_the_parsed_one_is_empty(self):
        """Bazel writes both, and a file that holds an empty parsed line still holds what the
        run was given in the canonical one. Dropping it would leave a filter that is in the file
        named nowhere, and say that the events record no command line when they do."""
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(), options(),
                          canonical("--config=ci", "--test_filter=TestA"),
                          result("//p:one"), summary("//p:one"))
            read = evidence.read_bep(path)
        self.assertEqual(read["options"], ["--test_filter=TestA"])
        self.assertEqual(read["option_words"], 2)
        self.assertEqual(evidence.filters(read["options"]), ["--test_filter"])
        self.assertTrue([line for line in read["unread"] if "no parsed command line" in line])

    def test_a_build_event_file_that_cannot_be_read_names_itself_and_reads_nothing(self):
        """The command's neighbours each make an UNKNOWN line of a file they cannot read; a
        reader that raised instead would leave the command with no exit code of its contract."""
        with TemporaryDirectory() as temp:
            read = evidence.read_bep(Path(temp) / "gone.json")
        self.assertEqual((read["options"], read["invocation"], read["results"]), (None, None, []))
        line, = read["unread"]
        self.assertIn("could not be read", line)

    def test_a_line_that_is_no_event_is_named_and_the_rest_is_read(self):
        """A run the machine killed leaves its last line half written. However many lines are
        broken, the document names the fault once, since no line says which event it was."""
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(), options(*RAN_WITH),
                          canonical(*RAN_WITH))
            with open(path, "a") as handle:
                handle.write('{"id": {"testResu\n')
                handle.write(json.dumps(result("//p:one")) + "\n")
                handle.write('{"id": {"testSumm\n')
            read = evidence.read_bep(path)
        self.assertEqual(read["invocation"], "inv-1")
        self.assertEqual([row["label"] for row in read["results"]], ["//p:one"])
        line, = [line for line in read["unread"] if "no event" in line]
        self.assertIn("a line of the build event file", line)

    def test_a_variable_a_repository_rule_reads_leaves_the_tests_of_a_target_alone(self):
        """`--repo_env` reaches repository rules and no test action, so the variable it sets is
        no filter even where it is spelled like one. `--test_env` and `--action_env` do reach
        the test action, and the same variable there is a filter."""
        self.assertEqual(evidence.filters(["--repo_env=TESTBRIDGE_TEST_ONLY"]), [])
        self.assertEqual(evidence.filters(["--repo_env=TESTBRIDGE_TEST_ONLY=^TestA$"]), [])
        self.assertEqual(evidence.filters(["--test_env=TESTBRIDGE_TEST_ONLY"]),
                         ["TESTBRIDGE_TEST_ONLY"])
        self.assertEqual(evidence.filters(["--action_env=TESTBRIDGE_TEST_ONLY"]),
                         ["TESTBRIDGE_TEST_ONLY"])


class RunProblemTests(unittest.TestCase):
    """What `build` and `observe` are told about the run a tree of reports came from. Each hole
    is named on its own: a reader of the document sees every reason it is UNKNOWN, not the
    first one a reader stopped at."""

    def test_a_run_with_no_tree_of_reports_still_names_what_its_events_left_unread(self):
        with TemporaryDirectory() as temp:
            path = events(Path(temp) / "bep.json", started(),
                          options("--an_option_nobody_thought_of=1"),
                          canonical("--an_option_nobody_thought_of=1"),
                          result("//p:one"), summary("//p:one"))
            read = evidence.read_bep(path)
            lines = evidence.run_problems(path, read, None)
        self.assertTrue([line for line in lines if "--an_option_nobody_thought_of" in line])
        self.assertTrue([line for line in lines if "no tree of reports" in line])


class ObserveTests(unittest.TestCase):
    def scene(self, temp, *given, invocation="inv-1", parsed=RAN_WITH):
        """The tree as the gatherer leaves it: the reports, and the run that wrote them."""
        root = Path(temp)
        testlogs = root / "testlogs"
        testlogs.mkdir()
        if invocation is not None:
            (testlogs / evidence.INVOCATION).write_text(invocation + "\n")
        return self.rewrite(root / "bep.json", *given, parsed=parsed), testlogs

    def rewrite(self, path, *given, parsed=RAN_WITH):
        """The events of the run, written again once the reports are staged. Bazel records the
        options it parsed for every run, and the canonical command line beside them, so a scene
        that holds neither is a run that never ran."""
        parsed = () if parsed is None else (options(*parsed), canonical(*parsed))
        return events(path, started(), *parsed, *given)

    def observe(self, path, testlogs, **named):
        """The run as the collector observes it: its commit, its configuration, its role and
        what its gatherer could not read, which `collect.sh` passes for every run it gathers."""
        named.setdefault("commit", "c0ffee")
        named.setdefault("configuration", CONFIGURATION)
        named.setdefault("role", "under-test")
        named.setdefault("unreadable", [])
        return evidence.observe(path, testlogs, **named)

    def separate_reference(self, document):
        """A second, separate reference run of the same tests. A copy of one run under another
        name is that run, which the comparison refuses, so the copy carries its own
        invocation."""
        held = json.loads(json.dumps(document))
        held["run"] = f"{document['run']}-reference"
        held["invocation"] = f"{document['invocation']}-reference"
        held["role"] = "reference"
        return held

    def test_a_cache_hit_reaches_the_comparison_as_a_cached_result(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp, result("//p:t", locally=True), summary("//p:t"))
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = self.rewrite(path, result("//p:t", locally=True, uri=uri),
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
            path = self.rewrite(path, result("//p:t", uri=uri), summary("//p:t"))
            document = self.observe(path, testlogs)
        self.assertFalse(document["targets"][0]["cached"])
        verdict = compare.compare(one_target_inventory("//p:t", "TestA"), [document],
                                  require_uncached=True,
                                  references=[self.separate_reference(document)])
        self.assertEqual(verdict["verdict"], "pass")

    def test_each_result_names_the_test_action_that_reported_it(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            given = []
            for shard, attempt, where in ((1, 1, "shard_1_of_2/test.xml"),
                                          (2, 1, "shard_2_of_2/test_attempts/attempt_1.xml"),
                                          (2, 2, "shard_2_of_2/test.xml")):
                uri = staged(testlogs, "//p:t", ONE_CASE.replace("TestA", f"Test{shard}{attempt}"),
                             where=where)
                given.append(result("//p:t", shard=shard, attempt=attempt, uri=uri))
            path = self.rewrite(path, *given, summary("//p:t", shards=2, attempts=2, results=3))
            document = self.observe(path, testlogs)
        self.assertEqual(document["unknown"], [])
        self.assertEqual({row["name"]: row["attempt"] for row in document["targets"][0]["tests"]},
                         {"Test11": {"run": 1, "shard": 1, "attempt": 1},
                          "Test21": {"run": 1, "shard": 2, "attempt": 1},
                          "Test22": {"run": 1, "shard": 2, "attempt": 2}})

    def test_a_report_no_test_action_claims_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            staged(testlogs, "//p:t", ONE_CASE)
            path = self.rewrite(path, result("//p:t", uri="file:///elsewhere/other/test.xml"),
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
            path = self.rewrite(path, result("//p:t", attempt=1, uri=first, status="FAILED"),
                                result("//p:t", attempt=2, uri=last),
                                summary("//p:t", "FLAKY", attempts=2))
            document = self.observe(path, testlogs)
        self.assertEqual(document["unknown"], [])
        self.assertEqual([row["attempt"]["attempt"] for row in document["targets"][0]["tests"]],
                         [2, 1])

    def test_the_run_numbers_a_target_had_are_named(self):
        """`--runs_per_test` gives a target more than one run number, and the comparison holds
        each of them to every expected name. A count of them would say that a target had two
        runs and leave a reader to guess which; the observation names them."""
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            first = staged(testlogs, "//p:t", ONE_CASE, where="run_1_of_2/test.xml")
            second = staged(testlogs, "//p:t", ONE_CASE, where="run_2_of_2/test.xml")
            path = self.rewrite(path, result("//p:t", run=1, uri=first),
                                result("//p:t", run=2, uri=second),
                                summary("//p:t", runs=2, results=2))
            document = self.observe(path, testlogs)
        self.assertEqual(document["unknown"], [])
        self.assertEqual([action["run"] for action in document["targets"][0]["actions"]], [1, 2])
        self.assertEqual([row["attempt"]["run"] for row in document["targets"][0]["tests"]],
                         [1, 2])

    def test_a_test_action_whose_report_this_tree_does_not_hold_is_unknown(self):
        """A run's events name an attempt whose report was never gathered: what that attempt ran
        is unread, and an observation that said nothing would read as a clean one."""
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            last = staged(testlogs, "//p:t", ONE_CASE)
            path = self.rewrite(path,
                                result("//p:t", attempt=1,
                                       uri="file:///x/testlogs/p/t/test_attempts/attempt_1.xml"),
                                result("//p:t", attempt=2, uri=last),
                                summary("//p:t", attempts=2))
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
            path = self.rewrite(path, result("//p:t", uri=uri), summary("//p:t"))
            document = self.observe(path, testlogs)
        line, = [line for line in document["unknown"] if "test-logs tree" in line]
        self.assertIn("another-run", line)
        self.assertIn("inv-1", line)

    def test_a_tree_that_names_no_run_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp, invocation=None)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = self.rewrite(path, result("//p:t", uri=uri), summary("//p:t"))
            document = self.observe(path, testlogs)
        self.assertTrue(any("names no run" in line for line in document["unknown"]))

    def test_the_run_names_its_commit_its_configuration_and_its_role(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = self.rewrite(path, result("//p:t", uri=uri), summary("//p:t"))
            document = self.observe(path, testlogs, commit="abc123", role="reference")
        self.assertEqual(document["commit"], "abc123")
        self.assertEqual(document["configuration"], CONFIGURATION)
        self.assertEqual(document["role"], "reference")
        self.assertEqual(document["unknown"], [])

    def test_a_run_that_names_no_role_or_configuration_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = self.rewrite(path, result("//p:t", uri=uri), summary("//p:t"))
            document = evidence.observe(path, testlogs, commit="abc123")
        self.assertTrue(any("role" in line for line in document["unknown"]))
        self.assertTrue(any("configuration" in line for line in document["unknown"]))

    def test_a_commit_the_events_contradict_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = self.rewrite(path, metadata("eventcommit"), result("//p:t", uri=uri),
                                summary("//p:t"))
            document = self.observe(path, testlogs, commit="askedcommit")
        self.assertTrue(any("eventcommit" in line and "askedcommit" in line
                            for line in document["unknown"]))

    def test_a_run_that_names_no_commit_at_all_is_unknown(self):
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = self.rewrite(path, result("//p:t", uri=uri), summary("//p:t"))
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
            path = self.rewrite(path, result("//c:bun_test", uri=uri),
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
            path = self.rewrite(path, result("//c:bun_test", uri=uri),
                                summary("//c:bun_test"))
            document = self.observe(path, testlogs, bun_directories={})
        self.assertEqual(document["targets"][0]["tests"], [])
        self.assertTrue(any("//c:bun_test" in line and "directory" in line
                            for line in document["unknown"]))

    def test_a_run_whose_events_record_no_parsed_options_is_unknown(self):
        """Where the events record no option, nothing says whether the run left tests out by
        name, and a reader cannot tell that from a run that ran with no filter. An event whose
        command line is empty records as little as no event at all."""
        for parsed in (None, ()):
            with self.subTest(parsed=parsed):
                with TemporaryDirectory() as temp:
                    path, testlogs = self.scene(temp, parsed=parsed)
                    uri = staged(testlogs, "//p:t", ONE_CASE)
                    path = self.rewrite(path, result("//p:t", uri=uri), summary("//p:t"),
                                        parsed=parsed)
                    document = self.observe(path, testlogs)
                self.assertIsNone(document["options"])
                self.assertTrue(any("no parsed options" in line
                                    for line in document["unknown"]))

    def test_a_run_whose_events_name_no_invocation_is_unknown(self):
        """Nothing else ties a gathered tree to the run that wrote it, so a run whose events
        name no invocation reads another run's reports as its own."""
        with TemporaryDirectory() as temp:
            root = Path(temp)
            testlogs = root / "testlogs"
            testlogs.mkdir()
            (testlogs / evidence.INVOCATION).write_text("another-run\n")
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = events(root / "bep.json", options(*RAN_WITH), result("//p:t", uri=uri),
                          summary("//p:t"))
            document = self.observe(path, testlogs)
        self.assertIsNone(document["invocation"])
        self.assertTrue(any("no invocation" in line for line in document["unknown"]))
        self.assertTrue(any("written by the run another-run" in line
                            for line in document["unknown"]))

    def test_a_retry_under_a_shard_reads_the_report_of_each_attempt(self):
        """Bazel writes the earlier attempt of a sharded target under the shard's own directory,
        which is the layout every retried sharded Go target of this repository produces."""
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            last = staged(testlogs, "//p:t", ONE_CASE, where="shard_1_of_2/test.xml")
            first = staged(testlogs, "//p:t", ONE_CASE,
                           where="shard_1_of_2/test_attempts/attempt_1.xml")
            other = staged(testlogs, "//p:t", ONE_CASE, where="shard_2_of_2/test.xml")
            path = self.rewrite(path, result("//p:t", attempt=1, uri=first, status="FAILED"),
                                result("//p:t", attempt=2, uri=last),
                                result("//p:t", shard=2, uri=other),
                                summary("//p:t", "FLAKY", shards=2, attempts=2, results=3))
            document = self.observe(path, testlogs)
        self.assertEqual(document["unknown"], [])
        self.assertEqual([(row["attempt"]["shard"], row["attempt"]["attempt"])
                          for row in document["targets"][0]["tests"]], [(1, 2), (1, 1), (2, 1)])

    def test_a_report_under_the_attempts_directory_that_no_action_claims_is_named(self):
        """Bazel writes no `test_attempts/test.xml`, so one in a gathered tree came from
        somewhere else. Passing over it without a word would leave it unread and unnamed."""
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            staged(testlogs, "//p:t", ONE_CASE, where="test_attempts/test.xml")
            path = self.rewrite(path, result("//p:t", uri=uri), summary("//p:t"))
            document = self.observe(path, testlogs)
        line, = [line for line in document["unknown"] if "no result of this run" in line]
        self.assertIn("test_attempts/test.xml", line)

    def test_one_run_read_under_other_names_is_still_that_run(self):
        """A run read again under another name is the same run: its events carry the invocation
        and `observe` records it, which is the only thing that carries it to the verdict."""
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = self.rewrite(path, result("//p:t", uri=uri), summary("//p:t"))
            document = self.observe(path, testlogs, run_id="under")
            first = self.observe(path, testlogs, run_id="ref-a", role="reference")
            second = self.observe(path, testlogs, run_id="ref-b", role="reference")
        verdict = compare.compare(one_target_inventory("//p:t", "TestA"), [document],
                                  references=[first, second])
        self.assertEqual(verdict["verdict"], "incomplete")
        repeated, = [row for row in verdict["findings"] if row["kind"] == "reference-repeated"]
        self.assertIn("inv-1", repeated["detail"])
        held = [row for row in verdict["findings"] if row["kind"] == "reference-is-observed"]
        self.assertEqual({row["run"] for row in held}, {"ref-a", "ref-b"})

    def test_a_run_whose_events_name_a_filter_is_no_reference(self):
        """The filter reaches the verdict because `observe` records the options the run's own
        events hold: the configuration string this run was given names none."""
        filtered = (*RAN_WITH, "--test_arg=-test.skip=^TestA$")
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp, parsed=filtered)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = self.rewrite(path, result("//p:t", uri=uri), summary("//p:t"),
                                parsed=filtered)
            document = self.observe(path, testlogs, run_id="under")
            reference = self.observe(path, testlogs, run_id="ref-a", role="reference")
        verdict = compare.compare(one_target_inventory("//p:t", "TestA"), [document],
                                  references=[reference])
        self.assertEqual(verdict["verdict"], "incomplete")
        finding, = [row for row in verdict["findings"] if row["kind"] == "reference-filtered"]
        self.assertIn("-test.skip", finding["detail"])

    def test_what_the_gatherer_could_not_read_reaches_the_observations(self):
        """`collect.sh` writes every item it could not read to one file and gives it to both
        documents of the run. Without the items the observations read as a gathering that found
        everything; with no file at all the document says that nobody asked the gatherer."""
        with TemporaryDirectory() as temp:
            path, testlogs = self.scene(temp)
            uri = staged(testlogs, "//p:t", ONE_CASE)
            path = self.rewrite(path, result("//p:t", uri=uri), summary("//p:t"))
            carried = self.observe(path, testlogs,
                                   unreadable=["//p:other: the run left no test report"])
            silent = evidence.observe(path, testlogs, commit="c0ffee",
                                      configuration=CONFIGURATION, role="under-test")
        self.assertIn("//p:other: the run left no test report", carried["unknown"])
        self.assertEqual(carried["unreadable"], ["//p:other: the run left no test report"])
        self.assertIsNone(silent["unreadable"])
        self.assertTrue([line for line in silent["unknown"]
                         if "the gatherer of this run" in line])


class ActionTests(unittest.TestCase):
    """What the events say of a target's test actions beside its reports: how many results Bazel
    counted, and how each action ended. A shard whose result was lost leaves no report that a
    reader could find missing, so the counts alone name it."""

    def lines(self, *results, counted, report=ONE_CASE):
        """The unread items of a run of `//p:t` that holds these results and this summary."""
        with TemporaryDirectory() as temp:
            root = Path(temp)
            given = []
            for held in results:
                where = "r{run}s{shard}a{attempt}/test.xml".format(**held["id"]["testResult"])
                uri = staged(root / "testlogs", "//p:t", report, where=where)
                held["testResult"]["testActionOutput"][0]["uri"] = uri
                given.append(held)
            path = events(root / "bep.json", *given, *([] if counted is None else [counted]))
            (_, lines), = evidence.read_targets(evidence.read_bep(path),
                                                root / "testlogs").values()
        return lines

    def test_results_that_are_all_counted_leave_nothing_unread(self):
        self.assertEqual(self.lines(result("//p:t", shard=1), result("//p:t", shard=2),
                                    counted=summary("//p:t", shards=2, results=2)), [])

    def test_a_result_the_counts_hold_and_the_events_do_not_is_named(self):
        for held, counted, said in (
                ([result("//p:t")], summary("//p:t", shards=2, results=2),
                 "hold no result of run 1 shard 2"),
                ([result("//p:t")], summary("//p:t", runs=2, results=2),
                 "hold no result of run 2 shard 1"),
                ([result("//p:t", attempt=2)], summary("//p:t", attempts=2),
                 "hold results of the attempts [2] of run 1 shard 1"),
                ([result("//p:t"), result("//p:t", run=2, attempt=0)],
                 summary("//p:t", runs=2, results=2),
                 "hold results of the attempts [0] of run 2 shard 1"),
                ([result("//p:t")], summary("//p:t", attempts=2),
                 "count 2 attempts and the last one they hold is 1"),
                ([result("//p:t", shard=2)], summary("//p:t"),
                 "hold a result of run 1 shard 2")):
            with self.subTest(said=said):
                lines = self.lines(*held, counted=counted)
                self.assertTrue([line for line in lines if said in line], lines)

    def test_the_last_attempt_of_one_shard_is_counted_where_another_shard_had_as_many(self):
        """Both shards were run twice and the second result of shard 1 is lost. The attempts still
        run from 1 to 2, so the count of results alone sees it."""
        lines = self.lines(result("//p:t", shard=1), result("//p:t", shard=2),
                           result("//p:t", shard=2, attempt=2),
                           counted=summary("//p:t", shards=2, attempts=2, results=4))
        self.assertEqual(lines, ["//p:t: the events count 4 results of it and hold 3"])

    def test_a_target_whose_results_nothing_counts_is_named(self):
        for counted in (None, summary("//p:t")):
            if counted:
                del counted["testSummary"]["totalRunCount"]
            with self.subTest(counted=counted):
                line, = self.lines(result("//p:t"), counted=counted)
                self.assertIn("no event counts its runs, shards, attempts and results", line)

    def test_an_action_that_ended_in_no_pass_and_no_failure_is_named(self):
        for status in ("TIMEOUT", "INCOMPLETE", None):
            with self.subTest(status=status):
                line, = self.lines(result("//p:t", status=status), counted=summary("//p:t"))
                self.assertIn(f"ended {status or 'NO_STATUS'}", line)

    def test_an_action_that_failed_with_no_failed_test_in_its_report_is_named(self):
        """Each test passed and the binary failed: what failed is in no report."""
        line, = self.lines(result("//p:t", status="FAILED"), counted=summary("//p:t"))
        self.assertIn("failed and its report names no failed test", line)
        self.assertEqual(self.lines(
            result("//p:t", status="FAILED"), counted=summary("//p:t"),
            report=ONE_CASE.replace('<testcase name="TestA"/>',
                                    '<testcase name="TestA"><failure/></testcase>')), [])


TEST_WROTE = """<testsuites>
	<testsuite errors="0" failures="0" skipped="0" tests="2" time="12.782" name="github.com/sjawhar/legion/daemon/internal/daemon.TestComposedWorkflowsLive" timestamp="2026-12-26T21:01:03.281Z">
		<testcase classname="daemon" name="TestComposedWorkflowsLive" time="12.780"></testcase>
		<testcase classname="daemon" name="TestComposedWorkflowsLive/readers" time="12.780"></testcase>
	</testsuite>
</testsuites>
"""


class ReportWriterTests(unittest.TestCase):
    """Who wrote a report: Bazel, where the test wrote none, or the test. The two shapes are cut
    from reports real runs left on this machine."""

    def writer(self, text):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "test.xml"
            path.write_text(text)
            return evidence.read_report(path)[1]

    def test_bazels_own_report_is_bazels(self):
        for code in (0, 1):
            self.assertEqual(self.writer(bazel_report("p/shell_test", code)), "bazel")

    def test_a_report_the_test_wrote_is_the_tests(self):
        self.assertEqual(self.writer(TEST_WROTE), "test")

    def test_a_report_of_one_case_with_no_run_status_is_the_tests(self):
        """Bazel's own report carries the status of the whole run on its one case. A writer that
        names its suite after its one case and gives it no status is no Bazel, and its name is
        the test's own, which no rule of the graph gives."""
        self.assertEqual(self.writer(
            '<testsuites><testsuite name="p/shell_test" tests="1">'
            '<testcase name="p/shell_test" time="1"/></testsuite></testsuites>'), "test")

    def test_a_go_report_of_one_case_is_the_tests(self):
        """One case and one suite is not enough: the case of Bazel's own report carries the run
        status of the whole test and no class name, and a converter's does neither."""
        self.assertEqual(self.writer(
            '<testsuites><testsuite name="p" tests="1">'
            '<testcase classname="p" name="TestA" time="1"/></testsuite></testsuites>'), "test")


class RecordedRunTests(unittest.TestCase):
    """A run that records what its Go tests execute passes `--//bazel/go:record`, under which
    every Go package compiles a rewritten copy of each of its own sources: no test file is left
    out and no test is added (`bazel/go/record.bzl`), so the set of tests is the set without it.
    Any other setting of that package stays UNKNOWN."""

    def test_the_recorder_setting_leaves_the_tests_alone(self):
        for word in ("--//bazel/go:record=true", "--@@//bazel/go:record=true",
                     "--//bazel/go:record"):
            with self.subTest(word=word):
                options, unknown = evidence.read_options([word])
                self.assertEqual((options, unknown), ([], []))

    def test_another_setting_of_the_same_package_is_unknown(self):
        options, unknown = evidence.read_options(["--//bazel/go:recorder=true"])
        self.assertEqual(options, [])
        self.assertEqual(len(unknown), 1)
        self.assertIn("--//bazel/go:recorder", unknown[0])


if __name__ == "__main__":
    unittest.main()
