"""Check the Job's fixture step against a fake rule graph and a fake `bazel` (milliseconds to seconds)."""

import importlib.util
import json
import os
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("daemon_go_job_fixtures", HERE / "daemon-go-job-fixtures.py")
fixtures = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fixtures)

CLI = "//packages/daemon/cmd/legion"
DAEMON = "//packages/daemon/cmd/legiond:legiond"
CLI_ENV = {
    "LEGION_TEST_FIXTURE_CLI": "$(rlocationpath :legion_cli_fixture)",
    "LEGION_TEST_FIXTURE_DAEMON": "$(rlocationpath //packages/daemon/cmd/legiond)",
}
CLI_DATA = [f"{CLI}:legion_cli_fixture", DAEMON]


def rule(name, kind, env, data):
    attrs = [
        {"name": "env", "stringDictValue": [{"key": key, "value": value} for key, value in env.items()]},
        {"name": "data", "stringListValue": data},
    ]
    return json.dumps({"type": "RULE", "rule": {"name": name, "ruleClass": kind, "attribute": attrs}})


def wrapped_cli(env=CLI_ENV, data=CLI_DATA):
    return fixtures.RuleGraph([
        rule(f"{CLI}:legion_test_inner", "go_test_binary", env, data),
        rule(f"{CLI}:legion_test", "service_test", {}, []),
    ])


class FixtureLabelsTest(unittest.TestCase):
    def test_a_wrapped_test_declares_its_fixtures_on_its_inner_binary(self):
        notices = []
        catalogs, relevant = fixtures.fixture_labels(wrapped_cli(), {CLI}, notices)
        self.assertEqual(notices, [])
        self.assertEqual(relevant, {CLI})
        self.assertEqual(
            {key: sorted(labels) for key, labels in catalogs[CLI].items()},
            {"LEGION_TEST_FIXTURE_CLI": [(f"{CLI}:legion_cli_fixture",)],
             "LEGION_TEST_FIXTURE_DAEMON": [(DAEMON,)]},
        )

    def test_each_spelling_of_a_main_repository_label_matches_data(self):
        for spelling in ("//packages/daemon/cmd/legiond", "@//packages/daemon/cmd/legiond",
                         "@@//packages/daemon/cmd/legiond", DAEMON, f"@@{DAEMON}"):
            with self.subTest(spelling=spelling):
                notices = []
                env = {"LEGION_TEST_FIXTURE_DAEMON": f"$(rlocationpath {spelling})"}
                catalogs, _ = fixtures.fixture_labels(wrapped_cli(env, [DAEMON]), {CLI}, notices)
                self.assertEqual(notices, [])
                self.assertEqual(sorted(catalogs[CLI]["LEGION_TEST_FIXTURE_DAEMON"]), [(DAEMON,)])

    def test_a_label_is_written_in_full_form(self):
        cases = {
            ":t": "//x:t", "t": "//x:t", "//a/b": "//a/b:b", "//a:t": "//a:t", "@//a": "//a:a",
            "@@//a:t": "//a:t", "@r//a": "@r//a:a", "@r//:t": "@r//:t", "@r": "@r//:r", "@@r": "@@r//:r",
        }
        for label, want in cases.items():
            with self.subTest(label=label):
                self.assertEqual(fixtures.runfile_label(label, "//x"), want)


FAKE_BAZEL = """\
import json, os, sys, time
with open(os.environ["FAKE_BAZEL_LOG"], "a") as log:
    log.write(json.dumps(sys.argv[1:]) + "\\n")
command = next(arg for arg in sys.argv[1:] if not arg.startswith("-"))
if command == "build":
    time.sleep(float(os.environ.get("FAKE_BAZEL_SLEEP", "0")))
    sys.exit(int(os.environ.get("FAKE_BAZEL_STATUS", "0")))
if command == "info":
    print(os.environ["FAKE_BAZEL_ROOT"])
"""


class BuildOutputsTest(unittest.TestCase):
    targets = [f"{CLI}:legion_cli_fixture", DAEMON]

    def build(self, status=0, sleep=0):
        with tempfile.TemporaryDirectory() as temp:
            fake, log = Path(temp) / "bazel.py", Path(temp) / "argv.jsonl"
            fake.write_text(FAKE_BAZEL)
            settings = {"FAKE_BAZEL_LOG": str(log), "FAKE_BAZEL_ROOT": temp,
                        "FAKE_BAZEL_STATUS": str(status), "FAKE_BAZEL_SLEEP": str(sleep)}
            notices = []
            with mock.patch.dict(os.environ, settings), open(os.devnull, "w") as quiet, \
                    mock.patch.object(sys, "stderr", quiet):
                fixtures.build_outputs([sys.executable, str(fake)], [], self.targets, None, notices)
            builds = [argv for argv in map(json.loads, log.read_text().splitlines()) if argv[0] == "build"]
            return builds, notices

    def test_the_inputs_build_in_parallel_and_the_fixtures_link_one_at_a_time(self):
        builds, notices = self.build()
        self.assertEqual(notices, [])
        self.assertEqual(len(builds), 2)
        first, second = builds
        self.assertIn("--output_groups=compilation_outputs", first)
        self.assertNotIn("--jobs=1", first)
        self.assertIn("--jobs=1", second)
        self.assertNotIn("--output_groups=compilation_outputs", second)
        for argv in builds:
            self.assertIn("--spawn_strategy=local", argv)
            self.assertEqual(argv[-len(self.targets):], self.targets)

    def test_a_failed_build_is_named_in_a_notice(self):
        _, notices = self.build(status=42)
        self.assertEqual(len(notices), 2)
        for notice in notices:
            self.assertIn("exited 42", notice)

    def test_a_build_that_does_not_end_is_stopped_and_named(self):
        with mock.patch.object(fixtures, "BUILD_TIMEOUT", 1, create=True):
            start = time.monotonic()
            _, notices = self.build(sleep=60)
        self.assertLess(time.monotonic() - start, 30)
        self.assertEqual(len(notices), 2)
        for notice in notices:
            self.assertIn("did not finish in 1 s", notice)


if __name__ == "__main__":
    unittest.main()
