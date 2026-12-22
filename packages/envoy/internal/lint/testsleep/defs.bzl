"""go_sleep_test: each package's test of the real-clock sleep rule (testsleep.go).

bazel/go/defs.bzl's all_files() calls go_sleep_test() in every package, and it declares the test
`go_sleep_test` in each one that holds a Go file. The test judges the files of its package that the
rule reads by their path, whatever their build constraint: each _test.go file, and, in a test
helper package, each non-test Go file. Its data are those files, the package's go.mod where it has
one, go.work, the package's lines of sleeps.txt, which an action cuts out of the list (sleeplist
rows), and //:bazel_pins (.bazelversion), which every test holds. An edit to the list reruns that
action in every package, and Bazel reruns a package's test only where its lines changed; an edit to
a package's other files reruns no sleep test. A line whose package no longer holds a Go file is
judged by no test.

The list itself, its form, its seed and its lines against those at the change base, is
//packages/envoy/internal/lint/testsleep:testsleep_test's, which reads go.work through
go_work_file and the maps since the base through @moves_since_base (moves.bzl).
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

def _helper(package):
    """Whether the rule reads the non-test Go files of package by its path."""
    if package in _HELPERS:
        return True
    in_tree = [root for root in _SERVER_TREE if package == root or package.startswith(root + "/")]
    return bool(in_tree) and bool([element for element in package.split("/") if element.endswith("test")])

def go_sleep_test():
    """Declares the package's go_sleep_test, where the package holds a Go file."""
    if not native.glob(["*.go"], allow_empty = True):
        return
    package = native.package_name() or "."
    helper = _helper(package)
    _go_sleep_test(
        name = "go_sleep_test",
        size = "small",
        srcs = native.glob(["*.go" if helper else "*_test.go", "go.mod"], exclude = [".*", "_*"], allow_empty = True),
        directory = package,
        helper = helper,
        data = ["//:bazel_pins"],
    )

def _go_sleep_test_impl(ctx):
    rows = ctx.actions.declare_file(ctx.label.name + ".rows")
    ctx.actions.run(
        executable = ctx.executable._cutter,
        arguments = ["rows", "-dir", ctx.attr.directory, "-list", ctx.file._list.path, "-out", rows.path],
        inputs = [ctx.file._list],
        outputs = [rows],
        mnemonic = "SleepRows",
        progress_message = "Cutting the lines of %{label} out of sleeps.txt",
    )
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = executable, target_file = ctx.executable._sleeplist, is_executable = True)
    runfiles = ctx.runfiles(files = ctx.files.srcs + [rows, ctx.file._work] + ctx.files.data)
    return [
        DefaultInfo(executable = executable, runfiles = runfiles.merge(ctx.attr._sleeplist[DefaultInfo].default_runfiles)),
        RunEnvironmentInfo(environment = {
            "TESTSLEEP_HELPER": "1" if ctx.attr.helper else "0",
            "TESTSLEEP_PACKAGE": ctx.attr.directory,
            "TESTSLEEP_ROWS": rows.short_path,
            "TESTSLEEP_WORK": ctx.file._work.short_path,
        }),
    ]

_go_sleep_test = rule(
    implementation = _go_sleep_test_impl,
    test = True,
    attrs = {
        "data": attr.label_list(allow_files = True, doc = "More files the test holds: the repository's pins (//:bazel_pins), as every test does, so a new Bazel runs it again."),
        "directory": attr.string(mandatory = True, doc = "The package's directory, relative to the repository root."),
        "helper": attr.bool(doc = "Whether srcs holds the package's non-test Go files."),
        "srcs": attr.label_list(allow_files = [".go", ".mod"], doc = "The files of the package the rule reads, and its go.mod."),
        "_cutter": attr.label(default = _TESTSLEEP + "/sleeplist", executable = True, cfg = "exec"),
        "_list": attr.label(default = _TESTSLEEP + ":sleeps.txt", allow_single_file = True),
        "_sleeplist": attr.label(default = _TESTSLEEP + "/sleeplist", executable = True, cfg = "target"),
        "_work": attr.label(default = _TESTSLEEP + ":go_work", allow_single_file = True),
    },
    doc = "The sleep rule over one package's files and its lines of sleeps.txt.",
)

def _go_work_file_impl(ctx):
    files = [
        file
        for src in ctx.attr.srcs
        for file in src[DefaultInfo].files.to_list()
        if file.is_source and not file.owner.workspace_name and file.short_path == "go.work"
    ]
    return [DefaultInfo(files = depset(files), runfiles = ctx.runfiles(files = files))]

go_work_file = rule(
    implementation = _go_work_file_impl,
    attrs = {"srcs": attr.label_list(allow_files = True, mandatory = True)},
    doc = "Of srcs, go.work alone: the rule's tests read the modules it uses, and an edit of a go.mod or a go.sum beside it reruns none of them.",
)
