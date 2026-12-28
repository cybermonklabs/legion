"""The build tags that the Go tests of a package of the envoy module compile with, beside their own.

They stand here because an edit of //bazel/go:defs.bzl selects every Go target of the repository in
CI, and an edit of this file selects far fewer: the targets whose tags change, and those that read it.
"""

load("//bazel/go:vet.bzl", "vet_module")

def envoy_test_tags(package):
    """The tags added to each Go test of a package, by its name, any of the repository.

    Envoy's test hooks build only under testhooks, so each test of the envoy module compiles with it,
    while the production build of each binary passes no tag. packages/envoy/infra is a module of its
    own, whose tests test Envoy's production build."""
    return ["testhooks"] if vet_module(package) == "packages/envoy" else []
