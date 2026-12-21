"""The registry test's comparison inputs, keyed on CI's selection, not the checkout tree."""

_VARIABLES = ["LEGION_BASE_SHA", "CI_COMPARISON_KIND", "REGISTRY_MODE", "REGISTRY_HEAD_SHA"]

_BUILD = """\
exports_files(["comparison.json", "trees.pack", "unused"])
"""

def _registry_inputs_impl(rctx):
    environment = {}
    for name in _VARIABLES:
        value = rctx.getenv(name, None)
        if value != None:
            environment[name] = value
    script = rctx.path(rctx.attr._script)
    rctx.watch(script)
    workspace = rctx.path(rctx.attr._workspace).dirname
    if environment.get("LEGION_BASE_SHA"):
        rctx.watch(workspace.get_child(".git"))
    result = rctx.execute(
        ["python3", "-I", script, workspace, rctx.path(".")],
        environment = environment,
        timeout = 600,
    )
    if result.return_code != 0:
        fail("registry_inputs: %s" % result.stderr.strip())
    for path in result.stdout.splitlines():
        rctx.watch(rctx.path(path))
    build = [_BUILD]
    has_moves = "object_format" in json.decode(rctx.read("comparison.json"))
    rctx.file("unused", "", executable = False)
    for name, tool in {
        "bun": rctx.attr._bun,
        "go": rctx.attr._go,
        "typescript": rctx.attr._typescript,
    }.items():
        build.append('alias(name = "%s", actual = "%s", visibility = ["//visibility:public"])' % (name, str(tool) if has_moves else ":unused"))
    rctx.file("BUILD.bazel", "\n".join(build), executable = False)

registry_inputs = repository_rule(
    implementation = _registry_inputs_impl,
    attrs = {
        "_bun": attr.label(default = "@bun//:bun"),
        "_go": attr.label(default = "//bazel/tools:go"),
        "_script": attr.label(default = "//tools/moves/registry:inputs.py", allow_single_file = True),
        "_typescript": attr.label(default = "//bazel/bun:typescript"),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "Registry directory facts and, for new maps, complete base/head trees and ordering logs.",
)

def _registry_test_files_impl(ctx):
    return [DefaultInfo(files = depset(ctx.files.srcs))]

registry_test_files = rule(
    implementation = _registry_test_files_impl,
    attrs = {
        "registry": attr.label(mandatory = True, doc = "The registry Bazel's test selector tracks without putting working-tree maps in the test's runfiles."),
        "srcs": attr.label_list(allow_files = True),
    },
)
