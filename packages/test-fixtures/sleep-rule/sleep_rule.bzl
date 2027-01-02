"""sleep_rule_test: the test of the sleep rule of the TypeScript tests in the calling package.

bazel/go/all_files.bzl's all_files(), which every package calls, calls it, so each package that
holds a TypeScript test file in the rule's scope (SUFFIXES, outside LEFT_OUT) has the small test
sleep_rule, and a package that gains its first such file gets it with no edit. The test runs
check-package.ts over those files, and its data holds them and no other package's: an edit to a
test file reruns the sleep rule of its own package alone.

It reads the Bun list only through sleep_rule_listed, the keys of the list that the package holds,
which a cached action extracts from the list: an edit to the list reruns the extract of each
package and the test of each package whose keys changed. The list's own policy is the test
//packages/test-fixtures/sleep-rule:policy.

The rule classes of sleep_rule_files and sleep_rule_listed are in rules.bzl, which does not load
the Bun defs, so an edit to the Bun defs selects the test and not those two targets.
"""

load("//bazel/bun:defs.bzl", "bun_script_test")
load(":rules.bzl", _listed = "listed_rule", _paths = "paths_rule")

SUFFIXES = ["**/*.test.ts", "**/*.test.tsx", "**/*.e2e.ts"]

LEFT_OUT = ["packages/dispatch/e2e", "packages/dispatch/web/src"]

_RULE = "//packages/test-fixtures/sleep-rule:"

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
