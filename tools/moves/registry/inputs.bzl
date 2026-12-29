"""The registry test's inputs.

registry_inputs holds the comparison, projected from the selected Git commits with pinned Git on
Linux and keyed on CI's selection, not the checkout tree. Bazel also fetches it again when this file
or a .bzl file that it loads changes.
The rules registry_gazelle_cache and registry_format_report run the nested Bazel of
@registry_head_bazel (head_bazel.bzl).

This file loads no list that changes with the tree, such as PACKAGES of @legion_workspace_packages.
Bazel gives @registry_inputs an attribute that is a digest of this file and of each .bzl file it
loads. Another attribute of @registry_inputs names a target of the main repository, so bazel-diff
has every repository that can name @registry_inputs, @bun among them, depend on it. With such a
load, ci would select every target that uses @bun whenever the list changed.
"""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")

_VARIABLES = ["LEGION_BASE_SHA", "CI_COMPARISON_KIND", "REGISTRY_MODE", "REGISTRY_HEAD_SHA"]

_BUILD = """\
exports_files(["comparison.json", "trees.idx", "trees.pack", "unused"])
"""

def _registry_inputs_impl(rctx):
    environment = {}
    for name in _VARIABLES:
        value = rctx.getenv(name, None)
        if value != None:
            environment[name] = value
    if not environment.get("LEGION_BASE_SHA"):
        kind = environment.get("CI_COMPARISON_KIND")
        if kind != None and kind != "none":
            fail("registry_inputs: CI_COMPARISON_KIND must be none, got %r" % kind)
        rctx.file("comparison.json", '{"state": "%s"}\n' % ("none" if kind == "none" else "unset"), executable = False)
        rctx.file("trees.idx", "", executable = False)
        rctx.file("trees.pack", "", executable = False)
    else:
        if "CI_COMPARISON_KIND" in environment:
            fail("registry_inputs: a run has either LEGION_BASE_SHA or CI_COMPARISON_KIND=none")
        _project(rctx, environment)
    build = [_BUILD]
    has_moves = "object_format" in json.decode(rctx.read("comparison.json"))
    rctx.file("unused", "", executable = False)
    for name, tool in {
        "bun": rctx.attr._bun,
        "typescript": rctx.attr._typescript,
    }.items():
        build.append('alias(name = "%s", actual = "%s", visibility = ["//visibility:public"])' % (name, str(tool) if has_moves else ":unused"))

    if rctx.path("modules").exists:
        build.insert(0, 'load("@@//bazel/go:module_proxy.bzl", "go_module_proxy")')
        build.append('go_module_proxy(name = "modules", srcs = glob(["modules/*/go.sum"]), mode = "sums", visibility = ["//visibility:public"])')
    else:
        build.append('alias(name = "modules", actual = ":unused", visibility = ["//visibility:public"])')
    rctx.file("BUILD.bazel", "\n".join(build), executable = False)

def _project(rctx, environment):
    source = rctx.path(rctx.attr._source)
    rctx.watch(source)
    goroot = rctx.path(rctx.attr._sdk_root).dirname
    go = goroot.get_child("bin").get_child("go.exe" if rctx.os.name.startswith("windows") else "go")
    if rctx.os.name == "linux":
        arch = {
            "aarch64": "arm64",
            "amd64": "amd64",
            "arm64": "arm64",
            "x86_64": "amd64",
        }.get(rctx.os.arch)
        if arch:
            git = rctx.path(Label("@alpine_tools_linux_%s//:bin/git" % arch))
            rctx.watch(git)
            rctx.watch(Label("//bazel/tools:alpine-tools.lock.json"))
            environment["LEGION_REGISTRY_GIT"] = str(git)
    environment.update({
        "CGO_ENABLED": "0",
        "GOARCH": "",
        "GOENV": "off",
        "GOEXPERIMENT": "",
        "GOFLAGS": "",
        "GOOS": "",
        "GOPROXY": "off",
        "GOROOT": str(goroot),
        "GOSUMDB": "off",
        "GOTOOLCHAIN": "local",
        "GOWORK": "off",
    })
    result = rctx.execute([go, "run", source, rctx.workspace_root, rctx.path(".")], environment = environment, timeout = 600)
    if result.return_code != 0:
        fail("registry_inputs: %s" % result.stderr.strip())
    for path in result.stdout.splitlines():
        rctx.watch(rctx.path(path))

registry_inputs = repository_rule(
    implementation = _registry_inputs_impl,
    attrs = {
        "_bun": attr.label(default = "@bun//:bun"),
        "_sdk_root": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("ROOT"), allow_single_file = True),
        "_source": attr.label(default = "//tools/moves/internal/registryinputs:main.go", allow_single_file = True),
        "_typescript": attr.label(default = "//bazel/bun:typescript"),
    },
    doc = "Registry directory facts and, for new maps, complete base/head trees, patches_base commits, ordering logs and the go.sum and go.work.sum files naming the versions their module_merge folds can read.",
)

def _gazelle_cache_resources(_os, _inputs):
    return {"cpu": 4, "memory": 2048}

def _registry_gazelle_cache_impl(ctx):
    disk_cache = ctx.actions.declare_directory(ctx.label.name + ".disk-cache")
    vendor = ctx.actions.declare_directory(ctx.label.name + ".vendor")
    args = ctx.actions.args()
    args.add_all([ctx.file.tree, ctx.file.bazel, ctx.file.repository_cache_listing])
    args.add_all([ctx.file.modules, disk_cache, vendor], expand_directories = False)
    ctx.actions.run(
        executable = ctx.executable._fill,
        arguments = [args],
        inputs = depset([ctx.file.tree, ctx.file.bazel, ctx.file.repository_cache_listing, ctx.file.modules], transitive = [ctx.attr.repository_cache.files]),
        outputs = [disk_cache, vendor],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "RegistryGazelleCache",
        progress_message = "Filling the disk cache and vendor directory of the head's //:gazelle build for %{label}",
        resource_set = _gazelle_cache_resources,
    )
    return [
        DefaultInfo(files = depset([disk_cache, vendor])),
        OutputGroupInfo(disk_cache = depset([disk_cache]), vendor = depset([vendor])),
    ]

registry_gazelle_cache = rule(
    implementation = _registry_gazelle_cache_impl,
    attrs = {
        "bazel": attr.label(mandatory = True, allow_single_file = True, cfg = "exec", doc = "@registry_head_bazel//:bazel."),
        "modules": attr.label(mandatory = True, allow_single_file = True, doc = "The tree's Go module tree (go_module_proxy, mode sums)."),
        "repository_cache": attr.label(mandatory = True, doc = "@registry_head_bazel//:repository_cache."),
        "repository_cache_listing": attr.label(mandatory = True, allow_single_file = True, doc = "@registry_head_bazel//:repository-cache.txt."),
        "tree": attr.label(mandatory = True, allow_single_file = True, doc = "@registry_head_bazel//:tree.tar."),
        "_fill": attr.label(default = "//tools/moves/internal/gazellefill", executable = True, cfg = "exec"),
    },
    doc = "The disk cache of one build of //:gazelle by the sealed nested Bazel of @registry_head_bazel, on the tree of the head's files, and a vendor directory of the repositories whose fetch compiles a program, zig_config and bazel_gazelle_go_repository_tools (tools/moves/internal/gazellefill), " +
          "so that registry_format_test's nested Bazel compiles neither the Gazelle binary, Gazelle's own tools nor the Zig launcher. Output groups disk_cache and vendor hold one each. Its inputs are that Bazel, the tree, the repository cache and the module tree alone.",
)

def _format_report_resources(_os, _inputs):
    return {"cpu": 4, "memory": 3072}

def _registry_format_report_impl(ctx):
    report = ctx.actions.declare_file(ctx.label.name + ".json")
    env = {"LEGION_REGISTRY_FORMAT_REPORT_OUT": report.path}
    inputs = [depset(ctx.files.srcs), ctx.attr.git[DefaultInfo].default_runfiles.files]
    for target, variable in ctx.attr.programs.items() + ctx.attr.data.items():
        files = target[DefaultInfo].files.to_list()
        if len(files) != 1:
            fail("registry_format_report %s: %s gives %d files, not one" % (ctx.label, target.label, len(files)))
        env[variable] = files[0].path
        inputs += [target[DefaultInfo].files, target[DefaultInfo].default_runfiles.files]
    ctx.actions.run_shell(
        command = 'root=$PWD; export TEST_SRCDIR=$root PATH=$root/$1:/usr/bin:/bin LEGION_REGISTRY_FORMAT_REPORT_OUT=$root/$LEGION_REGISTRY_FORMAT_REPORT_OUT; exec "$root/$2" -test.paniconexit0 -test.run "^TestRegistryMoves$"',
        arguments = [ctx.executable.git.dirname, ctx.executable.test.path],
        inputs = depset(transitive = inputs),
        tools = [ctx.attr.git[DefaultInfo].files_to_run, ctx.attr.test[DefaultInfo].files_to_run],
        outputs = [report],
        env = env,
        mnemonic = "RegistryFormatComparison",
        progress_message = "Comparing each registry map that sets bazel_format with its head for %{label}",
        resource_set = _format_report_resources,
    )
    return [DefaultInfo(files = depset([report]))]

registry_format_report = rule(
    implementation = _registry_format_report_impl,
    attrs = {
        "data": attr.label_keyed_string_dict(mandatory = True, allow_files = True, doc = "The comparison's other inputs, each one file or directory, with the environment variable that names it."),
        "git": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "programs": attr.label_keyed_string_dict(mandatory = True, allow_files = True, cfg = "exec", doc = "The programs the comparison runs, each with the environment variable that names it."),
        "srcs": attr.label_list(allow_files = True, doc = "The files the comparison reads beside those of data."),
        "test": attr.label(mandatory = True, executable = True, cfg = "exec", doc = "The Go test binary that holds TestRegistryMoves."),
    },
    doc = "RegistryFormatComparison: TestRegistryMoves run as one build action, with the report's path in LEGION_REGISTRY_FORMAT_REPORT_OUT. It applies each added map that sets bazel_format to its base and writes a report: for each comparison of @registry_inputs its base, its head, the maps it compared and each difference it found, which registry_format_test reads and fails on. It fails where it cannot make a comparison, so that Bazel does not cache a crash as a result.",
)

def _registry_test_files_impl(ctx):
    if ctx.attr.packages:
        fail("the registry holds no Bazel package, since glob() stops at one and ci would then not select registry_test for an edit there: %s" % ", ".join(ctx.attr.packages))
    return [DefaultInfo(files = depset(ctx.files.srcs))]

registry_test_files = rule(
    implementation = _registry_test_files_impl,
    attrs = {
        "packages": attr.string_list(doc = "The Bazel packages below the registry, which the rule refuses. ci selects the test when this list changes."),
        "registry": attr.label_list(allow_files = True, doc = "Map inputs the test selector tracks without putting working-tree maps in the runfiles."),
        "srcs": attr.label_list(allow_files = True),
    },
)
