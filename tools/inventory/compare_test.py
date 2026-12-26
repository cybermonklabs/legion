"""Controls for the comparison: the positive control, each negative control, and UNKNOWN."""

import copy
import unittest

from inventory import compare

ADDS = '["b/x.test.ts","adds"]'


def inventory(conditional=False):
    shard = {"label": "//p:api_test_shard_7", "runner": "go", "status": "complete", "tests": [
        {"name": "TestC", "kind": "top", "evidence": ["list", "run", "source"]},
        {"name": "TestC/sub1", "kind": "sub", "evidence": ["run", "source"]},
    ]}
    if conditional:
        shard["tests"][0]["conditional"] = {
            "runs_when": "needs DISPATCH_X", "configuration": ["DISPATCH_X"],
            "evidence": ["declared:s.sh:7"]}
    return {
        "schema": "legion.inventory.v1", "commit": "c0ffee", "status": "complete", "unknown": [],
        "targets": [
            shard,
            {"label": "//p:api_part_test", "runner": "go", "status": "complete", "tests": [
                {"name": "TestD", "kind": "top", "evidence": ["list", "run", "source"]}]},
            {"label": "//b:bun_test", "runner": "bun", "status": "complete", "tests": [
                {"name": ADDS, "kind": "case", "evidence": ["run", "source"]}]},
        ],
    }


def target(label, tests, cached=False):
    return {"label": label, "status": "PASSED", "cached": cached, "runs": 1,
            "tests": [{"name": name, "result": result} for name, result in tests]}


def observations(targets, run="inv-1", unknown=()):
    return {"schema": "legion.inventory.observations.v1", "run": run, "commit": "c0ffee",
            "targets": targets, "unknown": list(unknown)}


def full():
    return observations([
        target("//p:api_test_shard_7", [("TestC", "pass"), ("TestC/sub1", "pass")]),
        target("//p:api_part_test", [("TestD", "pass")]),
        target("//b:bun_test", [(ADDS, "pass")]),
    ])


def reference(run="reference-run"):
    """The unchanged uncached run the fixture inventory is derived from."""
    document = full()
    document["run"] = run
    return document


def kinds(document):
    return {finding["kind"] for finding in document["findings"]}


class PositiveControlTests(unittest.TestCase):
    def test_full_observations_pass(self):
        document = compare.compare(inventory(), [full()], reference=reference())
        self.assertEqual(document["verdict"], "pass")
        self.assertEqual(compare.code(document["verdict"]), 0)
        self.assertEqual(document["findings"], [])


class OmittedShardTests(unittest.TestCase):
    def test_a_missing_shard_target_is_incomplete(self):
        observed = full()
        observed["targets"] = [entry for entry in observed["targets"]
                               if entry["label"] != "//p:api_test_shard_7"]
        document = compare.compare(inventory(), [observed])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        finding, = [f for f in document["findings"] if f["kind"] == "target-not-observed"]
        self.assertEqual(finding["label"], "//p:api_test_shard_7")


class OmittedPartTests(unittest.TestCase):
    def test_a_missing_part_target_is_incomplete(self):
        observed = full()
        observed["targets"] = [entry for entry in observed["targets"]
                               if entry["label"] != "//p:api_part_test"]
        document = compare.compare(inventory(), [observed])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = [f for f in document["findings"] if f["kind"] == "target-not-observed"]
        self.assertEqual(finding["label"], "//p:api_part_test")


class FilteredOutOfBothRunsTests(unittest.TestCase):
    def test_two_agreeing_runs_that_both_lack_a_test_are_incomplete(self):
        first = observations([
            target("//p:api_test_shard_7", [("TestC", "pass")]),
            target("//p:api_part_test", [("TestD", "pass")]),
            target("//b:bun_test", [(ADDS, "pass")]),
        ], run="run-a")
        second = copy.deepcopy(first)
        second["run"] = "run-b"
        document = compare.compare(inventory(), [first, second])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        missing = [f for f in document["findings"] if f["kind"] == "test-not-observed"]
        self.assertEqual({f["detail"].split(":")[0] for f in missing}, {"TestC/sub1"})
        self.assertEqual({f["run"] for f in missing}, {"run-a", "run-b"})


class RuntimeNamedSubtestTests(unittest.TestCase):
    """A subtest whose name the code computes is in the inventory only because the reference
    uncached run reported it. Completeness is judged against that reference, so a run that
    withholds it entirely has no result for it and cannot pass."""

    def reference(self):
        document = inventory()
        document["targets"][0]["tests"].append(
            {"name": "TestC/case_7f3a", "kind": "sub", "evidence": ["run"]})
        return document

    def test_a_run_that_withholds_it_entirely_does_not_pass(self):
        withheld = full()
        document = compare.compare(self.reference(), [withheld])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        missing, = [f for f in document["findings"] if f["kind"] == "test-not-observed"]
        self.assertTrue(missing["detail"].startswith("TestC/case_7f3a"))
        self.assertEqual(missing["label"], "//p:api_test_shard_7")

    def test_the_reference_run_that_reports_it_passes(self):
        observed = full()
        observed["targets"][0]["tests"].append({"name": "TestC/case_7f3a", "result": "pass"})
        ref = full()
        ref["targets"][0]["tests"].append({"name": "TestC/case_7f3a", "result": "pass"})
        document = compare.compare(self.reference(), [observed], reference=ref)
        self.assertEqual(document["verdict"], "pass")


class UnexpectedTestTests(unittest.TestCase):
    """A name the reference run never ended has no counterpart in the inventory. The comparison
    cannot tell a test the selector added from one the inventory failed to enumerate, so it is
    incomplete and names it rather than judging the run."""

    def test_a_test_the_inventory_does_not_expect_is_incomplete(self):
        observed = full()
        observed["targets"][1]["tests"].append({"name": "TestGhost", "result": "pass"})
        document = compare.compare(inventory(), [observed])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        self.assertIn("unexpected-test", kinds(document))
        named, = [f for f in document["findings"] if f["kind"] == "unexpected-test"]
        self.assertTrue(named["detail"].startswith("TestGhost"))


class SubstitutedChildTests(unittest.TestCase):
    """The rule is identity, never a count: a run that executed a different child of a parent
    that itself passed keeps the number of children and must not pass."""

    def test_a_child_swapped_for_another_of_the_same_parent_does_not_pass(self):
        observed = full()
        tests = observed["targets"][0]["tests"]
        tests[:] = [row for row in tests if row["name"] != "TestC/sub1"]
        tests.append({"name": "TestC/sub_other", "result": "pass"})
        document = compare.compare(inventory(), [observed])
        self.assertNotEqual(document["verdict"], "pass")
        missing = [f for f in document["findings"] if f["kind"] == "test-not-observed"]
        extra = [f for f in document["findings"] if f["kind"] == "unexpected-test"]
        self.assertTrue(any("TestC/sub1" in f["detail"] for f in missing))
        self.assertTrue(any("TestC/sub_other" in f["detail"] for f in extra))


class TrimmedInventoryTests(unittest.TestCase):
    """No list and no exception removes a name from the matching. An inventory is only as good as
    the reference run it was derived from, so the comparison checks it against that run: a name
    the reference ended in a pass or a failure and the inventory does not expect is a trimmed
    list, which would otherwise agree with a run that never executed the test."""

    def reference_run(self):
        return observations([
            target("//p:api_test_shard_7", [("TestC", "pass"), ("TestC/sub1", "pass")]),
            target("//p:api_part_test", [("TestD", "pass")]),
            target("//b:bun_test", [(ADDS, "pass")]),
        ], run="reference")

    def trimmed(self):
        document = inventory()
        shard = document["targets"][0]
        shard["tests"] = [t for t in shard["tests"] if t["name"] != "TestC/sub1"]
        return document

    def without_it(self):
        return observations([
            target("//p:api_test_shard_7", [("TestC", "pass")]),
            target("//p:api_part_test", [("TestD", "pass")]),
            target("//b:bun_test", [(ADDS, "pass")]),
        ], run="run-without-it")

    def test_a_trimmed_inventory_agreeing_with_the_run_is_caught_by_the_reference(self):
        document = compare.compare(self.trimmed(), [self.without_it()],
                                   reference=self.reference_run())
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        named, = [f for f in document["findings"] if f["kind"] == "inventory-trimmed"]
        self.assertIn("TestC/sub1", named["detail"])

    def test_the_whole_inventory_against_its_reference_passes(self):
        document = compare.compare(inventory(), [full()], reference=self.reference_run())
        self.assertEqual(document["verdict"], "pass")

    def test_a_reference_naming_a_target_the_inventory_lacks_is_caught(self):
        document = inventory()
        document["targets"] = [t for t in document["targets"] if t["label"] != "//b:bun_test"]
        observed = observations([
            target("//p:api_test_shard_7", [("TestC", "pass"), ("TestC/sub1", "pass")]),
            target("//p:api_part_test", [("TestD", "pass")]),
        ], run="run")
        verdict = compare.compare(document, [observed], reference=self.reference_run())
        self.assertEqual(verdict["verdict"], "incomplete")
        self.assertTrue(any(f["kind"] == "inventory-trimmed" and "//b:bun_test" in (f["label"] or "")
                            for f in verdict["findings"]))


class ReferenceRequiredTests(unittest.TestCase):
    """Without the run the inventory was derived from, a trimmed list is invisible, so a
    comparison that was given no reference says so and does not pass."""

    def reference(self, run="the-reference-run"):
        return observations([
            target("//p:api_test_shard_7", [("TestC", "pass"), ("TestC/sub1", "pass")]),
            target("//p:api_part_test", [("TestD", "pass")]),
            target("//b:bun_test", [(ADDS, "pass")]),
        ], run=run)

    def test_no_reference_is_incomplete_and_named(self):
        document = compare.compare(inventory(), [full()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        named, = [f for f in document["findings"] if f["kind"] == "reference-missing"]
        self.assertIn("reference", named["detail"])

    def test_the_verdict_names_the_reference_run(self):
        document = compare.compare(inventory(), [full()], reference=self.reference())
        self.assertEqual(document["verdict"], "pass")
        self.assertEqual(document["reference"], "the-reference-run")

    def test_a_reference_that_enumerated_nothing_is_incomplete(self):
        document = compare.compare(inventory(), [full()], reference=observations([], run="empty"))
        self.assertEqual(document["verdict"], "incomplete")
        self.assertTrue(any(f["kind"] == "reference-empty" for f in document["findings"]))


class DoubleResultTests(unittest.TestCase):
    def test_one_test_reported_twice_with_different_results_fails(self):
        observed = full()
        observed["targets"][1]["tests"].append({"name": "TestD", "result": "fail"})
        document = compare.compare(inventory(), [observed])
        self.assertEqual(document["verdict"], "fail")
        self.assertIn("double-result", kinds(document))


class UndeclaredSkipTests(unittest.TestCase):
    def test_a_skip_with_no_conditional_fails(self):
        observed = full()
        observed["targets"][0]["tests"][0] = {"name": "TestC", "result": "skip"}
        document = compare.compare(inventory(), [observed])
        self.assertEqual(document["verdict"], "fail")
        self.assertIn("undeclared-skip", kinds(document))

    def test_a_skip_with_a_conditional_passes_and_is_reported(self):
        observed = full()
        observed["targets"][0]["tests"][0] = {"name": "TestC", "result": "skip"}
        document = compare.compare(inventory(conditional=True), [observed], reference=reference())
        self.assertEqual(document["verdict"], "pass")
        self.assertEqual(document["summary"]["skipped"], 1)


class CachedResultTests(unittest.TestCase):
    def test_a_cached_result_is_incomplete_when_freshness_is_required(self):
        observed = full()
        observed["targets"][0]["cached"] = True
        document = compare.compare(inventory(), [observed], require_uncached=True)
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("cached-result", kinds(document))

    def test_a_cached_result_passes_when_freshness_is_not_required(self):
        observed = full()
        observed["targets"][0]["cached"] = True
        document = compare.compare(inventory(), [observed], reference=reference())
        self.assertEqual(document["verdict"], "pass")


class UnknownInventoryTests(unittest.TestCase):
    def test_an_unknown_inventory_is_incomplete(self):
        broken = inventory()
        broken["status"] = "unknown"
        document = compare.compare(broken, [full()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("inventory-unknown", kinds(document))

    def test_a_target_with_no_test_is_incomplete(self):
        broken = inventory()
        broken["targets"][1]["tests"] = []
        document = compare.compare(broken, [full()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("inventory-empty", kinds(document))

    def test_no_observation_file_is_incomplete(self):
        document = compare.compare(inventory(), [])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("observation-unknown", kinds(document))

    def test_an_observation_that_read_nothing_is_incomplete(self):
        observed = full()
        observed["unknown"] = ["//p:api_test_shard_7: its BEP names no test action"]
        document = compare.compare(inventory(), [observed])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("observation-unknown", kinds(document))


if __name__ == "__main__":
    unittest.main()
