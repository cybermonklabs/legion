"""Test of registry_test_files: it refuses a Bazel package below the registry."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("//bazel/sh:command_result.bzl", "command_rule_test")
load(":inputs.bzl", "registry_test_files")

def _refusal_test_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "tools/moves/registry/a-map/below")
    return analysistest.end(env)

_refusal_test = analysistest.make(_refusal_test_impl, expect_failure = True)

def registry_test_files_test(name, **kwargs):
    """A registry with a package below it, and the test that registry_test_files refuses it by name."""
    registry_test_files(
        name = name + "_subject",
        packages = ["tools/moves/registry/a-map/below"],
        tags = ["manual"],
    )
    command_rule_test(_refusal_test, name = name, target_under_test = ":" + name + "_subject", **kwargs)
