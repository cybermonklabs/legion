"""Controls for the comparison: the positive control, each negative control, and UNKNOWN."""

import copy
import unittest

from inventory import compare

ADDS = '["b/x.test.ts","adds"]'
CONFIGURATION = "bazel test --config=ci --nocache_test_results"


def inventory(conditional=False, restricted=(), evidence_run="reference-run-invocation"):
    """The inventory as `build` writes it. `restricted` is what a target selection left out of
    it, empty here; `unreadable` is what the gatherer of its evidence could not read, none here;
    `evidence_run` is the run its names were derived from, which by design is a reference run,
    never the run under test."""
    shard = {"label": "//p:api_test_shard_7", "runner": "go", "status": "complete", "tests": [
        {"name": "TestC", "kind": "top", "evidence": ["list", "run", "source"]},
        {"name": "TestC/sub1", "kind": "sub", "evidence": ["run", "source"]},
    ]}
    if conditional:
        shard["tests"][0]["conditional"] = {
            "runs_when": "needs DISPATCH_X", "configuration": ["DISPATCH_X"], "runs_in": [],
            "evidence": ["declared:s.sh:7"]}
    return {
        "schema": "legion.inventory.v1", "commit": "c0ffee", "status": "complete", "unknown": [],
        "restricted": list(restricted), "excluded": [], "unreadable": [],
        "evidence_run": {"invocation": evidence_run, "options": [], "option_words": 48},
        "targets": [
            shard,
            {"label": "//p:api_part_test", "runner": "go", "status": "complete", "tests": [
                {"name": "TestD", "kind": "top", "evidence": ["list", "run", "source"]}]},
            {"label": "//b:bun_test", "runner": "bun", "status": "complete", "tests": [
                {"name": ADDS, "kind": "case", "evidence": ["run", "source"]}]},
        ],
    }


def attempt(run=1, shard=1, number=1):
    return {"run": run, "shard": shard, "attempt": number}


def action(run=1, shard=1, number=1, *, writer="test", status="PASSED"):
    """One test action of a target, with the writer of its report and how the action ended."""
    return {**attempt(run, shard, number), "status": status, "writer": writer}


def target(label, tests, cached=False, actions=None):
    """A target's row as `observe` writes it: one test action where none is given, and each
    result naming the first."""
    return {"label": label, "status": "PASSED", "cached": cached,
            "actions": actions or [action()],
            "tests": [{"name": name, "result": result, "attempt": attempt()}
                      for name, result in tests]}


def observations(targets, run="inv-1", unknown=(), commit="c0ffee", role="under-test",
                 configuration=CONFIGURATION, invocation=None,
                 options=("--cache_test_results=0",), option_words=48):
    """A run's observations, as `observe` writes them: a run that names itself, the invocation
    its events carry, the options they record and how many words of its command line were read.
    A real run of this repository records 48 to 85 words and keeps a few of them."""
    return {"schema": "legion.inventory.observations.v1", "run": run, "commit": commit,
            "invocation": invocation or (f"{run}-invocation" if run else None),
            "configuration": configuration, "options": list(options) if options else options,
            "option_words": option_words if options is not None else None,
            "role": role, "targets": targets, "unknown": list(unknown), "unreadable": []}


def full(run="inv-1", **named):
    return observations([
        target("//p:api_test_shard_7", [("TestC", "pass"), ("TestC/sub1", "pass")]),
        target("//p:api_part_test", [("TestD", "pass")]),
        target("//b:bun_test", [(ADDS, "pass")]),
    ], run=run, **named)


def reference(run="reference-run", **named):
    """A separate unchanged uncached run the inventory was derived from."""
    named.setdefault("role", "reference")
    return full(run=run, **named)


def kinds(document):
    return {finding["kind"] for finding in document["findings"]}


def named(document, kind):
    return [finding for finding in document["findings"] if finding["kind"] == kind]


class PositiveControlTests(unittest.TestCase):
    def test_full_observations_pass(self):
        document = compare.compare(inventory(), [full()], references=[reference()])
        self.assertEqual(document["verdict"], "pass")
        self.assertEqual(compare.code(document["verdict"]), 0)
        self.assertEqual(document["findings"], [])


class OmittedShardTests(unittest.TestCase):
    def test_a_missing_shard_target_is_incomplete(self):
        observed = full()
        observed["targets"] = [entry for entry in observed["targets"]
                               if entry["label"] != "//p:api_test_shard_7"]
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        finding, = named(document, "target-not-observed")
        self.assertEqual(finding["label"], "//p:api_test_shard_7")


class OmittedPartTests(unittest.TestCase):
    def test_a_missing_part_target_is_incomplete(self):
        observed = full()
        observed["targets"] = [entry for entry in observed["targets"]
                               if entry["label"] != "//p:api_part_test"]
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "target-not-observed")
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
        document = compare.compare(inventory(), [first, second], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        missing = named(document, "test-not-observed")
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
        document = compare.compare(self.reference(), [withheld], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        missing, = named(document, "test-not-observed")
        self.assertTrue(missing["detail"].startswith("TestC/case_7f3a"))
        self.assertEqual(missing["label"], "//p:api_test_shard_7")

    def test_the_reference_run_that_reports_it_passes(self):
        observed = full()
        observed["targets"][0]["tests"].append(
            {"name": "TestC/case_7f3a", "result": "pass", "attempt": attempt()})
        held = reference()
        held["targets"][0]["tests"].append(
            {"name": "TestC/case_7f3a", "result": "pass", "attempt": attempt()})
        document = compare.compare(self.reference(), [observed], references=[held])
        self.assertEqual(document["verdict"], "pass")


class UnexpectedTestTests(unittest.TestCase):
    """A name the reference run never ended has no counterpart in the inventory. The comparison
    cannot tell a test the selector added from one the inventory failed to enumerate, so it is
    incomplete and names it rather than judging the run."""

    def test_a_test_the_inventory_does_not_expect_is_incomplete(self):
        observed = full()
        observed["targets"][1]["tests"].append(
            {"name": "TestGhost", "result": "pass", "attempt": attempt()})
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        finding, = named(document, "unexpected-test")
        self.assertTrue(finding["detail"].startswith("TestGhost"))


class SubstitutedChildTests(unittest.TestCase):
    """The rule is identity, never a count: a run that executed a different child of a parent
    that itself passed keeps the number of children and must not pass."""

    def test_a_child_swapped_for_another_of_the_same_parent_does_not_pass(self):
        observed = full()
        tests = observed["targets"][0]["tests"]
        tests[:] = [row for row in tests if row["name"] != "TestC/sub1"]
        tests.append({"name": "TestC/sub_other", "result": "pass", "attempt": attempt()})
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertNotEqual(document["verdict"], "pass")
        self.assertTrue(any("TestC/sub1" in f["detail"] for f in named(document, "test-not-observed")))
        self.assertTrue(any("TestC/sub_other" in f["detail"] for f in named(document, "unexpected-test")))


class TrimmedInventoryTests(unittest.TestCase):
    """No list and no exception removes a name from the matching. An inventory is only as good as
    the reference run it was derived from, so the comparison checks it against that run: a name
    the reference ended in a pass or a failure and the inventory does not expect is a trimmed
    list, which would otherwise agree with a run that never executed the test."""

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
        document = compare.compare(self.trimmed(), [self.without_it()], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        finding, = named(document, "inventory-trimmed")
        self.assertIn("TestC/sub1", finding["detail"])

    def test_the_whole_inventory_against_its_reference_passes(self):
        document = compare.compare(inventory(), [full()], references=[reference()])
        self.assertEqual(document["verdict"], "pass")

    def test_a_reference_naming_a_target_the_inventory_lacks_is_caught(self):
        document = inventory()
        document["targets"] = [t for t in document["targets"] if t["label"] != "//b:bun_test"]
        observed = observations([
            target("//p:api_test_shard_7", [("TestC", "pass"), ("TestC/sub1", "pass")]),
            target("//p:api_part_test", [("TestD", "pass")]),
        ], run="run")
        verdict = compare.compare(document, [observed], references=[reference()])
        self.assertEqual(verdict["verdict"], "incomplete")
        self.assertTrue(any("//b:bun_test" in (f["label"] or "")
                            for f in named(verdict, "inventory-trimmed")))


class ReferenceRequiredTests(unittest.TestCase):
    """Without the run the inventory was derived from, a trimmed list is invisible, so a
    comparison that was given no reference says so and does not pass."""

    def test_no_reference_is_incomplete_and_named(self):
        document = compare.compare(inventory(), [full()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        finding, = named(document, "reference-missing")
        self.assertIn("reference", finding["detail"])

    def test_the_verdict_names_each_reference_run(self):
        document = compare.compare(inventory(), [full()],
                                   references=[reference("first"), reference("second")])
        self.assertEqual(document["verdict"], "pass")
        self.assertEqual(document["references"], ["first", "second"])

    def test_a_reference_that_enumerated_nothing_is_incomplete(self):
        document = compare.compare(inventory(), [full()],
                                   references=[observations([], run="empty", role="reference")])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("reference-empty", kinds(document))


class ReferenceQualityTests(unittest.TestCase):
    """A reference is judged before it is believed. Each case below removes one property of a
    reference that otherwise passes, so the acceptance beside each refusal is the positive
    control of this class."""

    def test_a_reference_with_no_target_holds_the_inventory_to_nothing(self):
        held = reference()
        held["targets"] = []
        document = compare.compare(inventory(), [full()], references=[held])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("reference-empty", kinds(document))

    def test_a_reference_that_ended_no_test_is_incomplete(self):
        held = reference()
        for entry in held["targets"]:
            for row in entry["tests"]:
                row["result"] = "skip"
        document = compare.compare(inventory(conditional=True), [full()], references=[held])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("reference-empty", kinds(document))

    def test_a_cached_reference_is_no_baseline(self):
        held = reference()
        held["targets"][0]["cached"] = True
        document = compare.compare(inventory(), [full()], references=[held])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "reference-cached")
        self.assertEqual(finding["label"], "//p:api_test_shard_7")

    def test_a_reference_that_names_an_unread_item_is_incomplete(self):
        held = reference()
        held["unknown"] = ["//p:api_test_shard_7: no report under testlogs"]
        document = compare.compare(inventory(), [full()], references=[held])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("reference-unknown", kinds(document))

    def test_a_reference_of_another_commit_is_incomplete(self):
        document = compare.compare(inventory(), [full()],
                                   references=[reference(commit="deadbeefdeadbeef")])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "reference-commit")
        self.assertIn("deadbeefdeadbeef", finding["detail"])

    def test_a_reference_that_names_no_commit_is_incomplete(self):
        document = compare.compare(inventory(), [full()], references=[reference(commit=None)])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("reference-commit", kinds(document))

    def test_a_reference_whose_own_events_name_a_filter_is_incomplete(self):
        """The configuration is what a run was told to be; the options are what its own events
        recorded. A filter in the events alone is still a filter."""
        held = reference()
        held["options"] = ["--cache_test_results=0", "--test_arg=-test.skip=^TestC$"]
        document = compare.compare(inventory(), [full()], references=[held])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "reference-filtered")
        self.assertIn("-test.skip", finding["detail"])

    def test_every_spelling_of_a_name_filter_refuses_the_reference(self):
        """`--test_filter` works by setting `TESTBRIDGE_TEST_ONLY`, which `bazel/go/wrapper.sh`
        reads, and a `--test_env` sets it without naming `--test_filter`; rules_go takes both
        dash forms of the Go flags; the Bun runner takes `-t` and `--test-name-pattern`; and a
        `--run_under` wrapper carries a whole command of its own."""
        for words in (["--test_arg=-test.run=^TestC$"], ["--test_arg=--test.run=^TestC$"],
                      ["--test_arg=--test.skip=^TestC$"], ["--test_filter=TestC"],
                      ["--test_env=TESTBRIDGE_TEST_ONLY"],
                      ["--test_arg=-t", "--test_arg=^adds$"],
                      ["--test_arg=--test-name-pattern=^adds$"],
                      ["--run_under=env TESTBRIDGE_TEST_ONLY=^TestC$"],
                      ["--run_under=//bazel/sh:test_path_ci -test.run=^TestC$"]):
            with self.subTest(words=words):
                held = reference()
                held["options"] = ["--cache_test_results=0", *words]
                document = compare.compare(inventory(), [full()], references=[held])
                self.assertEqual(document["verdict"], "incomplete")
                self.assertEqual(len(named(document, "reference-filtered")), 1)

    def test_a_reference_whose_events_name_no_filter_passes(self):
        """The options a run of this repository's CI configuration really records, with a test
        argument that is no filter. `--test_arg` holds `-t` inside its own name, so a reader
        that looked for a flag anywhere in the line would refuse every run there is."""
        held = reference()
        held["options"] = ["--test_env=PATH", "--test_env=HOME", "--test_env=CI",
                           "--run_under=//bazel/sh:test_path_ci", "--cache_test_results=0",
                           "--test_arg=-test.v", "--runs_per_test=2"]
        self.assertEqual(compare.compare(inventory(), [full()], references=[held])["verdict"],
                         "pass")

    def test_a_reference_that_left_tests_out_by_name_is_incomplete(self):
        held = reference(configuration=CONFIGURATION + " --test_arg=-test.skip=^TestC$/^sub1$")
        document = compare.compare(inventory(), [full()], references=[held])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "reference-filtered")
        self.assertIn("-test.skip", finding["detail"])

    def test_a_reference_that_names_no_configuration_is_incomplete(self):
        document = compare.compare(inventory(), [full()], references=[reference(configuration=None)])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("reference-configuration", kinds(document))

    def test_a_reference_that_ended_no_test_of_a_target_holds_its_names_to_nothing(self):
        held = reference()
        held["targets"] = [entry for entry in held["targets"]
                           if entry["label"] != "//b:bun_test"]
        document = compare.compare(inventory(), [full()], references=[held])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "reference-uncovered")
        self.assertEqual(finding["label"], "//b:bun_test")

    def test_a_second_reference_that_covers_it_holds_it(self):
        first = reference("ref-a")
        first["targets"] = [entry for entry in first["targets"]
                            if entry["label"] != "//b:bun_test"]
        second = reference("ref-b")
        second["targets"] = [entry for entry in second["targets"]
                             if entry["label"] == "//b:bun_test"]
        document = compare.compare(inventory(), [full()], references=[first, second])
        self.assertEqual(document["verdict"], "pass")

    def test_a_reference_that_did_not_end_an_expected_test_is_incomplete(self):
        """It is no unchanged run with nothing left out, whatever the run under test did."""
        for state in ("skip", "unfinished"):
            with self.subTest(state=state):
                held = reference()
                held["targets"][0]["tests"][1]["result"] = state
                document = compare.compare(inventory(), [full()], references=[held])
                self.assertEqual(document["verdict"], "incomplete")
                finding, = [row for row in named(document, "reference-incomplete")
                            if row["run"] == "reference-run"][:1]
                self.assertIn("TestC/sub1", finding["detail"])

    def test_two_references_that_failed_at_one_place_prove_nothing(self):
        """TestC stopped in its set-up in both, so both name none of its subtests, and neither
        disagrees with the other or with an inventory made from one of them."""
        held, references = inventory(), []
        held["targets"][0]["tests"] = [test for test in held["targets"][0]["tests"]
                                       if test["name"] != "TestC/sub1"]
        observed = full()
        for run in ("reference-run", "another-reference"):
            document = reference(run)
            document["targets"][0]["actions"][0]["status"] = "FAILED"
            references.append(document)
        for document in (observed, *references):
            tests = document["targets"][0]["tests"]
            tests[:] = [test for test in tests if test["name"] != "TestC/sub1"]
            if document is not observed:
                tests[0]["result"] = "fail"
        document = compare.compare(held, [observed], references=references)
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual({row["run"] for row in named(document, "reference-incomplete")},
                         {"reference-run", "another-reference"})
        self.assertIn("(TestC)", named(document, "reference-incomplete")[0]["detail"])

    def test_a_run_that_does_not_name_itself_a_reference_is_incomplete(self):
        document = compare.compare(inventory(), [full()],
                                   references=[reference(role="under-test")])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("reference-role", kinds(document))

    def test_the_run_under_test_is_no_reference_of_itself(self):
        document = compare.compare(inventory(), [full(run="one-run")],
                                   references=[reference(run="one-run")])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "reference-is-observed")
        self.assertEqual(finding["run"], "one-run")

    def test_the_run_under_test_read_under_another_name_is_no_reference_of_itself(self):
        """A copy of the run under test, renamed, is that run: the invocation its events carry
        says so where the id its caller gave it does not. The two control scripts of this change
        make their planted references by exactly this copy and rename."""
        observed = full(run="one-run")
        observed["invocation"] = "one-invocation"
        held = reference(run="another-name")
        held["invocation"] = "one-invocation"
        document = compare.compare(inventory(), [observed], references=[held])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "reference-is-observed")
        self.assertIn("one-invocation", finding["detail"])

    def test_a_reference_that_carries_no_id_is_named(self):
        """A reference a reader wrote by hand can carry no id at all, and a finding of it can
        then be tied to no run. Two such references are not thereby one run read twice."""
        held = [reference(run=None), reference(run=None)]
        document = compare.compare(inventory(), [full()], references=held)
        self.assertEqual(document["verdict"], "incomplete")
        self.assertTrue(any("carries no id" in finding["detail"]
                            for finding in named(document, "reference-unknown")))
        self.assertEqual(named(document, "reference-repeated"), [])

    def test_a_reference_that_records_no_invocation_or_no_options_is_named(self):
        """A document a hand wrote can drop either key, and then the check that two references
        are one run, or that a run left tests out by name, cannot fail at all."""
        for key, said in (("invocation", "names no invocation"),
                          ("options", "records no parsed options")):
            with self.subTest(key=key):
                held = reference()
                held[key] = None
                document = compare.compare(inventory(), [full()], references=[held])
                self.assertEqual(document["verdict"], "incomplete")
                self.assertTrue(any(said in finding["detail"]
                                    for finding in named(document, "reference-unknown")))


class TwoReferencesTests(unittest.TestCase):
    """Where a parent's names differ between two reference runs, the check says so and the run is
    incomplete; it does not fall back to a count."""

    def with_child(self, run, child):
        document = reference(run)
        document["targets"][0]["tests"].append(
            {"name": child, "result": "pass", "attempt": attempt()})
        return document

    def expecting(self, *children):
        document = inventory()
        for child in children:
            document["targets"][0]["tests"].append(
                {"name": child, "kind": "sub", "evidence": ["run"]})
        return document

    def test_two_references_that_end_the_same_names_pass(self):
        first = self.with_child("ref-a", "TestC/case_1")
        second = self.with_child("ref-b", "TestC/case_1")
        observed = full()
        observed["targets"][0]["tests"].append(
            {"name": "TestC/case_1", "result": "pass", "attempt": attempt()})
        document = compare.compare(self.expecting("TestC/case_1"), [observed],
                                   references=[first, second])
        self.assertEqual(document["verdict"], "pass")

    def test_two_references_whose_parents_name_different_children_are_incomplete(self):
        first = self.with_child("ref-a", "TestC/case_1")
        second = self.with_child("ref-b", "TestC/case_2")
        observed = full()
        for child in ("TestC/case_1", "TestC/case_2"):
            observed["targets"][0]["tests"].append(
                {"name": child, "result": "pass", "attempt": attempt()})
        document = compare.compare(self.expecting("TestC/case_1", "TestC/case_2"), [observed],
                                   references=[first, second])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        disagreed = named(document, "reference-disagrees")
        self.assertEqual({f["detail"].split(":")[0] for f in disagreed},
                         {"TestC/case_1", "TestC/case_2"})
        self.assertEqual({f["label"] for f in disagreed}, {"//p:api_test_shard_7"})
        self.assertTrue(all("ref-a" in f["detail"] and "ref-b" in f["detail"] for f in disagreed))

    def test_the_same_run_given_twice_is_one_reference_read_twice(self):
        document = compare.compare(inventory(), [full()],
                                   references=[reference("ref-a"), reference("ref-a")])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("reference-repeated", kinds(document))

    def test_one_run_copied_under_two_names_is_one_reference(self):
        """A run names itself, so a copy under another name would otherwise read as a second
        run. The invocation its events carry is the run itself."""
        first = reference("ref-a")
        first["invocation"] = "one-invocation"
        second = reference("ref-b")
        second["invocation"] = "one-invocation"
        document = compare.compare(inventory(), [full()], references=[first, second])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "reference-repeated")
        self.assertIn("one-invocation", finding["detail"])

    def test_two_runs_of_their_own_pass(self):
        first = reference("ref-a")
        first["invocation"] = "first-invocation"
        second = reference("ref-b")
        second["invocation"] = "second-invocation"
        self.assertEqual(compare.compare(inventory(), [full()],
                                         references=[first, second])["verdict"], "pass")

    def test_a_reference_that_ran_a_target_and_ended_none_of_it_disagrees(self):
        """The widest disagreement of all: one reference ended the target's tests and the other
        ran it and ended none. Dropping it from the comparison would read as a pass."""
        empty = reference("ref-b")
        for entry in empty["targets"]:
            if entry["label"] == "//b:bun_test":
                entry["tests"] = [{"name": ADDS, "result": "skip", "attempt": attempt()}]
        document = compare.compare(inventory(conditional=True), [full()],
                                   references=[reference("ref-a"), empty])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "reference-disagrees")
        self.assertEqual(finding["label"], "//b:bun_test")
        self.assertIn("ref-a ended it and ref-b did not", finding["detail"])

    def test_a_disagreement_names_a_reference_that_carries_no_id(self):
        """The line that names the runs of a disagreement must hold a reference with no id: a
        document written by hand carries none, and the comparison reports it rather than
        failing while it writes the finding."""
        first = self.with_child(None, "TestC/case_1")
        second = self.with_child("ref-b", "TestC/case_2")
        observed = full()
        for child in ("TestC/case_1", "TestC/case_2"):
            observed["targets"][0]["tests"].append(
                {"name": child, "result": "pass", "attempt": attempt()})
        document = compare.compare(self.expecting("TestC/case_1", "TestC/case_2"), [observed],
                                   references=[first, second])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertTrue(any("an unnamed run" in finding["detail"]
                            for finding in named(document, "reference-disagrees")))


class DoubleResultTests(unittest.TestCase):
    """A result that is double or contradictory for one attempt is refused. Two attempts of one
    shard are the retries of that test action, of which the last stands, whatever it reports."""

    def test_one_test_reported_twice_with_different_results_fails(self):
        observed = full()
        observed["targets"][1]["tests"].append(
            {"name": "TestD", "result": "fail", "attempt": attempt()})
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "fail")
        self.assertIn("double-result", kinds(document))

    def test_one_test_reported_twice_with_the_same_result_fails(self):
        observed = full()
        observed["targets"][1]["tests"].append(
            {"name": "TestD", "result": "pass", "attempt": attempt()})
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "fail")
        self.assertEqual(compare.code(document["verdict"]), 1)
        finding, = named(document, "double-result")
        self.assertIn("run 1 shard 1 attempt 1", finding["detail"])

    def test_a_retry_of_one_test_action_is_the_last_attempt(self):
        observed = full()
        observed["targets"][1].update(
            actions=[action(number=1, status="FAILED"), action(number=2)],
            tests=[{"name": "TestD", "result": "fail", "attempt": attempt(number=1)},
                   {"name": "TestD", "result": "pass", "attempt": attempt(number=2)}])
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "pass")
        self.assertEqual(document["summary"]["failed"], 0)

    def test_a_retry_that_ended_before_a_test_ended_nothing_of_it(self):
        """The last attempt stands, and it reports nothing of TestC/sub1: the pass of the attempt
        before it is no end of that test in this run."""
        observed = full()
        observed["targets"][0].update(
            actions=[action(number=1, status="FAILED"), action(number=2, status="FAILED")],
            tests=[{"name": "TestC", "result": "fail", "attempt": attempt(number=1)},
                   {"name": "TestC/sub1", "result": "pass", "attempt": attempt(number=1)},
                   {"name": "TestC", "result": "fail", "attempt": attempt(number=2)}])
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = document["findings"]
        self.assertEqual(finding["kind"], "test-not-observed")
        self.assertIn("TestC/sub1: in run 1: run 1 shard 1 attempt 1 reported it and the last "
                      "attempt of the shard did not", finding["detail"])

    def test_two_shards_of_one_run_reporting_one_leaf_fail(self):
        """A leaf: a name the report shows no subtest of. No shard mapping gives one leaf to two
        shards, and `SharedParentTests` holds the one name that may come from several."""
        observed = full()
        observed["targets"][1]["actions"].append(action(shard=2))
        observed["targets"][1]["tests"].append(
            {"name": "TestD", "result": "pass", "attempt": attempt(shard=2)})
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "fail")
        finding, = named(document, "double-result")
        self.assertIn("shards", finding["detail"])

    def test_results_that_name_no_attempt_are_one_action(self):
        observed = full()
        observed["targets"][1]["tests"] = [{"name": "TestD", "result": "pass"},
                                           {"name": "TestD", "result": "pass"}]
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "fail")
        self.assertIn("double-result", kinds(document))


class ObservationIdentityTests(unittest.TestCase):
    """Each observation names the commit, the configuration and the role of its run. The positive
    control of each case is the same comparison with that one property restored."""

    def test_a_run_of_another_commit_does_not_pass(self):
        document = compare.compare(inventory(), [full(commit="deadbeefdeadbeef")],
                                   references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        finding, = named(document, "observation-commit")
        self.assertIn("deadbeefdeadbeef", finding["detail"])

    def test_a_run_that_names_no_commit_does_not_pass(self):
        document = compare.compare(inventory(), [full(commit=None)], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("observation-commit", kinds(document))

    def test_an_inventory_that_names_no_commit_does_not_pass(self):
        document = inventory()
        document["commit"] = None
        verdict = compare.compare(document, [full(commit=None)], references=[reference(commit=None)])
        self.assertEqual(verdict["verdict"], "incomplete")
        self.assertTrue(any("names no commit" in f["detail"]
                            for f in named(verdict, "inventory-unknown")))

    def test_a_run_that_names_no_configuration_does_not_pass(self):
        document = compare.compare(inventory(), [full(configuration=None)],
                                   references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("observation-configuration", kinds(document))

    def test_a_run_whose_role_is_no_role_does_not_pass(self):
        document = compare.compare(inventory(), [full(role="whatever")], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "observation-role")
        self.assertIn("whatever", finding["detail"])

    def test_a_control_run_is_judged_as_one(self):
        document = compare.compare(inventory(), [full(role="control")], references=[reference()])
        self.assertEqual(document["verdict"], "pass")


class UndeclaredSkipTests(unittest.TestCase):
    def test_a_skip_with_no_conditional_fails(self):
        observed = full()
        observed["targets"][0]["tests"][0] = {"name": "TestC", "result": "skip",
                                              "attempt": attempt()}
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "fail")
        self.assertIn("undeclared-skip", kinds(document))


class SkippedNameTests(unittest.TestCase):
    """A skip ends no name, whatever the inventory says about it. It is no finding only where
    the same test ended in another target of the same run, which the declaration of the skip
    names: a test that skips itself in one configuration and must run in another has both
    attempts in the list, and the skip stays visible. A test that skips everywhere ran nowhere,
    and the run is not complete, by name.

    The pair of this repository is `//packages/dispatch:e2e_full_shard_1083`, whose two cases
    need `DISPATCH_E2E_EMBEDDER=fake`, and `//packages/dispatch:e2e_embedder`, the target that
    sets it."""

    OTHER = "//p:api_other_test"

    def expecting(self, *, declared=True, runs_in=()):
        """The inventory of both targets of the pair: the one that skips TestD in this
        configuration, and the one whose configuration runs it. A declaration is of a test of a
        package, so both targets of the package carry it."""
        document = inventory()
        document["targets"].append(
            {"label": self.OTHER, "runner": "go", "status": "complete", "tests": [
                {"name": "TestD", "kind": "top", "evidence": ["list", "run"]}]})
        if declared:
            for held in (document["targets"][1], document["targets"][-1]):
                held["tests"][0]["conditional"] = {
                    "runs_when": "needs DISPATCH_X", "configuration": ["DISPATCH_X"],
                    "runs_in": list(runs_in), "evidence": ["declared:s.sh:7"]}
        return document

    def pair(self, document, *, here="skip", there="pass"):
        """One run of both targets: TestD as `here` says in the target that declares the skip,
        and as `there` says in the target the declaration names."""
        document["targets"][1]["tests"][0] = {"name": "TestD", "result": here,
                                              "attempt": attempt()}
        document["targets"].append(target(self.OTHER, [("TestD", there)]))
        return document

    def judged(self, *, declared=True, runs_in=(), there="pass", reference_here="skip"):
        return compare.compare(self.expecting(declared=declared, runs_in=runs_in),
                               [self.pair(full(), there=there)],
                               references=[self.pair(reference(), here=reference_here,
                                                     there=there)])

    def test_a_skip_the_named_target_ended_stays_visible_and_is_no_finding(self):
        document = self.judged(runs_in=[self.OTHER])
        self.assertEqual(document["verdict"], "pass", document["findings"])
        self.assertEqual(document["summary"]["skipped"], 1)
        skip, = document["skips"]
        self.assertEqual((skip["label"], skip["name"], skip["ended_in"]),
                         ("//p:api_part_test", "TestD", self.OTHER))
        self.assertTrue([line for line in compare.report(document)
                         if line.startswith("skipped:") and self.OTHER in line])

    def test_a_cached_result_of_the_named_target_answers_no_skip(self):
        """Only with --subset, where the named target is no target of the inventory, can that
        result reach a verdict; nothing says that this run ran the test there."""
        document = self.expecting(runs_in=[self.OTHER])
        document["targets"].pop()
        runs = [self.pair(full()), self.pair(reference())]
        for run in runs:
            run["targets"][-1]["cached"] = True
        found = compare.compare(document, runs[:1], references=runs[1:], subset=True)
        self.assertEqual(found["skips"], [])
        self.assertTrue([row for row in named(found, "test-skipped")
                         if "TestD" in row["detail"]], found["findings"])

    def test_a_skip_the_named_target_also_skipped_is_a_finding(self):
        """Nothing ran it: both attempts of the pair are in the list and neither ended it."""
        document = self.judged(runs_in=[self.OTHER], there="skip")
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        self.assertTrue([row for row in named(document, "test-skipped")
                         if row["label"] == "//p:api_part_test" and "TestD" in row["detail"]])
        self.assertEqual(document["summary"]["skipped"], 0)

    def test_a_skip_whose_declaration_names_no_other_target_is_a_finding(self):
        document = self.judged()
        self.assertEqual(document["verdict"], "incomplete")
        finding, = [row for row in named(document, "test-skipped")
                    if row["label"] == "//p:api_part_test"]
        self.assertIn("TestD", finding["detail"])

    def test_a_skip_nothing_declares_fails_and_is_a_finding(self):
        """The two refusals are independent: a skip nothing declares is a fail, and a skip no
        other target ended is incomplete, whether or not the inventory declares it."""
        document = self.judged(declared=False)
        self.assertEqual(document["verdict"], "fail")
        self.assertEqual({"undeclared-skip", "test-skipped"} & kinds(document),
                         {"undeclared-skip", "test-skipped"})

    def test_a_skip_of_a_name_the_reference_ended_in_this_target_is_a_finding(self):
        """The reference ran the same target in the same configuration and ended the name, so
        this run left it out. The other target of the pair does not excuse that."""
        document = self.judged(runs_in=[self.OTHER], reference_here="pass")
        self.assertEqual(document["verdict"], "incomplete")
        self.assertTrue([row for row in named(document, "test-skipped")
                         if row["label"] == "//p:api_part_test"])

    def test_the_same_pair_with_nothing_skipped_passes(self):
        document = compare.compare(self.expecting(runs_in=[self.OTHER]),
                                   [self.pair(full(), here="pass")],
                                   references=[self.pair(reference(), here="pass")])
        self.assertEqual(document["verdict"], "pass", document["findings"])
        self.assertEqual(document["summary"]["skipped"], 0)
        self.assertEqual(document["skips"], [])


class UnfinishedResultTests(unittest.TestCase):
    """A report that holds no pass and no failure of a test ends nothing. rules_go writes
    `<error message="No pass/skip/fail event found for test">` for a test its binary was killed
    inside, which says that the test started and that nothing says how it ended."""

    def unfinished(self, document):
        document["targets"][1]["tests"][0]["result"] = "unfinished"
        return document

    def test_a_test_the_run_left_unfinished_does_not_pass(self):
        document = compare.compare(inventory(), [self.unfinished(full())],
                                   references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        finding, = named(document, "test-not-ended")
        self.assertEqual(finding["label"], "//p:api_part_test")
        self.assertIn("TestD", finding["detail"])
        self.assertEqual(document["summary"]["ran"], 3)
        self.assertEqual(document["summary"]["failed"], 0)

    def test_a_reference_that_left_it_unfinished_ends_no_test_of_that_target(self):
        document = compare.compare(inventory(), [full()],
                                   references=[self.unfinished(reference())])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "reference-uncovered")
        self.assertEqual(finding["label"], "//p:api_part_test")

    def test_the_same_run_with_its_pass_restored_passes(self):
        self.assertEqual(compare.compare(inventory(), [full()],
                                         references=[reference()])["verdict"], "pass")


class RunNumberTests(unittest.TestCase):
    """`--runs_per_test` gives a target more than one run number, and each of them must end
    every expected name: merged into one set, the run that left a test out is invisible."""

    def two_runs(self, *, in_the_second):
        row = target("//p:api_part_test", [], actions=[action(run=1), action(run=2)])
        row["tests"] = [{"name": "TestD", "result": "pass", "attempt": attempt(run=1)}]
        if in_the_second:
            row["tests"].append({"name": "TestD", "result": "pass", "attempt": attempt(run=2)})
        observed = full()
        observed["targets"][1] = row
        return compare.compare(inventory(), [observed], references=[reference()])

    def test_a_name_the_second_run_left_out_is_a_finding(self):
        document = self.two_runs(in_the_second=False)
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "test-not-observed")
        self.assertIn("TestD", finding["detail"])
        self.assertIn("run 2", finding["detail"])

    def test_every_run_number_that_ended_it_passes(self):
        self.assertEqual(self.two_runs(in_the_second=True)["verdict"], "pass")

    def test_a_run_that_does_not_say_which_test_actions_it_had_is_named(self):
        """A document that says nothing of its run numbers would hold the run to none of them."""
        for held in (None, [], 1, ["1"], [{**action(), "run": "1"}]):
            with self.subTest(actions=held):
                observed = full()
                observed["targets"][1]["actions"] = held
                document = compare.compare(inventory(), [observed], references=[reference()])
                self.assertEqual(document["verdict"], "incomplete")
                self.assertTrue([row for row in named(document, "observation-unknown")
                                 if "which test actions" in row["detail"]])


class SharedParentTests(unittest.TestCase):
    """A target whose shards each run one part of one test reports that test in every shard it
    gave work to (`//packages/envoy/scripts:forced_order_intake_test`, whose 12 shards each run
    one cell of a matrix inside one Go test). A name the report shows to have subtests may come
    from several shards of one run number; a leaf may not."""

    def held(self):
        document = inventory()
        document["targets"][0]["tests"].append(
            {"name": "TestC/sub2", "kind": "sub", "evidence": ["run"]})
        return document

    def reported(self, *, leaf_in_both):
        row = target("//p:api_test_shard_7", [], actions=[action(shard=1), action(shard=2)])
        row["tests"] = [
            {"name": "TestC", "result": "pass", "attempt": attempt(shard=1)},
            {"name": "TestC/sub1", "result": "pass", "attempt": attempt(shard=1)},
            {"name": "TestC", "result": "pass", "attempt": attempt(shard=2)},
            {"name": "TestC/sub2", "result": "pass", "attempt": attempt(shard=2)},
        ]
        if leaf_in_both:
            row["tests"].append({"name": "TestC/sub2", "result": "pass",
                                 "attempt": attempt(shard=1)})
        return row

    def judged(self, *, leaf_in_both):
        observed = full()
        observed["targets"][0] = self.reported(leaf_in_both=leaf_in_both)
        held = reference()
        held["targets"][0] = self.reported(leaf_in_both=False)
        return compare.compare(self.held(), [observed], references=[held])

    def test_a_parent_of_subtests_reported_by_several_shards_passes(self):
        document = self.judged(leaf_in_both=False)
        self.assertEqual(document["verdict"], "pass", document["findings"])

    def test_a_leaf_reported_by_two_shards_of_one_run_fails(self):
        document = self.judged(leaf_in_both=True)
        self.assertEqual(document["verdict"], "fail")
        finding, = named(document, "double-result")
        self.assertIn("TestC/sub2", finding["detail"])
        self.assertIn("shards", finding["detail"])


class CachedResultTests(unittest.TestCase):
    def test_a_cached_result_is_incomplete_when_freshness_is_required(self):
        observed = full()
        observed["targets"][0]["cached"] = True
        document = compare.compare(inventory(), [observed], require_uncached=True,
                                   references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("cached-result", kinds(document))

    def test_a_cached_result_passes_when_cache_is_allowed(self):
        observed = full()
        observed["targets"][0]["cached"] = True
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "pass")


class UnknownInventoryTests(unittest.TestCase):
    def test_an_unknown_inventory_is_incomplete(self):
        broken = inventory()
        broken["status"] = "unknown"
        document = compare.compare(broken, [full()], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("inventory-unknown", kinds(document))

    def test_a_target_with_no_test_is_incomplete(self):
        broken = inventory()
        broken["targets"][0]["tests"] = []
        document = compare.compare(broken, [full()], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("inventory-empty", kinds(document))

    def test_an_inventory_with_no_target_is_incomplete(self):
        document = compare.compare({"schema": "legion.inventory.v1", "commit": "c0ffee",
                                    "status": "unknown", "targets": [], "unknown": []},
                                   [full()], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("inventory-empty", kinds(document))


class UnknownTargetTests(unittest.TestCase):
    """A target the inventory could not read whole is never complete, and the cases it did
    enumerate are still compared: ignorance about one file of a target does not excuse the run
    from the thousands of cases the target did enumerate."""

    def partly(self):
        document = inventory()
        document["status"] = "unknown"
        bun = document["targets"][2]
        bun["status"] = "unknown"
        bun["unknown"] = ["//b:bun_test: b/y.test.ts: the source was not read"]
        return document

    def test_the_enumerated_cases_of_an_unknown_target_are_compared(self):
        observed = full()
        observed["targets"][2]["tests"] = []
        document = compare.compare(self.partly(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "test-not-observed")
        self.assertEqual(finding["label"], "//b:bun_test")
        self.assertIn(ADDS, finding["detail"])
        self.assertEqual(document["summary"]["unknown"], 1)
        self.assertEqual(document["summary"]["targets"], 2)

    def test_an_unknown_target_never_reads_as_complete(self):
        document = compare.compare(self.partly(), [full()], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(compare.code(document["verdict"]), 2)
        self.assertTrue(any(f["label"] == "//b:bun_test"
                            for f in named(document, "inventory-unknown")))

    def test_an_unknown_target_the_reference_ran_is_no_target_the_inventory_lacks(self):
        """The inventory names an UNKNOWN target, so a reference that ran it is no sign that a
        hand took it out of the list: what it could not read is already named. A target the
        inventory does not name at all is the trimmed one."""
        document = compare.compare(self.partly(), [full()], references=[reference()])
        self.assertEqual([finding["label"] for finding in named(document, "inventory-trimmed")],
                         [])
        lacking = self.partly()
        lacking["targets"] = [entry for entry in lacking["targets"]
                              if entry["label"] != "//b:bun_test"]
        verdict = compare.compare(lacking, [full()], references=[reference()])
        finding, = named(verdict, "inventory-trimmed")
        self.assertEqual(finding["label"], "//b:bun_test")

    def test_a_failing_case_of_an_unknown_target_still_fails(self):
        observed = full()
        observed["targets"][2]["tests"] = [{"name": ADDS, "result": "skip", "attempt": attempt()}]
        document = compare.compare(self.partly(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "fail")
        self.assertIn("undeclared-skip", kinds(document))


class ReportTests(unittest.TestCase):
    def test_the_report_names_the_references_and_the_counts(self):
        document = compare.compare(inventory(), [full()], references=[reference("ref-a")])
        lines = compare.report(document)
        self.assertEqual(lines[0], "verdict: pass")
        self.assertEqual(lines[1], "references: ref-a")
        self.assertIn("4 tests", lines[2])

    def test_a_comparison_with_no_reference_says_so(self):
        lines = compare.report(compare.compare(inventory(), [full()]))
        self.assertEqual(lines[1], "references: none")


class FilteredRunTests(unittest.TestCase):
    """A filter is read on the run under test, not on the reference alone. Half the expected
    list exists because a run reported it — every `kind: sub` row and every Bun case the source
    does not name literally — so a filter that drops only subtests drops them from the proof as
    well, and nothing else in the comparison would say so."""

    def test_a_filter_on_the_run_under_test_is_a_finding(self):
        observed = full()
        observed["options"] = ["--cache_test_results=0", "--test_arg=-test.run=^TestC$"]
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "observation-filtered")
        self.assertEqual(finding["run"], "inv-1")
        self.assertIn("-test.run", finding["detail"])

    def test_a_filter_that_reaches_the_run_through_an_action_environment_is_a_finding(self):
        """Measured in a build Job: `--action_env=TESTBRIDGE_TEST_ONLY=^Test…$` takes a real
        test action from 11 reported tests to 1 (20261226T161820Z-94e961073be0-8054 against
        20261226T161820Z-cf7dcda96836-d0c2), the same shrinking as the `--test_env` control
        (20261226T161820Z-be0d1cff7eaf-945c)."""
        observed = full()
        observed["options"] = ["--action_env=TESTBRIDGE_TEST_ONLY"]
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "observation-filtered")
        self.assertIn("TESTBRIDGE_TEST_ONLY", finding["detail"])

    def test_a_run_with_no_filter_is_no_finding(self):
        document = compare.compare(inventory(), [full()], references=[reference()])
        self.assertEqual(document["verdict"], "pass")
        self.assertEqual(named(document, "observation-filtered"), [])

    def test_an_inventory_whose_evidence_run_left_tests_out_by_name_is_a_finding(self):
        """The names a run alone can give are in the list because that run reported them, so a
        filtered evidence run holds a list it could not have filled."""
        held = inventory()
        held["evidence_run"] = {"invocation": "reference-run-invocation",
                                "options": ["--test_filter=TestC"], "option_words": 48}
        document = compare.compare(held, [full()], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "inventory-filtered")
        self.assertIn("--test_filter", finding["detail"])

    def test_an_inventory_whose_evidence_run_does_not_say_what_it_read_is_unknown(self):
        """A document a hand wrote gets a clean-looking evidence run by replacing a value rather
        than dropping the key, which is the hole the word count closes on every other run."""
        for options, words in ((None, 48), ([], None), (["--test_filter=TestC"], 0)):
            with self.subTest(options=options, option_words=words):
                held = inventory()
                held["evidence_run"] = {"invocation": "reference-run-invocation",
                                        "options": options, "option_words": words}
                document = compare.compare(held, [full()], references=[reference()])
                self.assertEqual(document["verdict"], "incomplete")
                self.assertTrue([row for row in named(document, "inventory-unknown")
                                 if "its evidence run" in row["detail"]])


class OptionCountTests(unittest.TestCase):
    """What a reader kept of a command line is no evidence on its own: a list of no option out
    of a line nobody read says the same as a list of no option out of 52 words read, and a
    document a hand wrote gets the first by replacing a value rather than dropping a key."""

    def test_a_run_that_does_not_say_how_many_words_it_read_is_named(self):
        observed = full(options=(), option_words=None)
        observed["options"] = []
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = [row for row in named(document, "observation-unknown")
                    if "words read" in row["detail"]]
        self.assertEqual(finding["run"], "inv-1")

    def test_a_run_that_keeps_more_options_than_it_read_words_is_named(self):
        observed = full(option_words=0)
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertTrue([row for row in named(document, "observation-unknown")
                         if "words read" in row["detail"]])


class NarrowedInventoryTests(unittest.TestCase):
    """`collect.sh` passes `--target` for every label it is given, so every inventory it writes
    covers that selection alone. The file says so, and a comparison that is not told to judge a
    selection refuses it: the expected list is made without the job's target selection."""

    def test_an_inventory_a_target_selection_narrowed_is_refused(self):
        document = compare.compare(inventory(restricted=["//x:a_test", "//x:b_test"]), [full()],
                                   references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "inventory-restricted")
        self.assertIn("2 public test targets", finding["detail"])
        self.assertIn("//x:a_test", finding["detail"])

    def test_a_caller_that_says_it_judges_a_selection_is_told_what_is_left_out(self):
        document = compare.compare(inventory(restricted=["//x:a_test"]), [full()],
                                   references=[reference()], subset=True)
        self.assertEqual(document["verdict"], "pass")
        self.assertEqual(document["waived"]["restricted"], ["//x:a_test"])
        self.assertIn("waived: the inventory is judged as a selection, and the verdict names "
                      "the 1 public test targets it leaves out", compare.report(document))

    def test_an_inventory_that_does_not_say_whether_it_was_narrowed_is_unknown(self):
        held = inventory()
        del held["restricted"]
        document = compare.compare(held, [full()], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertTrue([row for row in named(document, "inventory-unknown")
                         if "selection of them" in row["detail"]])


class EvidenceRunTests(unittest.TestCase):
    """The subtests of the inventory are in it because a run reported them, so the file names
    that run. By design it is a reference run: an inventory made from the run under test expects
    of that run exactly what it did."""

    def test_an_inventory_made_from_a_reference_run_passes(self):
        document = compare.compare(inventory(evidence_run="reference-run-invocation"), [full()],
                                   references=[reference()])
        self.assertEqual(document["verdict"], "pass")

    def test_an_inventory_made_from_the_run_under_test_is_refused(self):
        document = compare.compare(inventory(evidence_run="inv-1-invocation"), [full()],
                                   references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "inventory-is-observed")
        self.assertIn("inv-1-invocation", finding["detail"])

    def test_an_inventory_that_names_no_evidence_run_is_unknown(self):
        held = inventory()
        del held["evidence_run"]
        document = compare.compare(held, [full()], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertTrue([row for row in named(document, "inventory-unknown")
                         if "which run its evidence came from" in row["detail"]])


class UnsaidListTests(unittest.TestCase):
    """Each document holds lists that are empty on a clean run, so a document that lacks one of
    them reads as clean unless the comparison names the hole. Without the rule, a gathering that
    reported UNKNOWN and one whose gatherer nobody asked are the same file."""

    def refused(self, kind, words, *, held=None, under=None, against=None):
        """One finding, of this kind: the hole itself and nothing it dragged in."""
        verdict = compare.compare(held or inventory(), [under or full()],
                                  references=[against or reference()])
        self.assertEqual(verdict["verdict"], "incomplete")
        self.assertEqual([row["kind"] for row in verdict["findings"]], [kind])
        self.assertIn(words, verdict["findings"][0]["detail"])

    def lacking(self, document, key):
        """The document with the key gone, and with a value there that is no list."""
        gone = {name: value for name, value in document.items() if name != key}
        return ("gone", gone), ("null", {**document, key: None}), ("no list", {**document, key: {}})

    def test_an_inventory_that_lacks_one_of_its_lists_is_unknown(self):
        for key, words in (("unknown", "what of it could not be read"),
                           ("excluded", "which tests no full run selects"),
                           ("unreadable", "the gatherer of its evidence")):
            for how, held in self.lacking(inventory(), key):
                with self.subTest(key=key, how=how):
                    self.refused("inventory-unknown", words, held=held)

    def test_a_run_that_lacks_one_of_its_lists_is_unknown(self):
        for key, words in (("unknown", "what of it could not be read"),
                           ("unreadable", "what its gatherer could not read")):
            for how, run in self.lacking(full(), key):
                with self.subTest(key=key, how=how, used_as="the run under test"):
                    self.refused("observation-unknown", words, under=run)
            for how, run in self.lacking(reference(), key):
                with self.subTest(key=key, how=how, used_as="a reference"):
                    self.refused("reference-unknown", words, against=run)

    def test_documents_whose_lists_are_all_there_and_empty_pass(self):
        document = compare.compare(inventory(), [full()], references=[reference()])
        self.assertEqual(document["verdict"], "pass")


class ObservationRowTests(unittest.TestCase):
    """What a run's own document does not say about a result it reports. A row is read with no
    result rather than refused there, so that one unreadable row cannot hide the rest of the
    target; this is the rule that names it, and a test that counts toward the total and toward
    neither the runs nor the skips would otherwise pass without a word."""

    def test_a_row_that_carries_no_result_is_named(self):
        observed = full()
        del observed["targets"][0]["tests"][0]["result"]
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = [row for row in named(document, "observation-unknown")
                    if "which is none of" in row["detail"]]
        self.assertEqual(finding["label"], "//p:api_test_shard_7")
        self.assertIn("TestC", finding["detail"])

    def test_a_result_that_is_no_result_is_named(self):
        observed = full()
        observed["targets"][0]["tests"][0]["result"] = "PASSED"
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = [row for row in named(document, "observation-unknown")
                    if "which is none of" in row["detail"]]
        self.assertIn("'PASSED'", finding["detail"])

    def test_a_target_that_does_not_say_whether_its_result_was_served_from_a_cache_is_named(self):
        observed = full()
        del observed["targets"][0]["cached"]
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = [row for row in named(document, "observation-unknown")
                    if "came from a cache" in row["detail"]]
        self.assertEqual(finding["label"], "//p:api_test_shard_7")


class NameFilterTests(unittest.TestCase):
    """A case that a Bun target's own name filter leaves out. Bun reports it as skipped, which the
    inventory says beforehand; the same case ended says that the pattern is read wrong."""

    LEFT_OUT = '["b/x.test.ts","ends"]'

    def judged(self, result, *, filtered=True, of_reference="skip"):
        held = inventory()
        held["targets"][2]["absent"] = [{"name": self.LEFT_OUT, "reason": "-t adds",
                                         **({"filter": "adds"} if filtered else {})}]
        documents = [full(), reference()]
        for document, state in zip(documents, (result, of_reference)):
            document["targets"][2]["tests"].append(
                {"name": self.LEFT_OUT, "result": state, "attempt": attempt()})
        return compare.compare(held, documents[:1], references=documents[1:])

    def test_a_case_the_filter_leaves_out_and_bun_reports_skipped_is_no_finding(self):
        document = self.judged("skip")
        self.assertEqual(document["verdict"], "pass", document["findings"])
        self.assertEqual(document["summary"]["tests"], 4)

    def test_a_case_the_filter_leaves_out_and_the_run_ended_is_a_finding(self):
        for result in ("pass", "fail", "unfinished"):
            with self.subTest(result=result):
                document = self.judged(result)
                self.assertEqual(document["verdict"], "incomplete")
                finding, = named(document, "unexpected-test")
                self.assertIn(self.LEFT_OUT, finding["detail"])

    def test_a_case_the_filter_leaves_out_and_a_reference_ended_is_a_finding(self):
        document = self.judged("skip", of_reference="pass")
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn(self.LEFT_OUT, named(document, "inventory-trimmed")[0]["detail"])

    def test_a_skip_of_a_name_that_is_absent_for_another_reason_is_a_finding(self):
        document = self.judged("skip", filtered=False)
        self.assertEqual(document["verdict"], "incomplete")
        self.assertTrue(named(document, "unexpected-test"))


class UnexpectedTargetTests(unittest.TestCase):
    """A label the run reports that the inventory accounts for nowhere. The comparison walks the
    inventory's targets, so nothing else reads the run's own list of them, and a target that is
    in the run and in no account of the inventory is a list that moved under the check."""

    def test_a_target_the_inventory_accounts_for_nowhere_is_a_finding(self):
        observed = full()
        observed["targets"].append(target("//p:ghost_test", [("TestG", "pass")]))
        document = compare.compare(inventory(), [observed], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = named(document, "unexpected-target")
        self.assertEqual((finding["run"], finding["label"]), ("inv-1", "//p:ghost_test"))

    def test_a_target_a_selection_left_out_or_no_full_run_selects_is_accounted_for(self):
        """`restricted` and `excluded` are the inventory's account of the targets it holds no
        list for, so a run that reports one of them reports no target nobody expects."""
        held = inventory(restricted=["//x:restricted_test"])
        held["excluded"] = [{"label": "//x:manual_test", "reason": "tagged manual"}]
        observed = full()
        observed["targets"].append(target("//x:restricted_test", [("TestR", "pass")]))
        observed["targets"].append(target("//x:manual_test", [("TestM", "pass")]))
        document = compare.compare(held, [observed], references=[reference()], subset=True)
        self.assertEqual(named(document, "unexpected-target"), [])
        self.assertEqual(document["verdict"], "pass")


class UnreadTargetTests(unittest.TestCase):
    """A target of the inventory that names an item it could not read is never read as whole,
    whatever its status says: both are written by one producer, and a status alone would let a
    document whose list is short read as a complete one."""

    def held(self):
        document = inventory()
        document["targets"][0]["unknown"] = [
            "//p:api_test_shard_7: p/other_test.go: the source was not read"]
        return document

    def test_an_item_a_target_could_not_read_is_a_finding_of_that_target(self):
        document = compare.compare(self.held(), [full()], references=[reference()])
        self.assertEqual(document["verdict"], "incomplete")
        finding, = [row for row in named(document, "inventory-unknown")
                    if "p/other_test.go" in row["detail"]]
        self.assertEqual(finding["label"], "//p:api_test_shard_7")

    def test_a_target_that_names_an_unread_item_is_never_whole(self):
        document = compare.compare(self.held(), [full()], references=[reference()])
        self.assertEqual(document["summary"]["unknown"], 1)
        self.assertEqual(document["summary"]["targets"], 2)
        self.assertTrue([row for row in named(document, "inventory-unknown")
                         if "the target is UNKNOWN" in row["detail"]])


class ReportWriterTests(unittest.TestCase):
    """Bazel writes a report only where the test wrote none, so a run whose reports came from
    another writer than the inventory's did not report the same thing, whatever names it holds.
    Each run is held to it, the reference as well as the run under test."""

    def documents(self, inventory_writer, *writers):
        held = inventory(evidence_run="reference-run-invocation")
        held["targets"] = [{"label": "//p:shell_test", "runner": "target", "status": "complete",
                            "writer": inventory_writer, "executable": "p/shell_test", "tests": [
                                {"name": "p/shell_test", "kind": "target",
                                 "evidence": ["graph", "run"]}]}]
        rows = []
        for writer in writers:
            rows.append(target("//p:shell_test", [("p/shell_test", "pass")],
                               actions=[action(writer=writer)]))
        return held, rows

    def test_a_run_of_the_other_writer_is_a_finding(self):
        held, (row,) = self.documents("bazel", "test")
        document = compare.compare(held, [observations([row])],
                                   references=[observations([row], run="reference-run",
                                                            role="reference")])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(kinds(document) & {"observation-writer", "reference-writer"},
                         {"observation-writer", "reference-writer"})

    def test_a_run_of_the_writer_the_inventory_names_passes(self):
        held, (row,) = self.documents("bazel", "bazel")
        document = compare.compare(held, [observations([row])],
                                   references=[observations([row], run="reference-run",
                                                            role="reference")])
        self.assertEqual(document["verdict"], "pass", document["findings"])

    def test_a_run_that_says_nothing_of_its_writer_is_a_finding(self):
        held, (row,) = self.documents("bazel", None)
        document = compare.compare(held, [observations([row])],
                                   references=[observations([row], run="reference-run",
                                                            role="reference")])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertIn("observation-writer", kinds(document))
        self.assertTrue([finding for finding in named(document, "observation-unknown")
                         if "who wrote the report" in finding["detail"]])

    def failed_row(self, attempts):
        """The target's row in a run of these attempts, each a result Bazel wrote."""
        _, (row,) = self.documents("bazel", "bazel")
        row["actions"] = [
            action(number=number, writer="bazel",
                   status="PASSED" if result == "pass" else "FAILED")
            for number, result in enumerate(attempts, 1)]
        row["tests"] = [{"name": "p/shell_test", "result": result, "attempt": attempt(number=number)}
                        for number, result in enumerate(attempts, 1)]
        return row

    def judged(self, reference_attempts, observed_attempts):
        held, _ = self.documents("bazel")
        return compare.compare(
            held, [observations([self.failed_row(observed_attempts)])],
            references=[observations([self.failed_row(reference_attempts)], run="reference-run",
                                     role="reference")])

    def test_a_failure_bazel_wrote_is_no_complete_run(self):
        document = self.judged(["pass"], ["unfinished"])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(kinds(document), {"test-unreported"})
        self.assertEqual((document["summary"]["ran"], document["summary"]["failed"]), (0, 0))

    def test_a_failure_bazel_wrote_is_no_baseline(self):
        document = self.judged(["unfinished"], ["pass"])
        self.assertEqual(document["verdict"], "incomplete")
        self.assertEqual(kinds(document), {"reference-empty", "reference-uncovered",
                                           "test-not-in-reference", "reference-incomplete"})

    def test_a_later_attempt_that_passed_stands_on_both_sides(self):
        document = self.judged(["unfinished", "pass"], ["unfinished", "pass"])
        self.assertEqual(document["verdict"], "pass", document["findings"])


if __name__ == "__main__":
    unittest.main()
