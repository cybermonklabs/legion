"""The build tags that the Go tests of a package of the envoy module compile with, beside their own.

They stand here because an edit of //bazel/go:defs.bzl selects every Go test of the repository in CI,
and an edit of this file selects only the targets whose tags change, and those that read it.
These read a test's tags and know testhooks as the only one added here, so another tag needs them
changed too: bazel/bazel_patterns.py, bazel/casecap/census/main.go, tools/tagged-tests/tagged.go, and
daemon_go_job_test_selection.py, daemon-go-job-bazel.py and daemon-go-job-run.sh in scripts/e2e/lib.
bazel/go/testhooks_off.py knows which packages take it.

A package with a test file under testhooks has `# gazelle:build_tags testhooks` in its BUILD.bazel.
bazel/test-inventory.sh refuses such a file in a package without that line.
"""

def envoy_test_tags(package):
    """The tags added to each Go test of a package, by its name, any of the repository.

    Every package of the envoy module takes testhooks. packages/envoy/infra is a module of its own,
    whose tests test the production build."""
    infra = package == "packages/envoy/infra" or package.startswith("packages/envoy/infra/")
    module = package in ["dispatch", "packages/envoy"] or package.startswith("dispatch/") or package.startswith("packages/envoy/")
    production = package in ["packages/envoy/internal/dispatch/mergewindow", "packages/envoy/internal/dispatch/mergebot"]
    return ["testhooks"] if module and not infra and not production else []
