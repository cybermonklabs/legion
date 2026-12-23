"""go_sleep_test: each package's test of the real-clock sleep rule (testsleep.go).

bazel/go/defs.bzl's all_files() calls go_sleep_test() in every package, and it declares the test
`go_sleep_test` in each one that holds a Go file, in its own directory or in a subdirectory that no
package of its own holds, or a go_sleeps.txt. The test judges the files of its package that the rule
reads by their path, whatever their build constraint: each _test.go file, and, in a directory of a
test helper package, each non-test Go file. Its data are those files, the package's go_sleeps.txt
beside its BUILD file, which lists the sleeps that stay, and //:bazel_pins (.bazelversion), which
every test holds. An edit to a package's list reruns that package's test alone, and an edit to its
other files reruns no sleep test. A package with a list and no Go file the rule reads fails its test
until the list is deleted, and a go_sleeps.txt in a subdirectory of the package, outside testdata,
grants nothing and fails the test, which names it.

The lists themselves, their form, the seed and their lines against those at the change base, are
//packages/envoy/internal/lint/testsleep:testsleep_test's, which holds every list through
//:go_sleeps_tree (bazel/go/defs.bzl), reads the base's through @testsleep_base (base.bzl) and the
maps since the base through @moves_since_base (moves.bzl).
"""

# The name of a package's list, testsleep's ListName.
LIST = "go_sleeps.txt"

# The Dispatch server tree, where a non-test Go file of a directory with an element that ends in
# "test" is a test helper (testsleep's serverTree and pathClass).
_SERVER_TREE = ["dispatch", "packages/envoy/cmd/dispatch", "packages/envoy/internal/dispatch"]

# The packages testsleep's HelperPackages names; a package's test fails where the two differ.
_HELPERS = [
    "packages/envoy/internal/dispatch/benchtime",
    "packages/envoy/internal/dispatch/delivery/deliveryseed",
    "packages/envoy/internal/dispatch/pmdoc/heavybodies",
]

# The files the rule does not read, as testsleep's eligible leaves them out: below testdata or
# node_modules, and a file or directory whose name starts with . or _.
_LEFT_OUT = ["**/testdata/**", "**/node_modules/**", "**/.*", "**/_*", "**/.*/**", "**/_*/**"]

def _helper(directory):
    """Whether the rule reads the non-test Go files of directory by its path."""
    if directory in _HELPERS:
        return True
    in_tree = [root for root in _SERVER_TREE if directory == root or directory.startswith(root + "/")]
    return bool(in_tree) and bool([element for element in directory.split("/") if element.endswith("test")])

def _from_root(package, path):
    """path, relative to the package's directory, relative to the repository root."""
    return package + "/" + path if package else path

def _directory(path):
    """The directory of path, relative to the repository root, "." for the root's own."""
    return path.rpartition("/")[0] or "."

def go_sleep_test():
    """Declares the package's go_sleep_test, where the package holds a Go file the rule can read or a list."""
    files = native.glob(["**/*.go"], exclude = _LEFT_OUT, allow_empty = True)
    lists = native.glob(["**/" + LIST], exclude = ["**/testdata/**", "**/node_modules/**"], allow_empty = True)
    if not files and not lists:
        return
    package = native.package_name()
    directories = sorted({_directory(_from_root(package, file)): True for file in files}.keys())
    helpers = [directory for directory in directories if _helper(directory)]
    _go_sleep_test(
        name = "go_sleep_test",
        size = "small",
        srcs = [file for file in files if file.endswith("_test.go") or _directory(_from_root(package, file)) in helpers],
        list = LIST if LIST in lists else None,
        strays = [_from_root(package, each) for each in lists if each != LIST],
        directory = package or ".",
        directories = directories,
        helpers = helpers,
        subpackages = [_from_root(package, sub) for sub in native.subpackages(include = ["**"], allow_empty = True)],
        data = ["//:bazel_pins"],
    )

def _go_sleep_test_impl(ctx):
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = executable, target_file = ctx.executable._sleeplist, is_executable = True)
    runfiles = ctx.runfiles(files = ctx.files.srcs + ctx.files.list + ctx.files.data)
    return [
        DefaultInfo(executable = executable, runfiles = runfiles.merge(ctx.attr._sleeplist[DefaultInfo].default_runfiles)),
        RunEnvironmentInfo(environment = {
            "TESTSLEEP_DIRS": ",".join(ctx.attr.directories),
            "TESTSLEEP_HELPERS": ",".join(ctx.attr.helpers),
            "TESTSLEEP_LIST": ctx.file.list.short_path if ctx.file.list else "",
            "TESTSLEEP_PACKAGE": ctx.attr.directory,
            "TESTSLEEP_STRAYS": ",".join(ctx.attr.strays),
            "TESTSLEEP_SUBPACKAGES": ",".join(ctx.attr.subpackages),
        }),
    ]

_go_sleep_test = rule(
    implementation = _go_sleep_test_impl,
    test = True,
    attrs = {
        "data": attr.label_list(allow_files = True, doc = "More files the test holds: the repository's pins (//:bazel_pins), as every test does, so a new Bazel runs it again."),
        "directories": attr.string_list(doc = "The directories of the package's Go files, relative to the repository root."),
        "directory": attr.string(mandatory = True, doc = "The package's directory, relative to the repository root, . for the root package."),
        "helpers": attr.string_list(doc = "The directories of directories whose non-test Go files srcs holds."),
        "list": attr.label(allow_single_file = [".txt"], doc = "The package's go_sleeps.txt, where it holds one."),
        "srcs": attr.label_list(allow_files = [".go"], doc = "The files of the package the rule reads."),
        "strays": attr.string_list(doc = "Each go_sleeps.txt of the package below its directory, relative to the repository root, which grants nothing."),
        "subpackages": attr.string_list(doc = "The packages directly below the package, relative to the repository root, whose files the package's list may not name."),
        "_sleeplist": attr.label(default = "//packages/envoy/internal/lint/testsleep/sleeplist", executable = True, cfg = "target"),
    },
    doc = "The sleep rule over one package's files and its go_sleeps.txt.",
)
