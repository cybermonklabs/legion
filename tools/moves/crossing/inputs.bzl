"""crossing_inputs: the crossing check's comparison facts and Git objects, read with pinned Git.

The repository runs Git alone: no map transform, splitter, Bun, Go or module download. It holds
  comparison.json  version 1. state `none` or `unset` without a base. Under `base`: mode; the base's
                   two lists (lists), manifest paths (named), the maps HEAD adds (added), every
                   tracked .go symbolic link at HEAD (head_go_symlinks) and has_maps. Where the
                   crossing check runs the provenance producer (the base holds both lists, and the
                   mode is merged-range or HEAD adds a map) it also names base, head and
                   object_format; otherwise it names no commit, so an ordinary commit keeps the
                   test's key.
  trees.pack       for the producer: every commit HEAD reaches; HEAD's trees; the trees on each
                   selected map-ordering walk's first-parent range and of its first parents; and
                   the remaining first-parent ancestor trees below an excluded boundary other
                   than the walk's explicit stop, so Git can read trees before exclusion settles.
                   Whole trees with blobs cover the base, each first-parent commit of a merged
                   range and each map's patches_base. Empty when the producer does not run.
  modules/         the go.sum files that name what a module_merge map's go mod tidy reads.
bun, typescript, typescript_key and modules alias the pinned tools only while the producer
applies a map, and :unused otherwise.
"""

load(":project.bzl", "project")

def _crossing_inputs_impl(rctx):
    git = "git"
    if rctx.os.name == "linux":
        arch = {"aarch64": "arm64", "amd64": "amd64", "arm64": "arm64", "x86_64": "amd64"}.get(rctx.os.arch)
        if arch:
            git = rctx.path(Label("@alpine_tools_linux_%s//:bin/git" % arch))
            rctx.watch(git)
            rctx.watch(Label("//bazel/tools:alpine-tools.lock.json"))
    data = project(rctx, git)
    rctx.file("comparison.json", json.encode(data) + "\n", executable = False)
    rctx.file("unused", "", executable = False)
    build = ['exports_files(["comparison.json", "trees.pack", "unused"])']
    maps = data.get("has_maps", False)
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
        "_bun": attr.label(default = "@bun//:bun"),
        "_typescript": attr.label(default = "@carry_typescript//:install"),
        "_typescript_key": attr.label(default = "@carry_typescript//:install/key"),
    },
    doc = "The crossing comparison's Git facts and objects for //packages/envoy/cmd/dispatch-modules:crossing_check.",
)
