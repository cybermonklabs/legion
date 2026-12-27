import json
import os
from pathlib import Path
import subprocess
import tempfile
import types
import unittest

LISTS = ("packages/envoy/cmd/dispatch-modules/crossing.txt", "packages/envoy/cmd/dispatch-modules/shared-kits.txt")
FIXTURE_DATE = "2026-12-27T00:00:00Z"


class Location:
    def __init__(self, value):
        self.value = Path(value)

    def __str__(self):
        return str(self.value)


class RepositoryContext:
    def __init__(self, checkout, output, environment):
        self.workspace_root = Location(checkout)
        self.output = Path(output)
        self.environment = environment
        self.commands = []

    def path(self, value):
        return Location(self.output / str(value))

    def file(self, name, content, executable=False):
        target = self.output / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content)

    def delete(self, name):
        (self.output / name).unlink()

    def getenv(self, name, default=None):
        return self.environment.get(name, default)

    def watch(self, value):
        pass

    def execute(self, args, environment=None, timeout=None):
        args = [str(value) for value in args]
        self.commands.append(args)
        env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
        env.update({key: value for key, value in (environment or {}).items() if value is not None})
        result = subprocess.run(args, cwd=self.output, env=env, capture_output=True, text=True, timeout=timeout)
        return types.SimpleNamespace(return_code=result.returncode, stdout=result.stdout, stderr=result.stderr)


def load_project():
    def fail(message):
        raise ValueError(message)

    def decode(raw, default=None):
        try:
            return json.loads(raw)
        except ValueError:
            return default

    namespace = {"fail": fail, "json": types.SimpleNamespace(decode=decode)}
    source = Path(__file__).with_name("project.bzl")
    exec(compile(source.read_text(), str(source), "exec"), namespace)
    return namespace["project"]


class CrossingInputsTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.checkout = self.root / "checkout"
        self.checkout.mkdir()
        self.git("init", "-q")
        self.git("config", "user.name", "crossing fixture")
        self.git("config", "user.email", "crossing@example.invalid")
        self.write({"packages/envoy/go.mod": "module github.com/sjawhar/envoy\n"})
        self.base = self.commit()
        self.project = load_project()

    def git(self, *args, cwd=None):
        env = dict(os.environ, GIT_AUTHOR_DATE=FIXTURE_DATE, GIT_COMMITTER_DATE=FIXTURE_DATE)
        return subprocess.check_output(["git", "-C", str(cwd or self.checkout), *args], text=True, env=env).strip()

    def write(self, files):
        for name, content in files.items():
            target = self.checkout / name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(content)

    def commit(self, files=None):
        self.write(files or {})
        self.git("add", "-A")
        self.git("commit", "-q", "--allow-empty", "-m", "fixture")
        return self.git("rev-parse", "HEAD")

    def add_lists(self):
        self.base = self.commit({name: "" for name in LISTS})

    def collect(self, mode="head", base=None):
        output = Path(tempfile.mkdtemp(dir=self.root))
        rctx = RepositoryContext(self.checkout, output, {
            "LEGION_BASE_SHA": base or self.base,
            "REGISTRY_HEAD_SHA": self.git("rev-parse", "HEAD"),
            "REGISTRY_MODE": mode,
        })
        return self.project(rctx, "git"), output, rctx

    def unpack(self, output):
        unpacked = Path(tempfile.mkdtemp(dir=self.root))
        self.git("init", "-q", "--bare", cwd=unpacked)
        subprocess.run(["git", "--git-dir", str(unpacked), "index-pack", "--stdin"],
                       input=(output / "trees.pack").read_bytes(), check=True, capture_output=True)
        return unpacked

    def show(self, unpacked, rev):
        return subprocess.run(["git", "--git-dir", str(unpacked), "cat-file", "-p", rev], capture_output=True, text=True)

    def split_map(self, marker):
        directory = "tools/moves/registry/20261227000000-split/"
        return {
            directory + "manifest.json": json.dumps({
                "id": "20261227000000-split", "kind": "file_split",
                "sources": ["packages/envoy/source.txt"], "destinations": ["packages/envoy/entries"],
                "splitter": ["sh", "split.sh"], "writes": ["packages/envoy/source.txt", "packages/envoy/entries"],
            }),
            directory + "split.sh": "#!/bin/sh\nprintf attempted > '%s'\nexit 1\n" % marker,
        }

    def test_a_head_without_a_new_map_records_no_commit_and_no_objects(self):
        for lists in (False, True):
            with self.subTest(lists=lists):
                if lists:
                    self.add_lists()
                link = self.checkout / "packages/envoy/_kept/link.go"
                link.parent.mkdir(parents=True, exist_ok=True)
                if not link.is_symlink():
                    link.symlink_to("../go.mod")
                self.commit({"README.md": "head %s\n" % lists})
                data, output, _ = self.collect()
                self.assertEqual(data["head_go_symlinks"], ["packages/envoy/_kept/link.go"])
                self.assertEqual(sorted(data["lists"]), sorted(LISTS) if lists else [])
                self.assertFalse(data["has_maps"])
                self.assertNotIn("head", data)
                self.assertEqual((output / "trees.pack").read_bytes(), b"")
                self.commit({"README.md": "a later ordinary commit %s\n" % lists})
                later, _, _ = self.collect()
                self.assertEqual(later, data)

    def test_a_new_split_map_is_packed_and_its_splitter_never_runs(self):
        marker = self.root / "trusted-checker-marker"
        self.base = self.commit({**{name: "" for name in LISTS}, "packages/envoy/source.txt": "entry\n"})
        head = self.commit(self.split_map(marker))
        data, output, rctx = self.collect()
        self.assertFalse(marker.exists())
        self.assertEqual({command[0] for command in rctx.commands}, {"git", "/bin/sh"})
        self.assertEqual([command[4] for command in rctx.commands if command[0] == "/bin/sh"], ["git"])
        self.assertEqual((data["base"], data["head"], data["added"], data["has_maps"]), (self.base, head, ["20261227000000-split"], True))
        unpacked = self.unpack(output)
        self.assertEqual(self.show(unpacked, self.base + ":packages/envoy/source.txt").stdout, "entry\n")
        self.assertEqual(self.git("--git-dir", str(unpacked), "rev-list", "--first-parent", head, "^" + self.base), head)

    def test_a_merged_range_keeps_continuity_and_the_inputs_of_a_retired_map(self):
        self.add_lists()
        directory = "tools/moves/registry/20261227000000-retired/"
        layer = self.commit({directory + "manifest.json": "{}\n", directory + "nested/split.go": "historical splitter\n"})
        for name in ("nested/split.go", "manifest.json"):
            (self.checkout / directory / name).unlink()
        self.commit()
        ordinary = self.commit({"packages/envoy/a.go": "package envoy\n"})
        data, output, _ = self.collect("merged-range")
        self.assertTrue(data["has_maps"])
        self.assertEqual(data["added"], [])
        self.assertEqual(self.show(self.unpack(output), layer + ":" + directory + "nested/split.go").stdout, "historical splitter\n")

        self.base = self.git("rev-parse", ordinary + "^")
        data, output, _ = self.collect("merged-range")
        self.assertEqual((data["has_maps"], data["head"]), (False, ordinary))
        self.assertEqual(self.show(self.unpack(output), ordinary + ":packages/envoy/a.go").stdout, "package envoy\n")

    def test_a_module_fold_packs_patches_base_and_names_its_sums(self):
        self.base = self.commit({"a/go.sum": "example.com/x v1.0.0 h1:patches=\n"})
        patches = self.base
        self.base = self.commit({**{name: "" for name in LISTS}, "a/go.sum": "example.com/x v1.1.0 h1:base=\n", "go.work.sum": "example.com/y v1.0.0 h1:work="})
        directory = "tools/moves/registry/20261227000000-fold/"
        self.commit({
            directory + "manifest.json": json.dumps({"id": "20261227000000-fold", "kind": "module_merge", "sources": ["a"], "patches_base": patches}),
            "go.sum": "example.com/x v1.1.0 h1:head=\n",
        })
        data, output, _ = self.collect()
        self.assertTrue(data["has_maps"])
        sums = sorted(path.read_text() for path in (output / "modules").glob("*/go.sum"))
        self.assertEqual(sums, sorted([
            "example.com/x v1.0.0 h1:patches=\n", "example.com/x v1.1.0 h1:base=\n",
            "example.com/x v1.1.0 h1:head=\n", "example.com/y v1.0.0 h1:work=\n",
        ]))
        self.assertEqual(self.show(self.unpack(output), patches + ":a/go.sum").stdout, "example.com/x v1.0.0 h1:patches=\n")

    def test_a_stacked_merge_keeps_the_trees_of_recursive_ordering_walks(self):
        self.add_lists()
        fork = self.base
        main_one = self.commit({"main-one.txt": "one\n"})
        main_two = self.commit({"main-two.txt": "two\n"})
        self.base = self.commit({"main-three.txt": "three\n"})
        self.git("checkout", "-q", "--detach", fork)
        left = self.commit({"tools/moves/registry/20261227000001-left/manifest.json": "{}"})
        self.git("checkout", "-q", "--detach", main_two)
        self.commit({"tools/moves/registry/20261227000002-right/manifest.json": "{}"})
        right = self.commit({"tools/moves/registry/20261227000003-right/manifest.json": "{}"})
        self.git("checkout", "-q", "--detach", left)
        self.git("merge", "-q", "--no-ff", "-m", "stacked merge", right)
        stacked = self.git("rev-parse", "HEAD")
        self.git("checkout", "-q", "--detach", self.base)
        self.git("merge", "-q", "--no-ff", "-m", "comparison merge", stacked)
        data, output, _ = self.collect()
        unpacked = self.unpack(output)
        tree = self.git("rev-parse", main_one + "^{tree}")
        self.assertEqual(self.show(unpacked, tree).returncode, 0)
        args = ["log", "--first-parent", "--diff-merges=first-parent", "--reverse", "--no-renames",
                "--diff-filter=A", "--name-only", "-z", "--format=%x00%H %P", right, "^" + left,
                "--", "tools/moves/registry/"]
        expected = subprocess.check_output(["git", "-C", str(self.checkout), *args])
        actual = subprocess.run(["git", "--git-dir", str(unpacked), *args], capture_output=True)
        self.assertEqual(actual.returncode, 0, actual.stderr)
        self.assertEqual(actual.stdout, expected)
        self.assertEqual(data["added"], ["20261227000001-left", "20261227000002-right", "20261227000003-right"])

    def test_nested_ordering_keeps_trees_below_the_fork_merge_base(self):
        self.add_lists()
        z = self.base
        w1 = self.commit({"main-one.txt": "one\n"})
        w2 = self.commit({"main-two.txt": "two\n"})
        x = self.commit({"main-three.txt": "three\n"})
        a, b = "20261227000001-a", "20261227000002-b"
        self.git("checkout", "-q", "--detach", w2)
        self.commit({"tools/moves/registry/" + a + "/input.txt": "a\n"})
        r1 = self.commit({"tools/moves/registry/" + b + "/input.txt": "b\n"})
        self.git("checkout", "-q", "--detach", z)
        q1 = self.commit({"q.txt": "q\n"})
        self.git("merge", "-q", "--no-ff", "-m", "inner merge", r1)
        m = self.git("rev-parse", "HEAD")
        self.git("checkout", "-q", "--detach", x)
        self.git("merge", "-q", "--no-ff", "-m", "base merge", m)
        self.base = self.git("rev-parse", "HEAD")
        self.git("checkout", "-q", "--detach", x)
        p1 = self.commit({"pr.txt": "pr\n"})
        self.git("merge", "-q", "--no-ff", "-m", "PR merge", m)
        for name in (a, b):
            self.commit({"tools/moves/registry/" + name + "/manifest.json": json.dumps({
                "id": name, "kind": "file_rename", "sources": ["main-one.txt"],
                "destinations": [name + ".txt"], "writes": ["main-one.txt", name + ".txt"],
            })})
        p = self.git("rev-parse", "HEAD")
        self.git("checkout", "-q", "--detach", self.base)
        self.git("merge", "-q", "--no-ff", "-m", "comparison merge", p)
        head = self.git("rev-parse", "HEAD")
        data, output, _ = self.collect()
        unpacked = self.unpack(output)
        self.assertEqual(data["added"], [a, b])
        for tip, stop in ((head, self.base), (p, self.base), (m, p1), (r1, q1)):
            args = ["log", "--first-parent", "--diff-merges=first-parent", "--reverse", "--no-renames",
                    "--diff-filter=A", "--name-only", "-z", "--format=%x00%H %P", tip, "^" + stop,
                    "--", "tools/moves/registry/"]
            expected = subprocess.check_output(["git", "-C", str(self.checkout), *args])
            actual = subprocess.run(["git", "--git-dir", str(unpacked), *args], capture_output=True)
            self.assertEqual(actual.returncode, 0, actual.stderr)
            self.assertEqual(actual.stdout, expected)
        tree = self.git("rev-parse", w1 + "^{tree}")
        self.assertEqual(self.show(unpacked, tree).returncode, 0)

    def test_head_mode_refuses_a_base_that_is_not_the_merge_base(self):
        side = self.commit({"README.md": "side\n"})
        self.git("checkout", "-q", "--detach", self.base)
        self.commit({"README.md": "other\n"})
        with self.assertRaisesRegex(ValueError, "single merge base"):
            self.collect(base=side)


if __name__ == "__main__":
    unittest.main()
