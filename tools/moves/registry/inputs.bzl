"""Read the registry test's declared comparison, staged outside Bazel."""

load("//bazel/go:module_proxy.bzl", "go_module_proxy")

_BUILD = """\
exports_files(["comparison.json", "trees.pack", "unused"])
"""

def registry_modules(name, srcs, **kwargs):
    """The module tree a module_merge map's go mod tidy reads in the registry test: every module
    version the srcs name: the go.sum and go.work.sum contents that registryinputs writes."""
    go_module_proxy(name = name, srcs = srcs, mode = "sums", **kwargs)

def _full_commit_id(value):
    return len(value) in (40, 64) and not value.strip("0123456789abcdef")

def _read_snapshot(rctx, base):
    if not _full_commit_id(base):
        fail("registry_inputs: LEGION_BASE_SHA=%r is not a full commit ID" % base)
    head = rctx.getenv("REGISTRY_HEAD_SHA", "")
    if not _full_commit_id(head):
        fail("registry_inputs: REGISTRY_HEAD_SHA=%r is not a full commit ID" % head)
    mode = rctx.getenv("REGISTRY_MODE", "head")
    if mode not in ("head", "merged-range"):
        fail("registry_inputs: REGISTRY_MODE must be head or merged-range, got %r" % mode)
    location = rctx.getenv("LEGION_REGISTRY_SNAPSHOT", "")
    if not location.startswith("/"):
        fail("registry_inputs: set LEGION_REGISTRY_SNAPSHOT to an absolute archive path; stage it with python3 tools/moves/registry/stage-inputs.py %s %s %s <archive>" % (base, head, mode))

    archive = rctx.path(location)
    rctx.watch(archive)
    if not archive.exists:
        fail("registry_inputs: missing snapshot %s" % archive)
    rctx.extract(archive, watch_archive = "no")

    manifest = rctx.path("snapshot.json")
    if not manifest.exists:
        fail("registry_inputs: %s has no snapshot.json" % archive)
    expected = {"base": base, "head": head, "mode": mode}
    actual = json.decode(rctx.read(manifest, watch = "no"))
    if actual != expected:
        fail("registry_inputs: wrong snapshot in %s: expected %s, got %s" % (archive, expected, actual))
    rctx.delete(manifest)

    comparison = rctx.path("comparison.json")
    if not comparison.exists or not rctx.path("trees.pack").exists:
        fail("registry_inputs: %s must contain comparison.json and trees.pack" % archive)
    data = json.decode(rctx.read(comparison, watch = "no"))
    if type(data) != "dict" or data.get("state") != "base" or data.get("mode") != mode or type(data.get("entries")) != "list":
        fail("registry_inputs: %s contains an invalid comparison.json for %s mode" % (archive, mode))
    return "object_format" in data

def _registry_inputs_impl(rctx):
    base = rctx.getenv("LEGION_BASE_SHA", "")
    kind = rctx.getenv("CI_COMPARISON_KIND", None)
    if kind != None and (kind != "none" or base):
        fail("registry_inputs: a run has either LEGION_BASE_SHA or CI_COMPARISON_KIND=none, got %r and %r" % (base, kind))
    if base:
        has_moves = _read_snapshot(rctx, base)
    else:
        has_moves = False
        rctx.file("comparison.json", '{"state": "%s"}\n' % ("none" if kind == "none" else "unset"), executable = False)
        rctx.file("trees.pack", "", executable = False)
    build = [_BUILD]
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
    rctx.file("BUILD.bazel", "\n".join(build), executable = False)

registry_inputs = repository_rule(
    implementation = _registry_inputs_impl,
    attrs = {
        "_bun": attr.label(default = "@bun//:bun"),
        "_typescript": attr.label(default = "//bazel/bun:typescript"),
    },
    doc = "Staged registry comparisons, including trees, patches_base commits, ordering logs and module sums when the maps need them.",
)

def _registry_test_files_impl(_ctx):
    return [DefaultInfo()]

registry_test_files = rule(
    implementation = _registry_test_files_impl,
    attrs = {
        "registry": attr.label_list(allow_files = True, doc = "Sources the test selector tracks without putting them in the test runfiles."),
    },
)
