"""Quint trace archives that Go model replays read in place of running Quint (archive.go)."""

_TOOLS = [
    "//bazel/tools:git",
    "//bazel/tools:jq",
    "//bazel/tools:quint",
    "//bazel/tools:quint_evaluator",
    "//bazel/tools:quint_evaluator_row",
    "//bazel/tools:quint_row",
    "@tar",
    "@tar//:files",
]

_SCRIPT = "//packages/envoy/modelreplay:quint-trace.sh"

def quint_trace_archive(name, main, srcs, seed, traces, samples, steps, module = None, patch = None):
    """A genrule that writes model-traces/<name>.tar: one quint run's options, model files and ITF traces.

    The archive holds options.txt (the run's options and the Quint and evaluator pins), each model
    file at its repository path, after patch where one is given, and the traces in the order
    QuintRunner.Run reads them from a directory.

    Args:
      name: the genrule's name and the archive's base name.
      main: the repository path of the Quint file that quint run reads; one of the files of srcs.
      srcs: the model files, as source files or filegroups of this repository.
      seed: quint run's --seed.
      traces: quint run's --n-traces.
      samples: quint run's --max-samples.
      steps: quint run's --max-steps.
      module: quint run's --main, or None for the file's own module.
      patch: a fault patch applied with git apply -p1 to the copied model files, or None.

    Returns:
      The genrule's label, for a filegroup of the package's archives.
    """
    native.genrule(
        name = name,
        testonly = True,
        srcs = [_SCRIPT] + srcs + ([patch] if patch else []),
        outs = ["model-traces/%s.tar" % name],
        cmd = " ".join([
            "bash $(location %s)" % _SCRIPT,
            "$(location //bazel/tools:quint)",
            "$(location //bazel/tools:quint_row)",
            "$(location //bazel/tools:quint_evaluator)",
            "$(location //bazel/tools:quint_evaluator_row)",
            "$(location //bazel/tools:jq)",
            "$(location @tar)",
            "$(location //bazel/tools:git)",
            main,
            module or "-",
            seed,
            str(traces),
            str(samples),
            str(steps),
            "$(location %s)" % patch if patch else "-",
            "$@",
        ] + ["$(locations %s)" % src for src in srcs]),
        tags = ["block-network"],
        tools = _TOOLS,
    )
    return ":" + name
