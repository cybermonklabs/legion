import json
import os
import runpy
import unittest
from pathlib import Path
from unittest.mock import patch

fixtures = runpy.run_path(str(Path(__file__).with_name("daemon-go-job-fixtures.py")))


class FixtureDiscoveryTest(unittest.TestCase):
    def test_fixture_bindings_follow_go_test_rules(self):
        package = "//packages/daemon/cmd/legion"
        rows = [
            ("go_test_binary", "legion_test_inner", "LEGION_TEST_FIXTURE_CLI", "legion_cli_fixture"),
            ("go_test", "plain_test", "LEGION_TEST_FIXTURE_GIT_HOST", "git_host_fixture"),
            ("sh_binary", "helper", "LEGION_TEST_FIXTURE_HELPER", "helper_fixture"),
        ]
        graph = fixtures["RuleGraph"](json.dumps({
            "type": "RULE",
            "rule": {
                "name": f"{package}:{rule}",
                "ruleClass": kind,
                "attribute": [
                    {"name": "data", "stringListValue": [f"{package}:{fixture}"]},
                    {"name": "env", "stringDictValue": [
                        {"key": key, "value": f"$(rlocationpath :{fixture})"},
                    ]},
                ],
            },
        }) for kind, rule, key, fixture in rows)
        notices = []
        with patch.dict(os.environ, clear=True):
            catalogs, _ = fixtures["fixture_labels"](graph, {package}, notices)
        bindings, = fixtures["step_bindings"]([{"./cmd/legion": package}], catalogs, notices)
        with self.subTest("plain Go test"):
            self.assertEqual(bindings.get("LEGION_TEST_FIXTURE_GIT_HOST"),
                             ("//packages/daemon/cmd/legion:git_host_fixture",))
        with self.subTest("non-test rule"):
            self.assertNotIn("LEGION_TEST_FIXTURE_HELPER", bindings)
        with self.subTest("wrapped Go test"):
            self.assertEqual(bindings.get("LEGION_TEST_FIXTURE_CLI"),
                             ("//packages/daemon/cmd/legion:legion_cli_fixture",))
