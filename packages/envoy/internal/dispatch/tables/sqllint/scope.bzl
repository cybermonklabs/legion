"""The production source and compiler-export inputs of the shared Dispatch SQL reader."""

load("@legion_workspace_packages//:packages.bzl", "PACKAGES")

_TREES = [
    "cmd/dispatch",
    "cmd/dispatch-",
    "cmd/merge-",
    "dispatchbody",
    "dispatchwire",
    "going",
    "internal/cistore",
    "internal/contracts",
    "internal/dispatch",
    "mergegroupcancel",
    "steprecord",
]

DISPATCH_SQL_PACKAGES = [
    package
    for package, _ in PACKAGES
    if any([
        package == "packages/envoy/" + tree or package.startswith("packages/envoy/" + tree + ("" if tree.endswith("-") else "/"))
        for tree in _TREES
    ])
]

DISPATCH_SQL_SOURCES = [
    "//:dispatch_architecture",
    "//packages/envoy:go_tree",
    "//packages/envoy/internal/dispatch/tables:all_files",
]
