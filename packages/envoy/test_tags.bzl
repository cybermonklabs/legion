"""The build tags that the Go tests of a package of the envoy module compile with, beside their own.

They stand here because an edit of //bazel/go:defs.bzl selects every Go target of the repository in
CI, and an edit of this file selects far fewer: the targets whose tags change, and those that read it.
"""

def envoy_test_tags(_package):
    """The tags added to each Go test of a package, by its name, any of the repository. None has any."""
    return []
