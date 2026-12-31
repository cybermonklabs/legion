import json
import os
import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path

PLANNER = Path(__file__).resolve().with_name("daemon-go-job-bazel.py")

# Stands in for go: a package's tests are the lines of its tests file, "<name>" or "<name> <tag that it needs>".
# Each test has a file of its own, so a package whose tests all lack their tag has no Go file.
GO = """
    #!/usr/bin/env python3
    import json, os, sys
    module, args = sys.argv[2], sys.argv[3:]
    tags = next((arg.removeprefix("-tags=").split(",") for arg in args if arg.startswith("-tags=")), [])
    if args[0] == "list":
        directory = os.path.normpath(os.path.join(module, args[-1]))
        if all(set(line.split()[1:]) - set(tags) for line in open(os.path.join(directory, "tests"))):
            sys.exit("package " + args[-1] + ": build constraints exclude all Go files in " + directory)
        print(json.dumps({"Dir": directory, "ImportPath": "example.test/" + os.path.relpath(directory, os.environ["TREE"])}))
        sys.exit()
    for path in args[args.index("-list") + 2:]:
        directory = os.path.normpath(os.path.join(module, path))
        package = "example.test/" + os.path.relpath(directory, os.environ["TREE"])
        for line in open(os.path.join(directory, "tests")):
            name, *needs = line.split()
            if set(needs) <= set(tags):
                print(json.dumps({"Action": "output", "Package": package, "Output": name + "\\n"}))
        print(json.dumps({"Action": "pass", "Package": package}))
"""


class PlannerTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve() / "tree"
        self.tests = {"packages/envoy/a": "TestHook testhooks\n", "packages/envoy/b": "TestPlain\n",
                      "packages/envoy/infra/c": "TestStack\nTestHookInInfra testhooks\n", "packages/daemon/d": "TestDaemon\n"}
        for path, lines in self.tests.items():
            (self.root / path).mkdir(parents=True)
            (self.root / path / "tests").write_text(lines, encoding="utf-8")
        go = self.root.parent / "bin/go"
        go.parent.mkdir()
        go.write_text(textwrap.dedent(GO).lstrip(), encoding="utf-8")
        go.chmod(0o755)
        self.env = dict(os.environ, PATH=f"{go.parent}:{os.environ['PATH']}", TREE=str(self.root))

    def plan(self, directory, packages, tests):
        work = self.root.parent
        (work / "requested.json").write_text(json.dumps([dict(dir=directory, packages=packages, tests=tests)]), encoding="utf-8")
        server = dict(name="//bazel/postgres:server_pg_stat", attribute=[])
        rules = [server, *(dict(name=f"//{path}:t_test", attribute=[]) for path in self.tests)]
        (work / "rules.jsonl").write_text("".join(json.dumps(dict(rule=rule)) + "\n" for rule in rules), encoding="utf-8")
        for args in (("query", self.root, work / "requested.json", work / "resolved.json", self.root, "HEAD", "false"),
                     ("route", self.root, work / "resolved.json", work / "rules.jsonl", "postgres", "false")):
            result = subprocess.run([sys.executable, str(PLANNER), *map(str, args)], env=self.env, text=True, capture_output=True, check=False)
            if result.returncode:
                return result.stderr
        return [(step["product"], step["go_tags"], step["packages"], step["tests"]) for step in json.loads(result.stdout)["steps"]]

    def test_a_step_of_the_envoy_module_lists_and_runs_with_testhooks(self):
        self.assertEqual(self.plan("packages/envoy", ["./a", "./b"], ["TestHook", "TestPlain"]),
                         [("envoy", ["testhooks"], ["./a"], ["TestHook"]), ("envoy", ["testhooks"], ["./b"], ["TestPlain"])])

    def test_a_package_whose_files_all_need_the_tag_resolves(self):
        self.assertEqual(self.plan("packages/envoy", ["./a"], ["TestHook"]), [("envoy", ["testhooks"], ["./a"], ["TestHook"])])

    def test_a_step_from_the_root_takes_each_packages_own_tags(self):
        packages = [f"./{path}" for path in self.tests]
        self.assertEqual(self.plan(".", packages, ["TestHook", "TestPlain", "TestStack", "TestDaemon"]),
                         [("envoy", ["testhooks"], ["./packages/envoy/a"], ["TestHook"]),
                          ("envoy", ["testhooks"], ["./packages/envoy/b"], ["TestPlain"]),
                          ("envoy", [], ["./packages/envoy/infra/c"], ["TestStack"]),
                          ("daemon", [], ["./packages/daemon/d"], ["TestDaemon"])])

    def test_infra_never_builds_with_the_hooks(self):
        self.assertEqual(self.plan("packages/envoy/infra", ["./c"], ["TestStack"]), [("envoy", [], ["./c"], ["TestStack"])])
        self.assertIn("tests missing from all requested Go packages in .: TestHookInInfra",
                      self.plan(".", ["./packages/envoy/infra/c", "./packages/envoy/b"], ["TestHookInInfra", "TestPlain"]))


if __name__ == "__main__":
    unittest.main()
