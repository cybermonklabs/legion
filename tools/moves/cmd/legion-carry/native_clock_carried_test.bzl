"""Tests of the names that @native_clock_carried's BUILD files give Go modules."""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load("//bazel:case_rules.bzl", "case_end")
load("//bazel/sh:command_result.bzl", "COMMAND_RESULT_ATTRS")
load(":native_clock_carried.bzl", "go_module_repos", "name_go_modules")

_MODULE = """\
go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.from_file(go_mod = "//:go.mod")
use_repo(go_deps, "com_github_a_b", "org_c")
use_repo(
    go_deps,
    "com_github_a_b_v2",
)

bun = use_extension("//bazel/bun:extensions.bzl", "bun")
use_repo(bun, "bun_deps")
"""

def _go_module_repos_test_impl(ctx):
    env = unittest.begin(ctx)
    asserts.equals(env, ["com_github_a_b", "org_c", "com_github_a_b_v2"], go_module_repos(_MODULE))
    asserts.equals(env, [], go_module_repos("use_repo(bun, \"bun_deps\")\n"))
    return case_end(env)

go_module_repos_test = unittest.make(_go_module_repos_test_impl, attrs = COMMAND_RESULT_ATTRS)

def _name_go_modules_test_impl(ctx):
    env = unittest.begin(ctx)
    repos = ["com_github_a_b", "com_github_a_b_v2", "org_c"]
    for build, want, absent in [
        ("deps = [\"@com_github_a_b//d:e\", \":f\"]", "deps = [\"@@g+com_github_a_b//d:e\", \":f\"]", []),
        ("\"@com_github_a_b_v2//:v2\"", "\"@@g+com_github_a_b_v2//:v2\"", []),
        ("\"@org_c//d:e\", \"@org_c//f\", \"@org_c//:f\"", "\"//.native-clock-pin/absent/org_c:d=e\", \"//.native-clock-pin/absent/org_c:f\", \"//.native-clock-pin/absent/org_c:=f\"", ["org_c"]),
        ("load(\"@rules_go//go:def.bzl\", \"x\")", "load(\"@rules_go//go:def.bzl\", \"x\")", []),
    ]:
        asserts.equals(env, (want, absent), name_go_modules(build, repos, ["com_github_a_b", "com_github_a_b_v2"], "g+"), build)
    return case_end(env)

name_go_modules_test = unittest.make(_name_go_modules_test_impl, attrs = COMMAND_RESULT_ATTRS)
