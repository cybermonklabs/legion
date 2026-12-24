"""Patch inventories for the AgentSession runtime and simulation controls."""

load("//bazel:controls.bzl", "control_inventory_test")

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
