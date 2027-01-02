"""Patch inventories for the AgentSession runtime and simulation controls."""

load("//bazel:controls.bzl", "control_inventory_test", "control_run_inventory_test")

_E2E = "//packages/daemon/internal/agentsession/e2e:"

_E2E_RUNS = [
    "control_e2e_accept_ineffective_shake_run",
    "control_e2e_accept_unshrinking_shake_run",
    "control_e2e_accept_oversized_prompt_run",
    "control_e2e_authenticate_first_caller_run",
    "control_e2e_driver_cost_grows_with_history_run",
    "control_e2e_driver_cost_grows_with_history_split_run",
    "control_e2e_driver_ignores_gone_executors_run",
    "control_e2e_driver_keeps_history_run",
    "control_e2e_driver_keeps_history_split_run",
    "control_e2e_driver_loads_whole_history_run",
    "control_e2e_driver_loads_whole_history_split_run",
    "control_e2e_driver_reads_whole_log_memory_run",
    "control_e2e_driver_reads_whole_log_steps_run",
    "control_e2e_driver_reads_whole_log_steps_split_run",
    "control_e2e_executor_cost_grows_with_history_run",
    "control_e2e_executor_cost_grows_with_history_split_run",
    "control_e2e_executor_ignores_lost_records_run",
    "control_e2e_fail_when_no_compaction_fits_run",
    "control_e2e_ignore_anthropic_many_image_limit_run",
    "control_e2e_ignore_fallback_image_tokens_run",
    "control_e2e_ignore_provider_image_budgets_bytes_run",
    "control_e2e_ignore_provider_image_budgets_run",
    "control_e2e_ignore_route_image_limits_run",
    "control_e2e_ignore_summary_output_tokens_run",
    "control_e2e_ignore_summary_size_run",
    "control_e2e_ignore_tool_tokens_run",
    "control_e2e_loader_reads_and_discards_older_run",
    "control_e2e_loader_reads_and_discards_older_split_run",
    "control_e2e_log_permits_every_actor_run",
    "control_e2e_measure_tail_by_index_run",
    "control_e2e_shallow_step_prefix_run",
    "control_e2e_stop_at_ineffective_shake_run",
    "control_e2e_treat_all_images_as_wide_run",
    "control_e2e_unbound_summary_transcript_run",
]
_E2E_RUN_TARGETS = [_E2E + run for run in _E2E_RUNS] + ["//bazel/controltest:control_e2e_rebuild"]

_SIMULATION = "//packages/daemon/internal/agentsession/sim:"
_SIMULATION_RUN_TARGETS = [
    _SIMULATION + "control_sim_" + fault + "_run"
    for fault in [
        "ack_before_commit",
        "act_before_saving",
        "fence_without_epoch",
        "rerun_in_doubt",
        "result_after_cancel",
        "start_without_fenced_write",
    ]
]

def agentsession_controls():
    """Declare the inventories in the calling package to keep their test labels."""
    control_inventory_test(
        name = "e2e_control_patches",
        size = "small",
        controls = [
            "//packages/daemon/internal/agentsession/e2e:control_e2e_accept_ineffective_shake",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_accept_unshrinking_shake",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_accept_oversized_prompt",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_fail_when_no_compaction_fits",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_anthropic_many_image_limit",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_fallback_image_tokens",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_provider_image_budgets",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_route_image_limits",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_summary_output_tokens",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_summary_size",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_ignore_tool_tokens",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_measure_tail_by_index",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_stop_at_ineffective_shake",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_treat_all_images_as_wide",
            "//packages/daemon/internal/agentsession/e2e:control_e2e_unbound_summary_transcript",
        ],
        patches = ["//packages/daemon/internal/agentsession/e2e:a18_control_patches"],
        roots = ["packages/daemon/internal/agentsession/e2e/controls/"],
    )
    control_run_inventory_test(
        name = "e2e_control_runs",
        size = "small",
        runs = _E2E_RUN_TARGETS,
        patches = [_E2E + "control_patches"],
        roots = ["packages/daemon/internal/agentsession/e2e/controls/"],
    )
    control_inventory_test(
        name = "simulation_control_patches",
        size = "small",
        controls = [
            "//packages/daemon/internal/agentsession/driver:control_simulation_act_before_saving",
            "//packages/daemon/internal/agentsession/driver:control_simulation_rerun_in_doubt",
            "//packages/daemon/internal/agentsession/executor:control_simulation_start_without_fenced_write",
            "//packages/daemon/internal/agentsession/gateway:control_simulation_ack_before_commit",
            "//packages/daemon/internal/agentsession/sessionlog:control_simulation_fence_without_epoch",
            "//packages/daemon/internal/core/agentsession:control_simulation_result_after_cancel",
        ],
        patches = ["//packages/daemon/internal/agentsession/sim:control_patches"],
        roots = ["packages/daemon/internal/agentsession/sim/controls/"],
    )
    control_run_inventory_test(
        name = "simulation_control_runs",
        size = "small",
        runs = _SIMULATION_RUN_TARGETS,
        patches = [_SIMULATION + "control_patches"],
        roots = ["packages/daemon/internal/agentsession/sim/controls/"],
    )
    native.test_suite(
        name = "harness_runtime_control_runs",
        tags = ["manual"],
        tests = [":e2e_control_runs", ":simulation_control_runs"] + _E2E_RUN_TARGETS + _SIMULATION_RUN_TARGETS,
    )
