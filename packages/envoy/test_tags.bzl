"""The build tags that the Go tests of a package of the envoy module compile with, beside their own.

They stand here because an edit of //bazel/go:defs.bzl selects every Go test of the repository in CI,
and an edit of this file selects only the targets whose tags change, and those that read it.
bazel/bazel_patterns.py, bazel/casecap/census/main.go and tools/tagged-tests/tagged.go read a test's
tags and know testhooks as the only one added here, so another tag needs them changed too.
"""

# The packages whose tests call a test hook, and whether each one's tests compile with testhooks. A
# package turns it on here and with `# gazelle:build_tags testhooks` in its own BUILD.bazel in one
# change. bazel/test-inventory.sh refuses a tagged test file of a package without that line; with the
# line and False here, the file is in a test that leaves it out, and no check reports it.
_TESTHOOKS = {
    # The API.
    "packages/envoy/internal/dispatch/api": False,
    "packages/envoy/internal/dispatch/api/apicode": False,

    # Documents.
    "packages/envoy/internal/dispatch/docs": False,

    # The document model and Dispatch's smaller packages.
    "packages/envoy/internal/dispatch/dashboard": False,
    "packages/envoy/internal/dispatch/delivery": False,
    "packages/envoy/internal/dispatch/embedqueue": False,
    "packages/envoy/internal/dispatch/graphcensus": False,
    "packages/envoy/internal/dispatch/legion": False,
    "packages/envoy/internal/dispatch/outbox": False,
    "packages/envoy/internal/dispatch/pmdoc": False,
    "packages/envoy/internal/dispatch/pmdoc/schemanodes": False,
    "packages/envoy/internal/dispatch/refs": False,
    "packages/envoy/internal/dispatch/reviewer": False,
    "packages/envoy/internal/dispatch/routes": False,
    "packages/envoy/internal/dispatch/safedeletehooks": False,
    "packages/envoy/internal/dispatch/store": False,
    "packages/envoy/internal/dispatch/store/storetest": False,
    "packages/envoy/internal/dispatch/texttreefill": False,
    "packages/envoy/internal/dispatch/texttrees": False,

    # The commands, the bus and the sessions.
    "packages/envoy/cmd/dispatch": False,
    "packages/envoy/cmd/listener": False,
    "packages/envoy/internal/bus": False,
    "packages/envoy/internal/session": False,
    "packages/envoy/loadtest": False,
}

def envoy_test_tags(package):
    """The tags added to each Go test of a package, by its name, any of the repository."""
    return ["testhooks"] if _TESTHOOKS.get(package) else []
