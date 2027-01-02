"""The files of the tree that //scripts:typecheck_readers_test reads.

The test's script reads the BUILD and Starlark files to find each type check, the package manifests
to follow a check's scripts, and the configs and the TypeScript, JavaScript and JSON files that each
check compiles. .github/scripts/ci-required.py's is_typecheck_readers_input selects the test for a
change to one of these files or to bun.lock, which the test's Bun install holds and this rule leaves
out. The test copies its inputs before it runs, so it copies these files and not the whole tree.

The copy holds no directory without one of these files, so a check whose `directory` or `cd` names
such a directory fails the test, which cannot read where that check runs tsgo.
"""

_EXTENSIONS = ["ts", "tsx", "mts", "cts", "js", "jsx", "mjs", "cjs", "json", "jsonc", "bzl"]
_NAMES = ["BUILD", "BUILD.bazel"]

def _typecheck_readers_inputs_impl(ctx):
    inputs = [
        file
        for file in ctx.files.srcs
        if file.is_source and not file.short_path.startswith("../") and (
            file.basename in _NAMES or file.extension in _EXTENSIONS
        )
    ]
    return [DefaultInfo(files = depset(inputs), runfiles = ctx.runfiles(files = inputs))]

typecheck_readers_inputs = rule(
    implementation = _typecheck_readers_inputs_impl,
    attrs = {"srcs": attr.label_list(allow_files = True)},
    doc = "The source files of srcs that //scripts:typecheck_readers_test reads.",
)
