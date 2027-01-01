"""The AgentSession formal model targets and the catalog IDs they cover."""

load("//bazel/sh:defs.bzl", "deadline_test")
load("//bazel/tools:defs.bzl", "with_tools_test")

_AGENTSESSION_PARTS = {
    "scripted": ["cpu:4"],
    "inductive-init": ["cpu:2"],
    "inductive-false-init": ["cpu:2"],
    "inductive-gateway": ["cpu:2"],
    "inductive-driver": ["cpu:2"],
    "inductive-driver-lease": ["cpu:2"],
    "inductive-executor": ["cpu:2"],
    "inductive-faults": ["cpu:2"],
    "inductive-crash": ["cpu:2"],
    "inductive-stop": ["cpu:2"],
    "inductive-launch": ["cpu:2"],
    "inductive-log": ["cpu:2"],
    "inductive-start": ["cpu:2"],
    "witness-one": ["cpu:2"],
    "witness-two": ["cpu:2"],
    "witness-three": ["cpu:2"],
    "witness-four": ["cpu:2"],
    "witness-five": ["cpu:2"],
    "witness-six": ["cpu:2"],
    "fault-fence": ["cpu:2"],
    "fault-fence-stale-write": ["cpu:2"],
    "fault-reconcile-during-run": ["cpu:2"],
    "fault-log": ["cpu:2"],
    "fault-checkpoint-splits-pair": ["cpu:2"],
    "fault-mark-may-have-run-after-result": ["cpu:2"],
    "fault-cancel": ["cpu:2"],
    "fault-kill-running-as-not-started": ["cpu:2"],
    "fault-mark-may-have-run-with-record": ["cpu:2"],
    "fault-starting": ["cpu:2"],
} | {
    "scripted-%d" % part: ["cpu:4"]
    for part in range(2, 24)
} | {
    "witness-%d" % part: ["cpu:2"]
    for part in range(7, 97)
}

_CONTROL_SCRIPT = "agentsession/control-run.sh"

AGENTSESSION_PART_IDS = ["agentsession/" + part for part in _AGENTSESSION_PARTS]

def agentsession_targets(catalog_reads):
    """Declare the AgentSession tests under their existing //tests/models labels."""
    for part, tags in _AGENTSESSION_PARTS.items():
        with_tools_test(
            name = "formal_model_agentsession_" + part.replace("-", "_"),
            size = "small",
            args = [
                "--",
                "bash",
                "tests/models/matrix-leg.sh",
                "part",
                "$${TEST_SRCDIR}/_main/$(rootpath //tools/models/cmd/models)",
                "agentsession/" + part,
            ],
            data = catalog_reads + ["matrix-leg.sh"],
            deadline = 59,
            tags = ["block-network"] + tags,
            test = "//bazel/sh:checkout.sh",
            tools = [
                "git",
                "go",
                "model_tools",
                "source_tree",
            ],
        )

    for patch in native.glob(["agentsession/proof-controls/*.patch"], allow_empty = False):
        part = patch.split("/")[-1].removesuffix(".patch")
        with_tools_test(
            name = "control_agentsession_" + part.replace("-", "_"),
            size = "small",
            args = [
                "--",
                "bash",
                "tests/models/" + _CONTROL_SCRIPT,
                "proof",
                part,
                "$${TEST_SRCDIR}/_main/$(rootpath //tools/models/cmd/models)",
            ],
            data = catalog_reads + ["matrix-leg.sh", _CONTROL_SCRIPT],
            deadline = 59,
            tags = ["block-network"] + _AGENTSESSION_PARTS[part],
            test = "//bazel/sh:checkout.sh",
            tools = ["git", "go", "jq", "model_tools", "source_tree"],
        )

    for part, model in [
        ("inductive", "agentsession_ind.qnt"),
        ("log", "agentsession.qnt"),
        ("simulation", "agentsession_sim.qnt"),
    ]:
        with_tools_test(
            name = "formal_model_agentsession_typecheck_" + part,
            size = "small",
            args = ["--", "bash", "tests/models/" + _CONTROL_SCRIPT, "typecheck", model],
            data = [_CONTROL_SCRIPT, "//:bazel_pins"] + native.glob(["agentsession/*.qnt"]),
            deadline = 59,
            tags = ["block-network", "cpu:2"],
            test = "//bazel/sh:checkout.sh",
            tools = ["jq", "quint", "source_tree"],
        )

    for suffix, control_args in [
        ("", ["summary-drifts"]),
        ("_two", ["summary-clean", "0x5317c"]),
        ("_three", ["summary-clean", "0x9d242"]),
        ("_four", ["summary-clean", "0xe55e7"]),
    ]:
        with_tools_test(
            name = "control_agentsession_summary_drifts" + suffix,
            size = "small",
            args = ["--", "bash", "tests/models/" + _CONTROL_SCRIPT] + control_args,
            data = [
                _CONTROL_SCRIPT,
                "agentsession/agentsession.qnt",
                "agentsession/bounds.qnt",
                "agentsession/faults/summary-drifts.patch",
                "agentsession/protocol.qnt",
                "agentsession/protocol_state.qnt",
                "agentsession/protocol_stop.qnt",
                "agentsession/protocol_reaper.qnt",
                "agentsession/protocol_gateway.qnt",
                "agentsession/protocol_driver.qnt",
                "agentsession/protocol_executor.qnt",
                "//:bazel_pins",
            ],
            deadline = 59,
            tags = ["block-network", "cpu:2"],
            test = "//bazel/sh:checkout.sh",
            tools = ["git", "quint", "source_tree"],
        )

    with_tools_test(
        name = "formal_model_agentsession_liveness",
        size = "small",
        args = [
            "--",
            "env",
            "MODELS_JAVA=1",
            "$${TEST_SRCDIR}/_main/$(rootpath //tools/models/cmd/models)",
            "run",
            "agentsession-liveness",
            "--depth",
            "ci",
            "--jobs",
            "4",
            "--enforce-limit",
        ],
        data = catalog_reads,
        deadline = 60,
        tags = ["block-network", "cpu:4"],
        test = "//bazel/sh:checkout.sh",
        tools = [
            "git",
            "go",
            "model_tools",
            "source_tree",
        ],
    )

    deadline_test(
        name = "agentsession_steps",
        size = "small",
        src = "agentsession/steps-agree.sh",
        args = [
            "$(rootpath agentsession/protocol.qnt)",
            "$(rootpath agentsession/agentsession_ind.qnt)",
            "$(rootpath manifest.json)",
            "$(rootpath agentsession/agentsession.qnt)",
        ],
        data = [
            "agentsession/agentsession.qnt",
            "agentsession/agentsession_ind.qnt",
            "agentsession/protocol.qnt",
            "manifest.json",
            "//:bazel_pins",
        ],
    )

    deadline_test(
        name = "agentsession_proof_controls_apply",
        size = "small",
        src = "agentsession/proof-controls-applies.sh",
        data = [
            "manifest.json",
            "//:bazel_pins",
        ] + native.glob([
            "agentsession/*.qnt",
            "agentsession/faults/*.patch",
            "agentsession/proof-controls/*.patch",
        ]),
        deadline = 30,
    )

    native.exports_files(
        [
            "agentsession/agentsession.qnt",
            "agentsession/bounds.qnt",
            "agentsession/protocol.qnt",
            "agentsession/protocol_state.qnt",
            "agentsession/protocol_gateway.qnt",
            "agentsession/protocol_driver.qnt",
            "agentsession/protocol_executor.qnt",
            "agentsession/protocol_stop.qnt",
            "agentsession/protocol_reaper.qnt",
        ],
        visibility = ["//packages/daemon/internal/agentsession/sim:__pkg__"],
    )
