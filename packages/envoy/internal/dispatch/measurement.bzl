"""Go archives that add operator measurements to an existing package."""

load("//bazel/go:defs.bzl", "go_library")

def measurement_library(**kwargs):
    """Build a command-only variant without indexing it as a second package in Gazelle."""
    go_library(**kwargs)
