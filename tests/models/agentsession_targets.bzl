"""The AgentSession formal model targets and the catalog IDs they cover."""

load("//bazel/sh:defs.bzl", "deadline_test")
load("//bazel/tools:defs.bzl", "with_tools_test")

# An inductive proof reserves two CPUs for Apalache. The scripted leg runs alone.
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
    "inductive-log": ["cpu:2"],
    "inductive-start": ["cpu:2"],
    "hold-one": [],
    "hold-two": [],
    "hold-three": [],
    "hold-four": [],
    "hold-five": [],
    "hold-six": [],
    "witness-one": [],
    "witness-two": [],
    "witness-three": [],
    "witness-four": [],
    "witness-five": [],
    "fault-fence": ["cpu:3"],
    "fault-log": ["cpu:3"],
    "fault-cancel": ["cpu:3"],
    "fault-starting": [],
}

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
                "go",  # Manifest validation inspects Go-replay modules on each formal leg.
                "model_tools",
                "source_tree",
            ],
        )

    # TurnEventuallyEnds on liveness.qnt, a temporal instance of agentsession/protocol.qnt.
    # A missing, timed-out or skipped verdict exits nonzero.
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

    # The proved and sampled steps take the same branches. The preservation
    # selectors cover each branch of the proved step exactly once.
    deadline_test(
        name = "agentsession_steps",
        size = "small",
        src = "agentsession/steps-agree.sh",
        args = [
            "$(rootpath agentsession/protocol.qnt)",
            "$(rootpath agentsession/agentsession.qnt)",
            "$(rootpath manifest.json)",
        ],
        data = [
            "agentsession/agentsession.qnt",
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
        ["agentsession/agentsession.qnt", "agentsession/protocol.qnt"],
        visibility = ["//packages/daemon/internal/agentsession/sim:__pkg__"],
    )
