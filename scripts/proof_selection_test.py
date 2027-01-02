"""Every live test of an end-to-end package is selected, and every selection names a live test.

A live test is a test function of a `//go:build e2e` file of a package of PACKAGES. A selection
names it: a line of a shell script of scripts/e2e or of the package, a string of a Bazel file of
scripts or of the package, or a string of the package's Go tests (a test binary that runs a test of
its own). proof-selection.tsv holds a row for each live test that no selection runs, with the
reason (`unrun`); for each live test or composed workflow case that a Bazel target selects, with
that target (`bazel`); and for each selection of live_daemon_proof that names no test, with the
reason (`missing`). A row whose test a selection runs again is no error.
"""

import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DISPOSITIONS = ROOT / "scripts/proof-selection.tsv"
KINDS = ("unrun", "bazel", "missing")

PACKAGES = (
    "packages/daemon/internal/daemon",
    "packages/daemon/internal/runtime/sandbox",
    "packages/daemon/internal/runtime/tmux",
    "packages/envoy/cmd/dispatchd",
)

TEST_FUNC = re.compile(r"^func (Test[A-Z0-9_]\w*)\(", re.M)
BUILD_LINE = re.compile(r"^//go:build (.+)$", re.M)
E2E = re.compile(r"(?<![!\w])e2e(?!\w)")
TEST_NAME = re.compile(r"\bTest[A-Z0-9_]\w*")
GO_TOKEN = re.compile(r"""//[^\n]*|/\*.*?\*/|"(?:[^"\\\n]|\\.)*"|`[^`]*`|'(?:[^'\\\n]|\\.)*'""", re.S)
STARLARK_STRING = re.compile(r'"((?:[^"\\\n]|\\.)*)"')
LIVE_DAEMON_PROOF = re.compile(r"^\s*live_daemon_proof\s+(?:'[^']*'|\"[^\"]*\")\s+\S+\s+(\S+)", re.M)
BAZEL_RUNS = re.compile(r'\b(?:test|src|script)\s*=\s*"([^"]+\.sh)"|"([\w.-]+\.sh)"\s*:')
SCRIPT_NAME = re.compile(r"(?:^|/|:)([\w.-]+\.sh)$")


def text(path: Path) -> str:
    return path.read_text(errors="replace")


def uncommented(source: str) -> str:
    return "\n".join(line for line in source.splitlines() if not line.lstrip().startswith("#"))


def go_strings(source: str) -> str:
    return "\n".join(m.group() for m in GO_TOKEN.finditer(source) if not m.group().startswith("/"))


def go_tests(package: str) -> list:
    return sorted((ROOT / package).glob("*_test.go"))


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
    """The scripts that a Bazel test runs: a test's test, src or script, or a key of a dict of
    scripts (DAEMON_PROOFS)."""
    by_name = {}
    for path in scripts():
        by_name.setdefault(path.name, []).append(path)
    named = set()
    for path in bazel_files():
        for found in BAZEL_RUNS.finditer(uncommented(text(path))):
            name = SCRIPT_NAME.search(found.group(1) or found.group(2))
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
        tests = {name for package in PACKAGES for path in go_tests(package) for name in TEST_FUNC.findall(text(path))}
        unknown = sorted({name for value in self.bazel_values for name in TEST_NAME.findall(value)} - tests)
        self.assertEqual([], unknown, "these test names of a Bazel selection match no test of the packages")

    def test_every_row_names_a_live_test_or_case(self):
        unknown = []
        for name, (kind, _) in self.rows.items():
            test, _, case = name.partition("/")
            if kind == "missing":
                continue
            if test not in self.live or (case and f'"{case}":' not in text(ROOT / self.live[test])):
                unknown.append(name)
        self.assertEqual([], unknown, f"these rows of {DISPOSITIONS.name} name no live test or case")


if __name__ == "__main__":
    unittest.main()
