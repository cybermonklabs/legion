"""Checks whose runfiles contain only the Go sources of one Envoy Bazel package."""

load("//bazel/tools:defs.bzl", "with_tools_test")

_GOFMT_TAG = "envoy-gofmt"


def envoy_source_checks():
    """Register formatting for this package and a suite for its descendants."""
    package = native.package_name()
    if (package != "packages/envoy" and not package.startswith("packages/envoy/")) or native.existing_rule("envoy_gofmt_subtree"):
        return
    go_files = native.glob(["**/*.go"], allow_empty = True)
    checks = []
    if go_files:
        with_tools_test(
            name = "envoy_gofmt_test",
            size = "small",
            args = [package],
            data = go_files + ["//:bazel_pins"],
            tags = [_GOFMT_TAG] + ([] if package == "packages/envoy/infra" or package.startswith("packages/envoy/infra/") else ["x86_64"]),
            test = "//packages/envoy:gofmt_command",
            tools = ["gofmt", "source_tree"],
        )
        checks.append(":envoy_gofmt_test")

    native.test_suite(
        name = "envoy_gofmt_subtree",
        # With no own test or subpackage, Bazel's implicit test list must also be empty.
        tags = [_GOFMT_TAG],
        tests = checks + ["//" + package + "/" + sub + ":envoy_gofmt_subtree" for sub in native.subpackages(include = ["**"], allow_empty = True)],
        visibility = ["//packages/envoy:__subpackages__"],
    )
