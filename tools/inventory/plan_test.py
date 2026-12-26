"""Controls for the plan builder, over hand-built rule-graph fixtures."""

import json
import unittest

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


def by_label(document):
    return {target["label"]: target for target in document["targets"]}


class PlanTests(unittest.TestCase):
    def test_classifies_the_go_target_and_reports_its_variant(self):
        document = plan.plan(graph(), [])
        self.assertTrue(plan.complete(document))
        target = by_label(document)["//p:api_test"]
        self.assertEqual(target["runner"], "go")
        self.assertEqual(target["binary"], "//p:api_inner")
        self.assertEqual(target["variant"]["Skip"], "^(A|B)$")
        self.assertEqual(target["variant"]["Shards"], 48)
        self.assertTrue(target["variant"]["Race"])
        self.assertEqual(target["variant"]["Files"], ["p/a_test.go"])
        self.assertEqual(target["variant"]["Tags"], ["integration"])

    def test_a_harness_target_expects_only_itself(self):
        target = by_label(plan.plan(graph(), []))["//p:shell_test"]
        self.assertEqual(target["runner"], "target")
        self.assertNotIn("variant", target)

    def test_excludes_the_inner_and_the_manual_with_their_reasons(self):
        excluded = {item["label"]: item["reason"] for item in plan.plan(graph(), [])["excluded"]}
        self.assertIn("ci-inner", excluded["//p:api_inner"])
        self.assertIn("manual", excluded["//p:manual_test"])

    def test_a_target_filter_names_a_missing_rule(self):
        document = plan.plan(graph(), [], targets=["//p:no_such_test"])
        self.assertFalse(plan.complete(document))
        self.assertTrue(any("names no rule" in line for line in document["unknown"]))

    def test_an_empty_plan_is_unknown(self):
        document = plan.plan(RuleGraph([]), [])
        self.assertFalse(plan.complete(document))
        self.assertTrue(any("names no target" in line for line in document["unknown"]))


if __name__ == "__main__":
    unittest.main()
