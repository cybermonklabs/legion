"""The build tags that the Go tests of a package of the envoy module compile with, beside their own.

They stand here because an edit of //bazel/go:defs.bzl selects every Go test of the repository in CI,
and an edit of this file selects only the targets whose tags change, and those that read it.
bazel/bazel_patterns.py, bazel/casecap/census/main.go and tools/tagged-tests/tagged.go read a test's
tags and know testhooks as the only one added here, so another tag needs them changed too.

A package turns testhooks on here and with `# gazelle:build_tags testhooks` in its own BUILD.bazel in
one change. bazel/test-inventory.sh refuses a tagged test file of a package without that line; with
the line and False here, the file is in a test that leaves it out, and no check reports it.
"""

_TESTHOOKS = {
    "packages/envoy/internal/dispatch/api": True,
    "packages/envoy/internal/dispatch/api/apicode": False,
} | {
    "packages/envoy/internal/dispatch/docs": True,
} | {
    "packages/envoy/internal/dispatch/dashboard": True,
    "packages/envoy/internal/dispatch/delivery": True,
    "packages/envoy/internal/dispatch/embedqueue": True,
    "packages/envoy/internal/dispatch/graphcensus": True,
    "packages/envoy/internal/dispatch/legion": True,
    "packages/envoy/internal/dispatch/outbox": True,
    "packages/envoy/internal/dispatch/pmdoc": True,
    "packages/envoy/internal/dispatch/pmdoc/schemanodes": True,
    "packages/envoy/internal/dispatch/refs": True,
    "packages/envoy/internal/dispatch/reviewer": True,
    "packages/envoy/internal/dispatch/routes": False,
    "packages/envoy/internal/dispatch/safedeletehooks": True,
    "packages/envoy/internal/dispatch/store": True,
    "packages/envoy/internal/dispatch/store/storetest": True,
    "packages/envoy/internal/dispatch/texttreefill": True,
    "packages/envoy/internal/dispatch/texttrees": True,
} | {
    "packages/envoy/cmd/dispatch": True,
    "packages/envoy/cmd/listener": True,
    "packages/envoy/internal/bus": True,
    "packages/envoy/internal/session": True,
    "packages/envoy/loadtest": True,
}

def envoy_test_tags(package):
    """The tags added to each Go test of a package, by its name, any of the repository.

    Every package of the envoy module takes testhooks. packages/envoy/infra is a module of its own,
    whose tests test the production build."""
    infra = package == "packages/envoy/infra" or package.startswith("packages/envoy/infra/")
    module = package == "packages/envoy" or package.startswith("packages/envoy/")
    return ["testhooks"] if _TESTHOOKS.get(package) or module and not infra else []
