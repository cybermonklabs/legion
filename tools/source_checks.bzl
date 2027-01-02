load("//bazel/tools:defs.bzl", "with_tools_test")

_GOFMT_TAG = "tools-gofmt"

def tools_source_checks():
    package = native.package_name()
    sources = native.glob(["**/*.go"], allow_empty = True)
    if sources:
        with_tools_test(
            name = "tools_gofmt_test",
            size = "small",
            args = [package],
            data = sources + ["//:bazel_pins"],
            tags = [_GOFMT_TAG],
            test = "//tools:gofmt_command",
            command_case = True,
            tools = ["gofmt", "source_tree"],
        )
