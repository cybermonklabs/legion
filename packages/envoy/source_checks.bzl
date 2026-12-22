"""Checks whose runfiles contain only the Go sources of one Envoy Bazel package."""

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools:defs.bzl", "with_tools_test")

_GOFMT_TAG = "envoy-gofmt"
_WRITER_TAG = "envoy-writer"
_WRITER_BIN = "//packages/envoy/internal/cipher/requests:writer_fixture_test"
_PLACEMENT_TAG = "envoy-placement"
_PLACEMENT_BIN = "//packages/envoy/internal/testtmp:placement_test_bin"

def envoy_source_checks():
    """Register local source checks and suites of the same checks in descendants."""
    package = native.package_name()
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

    _check_subtree(package, "envoy_gofmt_subtree", _GOFMT_TAG, checks)

    directory = package.removeprefix("packages/envoy").removeprefix("/") or "."
    excluded = directory == "internal/testtmp" or directory.startswith("internal/testtmp/") or any([
        part == "node_modules" or part == "vendor" or part.startswith(".") and part != "."
        for part in directory.split("/")
    ])
    test_files = [] if excluded else native.glob(
        ["**/*_test.go"],
        exclude = ["**/.*/**", "**/node_modules/**", "**/vendor/**"],
        allow_empty = True,
    )
    checks = []
    if test_files:
        sh_test(
            name = "envoy_placement_test",
            size = "small",
            srcs = ["//bazel/tools:with-tools.sh"],
            data = test_files + [_PLACEMENT_BIN],
            env = {
                "ENVOY_PLACEMENT_DIRECTORY": directory,
                "LEGION_WRAPPED_TEST": "$(rlocationpath %s)" % _PLACEMENT_BIN,
            },
            tags = [_PLACEMENT_TAG],
        )
        checks.append(":envoy_placement_test")

    _check_subtree(package, "envoy_placement_subtree", _PLACEMENT_TAG, checks)

    writer_files = native.glob(["**/*.go", "**/*.sh"], exclude = ["**/*_test.go"], allow_empty = True)
    checks = []
    if writer_files:
        sh_test(
            name = "envoy_writer_test",
            size = "small",
            srcs = ["//bazel/tools:with-tools.sh"],
            args = ["-test.run=^TestOnlyTheRequestsPackageWritesTheRecordTables$$"],
            data = writer_files + [_WRITER_BIN],
            env = {
                "ENVOY_WRITER_DIRECTORY": directory,
                "LEGION_WRAPPED_TEST": "$(rlocationpath %s)" % _WRITER_BIN,
            },
            tags = [_WRITER_TAG],
        )
        checks.append(":envoy_writer_test")

    _check_subtree(package, "envoy_writer_subtree", _WRITER_TAG, checks)

def _check_subtree(package, name, tag, checks):
    native.test_suite(
        name = name,
        # With no own test or subpackage, Bazel's implicit test list must also be empty.
        tags = [tag],
        tests = checks + ["//" + package + "/" + sub + ":" + name for sub in native.subpackages(include = ["**"], allow_empty = True)],
        visibility = ["//packages/envoy:__subpackages__"],
    )
