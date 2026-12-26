"""Controls for the inventory builder, over small file fixtures."""

import json
import subprocess
import os
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory

from inventory import build, evidence


def write(path, text):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)


def go_xml(cases):
    body = ""
    for name, result in cases:
        inner = {"pass": "", "fail": "<failure/>", "skip": "<skipped/>"}[result]
        body += f'<testcase name="{name}">{inner}</testcase>'
    return f'<?xml version="1.0"?><testsuites><testsuite name="s">{body}</testsuite></testsuites>'


BUN_XML = """<?xml version="1.0"?>
<testsuites name="bun test" tests="2">
  <testsuite name="b/x.test.ts">
    <testcase name="adds" file="b/x.test.ts" line="4" time="0.1"/>
    <testsuite name="a group">
      <testcase name="nested" file="b/x.test.ts" line="7" time="0.2"/>
    </testsuite>
  </testsuite>
</testsuites>
"""

BUN_SKIPPED_XML = """<?xml version="1.0"?>
<testsuites name="bun test" tests="1">
  <testsuite name="b/x.test.ts">
    <testcase name="adds" file="b/x.test.ts" line="4" time="0.1"><skipped/></testcase>
  </testsuite>
</testsuites>
"""

BINARY = "//p:api_inner"
DECLARED = ["TestA", "TestB", "TestC", "TestD"]


def variant(**kw):
    base = {"Label": "//p:api_test", "Files": ["p/a_test.go"], "Tags": [], "Arch": "amd64",
            "Run": "", "Skip": "", "ExactTag": "", "Shard": 0, "Shards": 1, "Race": True}
    base.update(kw)
    return base


def cases_answer(label, subtests=(), computed=(), skips=(), files=("p/a_test.go",)):
    return {"Label": label, "Files": list(files), "Subtests": list(subtests),
            "Computed": list(computed), "Skips": list(skips), "Unknown": []}


def subtest(name, test, file="p/a_test.go", line=1, path=None):
    return {"Name": name, "Test": test, "File": file, "Line": line,
            "Path": path or name.split("/")[1:], "Ambiguous": False}


def census_answer(label, names):
    """One answer in the shape `bazel/casecap/census` writes. `CensusContractTests` holds this
    shape to the producer's own output, so a fixture written here cannot outlive the contract."""
    return {"Label": label, "Names": list(names)}


def run_real_census(root, requests):
    """The answers the real census binary writes for these requests. The binary comes from
    LEGION_INVENTORY_CENSUS where a Bazel target supplies it, else `go run` over its source.
    Where neither can run, the caller is told so and the test fails: a fixture that silently
    stood in for the producer is the fault this helper exists to prevent."""
    census = os.environ.get("LEGION_INVENTORY_CENSUS")
    command = [census] if census else [
        "go", "run", "./bazel/casecap/census/main.go"]
    text = "".join(json.dumps(request, sort_keys=True) + "\n" for request in requests)
    result = subprocess.run(command, input=text, capture_output=True, text=True, cwd=root,
                            env={**os.environ, "GOWORK": "off", "GO111MODULE": "off"})
    if result.returncode != 0:
        raise AssertionError(
            f"the census producer could not be run ({' '.join(command)}): {result.stderr[-400:]}")
    return [json.loads(line) for line in result.stdout.splitlines() if line.strip()]


def skip_row(test, name, environment=(), expression="", file="p/a_test.go", line=3):
    return {"Test": test, "Name": name, "File": file, "Line": line, "Expression": expression,
            "Environment": list(environment), "EnvironmentExpressions": [], "Helper": ""}


def declared_row(test, import_path, runs_when, configuration=(), line=7):
    return {"test": test, "import_path": import_path, "runs_when": runs_when,
            "configuration": list(configuration), "line": line}


class Scene:
    def __init__(self, temp):
        self.root = Path(temp)
        self.lists = self.root / "lists"
        self.shard_lists = self.root / "shard-lists"
        self.run_lists = self.root / "run-lists"
        self.testlogs = self.root / "testlogs"
        for directory in (self.lists, self.shard_lists, self.run_lists, self.testlogs):
            directory.mkdir()

    def list_of(self, label, names):
        write(self.lists / f"{evidence.mangle(label)}.txt", "\n".join(names) + "\n")

    def shard_of(self, label, names):
        write(self.shard_lists / f"{evidence.mangle(label)}.txt", "\n".join(names) + "\n")

    def report(self, label, xml):
        package, name = label[2:].split(":")
        write(self.testlogs / package / name / "test.xml", xml)

    def build(self, plan_doc, *, census, cases, bun_rows=None, skips=None, skips_path="skips.sh",
              hand=(), commit="c0ffee", labels=None):
        return build.build(
            plan_doc, root=self.root, census=list(census), cases=list(cases),
            bun_rows=bun_rows or {}, lists_dir=self.lists, shard_lists_dir=self.shard_lists,
            run_lists_dir=self.run_lists, testlogs_dir=self.testlogs, skips=skips,
            skips_path=skips_path, hand=list(hand), commit=commit, labels=labels)


def targets_by_label(document):
    return {target["label"]: target for target in document["targets"]}


def tests_by_name(target):
    return {test["name"]: test for test in target["tests"]}


class LabelMapTests(unittest.TestCase):
    """The per-target evidence directories are keyed by a mangled label, so two labels that
    mangle alike would read one another's lists and reports."""

    def plan_of(self, *labels):
        return {"schema": "legion.inventory.plan.v1", "excluded": [], "unknown": [], "targets": [
            {"label": label, "runner": "go", "binary": BINARY,
             "variant": variant(Label=label), "unknown": []} for label in labels]}

    def test_two_labels_that_mangle_alike_are_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            document = scene.build(self.plan_of("//p:a_test", "//p_a:test"),
                                   census=[census_answer("//p:a_test", ["TestA"]),
                                           census_answer("//p_a:test", ["TestA"])], cases=[])
        self.assertEqual(document["status"], "unknown")
        self.assertIn("the labels //p:a_test, //p_a:test share the on-disk name __p_a_test",
                      document["unknown"])

    def test_a_map_that_binds_a_name_to_another_label_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            path = scene.root / "labels.tsv"
            write(path, "__p_a_test\t//other:a_test\n")
            document = scene.build(self.plan_of("//p:a_test"), cases=[],
                                   census=[census_answer("//p:a_test", ["TestA"])],
                                   labels=str(path))
        self.assertEqual(document["status"], "unknown")
        self.assertIn("the labels map binds __p_a_test to //other:a_test, not //p:a_test",
                      document["unknown"])

    def test_a_map_that_agrees_adds_no_finding(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            path = scene.root / "labels.tsv"
            write(path, "__p_a_test\t//p:a_test\n")
            scene.list_of("//p:a_test", ["TestA"])
            scene.report("//p:a_test", go_xml([("TestA", "pass")]))
            document = scene.build(self.plan_of("//p:a_test"),
                                   census=[census_answer("//p:a_test", ["TestA"])],
                                   cases=[cases_answer("//p:a_test")], labels=str(path))
        self.assertEqual(document["unknown"], [])
        self.assertEqual(document["status"], "complete")

class PositiveControlTests(unittest.TestCase):
    def test_sharded_go_part_and_bun_build_complete(self):
        plan_doc = {"schema": "legion.inventory.plan.v1", "excluded": [], "unknown": [], "targets": [
            {"label": "//p:api_test", "runner": "go", "binary": BINARY,
             "variant": variant(Skip="^Test(A|B)$", Shard=0, Shards=2), "unknown": []},
            {"label": "//p:api_part_test", "runner": "go", "binary": BINARY,
             "variant": variant(Label="//p:api_part_test", Run="^TestD$"), "unknown": []},
            {"label": "//b:bun_test", "runner": "bun",
             "bun": {"directory": "", "files": ["b/x.test.ts"]}, "unknown": []},
        ]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.list_of("//p:api_part_test", DECLARED)
            scene.shard_of("//p:api_test", ["TestA", "TestC"])
            scene.report("//p:api_test", go_xml([("TestC", "pass"), ("TestC/sub1", "pass")]))
            scene.report("//p:api_part_test", go_xml([("TestD", "pass")]))
            scene.report("//b:bun_test", BUN_XML)
            document = scene.build(
                plan_doc,
                census=[census_answer("//p:api_test", ["TestC"]),
                        census_answer("//p:api_part_test", ["TestD"])],
                cases=[
                    cases_answer("//p:api_test", subtests=[
                        subtest("TestC/sub1", "TestC", line=10),
                        subtest("TestA/x", "TestA", line=5),
                        subtest("TestD/y", "TestD", line=20)]),
                    cases_answer("//p:api_part_test"),
                ],
                bun_rows={"b/x.test.ts": {"staticRows": [
                    ["b/x.test.ts", "adds"], ["b/x.test.ts", "a group", "nested"]]}},
            )
        self.assertEqual(document["status"], "complete")
        api = targets_by_label(document)["//p:api_test"]
        self.assertEqual([t["name"] for t in api["tests"]], ["TestC", "TestC/sub1"])
        self.assertEqual(tests_by_name(api)["TestC"]["evidence"], ["list", "run", "source"])
        self.assertEqual(tests_by_name(api)["TestC/sub1"]["evidence"], ["run", "source"])
        absent = {item["name"]: item["reason"] for item in api["absent"]}
        self.assertIn("filtered out", absent["TestA/x"])
        self.assertIn("another shard", absent["TestD/y"])
        part = targets_by_label(document)["//p:api_part_test"]
        self.assertEqual([t["name"] for t in part["tests"]], ["TestD"])
        bun = targets_by_label(document)["//b:bun_test"]
        self.assertEqual([t["name"] for t in bun["tests"]], [
            '["b/x.test.ts","a group","nested"]', '["b/x.test.ts","adds"]'])


class ShardReadingTests(unittest.TestCase):
    def test_shard_list_disagreeing_with_positional_is_a_finding(self):
        plan_doc = {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(Shard=0, Shards=2), "unknown": []}]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.shard_of("//p:api_test", ["TestA", "TestD"])
            scene.report("//p:api_test", go_xml([("TestA", "pass"), ("TestD", "pass")]))
            document = scene.build(plan_doc, census=[census_answer("//p:api_test", ["TestA"])],
                                   cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("disagrees with the positional" in line for line in target["unknown"]))


class SelectorTests(unittest.TestCase):
    def test_reads_the_real_shapes(self):
        run = build._split_top("^(A|B)$", False)
        self.assertTrue(build.selects("A", run, []))
        self.assertFalse(build.selects("C", run, []))
        window = build._split_top("^TestXidWindow.*$", False)
        self.assertTrue(build.selects("TestXidWindowOpens", window, []))
        child = build._split_top("^TestC/only$", False)
        self.assertTrue(build.selects("TestC", child, []))

    def test_a_skip_with_a_slash_does_not_skip_the_parent(self):
        skip = build._split_top("^TestC/only$", True)
        self.assertTrue(build.selects("TestC", [], skip))


class ComputedTests(unittest.TestCase):
    def test_a_listed_computed_name_is_expected_with_hand_evidence(self):
        plan_doc = {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(Run="^TestC$"), "unknown": []}]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_xml([("TestC", "pass")]))
            document = scene.build(
                plan_doc, census=[census_answer("//p:api_test", ["TestC"])],
                cases=[cases_answer("//p:api_test", computed=[
                    {"Test": "TestC", "Path": [], "Expression": "row.name",
                     "File": "p/a_test.go", "Line": 42}])],
                hand=[{"target": "//p:api_test", "case": "TestC/dynamic", "reason": "runtime row"}])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["computed"], [
            {"site": "p/a_test.go:42", "test": "TestC", "expression": "row.name", "listed": True}])
        self.assertEqual(tests_by_name(target)["TestC/dynamic"]["evidence"], ["hand"])


class ConditionalTests(unittest.TestCase):
    def _plan(self):
        return {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                             "variant": variant(Run="^TestC$"), "unknown": []}]}

    def test_a_declared_skip_gives_the_configuration_and_does_not_fail(self):
        skips = [declared_row("TestC", "github.com/sjawhar/legion/p", "needs DISPATCH_X set",
                              ["DISPATCH_X"])]
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_xml([("TestC", "skip")]))
            document = scene.build(self._plan(),
                                   census=[census_answer("//p:api_test", ["TestC"])],
                                   cases=[cases_answer("//p:api_test")],
                                   skips=skips, skips_path="s.sh")
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "complete")
        condition = tests_by_name(target)["TestC"]["conditional"]
        self.assertEqual(condition["configuration"], ["DISPATCH_X"])
        self.assertIn("run:skipped", condition["evidence"])
        self.assertIn("declared:s.sh:7", condition["evidence"])

    def test_a_skip_with_no_configuration_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_xml([("TestC", "skip")]))
            document = scene.build(self._plan(),
                                   census=[census_answer("//p:api_test", ["TestC"])],
                                   cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("no configuration" in line for line in target["unknown"]))


class UnknownTests(unittest.TestCase):
    def test_a_list_whose_every_name_the_filters_remove_leaves_no_expected_test(self):
        """The rule under control is the target's own: `complete` needs a test, not only an
        empty `unknown`. The binary lists tests and the run reported one, so nothing else here
        is unknown."""
        plan_doc = {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(Run="^TestZ$"), "unknown": []}]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_xml([("TestC", "pass")]))
            document = scene.build(plan_doc, census=[census_answer("//p:api_test", [])],
                                   cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["unknown"], [])
        self.assertEqual(target["tests"], [])
        self.assertEqual(target["status"], "unknown")
        self.assertEqual(document["status"], "unknown")

    def test_the_status_rule_needs_a_test_as_well_as_no_unknown_item(self):
        """Every runner's target takes its status from this one rule, the merged go+bun one
        too, so a reader of a complete target knows it names an expected test."""
        self.assertEqual(build.target_status([], []), "unknown")
        self.assertEqual(build.target_status([{"name": "TestA"}], ["a line"]), "unknown")
        self.assertEqual(build.target_status([{"name": "TestA"}], []), "complete")

    def test_an_inventory_with_no_target_is_unknown(self):
        document = build.build({"targets": []}, root=Path("."), census=[], cases=[], bun_rows={},
                               lists_dir=None, shard_lists_dir=None, run_lists_dir=None,
                               testlogs_dir=None, skips=None, skips_path="s", hand=[], commit="c")
        self.assertEqual(document["status"], "unknown")
        self.assertTrue(any("no target" in line for line in document["unknown"]))


class CensusAttributionTests(unittest.TestCase):
    """Each census answer carries the label it is of, so the order it arrives in cannot give one
    target another target's expected tests."""

    def plan_of(self, *labels):
        return {"targets": [{"label": label, "runner": "go", "binary": BINARY,
                             "variant": variant(Label=label), "unknown": []} for label in labels]}

    def scene_of(self, scene):
        for label, names in (("//p:one_test", ["TestA"]), ("//p:two_test", ["TestB"])):
            scene.list_of(label, names)
            scene.report(label, go_xml([(names[0], "pass")]))

    def test_answers_that_arrive_in_the_other_order_keep_their_own_target(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            self.scene_of(scene)
            document = scene.build(
                self.plan_of("//p:one_test", "//p:two_test"),
                census=[census_answer("//p:two_test", ["TestB"]),
                        census_answer("//p:one_test", ["TestA"])],
                cases=[cases_answer("//p:one_test"), cases_answer("//p:two_test")])
        targets = targets_by_label(document)
        self.assertEqual(document["status"], "complete")
        self.assertEqual(tests_by_name(targets["//p:one_test"])["TestA"]["evidence"],
                         ["list", "run", "source"])
        self.assertEqual(tests_by_name(targets["//p:two_test"])["TestB"]["evidence"],
                         ["list", "run", "source"])

    def test_an_answer_for_a_target_the_plan_does_not_name_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            self.scene_of(scene)
            document = scene.build(
                self.plan_of("//p:one_test"),
                census=[census_answer("//p:other_test", ["TestA"])],
                cases=[cases_answer("//p:one_test")])
        self.assertEqual(document["status"], "unknown")
        self.assertTrue(any("//p:other_test" in line for line in document["unknown"]))


class ShardMembershipTests(unittest.TestCase):
    """collect.sh measures a shard's membership by running the binary as that shard. Where that
    measurement is absent the positional reading is a guess, and a guess is UNKNOWN."""

    def plan_doc(self):
        return {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                             "variant": variant(Shard=0, Shards=2), "unknown": []}]}

    def test_a_shard_with_no_measured_membership_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_xml([("TestA", "pass"), ("TestC", "pass")]))
            document = scene.build(self.plan_doc(),
                                   census=[census_answer("//p:api_test", ["TestA", "TestC"])],
                                   cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("positional" in line and "//p:api_test" in line
                            for line in target["unknown"]))

    def test_a_measured_shard_is_complete(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.shard_of("//p:api_test", ["TestA", "TestC"])
            scene.report("//p:api_test", go_xml([("TestA", "pass"), ("TestC", "pass")]))
            document = scene.build(self.plan_doc(),
                                   census=[census_answer("//p:api_test", ["TestA", "TestC"])],
                                   cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["unknown"], [])
        self.assertEqual(target["status"], "complete")


class DeclaredPackageTests(unittest.TestCase):
    """A declared row belongs to its own Go package: the row's import path, less the module
    prefix, must be the target's Bazel package."""

    def plan_of(self, label):
        return {"targets": [{"label": label, "runner": "go", "binary": BINARY,
                             "variant": variant(Label=label, Run="^TestC$"), "unknown": []}]}

    def build_with(self, label, rows):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of(label, DECLARED)
            scene.report(label, go_xml([("TestC", "skip")]))
            return scene.build(self.plan_of(label),
                               census=[census_answer(label, ["TestC"])],
                               cases=[cases_answer(label)], skips=rows, skips_path="s.sh")

    def test_a_row_of_another_package_does_not_excuse_this_skip(self):
        label = "//packages/envoy/internal/dispatch/api:api_test"
        document = self.build_with(label, [declared_row(
            "TestC", "github.com/sjawhar/envoy/totally/unrelated", "needs DISPATCH_X",
            ["DISPATCH_X"])])
        target = targets_by_label(document)[label]
        self.assertNotIn("conditional", tests_by_name(target)["TestC"])
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("no configuration" in line for line in target["unknown"]))

    def test_each_target_of_the_package_matches_its_own_row(self):
        rows = [declared_row("TestC", "github.com/sjawhar/envoy/internal/dispatch/api",
                             "needs DISPATCH_X", ["DISPATCH_X"])]
        for name in ("api_test", "api_norace_test"):
            label = f"//packages/envoy/internal/dispatch/api:{name}"
            document = self.build_with(label, rows)
            target = targets_by_label(document)[label]
            self.assertEqual(target["status"], "complete", target["unknown"])
            self.assertEqual(tests_by_name(target)["TestC"]["conditional"]["configuration"],
                             ["DISPATCH_X"])

    def test_a_row_of_the_module_root_matches_its_own_package(self):
        document = self.build_with("//packages/envoy:envoy_test", [declared_row(
            "TestC", "github.com/sjawhar/envoy", "needs DISPATCH_X", ["DISPATCH_X"])])
        target = targets_by_label(document)["//packages/envoy:envoy_test"]
        self.assertEqual(target["status"], "complete", target["unknown"])


class ConfigurationTests(unittest.TestCase):
    """A conditional must name the configuration that makes the test run: a conditional with
    none would license a skip no run can turn into a pass."""

    def plan_doc(self, run="^TestC$"):
        return {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                             "variant": variant(Run=run), "unknown": []}]}

    def build_with(self, *, skips=None, cases=None, report=(("TestC", "skip"),)):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_xml(list(report)))
            return scene.build(self.plan_doc(),
                               census=[census_answer("//p:api_test", ["TestC"])],
                               cases=[cases or cases_answer("//p:api_test")],
                               skips=skips, skips_path="s.sh")

    def test_a_source_skip_that_names_nothing_gives_no_conditional(self):
        document = self.build_with(cases=cases_answer("//p:api_test", skips=[
            skip_row("TestC", "TestC", expression='databaseURL == ""')]))
        target = targets_by_label(document)["//p:api_test"]
        self.assertNotIn("conditional", tests_by_name(target)["TestC"])
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("no configuration" in line for line in target["unknown"]))

    def test_a_source_skip_that_names_a_variable_is_conditional(self):
        document = self.build_with(cases=cases_answer("//p:api_test", skips=[
            skip_row("TestC", "TestC", environment=["DISPATCH_X"],
                     expression='os.Getenv("DISPATCH_X") == ""')]))
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "complete", target["unknown"])
        condition = tests_by_name(target)["TestC"]["conditional"]
        self.assertEqual(condition["configuration"], ["DISPATCH_X"])
        self.assertIn("source:p/a_test.go:3", condition["evidence"])

    def test_a_declared_reason_that_names_an_input_is_its_configuration(self):
        reason = "needs testdata/drill, a recorded staging drill the repository does not hold"
        document = self.build_with(skips=[declared_row(
            "TestC", "github.com/sjawhar/legion/p", reason)])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "complete", target["unknown"])
        condition = tests_by_name(target)["TestC"]["conditional"]
        self.assertEqual(condition["configuration"], [reason])
        self.assertEqual(condition["runs_when"], reason)


class SubtestSkipTests(unittest.TestCase):
    """A subtest the run reported as skipped is judged as a top-level test is: its configuration
    from the sources, else UNKNOWN naming it."""

    def plan_doc(self):
        return {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                             "variant": variant(Run="^TestC$"), "unknown": []}]}

    def build_with(self, skips):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_xml([("TestC", "pass"), ("TestC/sub", "skip")]))
            return scene.build(
                self.plan_doc(), census=[census_answer("//p:api_test", ["TestC"])],
                cases=[cases_answer("//p:api_test",
                                    subtests=[subtest("TestC/sub", "TestC", line=10)],
                                    skips=skips)])

    def test_a_skipped_subtest_with_a_configuration_is_conditional(self):
        document = self.build_with([skip_row("TestC", "TestC/sub", environment=["DISPATCH_X"],
                                             expression='os.Getenv("DISPATCH_X") == ""')])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "complete", target["unknown"])
        self.assertNotIn("conditional", tests_by_name(target)["TestC"])
        self.assertEqual(tests_by_name(target)["TestC/sub"]["conditional"]["configuration"],
                         ["DISPATCH_X"])

    def test_a_skipped_subtest_with_no_configuration_is_unknown(self):
        document = self.build_with([])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("TestC/sub" in line for line in target["unknown"]))


class BunConditionalTests(unittest.TestCase):
    def plan_doc(self):
        return {"targets": [{"label": "//b:bun_test", "runner": "bun", "unknown": [],
                             "bun": {"directory": "", "files": ["b/x.test.ts"]}}]}

    def build_with(self, skips):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//b:bun_test", BUN_SKIPPED_XML)
            return scene.build(self.plan_doc(), census=[], cases=[], skips=skips,
                               skips_path="s.sh",
                               bun_rows={"b/x.test.ts": {"staticRows": [["b/x.test.ts", "adds"]]}})

    def test_a_skipped_case_nothing_declares_is_unknown(self):
        document = self.build_with(None)
        target = targets_by_label(document)["//b:bun_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("adds" in line for line in target["unknown"]))

    def test_a_declared_skip_of_the_case_gives_its_configuration(self):
        document = self.build_with([declared_row('["b/x.test.ts","adds"]', "b",
                                                 "needs CONTRACTS_SERVER", ["CONTRACTS_SERVER"])])
        target = targets_by_label(document)["//b:bun_test"]
        self.assertEqual(target["status"], "complete", target["unknown"])
        condition = tests_by_name(target)['["b/x.test.ts","adds"]']["conditional"]
        self.assertEqual(condition["configuration"], ["CONTRACTS_SERVER"])
        self.assertIn("declared:s.sh:7", condition["evidence"])


class HarnessTargetTests(unittest.TestCase):
    """A harness target's one expected test is the target itself, and the run's report for it is
    the only evidence that it ran."""

    def plan_doc(self):
        return {"targets": [{"label": "//p:shell_test", "runner": "target", "unknown": []}]}

    def test_a_harness_target_the_run_reported_is_complete(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", go_xml([("//p:shell_test", "pass")]))
            document = scene.build(self.plan_doc(), census=[], cases=[])
        target = targets_by_label(document)["//p:shell_test"]
        self.assertEqual(target["status"], "complete", target["unknown"])
        self.assertEqual(target["tests"],
                         [{"name": "//p:shell_test", "kind": "target", "evidence": ["run"]}])

    def test_a_harness_target_whose_report_cannot_be_read_expects_nothing(self):
        """The report is the only evidence the target ran, so one that cannot be read leaves no
        expected test: a target row written anyway would be an expectation with nothing behind it."""
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:shell_test", "<?xml version=\"1.0\"?><notatestsuites/>")
            document = scene.build(self.plan_doc(), census=[], cases=[])
        target = targets_by_label(document)["//p:shell_test"]
        self.assertEqual(target["tests"], [])
        self.assertEqual(target["status"], "unknown")

    def test_a_harness_target_with_no_report_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            document = scene.build(self.plan_doc(), census=[], cases=[])
        target = targets_by_label(document)["//p:shell_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("//p:shell_test" in line for line in target["unknown"]))


class CensusContractTests(unittest.TestCase):
    """`build` reads the census by label. The fixtures of this file are written by hand, and a
    hand-written fixture cannot witness a contract between two components: when the producer's
    shape moved and these fixtures did not, every suite stayed green and every real run crashed.
    These cases take the fixture from the producer itself."""

    REPO = Path(__file__).resolve().parents[2]
    FILES = ["tools/inventory/cases/testdata/census/a_test.go"]

    def request(self, label, files):
        return {"Label": label, "Files": list(files), "Tags": [], "Arch": "amd64", "Run": "",
                "Skip": "", "ExactTag": "", "Shard": 0, "Shards": 1, "Race": False}

    def test_the_hand_written_answer_has_the_shape_the_producer_writes(self):
        real, = run_real_census(self.REPO, [self.request("//p:api_test", self.FILES)])
        self.assertEqual(sorted(real), sorted(census_answer("//p:api_test", [])))
        self.assertEqual(real["Label"], "//p:api_test")
        self.assertIsInstance(real["Names"], list)

    def test_build_reads_the_answer_the_producer_wrote(self):
        real, = run_real_census(self.REPO, [self.request("//p:api_test", self.FILES)])
        self.assertIn("TestSkip", real["Names"])
        plan_doc = {"schema": "legion.inventory.plan.v1", "excluded": [], "unknown": [],
                    "targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(Files=self.FILES), "unknown": []}]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", ["TestSkip"])
            scene.report("//p:api_test", go_xml([("TestSkip", "pass")]))
            document = scene.build(plan_doc, census=[real],
                                   cases=[cases_answer("//p:api_test", files=self.FILES)])
        target, = document["targets"]
        self.assertIn("source", tests_by_name(target)["TestSkip"]["evidence"])



if __name__ == "__main__":
    unittest.main()
