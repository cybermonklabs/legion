"""Every list of cluster/cluster.test.sh's parts, each a cluster_parts*.bzl file of its own;
BUILD.bazel gives each part a test target, cluster_<part>_test."""

load(":cluster_parts.bzl", "CLUSTER_TEST_PARTS")
load(":cluster_parts_shapes.bzl", "CLUSTER_TEST_PARTS_SHAPES")

CLUSTER_PART_LISTS = [
    CLUSTER_TEST_PARTS,
    CLUSTER_TEST_PARTS_SHAPES,
]
