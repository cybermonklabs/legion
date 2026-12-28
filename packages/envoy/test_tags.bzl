"""The build tags that each Go test of the envoy module compiles with, beside its own.

They stand here because an edit of //bazel/go:defs.bzl selects every Go target of the repository in
CI, and an edit of this file selects only the targets whose tags change.
"""

ENVOY_TEST_TAGS = ["testhooks"]
