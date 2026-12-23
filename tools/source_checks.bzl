load("//bazel/tools:defs.bzl", "with_tools_test")

_GOFMT_TAG = "tools-gofmt"

def tools_source_checks():
    package = native.package_name()
    sources = native.glob(["**/*.go"], allow_empty = True)
    tests = []
    if sources:
        with_tools_test(
            name = "tools_gofmt_test",
            size = "small",
            args = [package],
            data = sources + ["//:bazel_pins"],
            tags = [_GOFMT_TAG],
            test = "//tools:gofmt_command",
            tools = ["gofmt", "source_tree"],
        )
        tests.append(":tools_gofmt_test")
    native.test_suite(
        name = "tools_gofmt_subtree",
        tags = [_GOFMT_TAG],
        tests = tests + ["//" + package + "/" + sub + ":tools_gofmt_subtree" for sub in native.subpackages(include = ["**"], allow_empty = True)],
        visibility = ["//tools:__subpackages__"],
    )
