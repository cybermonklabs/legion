"""Package-local inputs and source checks for Envoy."""

load("//bazel/tools:defs.bzl", "with_tools_test")

_GOFMT_TAG = "envoy-gofmt"

# Each exemption table a code-rule analyzer reads in the package it governs. The Go analyzers'
# astread.AnalysisTables holds the same names, and its TestAnalysisTablesAreTheBazelGuardsTables
# reads this list: keep it one quoted name per line.
_ANALYSIS_TABLES = [
    "approvalreaders_exemptions.go",
    "headcuts_exemptions.go",
    "itemwriters_exemptions.go",
    "lockwaits_exemptions.go",
    "routes_exemptions.go",
]

def envoy_require_analysis_tables(target, srcs, importpath):
    """Require exemption tables in the owning library before any build variant selects files."""
    prefix = "packages/envoy/"
    package = native.package_name()
    if not package.startswith(prefix) or importpath != "github.com/sjawhar/envoy/" + package[len(prefix):]:
        return
    for table in native.glob(_ANALYSIS_TABLES, allow_empty = True):
        label = native.package_relative_label(":" + table)
        if type(srcs) not in ("list", "tuple") or not any([native.package_relative_label(src) == label for src in srcs]):
            fail("%s must include its %s in srcs unconditionally" % (target, table))

def envoy_source_checks():
    """Declare migration inputs and Go formatting checks for this package."""
    package = native.package_name()
    if (package != "packages/envoy" and not package.startswith("packages/envoy/")) or native.existing_rule("envoy_migration_up_sql"):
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
