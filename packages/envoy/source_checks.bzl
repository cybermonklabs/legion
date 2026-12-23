"""Package-local inputs and source checks for Envoy."""

load("//bazel/tools:defs.bzl", "with_tools_test")

_GOFMT_TAG = "envoy-gofmt"

def envoy_source_checks():
    """Declare migration inputs and Go formatting checks for this package."""
    package = native.package_name()
    if (package != "packages/envoy" and not package.startswith("packages/envoy/")) or native.existing_rule("envoy_gofmt_subtree"):
        return
    migration_patterns = ["**/migrations/*.up.sql"]
    if package.endswith("/migrations"):
        migration_patterns.append("*.up.sql")
    native.filegroup(
        name = "envoy_migration_up_sql",
        srcs = [] if "testdata" in package.split("/") else native.glob(
            migration_patterns,
            exclude = ["**/testdata/**"],
            allow_empty = True,
        ),
        visibility = ["//packages/envoy:__pkg__"],
    )

    go_files = native.glob(["**/*.go"], allow_empty = True)
    checks = []
    if go_files:
        with_tools_test(
            name = "envoy_gofmt_test",
            size = "small",
            args = [package],
            data = go_files + ["//:bazel_pins"],
            tags = [_GOFMT_TAG] + ([] if package == "packages/envoy/infra" or package.startswith("packages/envoy/infra/") else ["x86_64"]),
            test = "//packages/envoy/checks/gofmt",
            tools = ["gofmt", "source_tree"],
        )
        checks.append(":envoy_gofmt_test")

    native.test_suite(
        name = "envoy_gofmt_subtree",
        tags = [_GOFMT_TAG],
        tests = checks + ["//" + package + "/" + sub + ":envoy_gofmt_subtree" for sub in native.subpackages(include = ["**"], allow_empty = True)],
        visibility = ["//packages/envoy:__subpackages__"],
    )
