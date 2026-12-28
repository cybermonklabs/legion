"""The build tags that the Go tests of a package of the envoy module compile with, beside their own.

They stand here because an edit of //bazel/go:defs.bzl selects every Go target of the repository in
CI, and an edit of this file selects only the targets whose tags change.
"""

def envoy_test_tags(package):
    """The tags added to each Go test of package, any package of the repository.

    Envoy's test hooks build only under testhooks, so each test of the envoy module compiles with it,
    while the production build of each binary passes no tag. packages/envoy/infra is a module of its
    own, whose tests test Envoy's production build."""
    envoy = package == "packages/envoy" or package.startswith("packages/envoy/")
    infra = package == "packages/envoy/infra" or package.startswith("packages/envoy/infra/")
    return ["testhooks"] if envoy and not infra else []
