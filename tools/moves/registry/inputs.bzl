"""Project registry comparisons from the selected Git commits, using pinned Git on Linux."""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")
load("@rules_go//go:def.bzl", "go_binary")
load("//bazel/go:module_proxy.bzl", "go_module_proxy")

_VARIABLES = ["LEGION_BASE_SHA", "CI_COMPARISON_KIND", "REGISTRY_MODE", "REGISTRY_HEAD_SHA"]

_BUILD = """\
exports_files(["comparison.json", "trees.pack", "unused"])
"""

def registry_modules(name, srcs, **kwargs):
    """The module tree a module_merge map's go mod tidy reads in the registry test: every module
    version the srcs name: the go.sum and go.work.sum contents that registryinputs writes."""
    go_module_proxy(name = name, srcs = srcs, mode = "sums", **kwargs)

def registry_program(name, srcs, **kwargs):
    """The program the registry test runs for a map's go run <srcs> <arguments>: srcs in the
    command's order, the order in which go run initializes them."""
    go_binary(name = name, srcs = sorted(srcs), out = name, pure = "on", **kwargs)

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
        build.insert(0, 'load("@@//tools/moves/registry:inputs.bzl", "registry_modules")')
        build.append('registry_modules(name = "modules", srcs = glob(["modules/*/go.sum"]), visibility = ["//visibility:public"])')
    else:
        build.append('alias(name = "modules", actual = ":unused", visibility = ["//visibility:public"])')
    programs = json.decode(rctx.read("programs.json")) if rctx.path("programs.json").exists else {}
    if programs:
        build.insert(0, 'load("@@//tools/moves/registry:inputs.bzl", "registry_program")')
        for key, files in programs.items():
            build.append('registry_program(name = "program-{}", srcs = {})'.format(key, repr(["programs/%s/%s" % (key, file) for file in files])))
        build.append('filegroup(name = "programs", srcs = ["programs.json"] + [{}], visibility = ["//visibility:public"])'.format(", ".join(['":program-%s"' % key for key in programs])))
    else:
        build.append('alias(name = "programs", actual = ":unused", visibility = ["//visibility:public"])')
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
    doc = "Registry directory facts and, for new maps, complete base/head trees, patches_base commits, ordering logs, the go.sum and go.work.sum files naming the versions their module_merge folds can read, and a program built from the files of each splitter or joiner written as go run <files> <arguments>, in the order the command names them.",
)

def _registry_test_files_impl(ctx):
    return [DefaultInfo(files = depset(ctx.files.srcs))]

registry_test_files = rule(
    implementation = _registry_test_files_impl,
    attrs = {
        "registry": attr.label_list(allow_files = True, doc = "Map inputs the test selector tracks without putting working-tree maps in the runfiles."),
        "srcs": attr.label_list(allow_files = True),
    },
)
