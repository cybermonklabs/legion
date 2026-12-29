import json
import os
import sys
import tempfile
import unittest
from pathlib import Path

TOOLS = Path(__file__).resolve().parents[3]
sys.path[:0] = [str(TOOLS / "bazel"), str(TOOLS / "bazel/go")]
from bazel_patterns import RuleGraph  # noqa: E402
from daemon_go_job_test_selection import select, selectors  # noqa: E402
from go_name_lists import go_tests  # noqa: E402

PACKAGE = "//packages/p"


def rule(name, kind, *, test=None, **lists):
    attribute = [{"name": key, "stringListValue": value} for key, value in lists.items()]
    if test:
        attribute.append({"name": "test", "stringValue": test})
    return json.dumps({"type": "RULE", "rule": {"name": name, "ruleClass": kind, "attribute": attribute}})


def service_test(name, *services, gotags):
    """The three rules of a Go test that runs beside services: its binary, its runner and itself."""
    label = f"{PACKAGE}:{name}"
    return [rule(f"{label}_inner", "go_test", srcs=[f"{label}.go"], tags=["ci-inner"], gotags=gotags),
            rule(f"{label}_runner", "sh_test", srcs=["//bazel/go:wrapper.sh"], data=[f"{label}_inner"], tags=["manual"]),
            rule(label, "service_test", test=f"{label}_runner", data=[f"{label}_inner"], services=list(services))]


class SelectionTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(directory.name)
        Path("packages/p").mkdir(parents=True)
        for name, test in (("board_test", "TestBoard"), ("frames_test", "TestFrames")):
            Path(f"packages/p/{name}.go").write_text(f"package p\n\nfunc {test}(t *testing.T) {{}}\n", encoding="utf-8")

    def selection(self, *gotags, board_service="//bazel/postgres:server"):
        graph = RuleGraph([
            *service_test("board_test", board_service, gotags=list(gotags)),
            *service_test("frames_test", "//bazel/postgres:server", "//bazel/clickhouse:server", gotags=list(gotags))])
        routes = selectors(graph, nats=False)
        return select({PACKAGE: routes.get(PACKAGE)}, ["TestBoard", "TestFrames"])

    def test_a_test_on_a_service_the_job_lacks_is_ci_only_in_a_package_built_with_testhooks(self):
        self.assertEqual(list(self.selection()["ci_only"]), ["TestFrames"])
        self.assertEqual(list(self.selection("testhooks")["ci_only"]), ["TestFrames"])

    def test_a_configured_tag_list_reads_as_its_default_branch(self):
        self.assertEqual(self.ci_only("e2e", "testhooks", "smoke", "testhooks"), ["TestFrames"])

    def test_a_rule_of_another_build_tag_gives_the_job_no_answer(self):
        self.assertEqual(list(self.selection("e2e", "testhooks")["ci_only"]), [])

    def test_the_job_supplies_the_combined_daemon_and_dispatch_postgres_service(self):
        selection = self.selection("testhooks", board_service="//bazel/postgres:server_daemon_dispatch")

        self.assertEqual(selection["groups"], [{"packages": [PACKAGE], "tests": ("TestBoard",)}])
        self.assertEqual(list(selection["ci_only"]), ["TestFrames"])

    def test_a_targets_gotags_are_the_tags_its_binary_is_built_with(self):
        for printed, built in (
            ((), ()),
            (("testhooks",), ("testhooks",)),
            (("e2e", "testhooks", "smoke", "testhooks"), ("testhooks",)),
        ):
            with self.subTest(printed=printed):
                graph = RuleGraph(service_test("board_test", "//bazel/postgres:server", gotags=list(printed)))
                self.assertEqual(go_tests(graph=graph)[f"{PACKAGE}:board_test"].gotags, built)


if __name__ == "__main__":
    unittest.main()
