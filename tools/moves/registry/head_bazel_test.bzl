"""Tests of registry_head_bazel's own rules: which files its tree takes from the head."""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load("//bazel:case_rules.bzl", "case_end")
load("//bazel/sh:command_result.bzl", "COMMAND_RESULT_ATTRS")
load(":head_bazel.bzl", "patch_build_files", "registry_head_files")

def _patch_build_files_test_impl(ctx):
    env = unittest.begin(ctx)
    for line, want in {
        "+    \"@@//a:flag\": Label(\"@//b/c:none\"),": ["a/BUILD.bazel", "b/c/BUILD.bazel"],
        "+load('@//d')": ["d/BUILD.bazel"],
        "+    \"@@//:root\",": ["BUILD.bazel"],
        "+    \"@@//f\",": ["f/BUILD.bazel"],
        "+    \"@other//e:flag\",": [],
        "-    \"@@//removed:flag\",": [],
        "     \"@@//context:flag\",": [],
    }.items():
        asserts.equals(env, want, patch_build_files(line), "the packages of %s" % line)
    asserts.equals(env, ["a/BUILD.bazel", "b/BUILD.bazel"], patch_build_files("--- a/x\n+++ b/x\n+@@//a:x\n @@//c:x\n+@@//b:x\n"), "each added line counts")
    return case_end(env)

patch_build_files_test = unittest.make(_patch_build_files_test_impl, attrs = COMMAND_RESULT_ATTRS)

_ROOTS = {
    ".bazelrc": "",
    ".bazelversion": "",
    "BUILD.bazel": "",
    "MODULE.bazel.lock": "",
    "REPO.bazel": "",
}

_WORKSPACE = {
    "MODULE.bazel": "go_deps.from_file(go_work = \"//:go.work\")",
    "go.work": "go 1.27\n\nuse (\n\t./a\n\t./b\n)\n",
    "go.work.sum": "",
    "a/go.mod": "",
    "a/go.sum": "",
    "b/go.mod": "",
}

_ROOT_MODULE = {
    "MODULE.bazel": "go_deps.from_file(go_mod = \"//:go.mod\")",
    "go.mod": "module example.com/root\n",
    "go.sum": "",
}

_OTHER_MODULE = {
    "c/go.mod": "",
    "c/go.sum": "",
}

def _registry_head_files_test_impl(ctx):
    env = unittest.begin(ctx)
    for head, go in {
        "go.work": _WORKSPACE,
        "a root go.mod and no go.work": _ROOT_MODULE,
        "a root go.mod with no go.sum": {name: text for name, text in _ROOT_MODULE.items() if name != "go.sum"},
    }.items():
        want = _ROOTS | go
        asserts.equals(env, sorted(want), sorted(registry_head_files((want | _OTHER_MODULE).get)), "the tree of a head with %s" % head)
    return case_end(env)

registry_head_files_test = unittest.make(_registry_head_files_test_impl, attrs = COMMAND_RESULT_ATTRS)
