#!/usr/bin/env python3
import importlib.util
import json
import sys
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
        self.write("positive/command.txt", "offline collector fixture\n")
        self.write("positive/targets.txt", f"//{PACKAGE}:api_test\n")
        for run in ("positive", "deal"):
            self.write(f"{run}/raw.exit", "0\n")
            self.write(f"{run}/collect.exit", "0\n")
        self.write("positive/api_test/test.outputs/shard-tests.txt", TEST + "\n")
        self.write("positive/api_test/test.log", self.passing() + PADDING)
        self.statuses()

    def write(self, relative, text):
        path = self.out / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        return path

    def passing(self):
        return f"\x16=== RUN   {TEST}\r\n{CLONE}\x16--- PASS: {TEST} (0.01s)\r\nPASS\n"

    def statuses(self, first="PASSED", second=None):
        labels = f"//{PACKAGE}:api_test\n"
        text = f"//{PACKAGE}:api_test {first} in 0.1s\n"
        if second is not None:
            labels += f"//{PACKAGE}:api_test_shard_2\n"
            text += f"//{PACKAGE}:api_test_shard_2 {second} in 0.1s\n"
            path = self.out / "positive/api_test_shard_2/test.outputs/shard-tests.txt"
            if not path.exists():
                self.write("positive/api_test_shard_2/test.outputs/shard-tests.txt", "TestUnselected\n")
        self.write("positive/targets.txt", labels)
        self.write("positive.log", text)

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
        self.write("control-fixture/targets.txt", f"//{PACKAGE}:api_test\n")
        self.write("control-fixture/api_test/test.outputs/shard-tests.txt", TEST + "\n")
        self.write("control-fixture/raw.exit", "3\n")
        self.write("control-fixture/restore.exit", "0\n")
        self.write("control-fixture/collect.exit", "0\n")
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

    def test_long_logs_keep_the_own_pass_without_judging_unexecuted_shards(self):
        result, summary = self.summarize()
        self.assertEqual(result.returncode, 0, result.stderr + summary)
        self.assertIn(f"| api_test | PASSED | `--- PASS: {TEST} (0.01s)` | yes |", summary)
        self.assertIn("Executed positive targets: 1 of 2", summary)
        self.assertIn("unexecuted targets have no verdict", summary)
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
        self.assertIn("--- PASS in 2 executed targets", summary)
        self.assertNotIn("no --- PASS line", summary)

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
        self.statuses(second="FAILED")
        result, summary = self.summarize()
        self.assertEqual(result.returncode, 1, result.stderr + summary)
        self.assertIn("Targets that failed otherwise:", summary)

    def test_long_control_logs_keep_the_own_failure_and_witness(self):
        controls = self.control(f"=== RUN   {TEST}\n\x0f    fixture_test.go:42: expected witness\x0e\n--- FAIL: {TEST} (0.01s)\n{PADDING}")
        result, summary = self.summarize(controls)
        self.assertEqual(result.returncode, 0, result.stderr + summary)
        self.assertIn(": FAIL; fails on the prescribed assertion: yes", summary)

    def test_control_rejects_unprescribed_assertions_and_failed_roots(self):
        witness = f"=== RUN   {TEST}\n\x0f    fixture_test.go:42: expected witness\x0e\n--- FAIL: {TEST} (0.01s)\n"
        for extra in (
            "\x0f    fixture_test.go:43: unrelated assertion\x0e\n",
            "=== RUN   TestOther\n\x0f    fixture_test.go:42: expected witness\x0e\n--- FAIL: TestOther (0.01s)\n",
            "--- FAIL: TestOther (0.01s)\n",
        ):
            with self.subTest(extra=extra):
                result, summary = self.summarize(self.control(witness + extra))
                self.assertEqual(result.returncode, 1, result.stderr + summary)
                self.assertIn("Unprescribed control failure", summary)

    def test_control_rejects_target_failures_beside_its_prescribed_witness(self):
        witness = f"=== RUN   {TEST}\n\x0f    fixture_test.go:42: expected witness\x0e\n--- FAIL: {TEST} (0.01s)\n"
        for failure in (
            "panic: test timed out after 1m0s",
            "fatal error: all goroutines are asleep - deadlock!",
            "WARNING: DATA RACE",
            "case cap: the prescribed test exceeded its allowance",
            "database_skips=1",
            "database_skips=UNKNOWN",
            "wrapper.sh: the inner failed (status 7)",
            "ERROR: target failed to build",
        ):
            with self.subTest(failure=failure):
                result, summary = self.summarize(self.control(witness + failure + "\n"))
                self.assertEqual(result.returncode, 1, result.stderr + summary)
                self.assertIn(failure, summary)

    def test_control_rejects_an_unrelated_failed_executed_target(self):
        controls = self.control(f"=== RUN   {TEST}\n\x0f    fixture_test.go:42: expected witness\x0e\n--- FAIL: {TEST} (0.01s)\n")
        self.write("control-fixture/targets.txt", f"//{PACKAGE}:api_test\n//{PACKAGE}:api_test_shard_2\n")
        self.write("control-fixture.log", f"//{PACKAGE}:api_test FAILED in 0.1s\n//{PACKAGE}:api_test_shard_2 FAILED in 0.1s\n")
        self.write("control-fixture/api_test_shard_2/test.log", "=== RUN   TestOther\n--- FAIL: TestOther (0.01s)\n")
        self.write("control-fixture/api_test_shard_2/test.outputs/shard-tests.txt", "TestOther\n")
        result, summary = self.summarize(controls)
        self.assertEqual(result.returncode, 1, result.stderr + summary)
        self.assertIn("api_test_shard_2", summary)

    def test_control_accepts_a_multiline_framed_prescribed_assertion(self):
        controls = self.control(
            f"=== RUN   {TEST}\n\x0f    fixture_test.go:42: expected witness\n"
            "ERROR: relation does not exist\n    PostgreSQL detail on a continuation line\x0e\n"
            f"--- FAIL: {TEST} (0.01s)\nFAIL\n"
        )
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
                self.statuses(second="FAILED")
                result, summary = self.summarize()
                self.assertEqual(result.returncode, 1, result.stderr + summary)
                self.assertIn("Targets that failed otherwise:", summary)
                self.assertIn(failure.strip(), summary)

    def test_empty_census_needs_its_own_no_completed_test_diagnostic(self):
        self.write("positive/api_test_shard_2/test.log", "wrapper.sh: the inner failed (status 7)\n" + PADDING)
        self.statuses(second="FAILED")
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

    def test_missing_duplicate_or_unknown_executed_targets_fail(self):
        for value in ("", f"//{PACKAGE}:api_test\n" * 2, f"//{PACKAGE}:api_test_shard_99\n"):
            with self.subTest(value=value):
                self.write("positive/targets.txt", value)
                result, summary = self.summarize()
                self.assertEqual(result.returncode, 1, result.stderr + summary)

    def test_missing_run_duplicate_pass_membership_and_selected_skip_fail(self):
        for log, membership in (
            (self.passing().replace(f"=== RUN   {TEST}", "=== RUN   TestOther"), TEST + "\n"),
            (self.passing() + f"--- PASS: {TEST} (0.01s)\n", TEST + "\n"),
            (self.passing(), TEST + "\n" + TEST + "\n"),
            (self.passing() + f"--- SKIP: {TEST}/child (0.01s)\n", TEST + "\n"),
        ):
            with self.subTest(log=log, membership=membership):
                self.write("positive/api_test/test.log", log)
                self.write("positive/api_test/test.outputs/shard-tests.txt", membership)
                result, summary = self.summarize()
                self.assertEqual(result.returncode, 1, result.stderr + summary)

    def test_failed_collection_or_mutation_restore_cannot_pass(self):
        controls = self.control(f"=== RUN   {TEST}\n    fixture_test.go:42: expected witness\n--- FAIL: {TEST} (0.01s)\n")
        for path, good, bad in (
            ("positive/collect.exit", "0\n", "1\n"),
            ("control-fixture/collect.exit", "0\n", "1\n"),
            ("control-fixture/raw.exit", "3\n", "2\n"),
            ("control-fixture/restore.exit", "0\n", "2\n"),
        ):
            with self.subTest(path=path):
                self.write(path, bad)
                result, summary = self.summarize(controls)
                self.assertEqual(result.returncode, 1, result.stderr + summary)
                self.write(path, good)

    def test_zero_database_skips_is_not_an_error_diagnostic(self):
        self.write("positive/api_test/test.log", self.passing() + "database_skips=0\n")
        self.statuses(first="FAILED")
        result, summary = self.summarize()
        self.assertEqual(result.returncode, 1, result.stderr + summary)
        self.assertNotIn("target: database_skips=0", summary)


class SelectionTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        path = SCRIPT.with_name("selection.py")
        spec = importlib.util.spec_from_file_location("native_selection", path)
        cls.selection = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(cls.selection)

    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="native-selection-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.labels = [f"//{PACKAGE}:api_test", f"//{PACKAGE}:api_test_shard_2"]
        self.members = [["TestA", "TestC", "TestExcluded"], ["TestB", "TestD"]]
        self.catalog = {
            "head": HEAD,
            "targets": [
                {"label": label, "members": members, "run": None, "skip": ["TestExcluded"]}
                for label, members in zip(self.labels, self.members)
            ],
        }

    def test_one_root_two_roots_one_owner_and_two_owners(self):
        for names, expected in (
            (["TestA"], [(self.labels[0], "^(TestC|TestExcluded)$")]),
            (["TestA", "TestC"], [(self.labels[0], "^(TestExcluded)$")]),
            (["TestA", "TestB"], [
                (self.labels[0], "^(TestC|TestExcluded)$"),
                (self.labels[1], "^(TestD|TestExcluded)$"),
            ]),
        ):
            with self.subTest(names=names):
                plan = self.selection.select(self.catalog, names)
                self.assertEqual([(row["label"], row["skip"]) for row in plan], expected)
                self.assertTrue(all(all("test.run" not in arg for arg in row["args"]) for row in plan))

    def test_declared_inclusion_and_exclusion_cannot_be_overridden(self):
        self.catalog["targets"][0]["run"] = ["TestC"]
        for name in ("TestA", "TestExcluded"):
            with self.subTest(name=name), self.assertRaises(ValueError):
                self.selection.select(self.catalog, [name])
        self.assertEqual(self.selection.select(self.catalog, ["TestC"])[0]["roots"], ["TestC"])

    def test_empty_unknown_duplicate_and_subtest_requests_are_refused(self):
        for names in ([], ["TestUnknown"], ["TestA", "TestA"], ["TestA/child"], ["Test.*"]):
            with self.subTest(names=names), self.assertRaises(ValueError):
                self.selection.select(self.catalog, names)

    def test_missing_duplicate_and_unknown_partition_membership_is_refused(self):
        for members in (
            [["TestA"], ["TestA"]],
            [["TestA", "TestA"], ["TestB"]],
            [["TestA/child"], ["TestB"]],
            [[], ["TestB"]],
        ):
            with self.subTest(members=members):
                for row, listed in zip(self.catalog["targets"], members):
                    row["members"] = listed
                with self.assertRaises(ValueError):
                    self.selection.select(self.catalog, ["TestA"])

    def test_oversized_single_argument_and_total_argv_are_refused(self):
        for argv, single, total in ((["x" * 128], 128, 4096), (["x" * 40] * 8, 128, 256)):
            with self.subTest(argv=argv), self.assertRaises(ValueError):
                self.selection.check_argv(argv, {}, single_limit=single, total_limit=total, reserve=0)
        self.selection.check_argv(["-test.skip=^(TestB|TestC)$"], {}, single_limit=128, total_limit=4096, reserve=0)
        plan = [{"label": self.labels[0], "args": ["-test.skip=" + "x" * 131072]}]
        (self.root / "positive-plan.json").write_text(json.dumps(plan))
        with self.assertRaises(ValueError):
            self.selection.preflight(self.root, ["never-launched"])
        self.assertFalse((self.root / "api_test").exists())

    def test_native_census_and_configured_arguments_must_agree(self):
        records = []
        for index, label in enumerate(self.labels):
            records.append({"rule": {"name": label, "attribute": [
                {"name": "args", "stringListValue": [
                    "300", "$(rootpath :service)", "--shard", str(index), "2",
                    "$(rootpath :api_test_inner)", "-test.skip", "^(TestExcluded)$$",
                ]},
            ]}})
        query = records
        lines = [
            f"shard-partition-check: shard {index + 1} of 2 (TEST_SHARD_INDEX={index}): {len(members)} tests"
            for index, members in enumerate(self.members)
        ]
        lines += [
            f"shard-partition-check: deal {index + 1} {name}"
            for index, members in enumerate(self.members) for name in members
        ]
        lines += ["shard-partition-check: total: 5 tests declared, 5 listed over 2 shards",
                  "shard-partition-check: each of the 5 tests runs in exactly one of the 2 shards"]
        catalog = self.selection.native_catalog(self.labels, query, "\n".join(lines), HEAD)
        self.assertEqual(catalog, self.catalog)
        for body in ("\n".join(lines[:-1]), "\n".join(lines + [lines[2]]),
                     "\n".join(lines).replace("deal 2 TestD", "deal 2 TestA")):
            with self.subTest(body=body), self.assertRaises(ValueError):
                self.selection.native_catalog(self.labels, query, body, HEAD)
        for pattern in ("TestA", "^(TestA/child)$", "^(Test.*)$", "^()$"):
            with self.subTest(pattern=pattern), self.assertRaises(ValueError):
                self.selection.whole_roots(pattern)
        records[0]["rule"]["attribute"][0]["stringListValue"][3] = "1"
        with self.assertRaises(ValueError):
            self.selection.native_catalog(self.labels, query, "\n".join(lines), HEAD)
        records[0]["rule"]["attribute"][0]["stringListValue"][3] = "0"
        records[0]["rule"]["attribute"].append({
            "name": "env", "stringDictValue": [{"key": "TESTBRIDGE_TEST_ONLY", "value": "^TestA$"}],
        })
        with self.assertRaises(ValueError):
            self.selection.native_catalog(self.labels, query, "\n".join(lines), HEAD)

    def test_bep_referenced_auxiliary_outputs_are_copied_with_unavailable_bytes_explicit(self):
        source, run = self.root / "source", self.root / "run"
        source.mkdir()
        run.mkdir()
        outputs = []
        for name in ("test.log", "test.xml", "test.outputs/inner.log",
                     "test.outputs/casecap/go-1.jsonl", "test.outputs/services-start.jsonl",
                     "test.outputs/postgres-1.log", "test.outputs/declared-tests.txt",
                     "test.outputs/shard-tests.txt"):
            path = source / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(name + "\n")
            outputs.append({"name": name, "uri": path.as_uri()})
        outputs.append({"name": "test.outputs/unavailable.log", "uri": "bytestream://unavailable"})
        event = {"id": {"testResult": {"label": self.labels[0], "run": 1, "shard": 1, "attempt": 1}},
                 "testResult": {"testActionOutput": outputs, "status": "PASSED"}}
        summary = {"id": {"testSummary": {"label": self.labels[0]}}, "testSummary": {"overallStatus": "PASSED"}}
        (run / "bep.json").write_text(json.dumps(event) + "\n" + json.dumps(summary) + "\n")
        receipt = self.selection.collect(run, self.labels[0], HEAD)
        self.assertTrue(receipt["errors"])
        for item in outputs[:-1]:
            self.assertEqual((run / "api_test" / item["name"]).read_text(), item["name"] + "\n")
        self.assertEqual(receipt["outputs"][-1]["available"], False)
        self.assertFalse((run / "api_test/test.outputs/unavailable.log").exists())
        self.assertEqual(receipt["head"], HEAD)

    def test_per_target_execution_retains_raw_precedence_commands_and_real_membership(self):
        plan = self.selection.select(self.catalog, ["TestA", "TestB"])
        binary = self.root / "bazel"
        binary.write_text(
            f"#!{sys.executable}\n"
            "import json, sys\n"
            "from pathlib import Path\n"
            "bep = Path(next(arg.split('=', 1)[1] for arg in sys.argv if arg.startswith('--build_event_json_file=')))\n"
            "label = sys.argv[-1]\n"
            "second = label.endswith('_shard_2')\n"
            "source = bep.parent / 'source'\n"
            "(source / 'test.outputs').mkdir(parents=True)\n"
            "members = ['TestB', 'TestD'] if second else ['TestA', 'TestC', 'TestExcluded']\n"
            "declared = ['TestA', 'TestB', 'TestC', 'TestD', 'TestExcluded']\n"
            "(source / 'test.log').write_text('retained native log\\n')\n"
            "(source / 'test.outputs/shard-tests.txt').write_text('\\n'.join(members) + '\\n')\n"
            "(source / 'test.outputs/declared-tests.txt').write_text('\\n'.join(declared) + '\\n')\n"
            "outputs = [{'name':str(path.relative_to(source)), 'uri':path.as_uri()} for path in source.rglob('*') if path.is_file()]\n"
            "event = {'id':{'testResult':{'label':label, 'run':1, 'shard':1, 'attempt':1}}, 'testResult':{'testActionOutput':outputs}}\n"
            "summary = {'id':{'testSummary':{'label':label}}, 'testSummary':{'overallStatus':'FAILED'}}\n"
            "bep.write_text(json.dumps(event) + '\\n' + json.dumps(summary) + '\\n')\n"
            "print(label + ' FAILED')\n"
            "sys.exit(1 if second else 3)\n"
        )
        binary.chmod(0o700)
        run = self.root / "execution"
        path = self.root / "plan.json"
        path.write_text(json.dumps(plan))
        result = subprocess.run(
            [sys.executable, "-B", str(SCRIPT.with_name("selection.py")), "execute",
             str(path), str(run), HEAD, "--", str(binary)],
            text=True, capture_output=True, timeout=10,
        )
        self.assertEqual(result.returncode, 1, result.stderr + result.stdout)
        self.assertEqual((run / "raw.exit").read_text(), "1\n")
        self.assertEqual((run / "collect.exit").read_text(), "0\n")
        self.assertEqual((run / "targets.txt").read_text(), "\n".join(self.labels) + "\n")
        for label, code in zip(self.labels, (3, 1)):
            command = run / label.rsplit(":", 1)[1] / "command"
            self.assertEqual((command / "raw.exit").read_text(), str(code) + "\n")
            argv = json.loads((command / "argv.json").read_text())
            self.assertEqual(argv[-1], label)
            self.assertTrue(any(arg.startswith("--test_arg=-test.skip=^(") for arg in argv))
            self.assertFalse(any("test.run" in arg for arg in argv))
            self.assertTrue((command / "bep.json").is_file())
            self.assertEqual(json.loads((command / "collection.json").read_text())["head"], HEAD)

    def test_real_wrapper_selection_and_collector_keep_native_lists_and_subtests(self):
        wrapper_root = Path(os.environ["NATIVE_WRAPPER_ROOT"])
        wrapper = wrapper_root / "bazel/go/wrapper.sh"
        inner = self.root / "inner"
        inner.write_text(
            f"#!{sys.executable}\n"
            "import json, os, re, sys\n"
            "names = ['TestA', 'TestB', 'TestC', 'TestD', 'TestExcluded']\n"
            "if os.environ.get('TEST_TOTAL_SHARDS', '0') != '0':\n"
            "    names = [name for index, name in enumerate(names) if index % 2 == int(os.environ['TEST_SHARD_INDEX'])]\n"
            "if sys.argv[1:2] == ['-test.list']:\n"
            "    print('\\n'.join(names)); sys.exit(0)\n"
            "skip = ''\n"
            "for index, arg in enumerate(sys.argv[1:], 1):\n"
            "    if arg == '-test.skip': skip = sys.argv[index + 1]\n"
            "    elif arg.startswith('-test.skip='): skip = arg.split('=', 1)[1]\n"
            "names = [name for name in names if not skip or not re.search(skip, name)]\n"
            "with open(os.environ['LEGION_GO_CASE_RECORD'], 'w') as record:\n"
            "    for name in names:\n"
            "        print('=== RUN   ' + name)\n"
            "        print('=== RUN   ' + name + '/child')\n"
            "        print('--- PASS: ' + name + '/child (0.01s)')\n"
            "        print('--- PASS: ' + name + ' (0.01s)')\n"
            "        record.write(json.dumps({'case':name, 'status':'pass', 'seconds':0.01}) + '\\n')\n"
            "    record.write('{\"complete\":true}\\n')\n"
        )
        checker = self.root / "check"
        checker.write_text(
            f"#!{sys.executable}\n"
            "import json, sys\n"
            "from pathlib import Path\n"
            "rows = [json.loads(line) for line in Path(sys.argv[-1]).read_text().splitlines()]\n"
            "sys.exit(0 if rows[-1] == {'complete':True} and len(rows) >= 2 else 1)\n"
        )
        inner.chmod(0o700)
        checker.chmod(0o700)
        check = self.root / "selection-check"
        check.write_text(
            f"#!{sys.executable}\n"
            "import os, sys\n"
            "from pathlib import Path\n"
            "assert os.environ['TEST_TOTAL_SHARDS'] == '2'\n"
            "assert os.environ['TEST_SHARD_INDEX'] == '0'\n"
            "assert not os.environ.get('LEGION_GO_SHARD_FILTER')\n"
            "assert Path(os.environ['GO_TEST_SHARD_TESTS']).read_text() == 'TestA\\nTestC\\nTestExcluded\\n'\n"
            "assert sys.argv[-1] == '-test.skip=^(TestC|TestExcluded)$'\n"
            "Path(os.environ['TEST_TMPDIR'], 'selection-check-ran').write_text('checked\\n')\n"
        )
        check.chmod(0o700)
        outputs = self.root / "outputs"
        (outputs / "casecap").mkdir(parents=True)
        env = dict(os.environ, TEST_TOTAL_SHARDS="0", TEST_TMPDIR=str(self.root),
                   TEST_UNDECLARED_OUTPUTS_DIR=str(outputs), TEST_SRCDIR=str(self.root),
                   LEGION_CASE_CAPS="default", LEGION_CASE_CAP_TARGET=self.labels[0],
                   LEGION_CASE_CAP_CHECK="check", LEGION_GO_TARGET_ARG_COUNT="2",
                   TESTBRIDGE_TEST_ONLY="")
        planned = self.selection.select(self.catalog, ["TestA"])[0]
        result = subprocess.run(["sh", str(wrapper), "--shard", "0", "2", "--check", str(check),
                                 str(inner), "-test.skip", "^(TestExcluded)$", *planned["args"]],
                                env=env, text=True, capture_output=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertEqual((self.root / "selection-check-ran").read_text(), "checked\n")
        self.assertIn("--- PASS: TestA/child ", result.stdout)
        self.assertNotIn("=== RUN   TestC", result.stdout)
        self.assertNotIn("=== RUN   TestExcluded", result.stdout)
        self.assertEqual((outputs / "shard-tests.txt").read_text(), "TestA\nTestC\nTestExcluded\n")
        bypass = self.root / "bypass"
        (bypass / "casecap").mkdir(parents=True)
        bypass_env = dict(env, TEST_UNDECLARED_OUTPUTS_DIR=str(bypass))
        subprocess.run(["sh", str(wrapper), "--shard", "0", "2", str(inner),
                        "-test.skip", "^(TestExcluded)$", "-test.run=^(TestA)$"],
                       env=bypass_env, text=True, capture_output=True, timeout=10)
        self.assertFalse((bypass / "shard-tests.txt").exists())
        self.assertFalse((bypass / "declared-tests.txt").exists())
        self.assertEqual((outputs / "declared-tests.txt").read_text(), "TestA\nTestB\nTestC\nTestD\nTestExcluded\n")
        out = self.root / "proof"
        target = out / "positive/api_test"
        target.mkdir(parents=True)
        shutil.copytree(outputs, target / "test.outputs")
        (target / "test.log").write_text(result.stdout)
        names = self.root / "names.txt"
        names.write_text("TestA\tfixture\n")
        (out / "targets.txt").write_text("\n".join(self.labels) + "\n")
        (out / "positive/targets.txt").write_text(self.labels[0] + "\n")
        (out / "positive/raw.exit").write_text("0\n")
        (out / "positive/collect.exit").write_text("0\n")
        (out / "positive.log").write_text(self.labels[0] + " PASSED\n")
        (out / "steps.tsv").write_text("deal\texit 0\npositive\texit 0\n")
        (out / "positive/command.txt").write_text("fixture wrapper\n")
        deal = out / "deal/api_test_shards_test"
        deal.mkdir(parents=True)
        (deal / "test.log").write_text("shard-partition-check: deal 1 TestA\n")
        (out / "deal/raw.exit").write_text("0\n")
        (out / "deal/collect.exit").write_text("0\n")
        result = subprocess.run(["bash", str(SCRIPT), str(out), HEAD, str(names)],
                                text=True, capture_output=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        (target / "test.log").write_text("--- PASS: TestA (0.01s)\n")
        rejected = subprocess.run(["bash", str(SCRIPT), str(out), HEAD, str(names)],
                                  text=True, capture_output=True, timeout=10)
        self.assertEqual(rejected.returncode, 1, rejected.stderr + rejected.stdout)



if __name__ == "__main__":
    unittest.main()
