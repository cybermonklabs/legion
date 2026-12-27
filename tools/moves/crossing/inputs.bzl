"""crossing_inputs: the crossing check's comparison facts and Git objects, read with pinned Git.

registryinputs --crossing (tools/moves/internal/registryinputs) writes the repository.
`go run` builds that program from main.go and crossing.go with no module download, and the
program runs Git alone: no map transform, splitter, Bun or `go mod tidy`. registry_inputs builds
main.go alone, so crossing.go registers its mode with main.go, and main.go names nothing in
crossing.go. The repository holds
  comparison.json  version 1. state `none` or `unset` without a base. Under `base`: mode; the
                   bytes of each path of `lists` that the base holds as a file (lists); every path
                   of the base named manifest.json (named); the maps HEAD adds (added); every
                   tracked .go symbolic link at HEAD (head_go_symlinks); every path under an added
                   map's directory at HEAD that is no regular file (added_map_nonregular); and
                   has_maps. Where the crossing check runs the provenance producer (the base holds
                   every list, and the mode is merged-range or HEAD adds a map) it also names base,
                   head and object_format; otherwise it names no commit, so an ordinary commit keeps
                   the test's key.
  trees.pack       for the producer: every commit HEAD reaches; HEAD's trees; the trees on each
                   map-ordering walk's first-parent range and of its first parents; and the
                   remaining first-parent ancestor trees below an excluded boundary other than the
                   walk's explicit stop, so Git can read trees before exclusion settles. Whole
                   trees with blobs cover the base, each first-parent commit of a merged range and
                   each map's patches_base. Empty when the producer does not run.
  modules/         the go.sum files that name what a module_merge map's go mod tidy reads.
bun, typescript, typescript_key and modules alias the pinned tools only while the producer
applies a map, and :unused otherwise.
"""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")

_VARIABLES = ["LEGION_BASE_SHA", "CI_COMPARISON_KIND", "REGISTRY_MODE", "REGISTRY_HEAD_SHA"]

def _crossing_inputs_impl(rctx):
    environment = {}
    for name in _VARIABLES:
        value = rctx.getenv(name, None)
        if value != None:
            environment[name] = value
    sources = [rctx.path(source) for source in rctx.attr._sources]
    for source in sources:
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
    args = [go, "run"] + sources + ["--crossing"]
    for path in rctx.attr.lists:
        args += ["--list", path]
    if rctx.attr.scan_root:
        args += ["--scan-root", rctx.attr.scan_root]
    result = rctx.execute(args + [rctx.workspace_root, rctx.path(".")], environment = environment, timeout = 600)
    if result.return_code != 0:
        fail("crossing_inputs: %s" % result.stderr.strip())
    for path in result.stdout.splitlines():
        rctx.watch(rctx.path(path))
    maps = json.decode(rctx.read("comparison.json")).get("has_maps", False)
    rctx.file("unused", "", executable = False)
    build = ['exports_files(["comparison.json", "trees.pack", "unused"])']
    for name, tool in [
        ("bun", rctx.attr._bun),
        ("typescript", rctx.attr._typescript),
        ("typescript_key", rctx.attr._typescript_key),
    ]:
        build.append('alias(name = "%s", actual = "%s", visibility = ["//visibility:public"])' % (name, str(tool) if maps else ":unused"))
    if maps and rctx.path("modules").exists:
        build.insert(0, 'load("@@//tools/moves/registry:inputs.bzl", "registry_modules")')
        build.append('registry_modules(name = "modules", srcs = glob(["modules/*/go.sum"]), visibility = ["//visibility:public"])')
    else:
        build.append('alias(name = "modules", actual = ":unused", visibility = ["//visibility:public"])')
    rctx.file("BUILD.bazel", "\n".join(build) + "\n", executable = False)

crossing_inputs = repository_rule(
    implementation = _crossing_inputs_impl,
    attrs = {
        "lists": attr.string_list(mandatory = True, allow_empty = False, doc = "The comparison lists, as repository paths: comparison.json holds the bytes of each one that the base holds as a file, and the producer runs only where the base holds them all."),
        "scan_root": attr.string(doc = "The crossing comparison's importer scan root: registryinputs --crossing refuses one that is not a clean repository-relative directory."),
        "_bun": attr.label(default = "@bun//:bun"),
        "_sdk_root": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("ROOT"), allow_single_file = True),
        "_sources": attr.label_list(
            default = [
                "//tools/moves/internal/registryinputs:main.go",
                "//tools/moves/internal/registryinputs:crossing.go",
            ],
            allow_files = True,
        ),
        "_typescript": attr.label(default = "@carry_typescript//:install"),
        "_typescript_key": attr.label(default = "@carry_typescript//:install/key"),
    },
    doc = "The crossing comparison's Git facts and objects for a crossing check, read by registryinputs --crossing.",
)
