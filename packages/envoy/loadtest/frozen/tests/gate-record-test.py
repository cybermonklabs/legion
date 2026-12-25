import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
repository = Path(sys.argv[2]).resolve() if len(sys.argv) > 2 else tools.parents[3]
sys.argv[1:] = []
spec = importlib.util.spec_from_file_location("gate_record", tools / "step1/gate-record.py")
record = importlib.util.module_from_spec(spec)
spec.loader.exec_module(record)
GATE = "TestTheLandingIssuePartsAnswerAsTheReadWithNoForm"
PACKAGE = "packages/envoy/internal/dispatch/api"
FAMILY = "//" + PACKAGE + ":api_test"
TARGET = FAMILY + "_shard_2"
DEDICATED = "//" + PACKAGE + ":api_backlink_landing_test"


def attribute(name, value):
    field = "stringListValue" if isinstance(value, list) else "stringValue"
    return {"name": name, field: value}


def rule(name, kind, **attrs):
    return {"type": "RULE", "rule": {"name": name, "ruleClass": kind,
            "attribute": [attribute(key, value) for key, value in attrs.items()]}}


def graph(skip="^TestOther$", tags=()):
    inner = FAMILY + "_inner"
    runner = FAMILY + "_runner"
    service = FAMILY + "_service"
    args = ["--shard", "1", "3", "$(rootpath :api_test_inner)", "-test.skip", skip]
    return [
        rule(inner, "go_test_binary", tags=["ci-inner"], srcs=["//" + PACKAGE + ":gate_test.go"], race="on"),
        rule(FAMILY, "timed_service_test", service=service, data=[inner],
             args=["300", "$(rootpath :api_test_service)", *args], tags=list(tags), size="medium"),
        rule(runner, "sh_binary", data=[inner]),
        rule(service, "service_test_binary", test=runner, data=[inner], args=args),
        rule(TARGET, "timed_service_test", service=service, data=[inner],
             args=["300", "$(rootpath :api_test_service)", *args], tags=list(tags), size="medium"),
    ]


def dedicated_graph(run="^" + GATE + "$", skip="^TestOther$", tags=(), race="on", package=PACKAGE, wrapper_tag=None):
    inner = "//" + package + ":api_backlink_landing_inner"
    runner = DEDICATED + "_runner"
    service = DEDICATED + "_service"
    tagged = ["--tagged", "landing", wrapper_tag] if wrapper_tag else []
    args = [*tagged, "$(rootpath " + inner + ")", "-test.run", run, "-test.skip", skip]
    return graph(skip="^(TestOther|" + GATE + ")$") + [
        rule(inner, "go_test_binary", tags=["ci-inner"], srcs=["//" + package + ":gate_test.go"], race=race),
        rule(runner, "sh_binary", data=[inner]),
        rule(service, "service_test_binary", test=runner, data=[inner], args=args),
        rule(DEDICATED, "timed_service_test", service=service, data=[inner],
             args=["60", "$(rootpath " + service + ")", *args], tags=list(tags), size="small"),
    ]


class GateRecordTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.root = Path(self.directory.name)
        self.rules = self.root / "rules.jsonl"
        self.partition = self.root / "partition.log"
        self.partition.write_text("shard-partition-check: case " + GATE + ": shard 2 of 3\n")
        self.log = self.root / "test.log"
        self.log.write_text("\x16=== RUN   " + GATE + "\n\x16--- PASS: " + GATE + " (0.01s)\nPASS\n")
        self.bep = self.root / "bep.json"
        self.write_result(TARGET)
        self.write_graph()

    def write_graph(self, **kwargs):
        self.rules.write_text("".join(json.dumps(item) + "\n" for item in graph(**kwargs)))

    def write_dedicated_graph(self, **kwargs):
        self.rules.write_text("".join(json.dumps(item) + "\n" for item in dedicated_graph(**kwargs)))
        self.partition.unlink()
        self.write_result(DEDICATED)

    def write_result(self, target, **kwargs):
        result = {"status": "PASSED", "testActionOutput": [{"name": "test.log", "uri": self.log.as_uri()}], **kwargs}
        self.bep.write_text(json.dumps({"id": {"testResult": {"label": target, "run": 1, "shard": 0, "attempt": 1}}, "testResult": result}) + "\n")

    def read(self):
        return record.assess(repository, self.rules, self.partition, self.bep, self.log)

    def test_native_graph_partition_and_pass(self):
        target, facts, failures = self.read()
        self.assertEqual(target, TARGET)
        self.assertEqual(failures, [])
        self.assertTrue(any("medium" in fact and "small" in fact for fact in facts))

    def test_small_dedicated_gate_needs_no_family_partition(self):
        self.write_dedicated_graph()
        target, facts, failures = self.read()
        self.assertEqual(target, DEDICATED)
        self.assertEqual(failures, [])
        self.assertTrue(any(fact.startswith("size ['small']") for fact in facts), facts)

    def test_dedicated_target_and_passed_bep_do_not_replace_the_case_pass(self):
        self.write_dedicated_graph()
        self.log.write_text("PASS\n")
        target, _, failures = self.read()
        self.assertEqual(target, DEDICATED)
        self.assertNotIn(record.SKIP_FAILURE, failures)
        self.assertTrue(any("exactly one RUN and PASS" in failure for failure in failures), failures)
        self.assertFalse(any("BEP must hold" in failure for failure in failures), failures)

    def test_dedicated_gate_identity_survives_wrong_run_or_skip(self):
        for run, skip in (("^TestArchitectureNotes$", "^TestOther$"),
                          ("^" + GATE + "$", "^" + GATE + "$"),
                          ("^TestArchitectureNotes$", "^" + GATE + "$")):
            with self.subTest(run=run, skip=skip):
                self.partition.touch()
                self.write_dedicated_graph(run=run, skip=skip)
                self.log.write_text("=== RUN   TestArchitectureNotes\n--- PASS: TestArchitectureNotes (0.01s)\nPASS\n")
                target, _, failures = self.read()
                self.assertEqual(target, DEDICATED)
                self.assertIn(record.SKIP_FAILURE, failures)
                self.assertTrue(any("exactly one RUN and PASS" in failure for failure in failures), failures)
                self.assertFalse(any("BEP must hold" in failure for failure in failures), failures)
                result = subprocess.run([sys.executable, "-B", str(tools / "step1/gate-record.py"), str(repository),
                                         "--rules", str(self.rules), "--partition-log", str(self.partition),
                                         "--bep", str(self.bep), "--log", str(self.log)], text=True, capture_output=True)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn("GATE-RECORD target " + DEDICATED, result.stdout)
                self.assertIn(record.SKIP_FAILURE, result.stdout)
                self.assertNotIn("GATE-RECORD PASS", result.stdout)

    def test_dedicated_gate_forbidden_literal_tag_is_refused(self):
        self.write_dedicated_graph(tags=["merge-group-excluded"])
        target, _, failures = self.read()
        self.assertEqual(target, DEDICATED)
        self.assertIn("the group route leaves the target out (merge-group-excluded)", failures)

    def test_dedicated_target_requires_an_untagged_race_build_of_the_api_package(self):
        for changed in ({"race": "off"}, {"package": "packages/envoy/internal/dispatch/refs"},
                        {"wrapper_tag": "testhooks"}):
            with self.subTest(changed=changed):
                self.partition.touch()
                self.write_dedicated_graph(**changed)
                with self.assertRaises(ValueError):
                    self.read()

    def test_dedicated_label_without_an_evaluated_go_test_is_not_evidence(self):
        self.rules.write_text(json.dumps(rule(DEDICATED, "filegroup")) + "\n")
        self.write_result(DEDICATED)
        with self.assertRaises(ValueError):
            self.read()

    def test_dedicated_gate_does_not_hide_a_second_explicit_target(self):
        self.write_dedicated_graph()
        with self.rules.open("a") as rules:
            rules.write(json.dumps(rule("//" + PACKAGE + ":second_gate_test", "go_test",
                                        race="on", args=["-test.run", "^" + GATE + "$"],
                                        srcs=["//" + PACKAGE + ":gate_test.go"])) + "\n")
        with self.assertRaisesRegex(ValueError, "more than one explicit race target"):
            self.read()

    def test_declared_skip_remains_a_failure(self):
        self.write_graph(skip="^(TestOther|" + GATE + ")$")
        _, _, failures = self.read()
        self.assertIn("api_test's -test.skip names the gate, and no part's -test.run does", failures)

    def test_current_manual_exclusion_remains_a_failure(self):
        self.write_graph(tags=["manual"])
        _, _, failures = self.read()
        self.assertIn("CI's -manual filter leaves the target out (manual)", failures)

    def test_wrong_bep_target_is_not_evidence(self):
        self.write_result(FAMILY)
        _, _, failures = self.read()
        self.assertTrue(any("one uncached PASSED result" in failure for failure in failures))

    def test_cached_result_is_not_a_fresh_gate_run(self):
        self.write_result(TARGET, cachedLocally=True)
        _, _, failures = self.read()
        self.assertTrue(any("one uncached PASSED result" in failure for failure in failures))

    def test_literal_gate_tag_refusal_survives_ci_leg_removal(self):
        self.write_graph(tags=["merge-group-excluded"])
        _, _, failures = self.read()
        self.assertIn("the group route leaves the target out (merge-group-excluded)", failures)

    def test_missing_skip_duplicate_and_failed_gate_are_refused(self):
        for body in ("PASS\n", "=== RUN   " + GATE + "\n--- SKIP: " + GATE + " (0.01s)\nPASS\n",
                     self.log.read_text() * 2, "=== RUN   " + GATE + "\n--- FAIL: " + GATE + " (0.01s)\nFAIL\n"):
            with self.subTest(body=body):
                self.log.write_text(body)
                _, _, failures = self.read()
                self.assertTrue(any("exactly one RUN and PASS" in failure for failure in failures))

    def test_native_partition_must_name_the_case_once(self):
        for body in ("", self.partition.read_text() * 2, "shard-partition-check: case TestOther: shard 2 of 3\n"):
            with self.subTest(body=body):
                self.partition.write_text(body)
                with self.assertRaises(ValueError):
                    self.read()

    def test_missing_rules_refuses_before_printing_a_pass(self):
        result = subprocess.run([sys.executable, "-B", str(tools / "step1/gate-record.py"), str(repository),
                                 "--rules", str(self.root / "missing"), "--partition-log", str(self.partition),
                                 "--bep", str(self.bep), "--log", str(self.log)], text=True, capture_output=True)
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertNotIn("GATE-RECORD PASS", result.stdout)


unittest.main()
