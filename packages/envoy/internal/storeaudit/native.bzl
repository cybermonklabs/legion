"""One observed NATS archive and its original-source reverse importers for tagged builds."""

load("@rules_go//go:def.bzl", "GoArchive", "GoInfo", "go_context", "go_rule")
load("//bazel/go:defs.bzl", "go_tagged_test", "go_test_part")
load(":index.bzl", "NATIVE", "NATIVE_ADDED", "NativeSourcesInfo", "archive_closure")

_COPY = """set -eu
while IFS="$(printf '\\t')" read -r from to; do
  mkdir -p "${to%/*}"
  cp -- "$from" "$to"
done < "$1"
"""

def native_files(ctx, info, native):
    """Places the generated NATS root sources at declared files rules_go can compile."""
    directory = ctx.label.name + ".native"
    sources = []
    lines = []
    for name in [file.basename for file in info.srcs] + [NATIVE_ADDED]:
        out = ctx.actions.declare_file(directory + "/" + name)
        sources.append(out)
        lines.append("%s/%s\t%s\n" % (native.tree.path, name, out.path))
    listing = ctx.actions.declare_file(directory + ".files")
    ctx.actions.write(listing, "".join(lines))
    ctx.actions.run_shell(
        command = _COPY,
        arguments = [listing.path],
        inputs = [native.tree, listing],
        outputs = sources,
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "StoreAuditNativePackage",
    )
    return sources

def replace_source(info, **changes):
    """Copies a GoInfo without dropping the selected compiler mode or package metadata."""
    fields = {name: getattr(info, name) for name in dir(info) if name not in ("to_json", "to_proto")}
    fields.update(changes)
    return GoInfo(**fields)

def observed_archives(ctx, go, roots, native, rewrite = None, relabel = None):
    """Rebuilds each native reverse importer once; rewrite optionally supplies module sources."""
    rebuilt = {}
    validations = []
    found = False
    for archive in archive_closure(roots):
        info = archive.source
        if info.importpath == NATIVE and ctx.label.name == "listener_storeaudit_generated":
            found = True
            continue
        deps = [rebuilt.get(dep.source.importmap, dep) for dep in info.deps]
        changed = info.importpath == NATIVE or info.importmap == relabel or any([before.data.file != after.data.file for before, after in zip(info.deps, deps)])
        if rewrite != None and rewrite.select(info):
            changed = True
        if not changed:
            continue
        if info.mode != go.mode:
            fail("%s: mode of %s differs from the tagged executable" % (ctx.label, info.importpath))
        srcs, embedsrcs = info.srcs, info.embedsrcs
        if info.importpath == NATIVE:
            found = True
            srcs = native_files(ctx, info, native)
        elif rewrite != None and rewrite.select(info):
            srcs, embedsrcs = rewrite.files(ctx, info, rewrite.generation)
            if info.importpath != rewrite.recorder and not any([dep.source.importmap == rewrite.recorder for dep in deps]):
                deps.append(rebuilt[rewrite.recorder])
        source = replace_source(
            info,
            name = "%s.packages/%s" % (ctx.label.name, info.importpath),
            label = ctx.label if info.importmap == relabel else info.label,
            srcs = srcs,
            embedsrcs = embedsrcs,
            deps = deps,
        )
        built = go.archive(go, source)
        rebuilt[info.importmap] = built
        if built.data._validation_output:
            validations.append(built.data._validation_output)
    if not found:
        fail("%s: tagged archive closure contains no %s" % (ctx.label, NATIVE))
    return rebuilt, validations

def _observed_test_library_impl(ctx):
    library = ctx.attr.library[GoArchive]
    go = go_context(ctx, importpath = library.source.importpath, importmap = library.source.importmap, embed = [])
    if "storeaudit" not in go.mode.tags:
        fail("%s: observed tests require the storeaudit tag" % ctx.label)
    roots = [dep[GoArchive] for dep in ctx.attr.deps] + [library]
    rebuilt, validations = observed_archives(ctx, go, roots, ctx.attr.native[NativeSourcesInfo], relabel = library.source.importmap)
    source = rebuilt[library.source.importmap].source
    deps = {dep.source.importmap: dep for dep in source.deps}
    for dep in ctx.attr.deps:
        archive = dep[GoArchive]
        deps[archive.source.importmap] = rebuilt.get(archive.source.importmap, archive)
    source = replace_source(source, label = ctx.label, deps = deps.values())
    return [
        source,
        DefaultInfo(files = depset(source.srcs + source.embedsrcs), runfiles = source.runfiles),
        OutputGroupInfo(_validation = depset(validations)),
    ]

observed_test_library = go_rule(
    _observed_test_library_impl,
    attrs = {
        "library": attr.label(mandatory = True, providers = [GoArchive, GoInfo]),
        "deps": attr.label_list(providers = [GoArchive]),
        "native": attr.label(default = Label("//packages/envoy/internal/storeaudit:native_observation"), providers = [NativeSourcesInfo]),
        "_go_context_data": attr.label(default = Label("@rules_go//:go_context_data")),
        "_nogo": attr.label(default = Label("//bazel/go:nogo"), cfg = "exec"),
    },
    provides = [GoInfo],
    doc = "Original test/library sources and one coherent observed native dependency closure in the test's actual mode.",
)

def observed_test(name, of, tagged = False, **kwargs):
    """Keeps an existing test's sources and run surface with one observed dependency closure."""
    public = native.existing_rule(of)
    if public == None:
        fail("%s: test %s has not been declared" % (name, of))
    build = native.existing_rule(of + "_inner") or public
    embedded = build.get("embed", [])
    if len(embedded) != 1:
        fail("%s: observed test requires exactly one embedded library" % name)
    observed = name + "_native_library"
    observed_test_library(
        name = observed,
        library = embedded[0],
        deps = build.get("deps", []),
        tags = ["manual"],
        testonly = True,
    )
    kwargs.update(embed = [":" + observed], deps = [])
    if tagged:
        go_tagged_test(name = name, of = of, tag = "storeaudit", **kwargs)
    else:
        go_test_part(name = name, of = of, gotags = ["storeaudit"], **kwargs)
