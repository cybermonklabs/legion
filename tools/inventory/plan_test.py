"""Controls for the plan builder, over hand-built rule-graph fixtures."""

import json
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory

from bazel_patterns import RuleGraph
from inventory import plan


def rule(name, kind, *, srcs=(), data=(), args=(), tags=(), env=None, race=None,
         gotags=(), embed=()):
    attribute = [
        {"name": "srcs", "stringListValue": list(srcs)},
        {"name": "data", "stringListValue": list(data)},
        {"name": "args", "stringListValue": list(args)},
        {"name": "tags", "stringListValue": list(tags)},
        {"name": "gotags", "stringListValue": list(gotags)},
        {"name": "embed", "stringListValue": list(embed)},
    ]
    if env:
        attribute.append({"name": "env", "stringDictValue": [
            {"key": key, "value": value} for key, value in env.items()]})
    if race is not None:
        attribute.append({"name": "race", "stringValue": race})
    return json.dumps({"type": "RULE", "rule": {
        "name": name, "ruleClass": kind, "attribute": attribute,
        "ruleInput": list(srcs) + list(data), "ruleOutput": []}})


WRAPPER = "//bazel/go:wrapper.sh"
CHECK = "//bazel/casecap:check"


def graph():
    return RuleGraph([
        rule("//p:api_inner", "go_test", srcs=["//p:a_test.go"], tags=["ci-inner"],
             race="on", gotags=["integration"]),
        rule("//p:api_test", "sh_test", srcs=[WRAPPER], data=["//p:api_inner", CHECK],
             args=["$(rlocationpath //p:api_inner)", "--shard", "0", "48", "-test.skip=^(A|B)$"],
             tags=["go-case-cap"], env={}),
        rule("//p:manual_test", "sh_test", srcs=[WRAPPER], data=["//p:api_inner", CHECK],
             args=["$(rlocationpath //p:api_inner)"], tags=["manual", "go-case-cap"], env={}),
        rule("//p:shell_test", "sh_test", srcs=["//p:run.sh"], tags=[]),
    ])


EXECUTABLES = {"//p:shell_test": "p/shell_test", "//p:api_test": "p/api_test"}


def by_label(document):
    return {target["label"]: target for target in document["targets"]}


class PlanTests(unittest.TestCase):
    def test_classifies_the_go_target_and_reports_its_variant(self):
        document = plan.plan(graph(), [], executables=EXECUTABLES)
        self.assertTrue(plan.complete(document))
        target = by_label(document)["//p:api_test"]
        self.assertEqual(target["runner"], "go")
        self.assertEqual(target["binary"], "//p:api_inner")
        self.assertEqual(target["variant"]["Skip"], "^(A|B)$")
        self.assertEqual(target["variant"]["Shards"], 48)
        self.assertTrue(target["variant"]["Race"])
        self.assertEqual(target["variant"]["Files"], ["p/a_test.go"])
        self.assertEqual(target["variant"]["Tags"], ["integration"])

    def test_a_go_target_is_read_with_the_tags_its_default_build_compiles(self):
        rules = RuleGraph([
            rule("//p:api_inner", "go_test", srcs=["//p:a_test.go"], tags=["ci-inner"],
                 gotags=["e2e", "testhooks", "smoke", "testhooks", "testhooks"]),
            rule("//p:api_test", "sh_test", srcs=[WRAPPER], data=["//p:api_inner", CHECK],
                 args=["$(rlocationpath //p:api_inner)"], tags=["go-case-cap"], env={}),
        ])
        target = by_label(plan.plan(rules, [], executables={"//p:api_test": "p/api_test"}))["//p:api_test"]
        self.assertEqual(target["variant"]["Tags"], ["testhooks"])

    def test_a_harness_target_names_the_file_bazel_runs_and_its_shards(self):
        """The one case of a report Bazel writes is named after that file, so the plan carries
        it: the alternative is to take the name from the run the inventory judges."""
        target = by_label(plan.plan(graph(), [], executables=EXECUTABLES))["//p:shell_test"]
        self.assertEqual(target["runner"], "target")
        self.assertNotIn("variant", target)
        self.assertEqual(target["executable"], "p/shell_test")
        self.assertEqual(target["shards"], 0)
        self.assertEqual(target["unknown"], [])

    def test_a_harness_target_nothing_names_the_file_of_is_unknown(self):
        """Nobody asked the configured graph, and the answer naming no file of it, are two
        documents, and neither leaves the target's one case named by its own run."""
        for executables, words in ((None, "nothing gathered the executables"),
                                   ({}, "name no file Bazel runs")):
            with self.subTest(executables=executables):
                document = plan.plan(graph(), [], executables=executables)
                target = by_label(document)["//p:shell_test"]
                self.assertFalse(plan.complete(document))
                self.assertIsNone(target["executable"])
                self.assertTrue(any(words in line for line in target["unknown"]),
                                target["unknown"])

    def test_a_model_target_runs_the_tests_it_names_of_its_binary(self):
        """The binary of a model target can hold a package's every test, and the model's runner
        gives it the model's alone, so the target says which, in the declaration of its binary."""
        def variant(declared):
            document = plan.plan(RuleGraph([
                rule("//p:api_inner", "go_test", srcs=["//p:a_test.go"], tags=["ci-inner"]),
                rule("//p:model_test", "sh_test", srcs=["//p:run.sh"], data=["//p:api_inner", WRAPPER],
                     tags=["go-case-cap"], env={"MODELS_GO_TEST_BINARY": declared}),
            ]), [])
            return plan.complete(document), by_label(document)["//p:model_test"]
        binary = '"binary": "$(rlocationpath :api_inner)"'
        for declared, run in ((f'{{{binary}, "run": "^(TestA|TestB)$$"}}', "^(TestA|TestB)$"),
                              (f"{{{binary}}}", "")):
            with self.subTest(declared=declared):
                complete, target = variant(declared)
                self.assertTrue(complete, target["unknown"])
                self.assertEqual(target["binary"], "//p:api_inner")
                self.assertEqual(target["variant"]["Run"], run)
        complete, target = variant(f"{{{binary}")
        self.assertFalse(complete)
        self.assertTrue(any("cannot read its Go variant" in line for line in target["unknown"]),
                        target["unknown"])

    def test_excludes_the_inner_and_the_manual_with_their_reasons(self):
        excluded = {item["label"]: item["reason"] for item in plan.plan(graph(), [])["excluded"]}
        self.assertIn("ci-inner", excluded["//p:api_inner"])
        self.assertIn("manual", excluded["//p:manual_test"])

    def test_a_target_filter_cuts_every_other_target(self):
        document = plan.plan(graph(), [], targets=["//p:api_test"])
        self.assertEqual(sorted(by_label(document)), ["//p:api_test"])
        self.assertTrue(plan.complete(document))

    def test_a_target_filter_names_a_missing_rule(self):
        document = plan.plan(graph(), [], targets=["//p:no_such_test"])
        self.assertFalse(plan.complete(document))
        self.assertTrue(any("names no rule" in line for line in document["unknown"]))

    def test_an_empty_plan_is_unknown(self):
        document = plan.plan(RuleGraph([]), [])
        self.assertFalse(plan.complete(document))
        self.assertTrue(any("names no target" in line for line in document["unknown"]))


class BunCommandTests(unittest.TestCase):
    """A Bun runner that runs `bun run <script>` names its command only in the package.json of
    its directory, so the plan must read that manifest from the tree."""

    BUN = "$(rlocationpath @bun//:bun)"

    def graph(self):
        return RuleGraph([
            rule("//c:bun_test", "sh_test",
                 args=[self.BUN, "--directory", "packages/contracts", "--junit", "--",
                       "bun", "run", "test"],
                 data=["//packages/contracts:src/x.test.ts", "//packages/contracts:src/x.ts"],
                 tags=["bun-case-cap", "bun-runner"]),
        ])

    def test_the_manifest_expands_the_command_and_picks_the_files(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            (root / "packages/contracts").mkdir(parents=True)
            (root / "packages/contracts/package.json").write_text(
                json.dumps({"scripts": {"test": "bun test"}}))
            files = ["packages/contracts/package.json", "packages/contracts/src/x.test.ts",
                     "packages/contracts/src/x.ts"]
            document = plan.plan(self.graph(), files, root=root)
        target = by_label(document)["//c:bun_test"]
        self.assertEqual(target["unknown"], [])
        self.assertEqual(target["runner"], "bun")
        self.assertEqual(target["bun"]["directory"], "packages/contracts")
        self.assertEqual(target["bun"]["files"], ["packages/contracts/src/x.test.ts"])

    def test_a_command_that_runs_no_tracked_file_is_unknown(self):
        """No source then names a case of the target, and the plan is no whole one."""
        with TemporaryDirectory() as temp:
            root = Path(temp)
            (root / "packages/contracts").mkdir(parents=True)
            (root / "packages/contracts/package.json").write_text(
                json.dumps({"scripts": {"test": "bun test"}}))
            document = plan.plan(self.graph(), ["packages/contracts/package.json"], root=root)
        self.assertFalse(plan.complete(document))
        line, = by_label(document)["//c:bun_test"]["unknown"]
        self.assertIn("//c:bun_test: its Bun command runs no tracked file", line)

    def files(self, given, *words, directory="p"):
        """The files of a target whose rule gives its test these files, for these words."""
        tracked = ["p/a.test.ts", "p/b.test.ts", "p/b.fixture.ts", "p/q/BUILD.bazel",
                   "p/q/c.test.ts", "p/live.ts"]
        graph = RuleGraph([rule(
            "//c:bun_test", "sh_test", tags=["bun-case-cap", "bun-runner"],
            data=[f"//p:{path.removeprefix('p/')}" for path in given or tracked],
            args=[self.BUN, "--directory", directory, "--junit", "--", "bun", "test", *words])])
        return by_label(plan.plan(graph, tracked))["//c:bun_test"]["bun"]["files"]

    def test_two_targets_that_split_a_directory_by_their_rules_run_their_own_files(self):
        """Their commands are one: `bun test`, which runs each test file it finds."""
        self.assertEqual(self.files(["p/a.test.ts"]), ["p/a.test.ts"])
        self.assertEqual(self.files(["p/b.test.ts", "p/b.fixture.ts", "p/q/c.test.ts"]),
                         ["p/b.test.ts", "p/q/c.test.ts"])

    def test_a_directory_named_in_the_command_runs_its_test_files_alone(self):
        self.assertEqual(self.files(None, "p/q", directory="."), ["p/q/c.test.ts"])

    def test_a_file_the_command_names_in_full_runs_whatever_its_name(self):
        self.assertEqual(self.files(None, "./live.ts"), ["p/live.ts"])

    def filtered(self, *more, script="bun test"):
        """The Bun section of a target whose command ends in these words."""
        graph = RuleGraph([rule(
            "//c:bun_test", "sh_test", tags=["bun-case-cap", "bun-runner"],
            data=["//packages/contracts:src/x.test.ts"],
            args=[self.BUN, "--directory", "packages/contracts", "--junit", "--",
                  "bun", "run", "test", *more])])
        with TemporaryDirectory() as temp:
            root = Path(temp)
            (root / "packages/contracts").mkdir(parents=True)
            (root / "packages/contracts/package.json").write_text(
                json.dumps({"scripts": {"test": script}}))
            document = plan.plan(graph, ["packages/contracts/package.json",
                                         "packages/contracts/src/x.test.ts"], root=root)
        return by_label(document)["//c:bun_test"]

    def test_the_commands_own_name_filter_is_carried(self):
        """Bazel takes the quotes off an argument, and a script's words have none."""
        for more, script, pattern in (
                ((), "bun test", None),
                (("-t", "'^a (held|silent) Send'"), "bun test", "^a (held|silent) Send"),
                (("--test-name-pattern", '"a person\'s Send"'), "bun test", "a person's Send"),
                ((), "bun test -t adds", "adds"),
                (("--timeout", "50000"), "bun test", None)):
            with self.subTest(more=more, script=script):
                target = self.filtered(*more, script=script)
                self.assertEqual(target["unknown"], [])
                self.assertEqual(target["bun"]["filter"], pattern)

    def test_a_command_with_two_name_filters_is_unknown(self):
        target = self.filtered("-t", "'one'", "-t", "'two'")
        self.assertNotIn("bun", target)
        line, = target["unknown"]
        self.assertIn("does not give one name pattern", line)

    def test_without_the_manifest_it_says_what_it_could_not_read(self):
        with TemporaryDirectory() as temp:
            document = plan.plan(self.graph(), ["packages/contracts/src/x.test.ts"],
                                 root=Path(temp))
        target = by_label(document)["//c:bun_test"]
        self.assertFalse(plan.complete(document))
        self.assertTrue(any("Bun command" in line for line in target["unknown"]))


class TargetSelectionTests(unittest.TestCase):
    """`--target` makes the plan a selection of the public test targets. `collect.sh` passes it
    for every label it is given, so every plan it writes is one, and the file says what it left
    out: without that a plan of one target and a plan of the whole repository read alike."""

    def test_a_plan_of_the_whole_graph_leaves_nothing_out(self):
        document = plan.plan(graph(), set())
        self.assertEqual(document["restricted"], [])
        self.assertEqual(sorted(by_label(document)), ["//p:api_test", "//p:shell_test"])

    def test_a_target_selection_names_the_public_targets_it_left_out(self):
        document = plan.plan(graph(), set(), targets=("//p:api_test",))
        self.assertEqual(list(by_label(document)), ["//p:api_test"])
        self.assertEqual(document["restricted"], ["//p:shell_test"])
        # The manual and ci-inner targets are no public test, so they are excluded with their
        # reason rather than left out by the selection.
        self.assertEqual(sorted(row["label"] for row in document["excluded"]),
                         ["//p:api_inner", "//p:manual_test"])

    def test_a_selection_that_names_no_rule_of_the_graph_is_unknown(self):
        document = plan.plan(graph(), set(), targets=("//p:api_test", "//x:gone_test"))
        self.assertEqual(document["restricted"], ["//p:shell_test"])
        self.assertTrue(any("//x:gone_test" in line for line in document["unknown"]))


class ExecutablesTests(unittest.TestCase):
    """The answer of the configured graph, as collect.sh writes it: one label and the path of the
    file Bazel runs for it, a tab between them."""

    def read(self, text):
        with TemporaryDirectory() as temp:
            path = Path(temp) / "executables.tsv"
            path.write_text(text)
            return plan.read_executables(path)

    def test_it_reads_a_row_of_each_repository_spelling(self):
        self.assertEqual(self.read("@@//p:shell_test\tp/shell_test\n//p:other\tp/other.sh\n"),
                         {"//p:shell_test": "p/shell_test", "//p:other": "p/other.sh"})

    def test_a_label_with_no_file_is_no_file_found(self):
        self.assertEqual(self.read("//p:shell_test\t\n"), {"//p:shell_test": ""})
        document = plan.plan(graph(), [], executables=self.read("//p:shell_test\t\n"))
        self.assertFalse(plan.complete(document))

    def test_a_row_that_is_no_row_is_refused(self):
        with self.assertRaises(ValueError):
            self.read("//p:shell_test p/shell_test\n")

    def test_two_files_for_one_label_are_refused(self):
        with self.assertRaises(ValueError):
            self.read("//p:a\tp/a\n//p:a\tp/a.sh\n")


class ShardedHarnessTests(unittest.TestCase):
    """Bazel writes one report for each shard of a rule that asks for shards, and names the case
    of each after the shard, so the plan carries the count the rule asks for."""

    def graph(self):
        return RuleGraph([
            rule("//p:shard_test", "sh_test", srcs=["//p:run.sh"]).replace(
                '"stringListValue": []}]',
                '"stringListValue": []}, {"name": "shard_count", "intValue": 4}]'),
        ])

    def test_the_plan_carries_the_count_the_rule_asks_for(self):
        document = plan.plan(self.graph(), [], executables={"//p:shard_test": "p/shard_test"})
        self.assertEqual(by_label(document)["//p:shard_test"]["shards"], 4)
        self.assertTrue(plan.complete(document))


class RigBesideBunTests(unittest.TestCase):
    """//packages/pi-legion:bun_test declares the Go case cap because its Bun cases run Go
    programs under it, and the graph names no Go test binary of it. Its cases are its Bun
    runner's, and reading it as a Go target left the whole repository's inventory UNKNOWN."""

    def graph(self):
        """The shape that matters: both case-cap tags, the Bun runner's own command, and no Go
        test binary in srcs or data. The real target reaches its runner through a service rule,
        which decides nothing here."""
        return RuleGraph([
            rule("//l:bun_test", "sh_test",
                 args=["$(rlocationpath @bun//:bun)", "--directory", "packages/pi-legion",
                       "--junit", "--", "bun", "run", "test:main"],
                 data=["//bazel/go:wrapper.sh", "//packages/pi-legion:src/x.test.ts"],
                 tags=["bun-case-cap", "go-case-cap", "bun-runner"]),
        ])

    def test_a_rig_with_no_go_test_binary_is_a_bun_target(self):
        with TemporaryDirectory() as temp:
            location = Path(temp)
            (location / "packages/pi-legion").mkdir(parents=True)
            (location / "packages/pi-legion/package.json").write_text(
                json.dumps({"scripts": {"test:main": "bun test"}}))
            document = plan.plan(
                self.graph(), ["packages/pi-legion/package.json",
                               "packages/pi-legion/src/x.test.ts"], root=location)
        target = by_label(document)["//l:bun_test"]
        self.assertEqual(target["unknown"], [])
        self.assertEqual(target["runner"], "bun")
        self.assertEqual(target["bun"]["files"], ["packages/pi-legion/src/x.test.ts"])
        self.assertTrue(plan.complete(document))


if __name__ == "__main__":
    unittest.main()
