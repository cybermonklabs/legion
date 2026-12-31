"""The rule classes of the two targets sleep_rule.bzl declares beside the test: the package's test
files, and the keys of the Bun list that the package holds.

They are apart from sleep_rule.bzl, which loads the Bun defs for the test itself: bazel-diff hashes
each target with its rule class's .bzl file and every file that file loads. Bazel names a rule
class after its first assignment, so each private kind keeps its name; the public names at the end
let sleep_rule.bzl's macro load them.
"""

def _paths_impl(ctx):
    listing = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted([file.short_path for file in ctx.files.srcs])]))
    return [DefaultInfo(files = depset([listing]), runfiles = ctx.runfiles([listing]))]

_paths = rule(
    implementation = _paths_impl,
    attrs = {"srcs": attr.label_list(allow_files = True)},
)

def _listed_impl(ctx):
    listing = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.run(
        executable = ctx.file._bun,
        arguments = [ctx.file._extract.path, ctx.file.list.path, listing.path, ctx.attr.of_package] + ctx.attr.subpackages,
        inputs = [ctx.file._extract, ctx.file.list],
        outputs = [listing],
        env = {
            "BUN_RUNTIME_TRANSPILER_CACHE_PATH": "0",
            "DO_NOT_TRACK": "1",
            "PATH": "/usr/bin:/bin",
        },
        mnemonic = "SleepRuleListed",
        progress_message = "Extracting the Bun list's keys of %{label}",
    )
    return [DefaultInfo(files = depset([listing]), runfiles = ctx.runfiles([listing]))]

_listed = rule(
    implementation = _listed_impl,
    attrs = {
        "list": attr.label(mandatory = True, allow_single_file = True),
        "of_package": attr.string(),
        "subpackages": attr.string_list(),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_extract": attr.label(default = "//packages/test-fixtures/sleep-rule:listed.ts", allow_single_file = True),
    },
)

paths_rule = _paths
listed_rule = _listed
