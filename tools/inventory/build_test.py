"""Controls for the inventory builder, over small file fixtures."""

import json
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
                                   census=[["TestA"], ["TestA"]], cases=[])
        self.assertEqual(document["status"], "unknown")
        self.assertIn("the labels //p:a_test, //p_a:test share the on-disk name __p_a_test",
                      document["unknown"])

    def test_a_map_that_binds_a_name_to_another_label_is_unknown(self):
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            path = scene.root / "labels.tsv"
            write(path, "__p_a_test\t//other:a_test\n")
            document = scene.build(self.plan_of("//p:a_test"), census=[["TestA"]], cases=[],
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
            document = scene.build(self.plan_of("//p:a_test"), census=[["TestA"]],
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
                census=[["TestC"], ["TestD"]],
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
            document = scene.build(plan_doc, census=[["TestA"]], cases=[cases_answer("//p:api_test")])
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
                plan_doc, census=[["TestC"]],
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
        skips = [{"test": "TestC", "import_path": "x/p", "runs_when": "needs DISPATCH_X set",
                  "configuration": ["DISPATCH_X"], "line": 7}]
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.list_of("//p:api_test", DECLARED)
            scene.report("//p:api_test", go_xml([("TestC", "skip")]))
            document = scene.build(self._plan(), census=[["TestC"]],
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
            document = scene.build(self._plan(), census=[["TestC"]],
                                   cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertTrue(any("no configuration" in line for line in target["unknown"]))


class UnknownTests(unittest.TestCase):
    def test_an_empty_test_list_leaves_no_expected_test(self):
        plan_doc = {"targets": [{"label": "//p:api_test", "runner": "go", "binary": BINARY,
                                 "variant": variant(Run="^TestC$"), "unknown": []}]}
        with TemporaryDirectory() as temp:
            scene = Scene(temp)
            scene.report("//p:api_test", go_xml([("TestC", "pass")]))
            document = scene.build(plan_doc, census=[[]], cases=[cases_answer("//p:api_test")])
        target = targets_by_label(document)["//p:api_test"]
        self.assertEqual(target["status"], "unknown")
        self.assertEqual(target["tests"], [])

    def test_an_inventory_with_no_target_is_unknown(self):
        document = build.build({"targets": []}, root=Path("."), census=[], cases=[], bun_rows={},
                               lists_dir=None, shard_lists_dir=None, run_lists_dir=None,
                               testlogs_dir=None, skips=None, skips_path="s", hand=[], commit="c")
        self.assertEqual(document["status"], "unknown")
        self.assertTrue(any("no target" in line for line in document["unknown"]))


if __name__ == "__main__":
    unittest.main()
