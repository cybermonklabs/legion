"""go_sleep_test: each package's test of the real-clock sleep rule (testsleep.go).

bazel/go/defs.bzl's all_files() calls go_sleep_test() in every package, and it declares the test
`go_sleep_test` in each one that holds a Go file, in its own directory or in a subdirectory that no
package of its own holds. The test judges the files of its package that the rule reads by their
path, whatever their build constraint: each _test.go file, and, in a directory of a test helper
package, each non-test Go file. Its data are those files, the package's lines of sleeps.txt, which
an action cuts out of the list (sleeplist rows), and //:bazel_pins (.bazelversion), which every test
holds. An edit to the list reruns that action in every package, and Bazel reruns a package's test
only where its lines changed; an edit to a package's other files reruns no sleep test. A line whose
package no longer holds a Go file is judged by no test.

The list itself, its form, its seed and its lines against those at the change base, is
//packages/envoy/internal/lint/testsleep:testsleep_test's, which reads the maps since the base
through @moves_since_base (moves.bzl).
"""

_TESTSLEEP = "//packages/envoy/internal/lint/testsleep"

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
    """Declares the package's go_sleep_test, where the package holds a Go file the rule can read."""
    files = native.glob(["**/*.go"], exclude = _LEFT_OUT, allow_empty = True)
    if not files:
        return
    package = native.package_name()
    directories = sorted({_directory(_from_root(package, file)): True for file in files}.keys())
    helpers = [directory for directory in directories if _helper(directory)]
    _go_sleep_test(
        name = "go_sleep_test",
        size = "small",
        srcs = [file for file in files if file.endswith("_test.go") or _directory(_from_root(package, file)) in helpers],
        directory = package or ".",
        directories = directories,
        helpers = helpers,
        subpackages = [_from_root(package, sub) for sub in native.subpackages(include = ["**"], allow_empty = True)],
        data = ["//:bazel_pins"],
    )

def _go_sleep_test_impl(ctx):
    rows = ctx.actions.declare_file(ctx.label.name + ".rows")
    ctx.actions.run(
        executable = ctx.executable._cutter,
        arguments = ["rows", "-dir", ctx.attr.directory, "-subpackages", ",".join(ctx.attr.subpackages), "-list", ctx.file._list.path, "-out", rows.path],
        inputs = [ctx.file._list],
        outputs = [rows],
        mnemonic = "SleepRows",
        progress_message = "Cutting the lines of %{label} out of sleeps.txt",
    )
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = executable, target_file = ctx.executable._sleeplist, is_executable = True)
    runfiles = ctx.runfiles(files = ctx.files.srcs + [rows] + ctx.files.data)
    return [
        DefaultInfo(executable = executable, runfiles = runfiles.merge(ctx.attr._sleeplist[DefaultInfo].default_runfiles)),
        RunEnvironmentInfo(environment = {
            "TESTSLEEP_DIRS": ",".join(ctx.attr.directories),
            "TESTSLEEP_HELPERS": ",".join(ctx.attr.helpers),
            "TESTSLEEP_PACKAGE": ctx.attr.directory,
            "TESTSLEEP_ROWS": rows.short_path,
        }),
    ]

_go_sleep_test = rule(
    implementation = _go_sleep_test_impl,
    test = True,
    attrs = {
        "data": attr.label_list(allow_files = True, doc = "More files the test holds: the repository's pins (//:bazel_pins), as every test does, so a new Bazel runs it again."),
        "directories": attr.string_list(mandatory = True, doc = "The directories of the package's Go files, relative to the repository root."),
        "directory": attr.string(mandatory = True, doc = "The package's directory, relative to the repository root, . for the root package."),
        "helpers": attr.string_list(doc = "The directories of directories whose non-test Go files srcs holds."),
        "srcs": attr.label_list(allow_files = [".go"], doc = "The files of the package the rule reads."),
        "subpackages": attr.string_list(doc = "The packages directly below the package, relative to the repository root, whose lines the package's are not."),
        "_cutter": attr.label(default = _TESTSLEEP + "/sleeplist", executable = True, cfg = "exec"),
        "_list": attr.label(default = _TESTSLEEP + ":sleeps.txt", allow_single_file = True),
        "_sleeplist": attr.label(default = _TESTSLEEP + "/sleeplist", executable = True, cfg = "target"),
    },
    doc = "The sleep rule over one package's files and its lines of sleeps.txt.",
)
