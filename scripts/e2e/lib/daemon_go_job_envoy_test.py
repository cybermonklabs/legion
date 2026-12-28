import importlib.util
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[3]
LIB = ROOT / "scripts/e2e/lib"
sys.path[:0] = [str(LIB), str(ROOT / "bazel"), str(ROOT / "bazel/go")]
from bazel_patterns import RuleGraph
from daemon_go_job_test_selection import selectors
import go_name_lists

spec = importlib.util.spec_from_file_location("daemon_go_job_envoy", LIB / "daemon-go-job-envoy.py")
envoy = importlib.util.module_from_spec(spec)
spec.loader.exec_module(envoy)

PACKAGE = "packages/envoy/internal/dispatch/fixture"
LABEL = f"//{PACKAGE}"
MODULE = "example.com/envoy"
IMPORT = f"{MODULE}/internal/dispatch/fixture"
MEASUREMENT = "TestMeasurement"
ORDINARY = "TestOrdinary"
ORDINARY_SKIP = "TestOrdinarySkip"
LEGACY = "TestLegacy"


def rule(name, kind, **attributes):
    attrs = []
    for key, value in attributes.items():
        field = "stringValue" if isinstance(value, str) else "stringListValue"
        attrs.append({"name": key, field: value})
    return json.dumps({"type": "RULE", "rule": {
        "name": f"{LABEL}:{name}", "ruleClass": kind, "attribute": attrs,
    }})


def graph(*, ci_skip="^(TestMeasurement|TestLegacy)$", measurement_run="^TestMeasurement$", extra=()):
    return RuleGraph([
        rule("fixture_test", "go_test", args=["-test.skip", ci_skip], srcs=[f"{LABEL}:fixture_test.go"]),
        rule("measurements", "sh_binary", srcs=["//bazel/go:by-hand.sh"],
             data=[f"{LABEL}:measurements_binary"],
             args=["$(rootpath :measurements_binary)", "-test.paniconexit0", "-test.v", "-test.run", measurement_run]),
        rule("measurements_binary", "go_test_binary", srcs=[f"{LABEL}:fixture_test.go"]),
        rule("legacy_test", "go_test", tags=["manual", "ci-excluded"], args=["-test.run", "^TestLegacy$"]),
        *extra,
    ])


class EnvoySkipPolicyTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        previous = Path.cwd()
        os.chdir(self.root)
        self.addCleanup(os.chdir, previous)
        directory = Path(PACKAGE)
        directory.mkdir(parents=True)
        (directory / "BUILD.bazel").touch()
        (directory / "fixture_test.go").write_text(
            "package fixture\n\nimport \"testing\"\n\n"
            "func TestMeasurement(t *testing.T) {}\n"
            "func TestOrdinary(t *testing.T) {}\n"
            "func TestOrdinarySkip(t *testing.T) {}\n"
            "func TestLegacy(t *testing.T) {}\n"
        )
        checker = self.root / envoy.CHECKER
        checker.parent.mkdir(parents=True, exist_ok=True)
        checker.write_text("EXPECTED_SKIPS=''\n")
        go_name_lists.problems.clear()
        self.addCleanup(go_name_lists.problems.clear)

    def selection(self, inventory=None, *, names=None, allowances=(), whole=True):
        if inventory is None:
            inventory = graph()
        if names is None:
            names = {MEASUREMENT, ORDINARY, LEGACY}
        with patch.object(envoy.RuleGraph, "load", return_value=inventory):
            return envoy.target_selection(Path(PACKAGE), set(names), set(allowances), whole)

    def judge(self, events, *, selected=None, whole=True):
        log = self.root / "events.jsonl"
        log.write_text("".join(json.dumps({"Package": IMPORT, **event}) + "\n" for event in events))
        if selected is None:
            selected = {MEASUREMENT, ORDINARY, LEGACY}
        with patch.object(envoy.RuleGraph, "load", return_value=graph()):
            return envoy.judge(log, MODULE, set(selected), whole)

    def test_target_selection_uses_public_selectors_and_preserves_ci_ownership(self):
        owners = {MEASUREMENT: f"{LABEL}:measurements", LEGACY: f"{LABEL}:legacy_test"}
        self.assertEqual(self.selection(), (owners, {MEASUREMENT, LEGACY}))
        self.assertEqual(
            self.selection(graph(measurement_run="^(TestMeasurement|TestOrdinary)$")),
            (owners, {MEASUREMENT, LEGACY}),
        )
        self.assertEqual(
            self.selection(graph(ci_skip="^TestLegacy$")),
            ({LEGACY: f"{LABEL}:legacy_test"}, {LEGACY}),
        )
        self.assertEqual(self.selection(names={ORDINARY}, whole=False), ({}, set()))
        self.assertEqual(
            self.selection(names={MEASUREMENT}, whole=False),
            ({MEASUREMENT: f"{LABEL}:measurements"}, {MEASUREMENT}),
        )

    def test_whole_package_allowances_keep_measurements_out_of_the_ordinary_selection(self):
        self.assertEqual(
            self.selection(names={ORDINARY}, allowances={MEASUREMENT}),
            ({MEASUREMENT: f"{LABEL}:measurements"}, {MEASUREMENT}),
        )
        self.assertEqual(
            self.selection(names={ORDINARY}, allowances={MEASUREMENT}, whole=False),
            ({}, set()),
        )

    def test_legacy_excluded_wrappers_keep_their_public_ownership(self):
        inventory = RuleGraph([
            rule("fixture_test", "go_test", args=["-test.skip", "^TestLegacy$"]),
            rule("legacy_test", "sh_test", tags=["manual", "ci-excluded"],
                 data=[f"{LABEL}:legacy_inner"],
                 args=["$(rootpath :legacy_inner)", "-test.run", "^TestLegacy$"]),
            rule("legacy_inner", "go_test_binary", tags=["ci-inner"]),
        ])
        self.assertEqual(
            self.selection(inventory),
            ({LEGACY: f"{LABEL}:legacy_test"}, {LEGACY}),
        )

    def test_whole_package_measurement_skips_keep_public_owner_and_reason(self):
        result = self.judge([
            {"Action": "run", "Test": ORDINARY},
            {"Action": "pass", "Test": ORDINARY},
            {"Action": "run", "Test": MEASUREMENT},
            {"Action": "output", "Test": MEASUREMENT, "Output": "    fixture_test.go:12: needs seeded database\n"},
            {"Action": "skip", "Test": MEASUREMENT},
            {"Action": "pass"},
        ])
        self.assertEqual(result, {"status": 0, "tests": [{
            "package": IMPORT, "test": MEASUREMENT, "target": f"{LABEL}:measurements",
            "reason": "needs seeded database", "disposition": "opt-in-skip",
        }]})

    def test_whole_package_measurement_only_skip_needs_no_ordinary_report(self):
        self.assertEqual(self.judge(
            [{"Action": "run", "Test": MEASUREMENT}, {"Action": "skip", "Test": MEASUREMENT}],
            selected={MEASUREMENT},
        ), {"status": 0, "tests": [{
            "package": IMPORT, "test": MEASUREMENT, "target": f"{LABEL}:measurements",
            "reason": "Go did not report a skip reason", "disposition": "opt-in-skip",
        }]})

    def test_explicit_measurement_skip_fails_even_without_an_ordinary_case(self):
        for include_ordinary in (False, True):
            with self.subTest(include_ordinary=include_ordinary):
                events = [{"Action": "run", "Test": MEASUREMENT}, {"Action": "skip", "Test": MEASUREMENT}]
                selected = {MEASUREMENT}
                if include_ordinary:
                    events.append({"Action": "pass", "Test": ORDINARY})
                    selected.add(ORDINARY)
                result = self.judge(events, selected=selected, whole=False)
                self.assertEqual(result["status"], 1)
                self.assertEqual(result["tests"][0]["target"], f"{LABEL}:measurements")
                self.assertEqual(result["tests"][0]["disposition"], "opt-in-skip")

    def test_successful_explicit_measurement_keeps_its_opt_in_attribution(self):
        self.assertEqual(self.judge(
            [{"Action": "run", "Test": MEASUREMENT}, {"Action": "pass", "Test": MEASUREMENT}],
            selected={MEASUREMENT}, whole=False,
        ), {"status": 0, "tests": [{
            "package": IMPORT, "test": MEASUREMENT, "target": f"{LABEL}:measurements",
            "reason": "", "disposition": "opt-in",
        }]})

    def test_measurement_subtest_skip_does_not_reject_a_passing_top_level_test(self):
        skipped = f"{MEASUREMENT}/needs_rows"
        passed = f"{MEASUREMENT}/empty_rows"
        for whole in (False, True):
            with self.subTest(whole=whole):
                self.assertEqual(self.judge([
                    {"Action": "run", "Test": MEASUREMENT},
                    {"Action": "run", "Test": skipped},
                    {"Action": "output", "Test": skipped, "Output": "        fixture_test.go:20: needs seeded rows\n"},
                    {"Action": "skip", "Test": skipped},
                    {"Action": "run", "Test": passed},
                    {"Action": "pass", "Test": passed},
                    {"Action": "pass", "Test": MEASUREMENT},
                    {"Action": "pass"},
                ], selected={MEASUREMENT}, whole=whole), {"status": 0, "tests": [
                    {"package": IMPORT, "test": skipped, "target": f"{LABEL}:measurements",
                     "reason": "needs seeded rows", "disposition": "opt-in-skip"},
                    {"package": IMPORT, "test": MEASUREMENT, "target": f"{LABEL}:measurements",
                     "reason": "", "disposition": "opt-in"},
                ]})

    def test_top_level_measurement_skip_beside_a_subtest_skip_fails_only_an_explicit_selection(self):
        skipped = f"{MEASUREMENT}/needs_rows"
        for whole, status in ((False, 1), (True, 0)):
            with self.subTest(whole=whole):
                self.assertEqual(self.judge([
                    {"Action": "run", "Test": MEASUREMENT},
                    {"Action": "run", "Test": skipped},
                    {"Action": "skip", "Test": skipped},
                    {"Action": "skip", "Test": MEASUREMENT},
                    {"Action": "pass"},
                ], selected={MEASUREMENT}, whole=whole), {"status": status, "tests": [
                    {"package": IMPORT, "test": skipped, "target": f"{LABEL}:measurements",
                     "reason": "Go did not report a skip reason", "disposition": "opt-in-skip"},
                    {"package": IMPORT, "test": MEASUREMENT, "target": f"{LABEL}:measurements",
                     "reason": "Go did not report a skip reason", "disposition": "opt-in-skip"},
                ]})

    def test_an_ordinary_skip_beside_an_ordinary_pass_is_rejected(self):
        for whole in (False, True):
            with self.subTest(whole=whole):
                self.assertEqual(self.judge([
                    {"Action": "run", "Test": ORDINARY},
                    {"Action": "pass", "Test": ORDINARY},
                    {"Action": "run", "Test": ORDINARY_SKIP},
                    {"Action": "output", "Test": ORDINARY_SKIP, "Output": "    fixture_test.go:8: needs a database\n"},
                    {"Action": "skip", "Test": ORDINARY_SKIP},
                    {"Action": "pass"},
                ], selected={ORDINARY, ORDINARY_SKIP}, whole=whole), {"status": 0, "tests": [{
                    "package": IMPORT, "test": ORDINARY_SKIP, "target": None,
                    "reason": "needs a database", "disposition": "rejected",
                }]})

    def test_ordinary_missing_allowance_still_fails_the_policy(self):
        envoy.CHECKER.write_text(f"EXPECTED_SKIPS='{IMPORT} TestAllowed fixture allowance'\n")
        self.assertEqual(self.judge(
            [{"Action": "pass", "Test": ORDINARY}],
            selected={ORDINARY, "TestAllowed"}, whole=False,
        )["status"], 1)

    def test_json_rows_of_the_table_allow_a_skip_and_leave_out_an_absent_opt_in_test(self):
        envoy.CHECKER.write_text(
            f"EXPECTED_SKIPS='[\"{IMPORT}\", \"{ORDINARY_SKIP}\", \"needs a database\"]\n"
            f"[\"{IMPORT}\", \"{MEASUREMENT}\", \"needs seeded database\"]'\n"
        )
        self.assertEqual(self.judge([
            {"Action": "run", "Test": ORDINARY},
            {"Action": "pass", "Test": ORDINARY},
            {"Action": "run", "Test": ORDINARY_SKIP},
            {"Action": "output", "Test": ORDINARY_SKIP, "Output": "    fixture_test.go:8: needs a database\n"},
            {"Action": "skip", "Test": ORDINARY_SKIP},
            {"Action": "pass"},
        ], selected={ORDINARY, ORDINARY_SKIP}), {"status": 0, "tests": [{
            "package": IMPORT, "test": ORDINARY_SKIP, "target": None,
            "reason": "needs a database", "disposition": "allowed",
        }]})

    def test_measurements_are_not_ordinary_capability_routes(self):
        inventory = graph(extra=[rule(
            "docker_test", "go_test", tags=["requires-docker"],
            srcs=[f"{LABEL}:fixture_test.go"], args=["-test.run", "^TestOrdinary$"],
        )])
        routes = selectors(inventory, nats=False)[LABEL]
        self.assertEqual([route["label"] for route in routes], [f"{LABEL}:fixture_test", f"{LABEL}:docker_test"])


if __name__ == "__main__":
    unittest.main()
