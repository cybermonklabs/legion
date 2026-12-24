"""count.py's count and summary, each UNKNOWN rule with a run that must trip it.

Run: python3 tools/reach-replay/count_test.py
"""

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
COUNT = HERE / "count.py"
TESTDATA = HERE / "testdata"
FINISHED = {"id": {"buildFinished": {}}, "finished": {"exitCode": {"name": "SUCCESS"}}}

POPULATION = ["//a:one", "//a:two", "//b:three", "//c:outside"]
EXTERNAL = ["//c:outside"]


def run_count(*args):
    return subprocess.run([sys.executable, str(COUNT), *map(str, args)], capture_output=True,
                          text=True, check=True).stdout


def write_bep(path, ran, cached=(), exit_name="SUCCESS"):
    lines = [json.dumps({"id": {"testResult": {"label": label, "run": 1, "shard": 1, "attempt": 1}},
                         "testResult": {"status": "PASSED", **({"cachedLocally": True} if label in cached else {})}})
             for label in [*ran, *cached]]
    if exit_name:
        lines.append(json.dumps({"id": {"buildFinished": {}}, "finished": {"exitCode": {"name": exit_name}}}))
    Path(path).write_text("".join(line + "\n" for line in lines))


class Count(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())

    def test_sample_counts_as_recorded(self):
        bep = self.dir / "bep.json"
        bep.write_text((TESTDATA / "bep-sample.json").read_text() + json.dumps(FINISHED) + "\n")
        out = run_count("count", bep, TESTDATA / "external-sample.txt", TESTDATA / "tests-sample.txt")
        self.assertEqual(out, (TESTDATA / "count-sample.txt").read_text())

    def test_unknown(self):
        cut = self.dir / "cut.json"
        cut.write_text((TESTDATA / "bep-sample.json").read_text() + '{"id": {"buildFin')
        empty = self.dir / "empty.json"
        write_bep(empty, [])
        oom = self.dir / "oom.json"
        write_bep(oom, ["//a:one"], exit_name="OOM_ERROR")
        for bep, reason in ((TESTDATA / "bep-sample.json", "BEP has no buildFinished event"),
                            (cut, "is not JSON"), (empty, "BEP holds no test result"),
                            (oom, "bazel ended OOM_ERROR"), (self.dir / "absent.json", "no BEP file")):
            out = run_count("count", bep, TESTDATA / "external-sample.txt", TESTDATA / "tests-sample.txt")
            self.assertTrue(out.startswith("UNKNOWN: ") and reason in out, out)
            self.assertEqual(len(out.splitlines()), 1, out)

    def test_selected_label_missing_from_each_arm(self):
        external = self.dir / "external.txt"
        given = self.dir / "population.txt"
        external.write_text("\n".join(EXTERNAL) + "\n")
        given.write_text("\n".join(POPULATION) + "\n")
        for phase in ("positive", "e01", "r01"):
            with self.subTest(phase=phase):
                bep = self.dir / f"{phase}.bep.json"
                write_bep(bep, ["//a:one", "//a:two", *EXTERNAL])
                out = run_count("count", bep, external, given)
                self.assertIn("UNKNOWN:", out)
                self.assertIn("//b:three", out)
                self.assertNotIn("\nrun ", out)
                write_bep(bep, POPULATION)
                out = run_count("count", bep, external, given)
                self.assertIn("\nrun 4: cacheable 3 (public 3), external 1\n", out)


class PlatformPartition(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.out = Path(scratch.name)
        self.arm = "//platform:arm64"
        self.write("unconfigured.txt", "\n".join([*POPULATION, self.arm]) + "\n")
        self.write("external-unconfigured.txt", "\n".join([*EXTERNAL, self.arm]) + "\n")
        self.rows = [f"compatible\t@@{label}" for label in POPULATION] + [f"incompatible\t@{self.arm}"]

    def file(self, name):
        return self.out / f"main-{name}"

    def write(self, name, text):
        self.file(name).write_text(text)

    def partition(self, rows):
        self.write("compatibility.tsv", "\n".join(rows) + "\n")
        return subprocess.run([sys.executable, str(COUNT), "partition", str(self.out), "main"],
                              capture_output=True, text=True)

    def test_drops_only_the_provider_marked_label(self):
        result = self.partition(self.rows)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("compatible=4 incompatible=1", result.stdout)
        self.assertEqual(self.file("incompatible.txt").read_text(), self.arm + "\n")
        self.assertEqual(self.file("population.txt").read_text().splitlines(), sorted(POPULATION))
        self.assertEqual(self.file("external.txt").read_text().splitlines(), EXTERNAL)
        bep = self.file("positive.bep.json")
        write_bep(bep, POPULATION)
        out = run_count("count", bep, self.file("external.txt"), self.file("population.txt"))
        self.assertIn("run 4: cacheable 3 (public 3), external 1", out)
        self.assertNotIn(self.arm, out)
        write_bep(bep, POPULATION[1:])
        out = run_count("count", bep, self.file("external.txt"), self.file("population.txt"))
        self.assertEqual(out, "UNKNOWN: 1 selected labels have no result\n//a:one\n")

    def test_unclassified_label_cannot_be_treated_as_incompatible(self):
        result = self.partition(self.rows[1:])
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("unclassified: //a:one", result.stderr)
        self.assertFalse(self.file("population.txt").exists())

    def test_conflicting_configurations_do_not_pick_a_side(self):
        result = self.partition([*self.rows, "incompatible\t//a:one"])
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("conflicting compatibility: //a:one", result.stderr)
        self.assertFalse(self.file("population.txt").exists())


class Summary(unittest.TestCase):
    """A base whose controls all hold, and each fault that must turn it UNKNOWN."""

    def setUp(self):
        self.out = Path(tempfile.mkdtemp())
        self.write("population.txt", "\n".join(POPULATION) + "\n")
        self.write("external.txt", "\n".join(EXTERNAL) + "\n")
        self.write("status.txt", "sha 0123\ncheckout ok\npopulation_exit 0\nexternal_exit 0\n")
        self.write("edits.tsv", "01\tpkg/a.go\tapplied\n")
        cacheable = [label for label in POPULATION if label not in EXTERNAL]
        self.bep("base", POPULATION)
        self.bep("base-again", EXTERNAL, cached=cacheable)
        self.bep("e01", ["//a:one", *EXTERNAL], cached=["//a:two", "//b:three"])
        self.bep("r01", ["//a:one", *EXTERNAL], cached=["//a:two", "//b:three"])
        self.bep("positive", POPULATION)

    def write(self, name, text):
        (self.out / f"main-{name}").write_text(text)

    def bep(self, phase, ran, cached=(), exit_name="SUCCESS"):
        write_bep(self.out / f"main-{phase}.bep.json", ran, cached, exit_name)

    def lines(self):
        out = run_count("summary", self.out, "main").splitlines()
        return next(line for line in out if line.startswith("BASE ")), [line for line in out if line.startswith("RESULT ")]

    def assert_unknown(self, reason, base_unknown=True):
        base, results = self.lines()
        self.assertEqual(len(results), 1)
        self.assertIn("verdict=UNKNOWN: ", results[0])
        self.assertIn(reason, results[0])
        self.assertEqual("verdict=UNKNOWN: " in base, base_unknown, base)
        if base_unknown:
            self.assertIn(reason, base)

    def test_controls_hold(self):
        base, results = self.lines()
        self.assertIn("population=4 external=1 cacheable=3 built=4 positive=3/3 unchanged-rerun=0 verdict=OK", base)
        self.assertEqual(results, ["RESULT main 0123 pkg/a.go cacheable=1 public=1 external=1 revert=1 verdict=1"])

    def test_positive_control_short(self):
        self.bep("positive", ["//a:one", "//a:two", *EXTERNAL], cached=["//b:three"])
        self.assert_unknown("positive control short by 1 of 3 (1 served from cache, 0 with no result)")

    def test_positive_control_missing_a_result(self):
        self.bep("positive", ["//a:one", "//a:two", *EXTERNAL])
        self.assert_unknown("positive control short by 1 of 3 (0 served from cache, 1 with no result)")
        out = run_count("summary", self.out, "main")
        self.assertIn("\n//b:three\n", out)

    def test_positive_control_missing_external_result(self):
        self.bep("positive", ["//a:one", "//a:two", "//b:three"])
        self.assert_unknown("positive control: 1 selected labels have no result")
        self.assertIn("-- positive control: no result (1)\n//c:outside\n",
                      run_count("summary", self.out, "main"))

    def test_positive_control_rejects_unselected_result(self):
        self.bep("positive", [*POPULATION, "//other:unexpected"])
        self.assert_unknown("positive control: 1 result labels outside population")

    def test_empty_external_list(self):
        self.write("external.txt", "")
        self.assert_unknown("external list is empty")

    def test_population_query_failed(self):
        self.write("status.txt", "sha 0123\ncheckout ok\npopulation_exit 7\n")
        self.write("edits.tsv", "01\tpkg/a.go\tbase not measured\n")
        self.assert_unknown("population query: 7")

    def test_base_build_without_result(self):
        self.bep("base", [])
        self.assert_unknown("base build: BEP holds no test result")

    def test_rerun_with_no_change(self):
        self.bep("base-again", ["//a:two", *EXTERNAL], cached=["//a:one", "//b:three"])
        self.assert_unknown("1 cacheable tests reran with no change")

    def test_revert_differs(self):
        self.bep("r01", EXTERNAL, cached=["//a:one", "//a:two", "//b:three"])
        self.assert_unknown("revert differs (1 in the edit's run only, 0 in the revert's only)", base_unknown=False)

    def test_edit_lost_a_result(self):
        self.bep("e01", ["//a:one", *EXTERNAL], cached=["//a:two"])
        self.bep("r01", ["//a:one", *EXTERNAL], cached=["//a:two"])
        self.assert_unknown("edit: 1 selected labels have no result", base_unknown=False)

    def test_edit_run_did_not_end(self):
        self.bep("e01", ["//a:one", *EXTERNAL], cached=["//a:two", "//b:three"], exit_name=None)
        self.assert_unknown("edit: BEP has no buildFinished event", base_unknown=False)

    def test_edit_not_applied(self):
        self.write("edits.tsv", "01\tdocs/a.png\tno edit form for a.png\n")
        self.assert_unknown("no edit form for a.png", base_unknown=False)


if __name__ == "__main__":
    unittest.main()
