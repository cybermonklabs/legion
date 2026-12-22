"""sleep_rule_test: the test of the sleep rule of the TypeScript tests in the calling package.

bazel/go/defs.bzl's all_files(), which every package calls, calls it, so each package that holds a
TypeScript test file in the rule's scope (SUFFIXES, outside LEFT_OUT) has the small test
sleep_rule, and a package that gains its first such file gets it with no edit. The test runs
check-package.ts over those files, and its data holds them and no other package's: an edit to a
test file reruns the sleep rule of its own package alone.

It reads the Bun list only through sleep_rule_listed, the keys of the list that the package holds,
which a cached action extracts from the list: an edit to the list reruns the extract of each
package and the test of each package whose keys changed. The list's own policy is the test
//packages/test-fixtures/sleep-rule:policy.
"""

load("//bazel/bun:defs.bzl", "bun_script_test")

# The TypeScript test files the rule reads, at any depth of a package.
SUFFIXES = ["**/*.test.ts", "**/*.test.tsx", "**/*.e2e.ts"]

# The directories, from the repository's root, whose test files the rule leaves out (as
# list.ts's LEFT_OUT).
LEFT_OUT = ["packages/dispatch/e2e", "packages/dispatch/web/src"]

_RULE = "//packages/test-fixtures/sleep-rule:"

def _paths_impl(ctx):
    listing = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted([file.short_path for file in ctx.files.srcs])]))
    return [DefaultInfo(files = depset([listing]), runfiles = ctx.runfiles([listing]))]

# The paths of srcs from the repository's root, one a line, sorted: their names, and no byte of
# them.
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

# The keys of the Bun list under of_package and under none of its subpackages, one a line, sorted
# (listed.ts).
_listed = rule(
    implementation = _listed_impl,
    attrs = {
        "list": attr.label(mandatory = True, allow_single_file = True),
        "of_package": attr.string(),
        "subpackages": attr.string_list(),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_extract": attr.label(default = _RULE + "listed.ts", allow_single_file = True),
    },
)

def sleep_rule_test():
    """The calling package's test sleep_rule, where it holds a test file in the rule's scope."""
    if native.existing_rule("sleep_rule"):
        return
    package = native.package_name()
    exclude = []
    for dir in LEFT_OUT:
        if package == dir or package.startswith(dir + "/"):
            return
        if not package:
            exclude.append(dir + "/**")
        elif dir.startswith(package + "/"):
            exclude.append(dir[len(package) + 1:] + "/**")
    files = native.glob(SUFFIXES, exclude = exclude, allow_empty = True)
    if not files:
        return
    _paths(
        name = "sleep_rule_files",
        srcs = files,
        testonly = True,
        visibility = ["//visibility:private"],
    )
    _listed(
        name = "sleep_rule_listed",
        list = _RULE + "bun-sleep-allowlist.json",
        of_package = package,
        subpackages = native.subpackages(include = ["**"], allow_empty = True),
        testonly = True,
        visibility = ["//visibility:private"],
    )
    bun_script_test(
        name = "sleep_rule",
        size = "small",
        command = [
            "bun",
            "packages/test-fixtures/sleep-rule/check-package.ts",
        ],
        data = files + [
            ":sleep_rule_files",
            ":sleep_rule_listed",
            _RULE + "check-package.ts",
            _RULE + "list.ts",
            _RULE + "no-test-sleep.grit",
            _RULE + "plugin.json",
        ],
        directory = "",
        env = {
            "SLEEP_RULE_FILES": "$(rlocationpath :sleep_rule_files)",
            "SLEEP_RULE_LISTED": "$(rlocationpath :sleep_rule_listed)",
        },
        tools = ["node"],
    )
