"""Patch inventory for the answer writer's daemon controls."""

load("//bazel:controls.bzl", "control_run_inventory_test")

_RUNS = [
    "//packages/daemon/internal/daemon:control_declare_answer_key_without_sending_it_run",
]

def answer_controls():
    control_run_inventory_test(
        name = "answer_control_runs",
        size = "small",
        runs = _RUNS,
        patches = ["//packages/daemon/internal/daemon:control_patches"],
        roots = ["packages/daemon/internal/daemon/controls/"],
    )
