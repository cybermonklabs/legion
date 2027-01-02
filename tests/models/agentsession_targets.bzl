"""The AgentSession formal model targets and the catalog IDs they cover."""

load("//bazel/sh:defs.bzl", "deadline_test")
load("//bazel/tools:defs.bzl", "with_tools_test")

_AGENTSESSION_PARTS = {
    "scripted": ["cpu:16", "exclusive-if-local"],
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
    "fault-fence": ["cpu:3"],
    "fault-log": ["cpu:3"],
    "fault-cancel": ["cpu:3"],
    "fault-starting": ["cpu:2"],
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

    with_tools_test(
        name = "control_agentsession_runcrash_evidence",
        size = "medium",
        args = ["--", "bash", "tests/models/" + _CONTROL_SCRIPT, "runcrash-evidence"],
        data = [
            _CONTROL_SCRIPT,
            "agentsession/agentsession.qnt",
            "agentsession/bounds.qnt",
            "agentsession/faults/crash-reserves-cancelled-call.patch",
            "agentsession/faults/crash-reserves-after-lease-expiry.patch",
            "agentsession/protocol.qnt",
            "agentsession/protocol_state.qnt",
            "agentsession/protocol_stop.qnt",
            "agentsession/protocol_reaper.qnt",
            "agentsession/protocol_gateway.qnt",
            "agentsession/protocol_driver.qnt",
            "agentsession/protocol_executor.qnt",
            "//:bazel_pins",
        ],
        deadline = 280,
        tags = ["block-network", "cpu:2"],
        test = "//bazel/sh:checkout.sh",
        tools = ["git", "quint", "source_tree"],
    )

    with_tools_test(
        name = "control_agentsession_summary_drifts",
        size = "small",
        args = ["--", "bash", "tests/models/" + _CONTROL_SCRIPT, "summary-drifts"],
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
        deadline = 60,
        tags = ["block-network"],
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
        ],
        data = [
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
