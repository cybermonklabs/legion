"""Every live test of an end-to-end package is selected, and every selection names a test.

A live test is a test function of a `//go:build e2e` file of a package of PACKAGES. A selection
names it: a line of a shell script of scripts/e2e or of the package, a string of a Bazel file of
scripts or of the package, or a string of the package's Go tests (a test binary that runs a test of
its own). proof-selection.tsv holds a row for each live test that no selection runs, with the
reason (`unrun`); for each live test or composed workflow case that a Bazel target selects, with
that target (`bazel`); and for each selection of live_daemon_proof that names no test, with the
reason (`missing`). Each test name of a script that a Bazel test runs names a test of a package of
SCRIPT_PACKAGES, or has a `missing` row. A row whose test a selection runs again is no error.
"""

import json
import os
import re
import subprocess
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory

from e2e.lib import driver_junit_test
from proof_selection_graph import (
    OWNER_PARTS,
    Selection,
    expand_entrypoints,
    go_definitions,
    script_selections,
)
from proof_selection_live import TARGETS, case_outcome, run_targets
from proof_selection_report import ProofSelectionResult

ROOT = Path(__file__).absolute().parents[1]
DISPOSITIONS = ROOT / "scripts/proof-selection.tsv"
KINDS = ("unrun", "bazel", "missing")

PACKAGES = (
    "packages/daemon/internal/daemon",
    "packages/daemon/internal/runtime/sandbox",
    "packages/daemon/internal/runtime/tmux",
    "packages/envoy/cmd/dispatch",
)
SCRIPT_PACKAGES = PACKAGES + ("packages/envoy/internal/dispatch/pmdoc",)

TEST_FUNC = re.compile(r"^func (Test[A-Z0-9_]\w*)\(", re.M)
BUILD_LINE = re.compile(r"^//go:build (.+)$", re.M)
E2E = re.compile(r"(?<![!\w])e2e(?!\w)")
TEST_NAME = re.compile(r"\bTest[A-Z0-9_]\w*")
GO_TOKEN = re.compile(r"""//[^\n]*|/\*.*?\*/|"(?:[^"\\\n]|\\.)*"|`[^`]*`|'(?:[^'\\\n]|\\.)*'""", re.S)
STARLARK_STRING = re.compile(r'"((?:[^"\\\n]|\\.)*)"')
LIVE_DAEMON_PROOF = re.compile(r"^\s*live_daemon_proof\s+(?:'[^']*'|\"[^\"]*\")\s+\S+\s+(\S+)", re.M)
BAZEL_RUNS = re.compile(r'\b(?:test|src|script)\s*=\s*"([^"]+\.sh)"')
DAEMON_PROOFS = re.compile(r"^DAEMON_PROOFS\s*=\s*\{(.*?)^\}", re.M | re.S)
DICT_SCRIPT = re.compile(r'"([\w.-]+\.sh)"\s*:')
SCRIPT_NAME = re.compile(r"(?:^|/|:)([\w.-]+\.sh)$")


def text(path: Path) -> str:
    return path.read_text(errors="replace")


def uncommented(source: str) -> str:
    return "\n".join(line for line in source.splitlines() if not line.lstrip().startswith("#"))


def go_strings(source: str) -> str:
    return "\n".join(m.group() for m in GO_TOKEN.finditer(source) if not m.group().startswith("/"))


def go_tests(package: str) -> list:
    return sorted((ROOT / package).glob("*_test.go"))


def go_test_names(packages) -> set:
    return {name for package in packages for path in go_tests(package) for name in TEST_FUNC.findall(text(path))}


def live_tests() -> dict:
    """{test: its file} for each test function of an e2e file of PACKAGES."""
    found = {}
    for package in PACKAGES:
        for path in go_tests(package):
            source = text(path)
            header = BUILD_LINE.search(source.split("\npackage ", 1)[0])
            if header and E2E.search(header.group(1)):
                found.update(dict.fromkeys(TEST_FUNC.findall(source), str(path.relative_to(ROOT))))
    return found


def bazel_files() -> list:
    files = [ROOT / "scripts/BUILD.bazel", ROOT / "scripts/e2e/lib/BUILD.bazel"]
    files += sorted((ROOT / "scripts/e2e/lib").glob("*.bzl"))
    for package in PACKAGES:
        files += [ROOT / package / "BUILD.bazel", *sorted((ROOT / package).glob("*.bzl"))]
    return files


def bazel_strings() -> dict:
    """{Bazel file: the strings of its code}."""
    return {path: STARLARK_STRING.findall(uncommented(text(path))) for path in bazel_files()}


def scripts() -> list:
    paths = sorted((ROOT / "scripts/e2e").rglob("*.sh"))
    for package in PACKAGES:
        paths += sorted((ROOT / package).glob("*.sh"))
    return paths


def bazel_scripts() -> set:
    """The scripts that a Bazel test runs: a test's test, src or script, or a key of DAEMON_PROOFS."""
    by_name = {}
    for path in scripts():
        by_name.setdefault(path.name, []).append(path)
    named = set()
    for path in bazel_files():
        source = uncommented(text(path))
        values = BAZEL_RUNS.findall(source)
        values += [key for proofs in DAEMON_PROOFS.findall(source) for key in DICT_SCRIPT.findall(proofs)]
        for value in values:
            name = SCRIPT_NAME.search(value)
            if name:
                named.update(by_name.get(name.group(1), []))
    return named


def selected() -> tuple:
    """(every test name a selection names, the names a Bazel target selects, every string of a
    Bazel file)."""
    values = {value for strings in bazel_strings().values() for value in strings}
    by_bazel = {name for value in values for name in TEST_NAME.findall(value)}
    names = set(by_bazel)
    run_by_bazel = bazel_scripts()
    for path in scripts():
        found = set(TEST_NAME.findall(uncommented(text(path))))
        names |= found
        if path in run_by_bazel:
            by_bazel |= found
    for package in PACKAGES:
        for path in go_tests(package):
            names |= set(TEST_NAME.findall(go_strings(text(path))))
    return names, by_bazel, values


def dispositions() -> dict:
    """{test, or test/case: (kind, its reason or target)}."""
    rows = {}
    for number, line in enumerate(text(DISPOSITIONS).splitlines(), 1):
        fields = line.split("\t")
        if len(fields) != 3 or fields[1] not in KINDS or not fields[2]:
            raise AssertionError(f"{DISPOSITIONS.name}:{number}: a row is <test>\\t<{'|'.join(KINDS)}>\\t<reason or target>")
        if fields[0] in rows:
            raise AssertionError(f"{DISPOSITIONS.name}:{number}: {fields[0]} has a second row")
        rows[fields[0]] = (fields[1], fields[2])
    return rows


class ProofSelectionTest(unittest.TestCase):
    maxDiff = None

    @classmethod
    def setUpClass(cls):
        cls.live = live_tests()
        cls.names, cls.by_bazel, cls.bazel_values = selected()
        cls.rows = dispositions()

    def kind(self, name):
        return self.rows.get(name, ("", ""))[0]

    def test_every_live_test_is_selected_or_unrun(self):
        unselected = {name: path for name, path in self.live.items()
                      if name not in self.names and self.kind(name) != "unrun"}
        self.assertEqual({}, unselected, "no selection runs these live tests, and no unrun row of "
                         f"{DISPOSITIONS.name} gives the reason")

    def test_every_bazel_selection_stays(self):
        dropped = []
        for name, (kind, target) in self.rows.items():
            test, _, case = name.partition("/")
            if kind == "bazel" and (case not in self.bazel_values if case else test not in self.by_bazel):
                dropped.append(f"{name} ({target})")
        self.assertEqual([], dropped, "no Bazel target selects these any more while their source "
                         f"remains: restore the selection, or give the test an unrun row in {DISPOSITIONS.name}")

    def test_every_live_daemon_proof_names_a_live_test(self):
        daemon = {name for name, path in self.live.items() if path.startswith(PACKAGES[0] + "/")}
        unknown = []
        for path in scripts():
            for name in LIVE_DAEMON_PROOF.findall(uncommented(text(path))):
                if TEST_NAME.fullmatch(name) and name not in daemon and self.kind(name) != "missing":
                    unknown.append(f"{path.relative_to(ROOT)}: {name}")
        self.assertEqual([], unknown, f"these live_daemon_proof selections match no live test of {PACKAGES[0]}")

    def test_every_bazel_string_names_a_test(self):
        tests = go_test_names(PACKAGES)
        unknown = sorted({name for value in self.bazel_values for name in TEST_NAME.findall(value)} - tests)
        self.assertEqual([], unknown, "these test names of a Bazel selection match no test of the packages")

    def test_every_test_name_of_a_bazel_run_script_names_a_test(self):
        tests = go_test_names(SCRIPT_PACKAGES)
        unknown = sorted(f"{path.relative_to(ROOT)}: {name}" for path in bazel_scripts()
                         for name in set(TEST_NAME.findall(uncommented(text(path))))
                         if name not in tests and self.kind(name) != "missing")
        self.assertEqual([], unknown, "these test names of a script that a Bazel test runs match no test of "
                         "SCRIPT_PACKAGES: restore the test, drop the name, or give it a missing row in "
                         f"{DISPOSITIONS.name}")

    def test_every_row_names_a_live_test_or_case(self):
        unknown = []
        for name, (kind, _) in self.rows.items():
            test, _, case = name.partition("/")
            if kind == "missing":
                continue
            if test not in self.live or (case and f'"{case}":' not in text(ROOT / self.live[test])):
                unknown.append(name)
        self.assertEqual([], unknown, f"these rows of {DISPOSITIONS.name} name no live test or case")

    def test_protected_proof_graph_runs_every_retained_case(self):
        predecessor = json.loads(text(ROOT / "scripts/proof-selection-predecessor.json"))
        self.assertEqual("49494c15a5b11c36e64c412eea1cc69702fb71e5", predecessor["merge"])
        self.assertEqual("5bb99f0e17f1d5ca97141a264f845504e4ecf29d", predecessor["predecessor"])
        protected = {Selection(*row[:-1]): row[-1] for row in predecessor["selections"]}
        self.assertEqual(set(predecessor["entrypoints"]), {selection.target for selection in protected})

        rules = json.loads(text(ROOT / "scripts/proof_selection_graph.json"))
        entrypoints = expand_entrypoints(rules)
        sources = {script: text(ROOT / script) for script, _, _ in entrypoints.values() if script}
        candidate = script_selections(entrypoints, sources)
        packages = {selection.package for selection in candidate if selection.package}
        definitions = go_definitions(ROOT, packages)
        unknown = [f"{selection.describe()} in {selection.package} via {selection.script}"
                   for selection in sorted(candidate)
                   if selection.test and selection.test not in definitions[selection.package]]
        self.assertFalse(unknown, "Bazel proof selector has no definition in its driver package")

        removals = {}
        for line in text(ROOT / "scripts/proof-selection-removals.tsv").splitlines():
            target, script, test, case, purpose, reason, replacement = line.split("\t")
            key = (target, script, test, case)
            self.assertNotIn(key, removals, "duplicate proof disposition")
            self.assertTrue(purpose and reason and replacement, f"incomplete proof disposition for {key}")
            removals[key] = replacement

        removed = {(s.target, s.script, s.test, s.case): s for s in protected.keys() - candidate}
        missing = [s.describe() for key, s in sorted(removed.items()) if key not in removals]
        self.assertFalse(missing, "retained proof selection missing from its exact Bazel target")
        self.assertEqual(set(removals), set(removed), "proof dispositions must account for actual deletions")
        for key, replacement in removals.items():
            if replacement == "-":
                continue
            original = removed[key]
            for target in replacement.split(","):
                self.assertTrue(any(s.target == target and s.package == original.package
                                    and s.test == original.test for s in candidate),
                                f"restored proof selection missing: {original.test} ({target})")

        owner_file = definitions.get(PACKAGES[0], {}).get("TestOwnerStepsClientLive")
        self.assertIsNotNone(owner_file, "restored owner proof has no driver definition")
        parts = OWNER_PARTS.search(text(ROOT / owner_file))
        self.assertIsNotNone(parts, "owner proof driver declares no parts")
        driver_parts = set(re.findall(r'"([^"]+)"', parts[1]))
        self.assertEqual(driver_parts, {s.case for s in candidate if s.test == "TestOwnerStepsClientLive"},
                         "owner proof driver parts differ from selected Bazel parts")

        with TemporaryDirectory() as scratch:
            cases = Path(scratch)
            (cases / "cases.txt").touch()
            report = subprocess.run(
                ["python3", "-B", str(ROOT / "scripts/e2e/lib/driver-junit.py"),
                 str(cases), str(cases / "test.xml"), "0"],
                check=False, capture_output=True, timeout=5,
            )
            self.assertEqual(report.returncode, 1, report.stderr)
            self.assertIn(b"expected at least one case", report.stderr)
            self.assertFalse((cases / "test.xml").exists())
        for name in (
            "test_does_not_publish_an_apparently_successful_partial_report",
            "test_keeps_the_original_failure_when_the_last_child_left_no_xml",
        ):
            driver_junit_test.DriverReportTest(name).debug()
        with TemporaryDirectory() as scratch:
            work = Path(scratch)
            (work / "casecap").mkdir()
            driver = work / "driver"
            driver.write_text("#!/bin/sh\nprintf '%s\\n' '{\"complete\":true}' >\"$LEGION_GO_CASE_RECORD\"\n")
            driver.chmod(0o755)
            (work / "checker").symlink_to("/bin/true")
            wrapper = subprocess.run(
                ["bash", str(ROOT / "bazel/go/wrapper.sh"), str(driver), "-test.run=^TestDoesNotExist$"],
                env=dict(os.environ, LEGION_GO_CASE_RUNFILES=scratch, LEGION_CASE_CAP_CHECK="checker",
                         LEGION_CASE_CAPS="default", LEGION_CASE_CAP_TARGET="//fixture:go_test",
                         TEST_UNDECLARED_OUTPUTS_DIR=scratch),
                check=False, capture_output=True, text=True, timeout=5,
            )
            self.assertNotEqual(0, wrapper.returncode, "an unsharded run whose selector matched no test passed")
            self.assertIn("no tests matched filter ^TestDoesNotExist$", wrapper.stderr)


class ProofSelectionLiveTest(unittest.TestCase):
    maxDiff = None

    def test_retained_proof_runs_report_each_case(self):
        predecessor = json.loads(text(ROOT / "scripts/proof-selection-predecessor.json"))
        required = {s for row in predecessor["selections"] if (s := Selection(*row[:-1])).target in TARGETS
                    and (row[-1] is not None or s.test == "TestTaskCopiesLive")}
        rules = json.loads(text(ROOT / "scripts/proof_selection_graph.json"))
        entries = expand_entrypoints(rules)
        selections = script_selections(entries, {s: text(ROOT / s) for s, _, _ in entries.values() if s})
        required.update(s for s in selections if s.target in TARGETS and s.test == "TestOwnerStepsClientLive")
        self.assertEqual(TARGETS, {s.target for s in required}, "live proof selection does not cover all retained targets")
        invocation = json.loads(text(Path(os.environ["PROOF_SELECTION_RUNS"])))
        self.assertEqual(TARGETS, invocation.keys(), "Bazel did not supply every retained test executable")
        with TemporaryDirectory(dir=os.environ["TEST_TMPDIR"]) as scratch:
            results = run_targets(ROOT, Path(scratch), invocation)
            failures = []
            for selection in sorted(required):
                _, log = results[selection.target]
                if outcome := case_outcome(selection, log):
                    failures.append(f"{selection.describe()}: {outcome}")
                else:
                    print(f"{selection.describe()}: named run passed")
            self.assertFalse(failures, "retained cases without passing run events")
            failed_targets = {label: status for label, (status, _) in results.items() if status}
            self.assertEqual({}, failed_targets, "Bazel test launchers returned failure")


def load_tests(loader, tests, pattern):
    return loader.loadTestsFromTestCase(ProofSelectionTest)


def main():
    unittest.main(module=__name__, testRunner=unittest.TextTestRunner(
        verbosity=2, resultclass=ProofSelectionResult,
    ))


if __name__ == "__main__":
    main()
