"""Test of registry_test_files: it refuses a Bazel package below the registry."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("//bazel:case_rules.bzl", "analysis_case_rule", "case_end")
load(":inputs.bzl", "registry_test_files")

def _refusal_test_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "tools/moves/registry/a-map/below")
    return case_end(env)

_refusal_test = analysis_case_rule(_refusal_test_impl, expect_failure = True)

def registry_test_files_test(name, **kwargs):
    """A registry with a package below it, and the test that registry_test_files refuses it by name."""
    registry_test_files(
        name = name + "_subject",
        packages = ["tools/moves/registry/a-map/below"],
        tags = ["manual"],
    )
    _refusal_test(name = name, target_under_test = ":" + name + "_subject", **kwargs)
