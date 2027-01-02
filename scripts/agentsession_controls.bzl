"""Patch inventories for the AgentSession runtime and simulation controls."""

load("//bazel:controls.bzl", "control_inventory_test", "control_run_inventory_test")

_E2E = "//packages/daemon/internal/agentsession/e2e:"

_E2E_RUNS = [
    "control_e2e_accept_ineffective_shake_run",
    "control_e2e_accept_unshrinking_shake_run",
    "control_e2e_accept_oversized_prompt_run",
    "control_e2e_authenticate_first_caller_run",
    "control_e2e_bash_interceptor_allows_denials_run",
    "control_e2e_bash_interceptor_checks_piped_stdin_run",
    "control_e2e_child_mcp_ignores_subset_run",
    "control_e2e_child_mcp_offers_unnarrowed_tools_run",
    "control_e2e_driver_cost_grows_with_history_run",
    "control_e2e_driver_cost_grows_with_history_split_run",
    "control_e2e_driver_drops_bundle_hooks_run",
    "control_e2e_driver_drops_inherited_hooks_run",
    "control_e2e_driver_ignores_gone_executors_run",
    "control_e2e_driver_ignores_hook_deny_run",
    "control_e2e_driver_ignores_mcp_ends_turn_wildcard_run",
    "control_e2e_driver_keeps_history_run",
    "control_e2e_driver_keeps_history_split_run",
    "control_e2e_driver_loads_whole_history_run",
    "control_e2e_driver_loads_whole_history_split_run",
    "control_e2e_driver_loads_workspace_hooks_run",
    "control_e2e_driver_reads_whole_log_memory_run",
    "control_e2e_driver_reads_whole_log_steps_run",
    "control_e2e_driver_reads_whole_log_steps_split_run",
    "control_e2e_driver_repeats_stop_hook_run",
    "control_e2e_driver_reruns_hook_run",
    "control_e2e_driver_resends_mcp_driver_run",
    "control_e2e_driver_sends_http_mcp_to_executor_run",
    "control_e2e_driver_tool_user_skips_start_check_run",
    "control_e2e_executor_cost_grows_with_history_run",
    "control_e2e_executor_cost_grows_with_history_split_run",
    "control_e2e_executor_ignores_lost_records_run",
    "control_e2e_executor_ignores_workspace_run",
    "control_e2e_failed_setup_starts_mcp_run",
    "control_e2e_fail_when_no_compaction_fits_run",
    "control_e2e_gateway_ignores_forged_hooks_run",
    "control_e2e_gateway_ignores_workspace_run",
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
    "control_e2e_mcp_refreshes_tools_mid_window_run",
    "control_e2e_mcp_result_skips_chunking_run",
    "control_e2e_measure_tail_by_index_run",
    "control_e2e_opening_checkpoint_consumes_compaction_run",
    "control_e2e_pinned_setup_hides_mcp_run",
    "control_e2e_recovered_setup_omits_definition_run",
    "control_e2e_recovery_skips_invalidated_compaction_run",
    "control_e2e_replay_drops_skipped_compaction_run",
    "control_e2e_request_prepends_hook_text_run",
    "control_e2e_shallow_step_prefix_run",
    "control_e2e_stop_at_ineffective_shake_run",
    "control_e2e_treat_all_images_as_wide_run",
    "control_e2e_unbound_summary_transcript_run",
    "control_e2e_unreadable_definition_offers_bundle_mcp_run",
    "control_e2e_window_keeps_old_authority_run",
    "control_e2e_window_replays_old_hooks_run",
    "control_e2e_window_switches_while_busy_run",
]
_E2E_RUN_TARGETS = [_E2E + run for run in _E2E_RUNS] + ["//bazel/controltest:control_e2e_rebuild"]

_SIMULATION = "//packages/daemon/internal/agentsession/sim:"
_SIMULATION_RUN_TARGETS = [
    _SIMULATION + "control_sim_" + fault + "_run"
    for fault in [
        "ack_before_commit",
        "act_before_saving",
        "driver_sends_before_start",
        "executor_sends_before_start",
        "fence_without_epoch",
        "rerun_in_doubt",
        "resend_mcp_call",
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
        name = "e2e_paired_control_patches",
        size = "small",
        controls = [
            _E2E + "control_e2e_driver_resends_mcp_executor",
            _E2E + "control_e2e_executor_accepts_mcp_resend",
        ],
        patches = [_E2E + "paired_control_patches"],
        roots = ["packages/daemon/internal/agentsession/e2e/controls/"],
    )
    control_inventory_test(
        name = "simulation_control_patches",
        size = "small",
        controls = [
            "//packages/daemon/internal/agentsession/driver:control_simulation_act_before_saving",
            "//packages/daemon/internal/agentsession/driver:control_simulation_driver_sends_before_start",
            "//packages/daemon/internal/agentsession/driver:control_simulation_resend_mcp_call",
            "//packages/daemon/internal/agentsession/driver:control_simulation_resend_mcp_call_executor",
            "//packages/daemon/internal/agentsession/driver:control_simulation_rerun_in_doubt",
            "//packages/daemon/internal/agentsession/executor:control_simulation_executor_sends_before_start",
            "//packages/daemon/internal/agentsession/executor:control_simulation_start_without_fenced_write",
            "//packages/daemon/internal/agentsession/gateway:control_simulation_ack_before_commit",
            "//packages/daemon/internal/agentsession/sessionlog:control_simulation_fence_without_epoch",
            "//packages/daemon/internal/core/agentsession:control_simulation_result_after_cancel",
        ],
        patches = [_SIMULATION + "control_patches", _SIMULATION + "paired_control_patches"],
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
