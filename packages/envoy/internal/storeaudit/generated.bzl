"""Compile generated module sources through rules_go and bind the finished binaries."""

load("@rules_go//go:def.bzl", "GoArchive", "GoInfo", "go_context", "go_rule")
load("@rules_go//go/private/rules:transition.bzl", "non_go_transition")
load(":index.bzl", "BuildOptionsInfo", "GeneratedSourcesInfo", "MODULE", "RECORDER", "build_options", "module_archives", "run_indexgen")

_PACKAGES = "packages/envoy/"

_COPY = """set -eu
while IFS="$(printf '\\t')" read -r from to; do
  mkdir -p "${to%/*}"
  cp -- "$from" "$to"
done < "$1"
"""

def _placed_file(ctx, directory, package, file):
    prefix = _PACKAGES + package + "/"
    if not file.short_path.startswith(prefix):
        fail("%s: %s is not a source of package %s" % (ctx.label, file.short_path, package))
    return ctx.actions.declare_file(directory + "/" + file.short_path.removeprefix(prefix))

def _package_files(ctx, info, generated):
    package = info.importpath.removeprefix(MODULE)
    directory = "%s.sources/%s" % (ctx.label.name, package)
    inputs = [generated]
    lines = []
    outputs = {}
    srcs = []
    for file in info.srcs:
        out = _placed_file(ctx, directory, package, file)
        outputs[file.path] = out
        if file.extension == "go" and info.importpath != RECORDER:
            lines.append("%s/generated/%s\t%s" % (generated.path, file.short_path.removeprefix(_PACKAGES), out.path))
        else:
            inputs.append(file)
            lines.append("%s\t%s" % (file.path, out.path))
        srcs.append(out)
    added = "storeaudit_binding.go" if info.importpath == RECORDER else "storeaudit_generated.go"
    out = ctx.actions.declare_file("%s/%s" % (directory, added))
    lines.append("%s/generated/%s/%s\t%s" % (generated.path, package, added, out.path))
    srcs.append(out)
    embedsrcs = []
    for file in info.embedsrcs:
        out = outputs.get(file.path)
        if out == None:
            out = _placed_file(ctx, directory, package, file)
            outputs[file.path] = out
            inputs.append(file)
            lines.append("%s\t%s" % (file.path, out.path))
        embedsrcs.append(out)
    listing = ctx.actions.declare_file(directory + ".files")
    ctx.actions.write(listing, "".join([line + "\n" for line in lines]))
    ctx.actions.run_shell(
        command = _COPY,
        arguments = [listing.path],
        inputs = depset(inputs + [listing]),
        outputs = depset(srcs + embedsrcs).to_list(),
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "StoreAuditPackage",
        progress_message = "Placing generated sources of %s for %%{label}" % info.importpath,
    )
    return srcs, embedsrcs

def _generated_library_impl(ctx):
    library = ctx.attr.library[GoArchive]
    recorder = ctx.attr.recorder[GoArchive]
    if recorder.source.importpath != RECORDER:
        fail("%s: recorder is %s, not %s" % (ctx.label, recorder.source.importpath, RECORDER))
    generation = ctx.attr.generation[0][GeneratedSourcesInfo]
    if library.source.importpath not in generation.roots:
        fail("%s: generation has no root %s" % (ctx.label, library.source.importpath))
    go = go_context(ctx, importpath = library.source.importpath, importmap = library.source.importmap, embed = [])
    if not go.mode.pure or go.mode.race or list(go.mode.tags) != ["storeaudit"]:
        fail("%s: generated_library requires the final binary's pure storeaudit configuration" % ctx.label)
    rebuilt = {}
    importmaps = {}
    validations = []
    packages = [recorder] + [archive for archive in module_archives(library) if archive.source.importpath != RECORDER]
    result = None
    for archive in packages:
        info = archive.source
        if info.mode != go.mode:
            fail("%s: source mode of %s differs from the final binary configuration" % (ctx.label, info.importpath))
        previous = importmaps.get(info.importpath)
        if previous != None and previous != info.importmap:
            fail("%s: package %s has competing import maps" % (ctx.label, info.importpath))
        importmaps[info.importpath] = info.importmap
        srcs, embedsrcs = _package_files(ctx, info, generation.tree)
        deps = {}
        for dep in info.deps:
            if dep.source.importpath.startswith(MODULE):
                if dep.source.importmap not in rebuilt:
                    fail("%s: %s precedes its module dependency %s" % (ctx.label, info.importpath, dep.source.importpath))
                dep = rebuilt[dep.source.importmap]
            previous = deps.get(dep.source.importpath)
            if previous != None and previous.data.file != dep.data.file:
                fail("%s: duplicate archives for dependency %s" % (ctx.label, dep.source.importpath))
            deps[dep.source.importpath] = dep
        if info.importpath != RECORDER:
            deps[RECORDER] = rebuilt[recorder.source.importmap]
        fields = {name: getattr(info, name) for name in dir(info) if name not in ("to_json", "to_proto")}
        fields.update(
            name = "%s.packages/%s" % (ctx.label.name, info.importpath.removeprefix(MODULE)),
            label = ctx.label,
            srcs = srcs,
            embedsrcs = embedsrcs,
            deps = deps.values(),
            cover = depset(),
        )
        source = GoInfo(**fields)
        if info.importmap == library.source.importmap:
            result = source
        else:
            built = go.archive(go, source)
            rebuilt[info.importmap] = built
            if built.data._validation_output:
                validations.append(built.data._validation_output)
    if result == None:
        fail("%s: generated root source is absent" % ctx.label)
    return [
        result,
        DefaultInfo(files = depset(result.srcs + result.embedsrcs), runfiles = result.runfiles),
        OutputGroupInfo(_validation = depset(validations)),
    ]

generated_library = go_rule(
    _generated_library_impl,
    attrs = {
        "library": attr.label(mandatory = True, providers = [GoInfo, GoArchive], doc = "The original-source main package library, compiled in the final binary's configuration."),
        "recorder": attr.label(default = Label("//packages/envoy/internal/siterecord"), providers = [GoInfo, GoArchive]),
        "generation": attr.label(mandatory = True, providers = [GeneratedSourcesInfo], cfg = non_go_transition),
        "_go_context_data": attr.label(default = Label("@rules_go//:go_context_data")),
        "_nogo": attr.label(default = Label("//bazel/go:nogo"), cfg = "exec"),
        "_allowlist_function_transition": attr.label(default = Label("@bazel_tools//tools/allowlists/function_transition_allowlist")),
    },
    provides = [GoInfo],
    doc = "Generated main-package sources and rebuilt module dependencies for a standard tagged go_binary to embed.",
)

def _build_manifest_impl(ctx):
    generation = ctx.attr.generation[GeneratedSourcesInfo]
    if sorted(ctx.attr.roots) != generation.roots or len(ctx.attr.original) != len(ctx.attr.roots) or len(ctx.attr.tagged) != len(ctx.attr.roots):
        fail("%s: finished binaries must cover the generation's exact roots" % ctx.label)
    manifest = ctx.actions.declare_file(ctx.label.name + ".json")
    config = ctx.actions.declare_file(ctx.label.name + ".config.json")
    inputs = [config, generation.tree]
    roots = []
    for i, root in enumerate(ctx.attr.roots):
        original = ctx.attr.original[i]
        tagged = ctx.attr.tagged[i]
        if original[BuildOptionsInfo].archive.source.importpath != root or tagged[BuildOptionsInfo].archive.source.importpath != root:
            fail("%s: finished binary root differs from %s" % (ctx.label, root))
        original_binary = original[DefaultInfo].files_to_run.executable
        tagged_binary = tagged[DefaultInfo].files_to_run.executable
        if original_binary == None or tagged_binary == None:
            fail("%s: root %s has no finished executable" % (ctx.label, root))
        inputs += [original_binary, tagged_binary]
        roots.append({
            "root": root,
            "original": original_binary.path,
            "tagged": tagged_binary.path,
            "original_options": original[BuildOptionsInfo].options,
            "tagged_options": tagged[BuildOptionsInfo].options,
        })
    ctx.actions.write(config, json.encode({"generation": generation.tree.path, "roots": roots}))
    run_indexgen(
        ctx,
        sources = generation.sources,
        arguments = ["manifest", manifest.path, config.path],
        inputs = inputs,
        outputs = [manifest],
        mnemonic = "StoreAuditManifest",
        progress_message = "Binding finished store-audit binaries of %{label}",
    )
    return [DefaultInfo(files = depset([manifest]), runfiles = ctx.runfiles(files = [manifest]))]

build_manifest = rule(
    implementation = _build_manifest_impl,
    attrs = {
        "generation": attr.label(mandatory = True, providers = [GeneratedSourcesInfo]),
        "roots": attr.string_list(mandatory = True),
        "original": attr.label_list(mandatory = True, aspects = [build_options], providers = [GoArchive]),
        "tagged": attr.label_list(mandatory = True, aspects = [build_options], providers = [GoArchive]),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The final manifest, assembled only after actual original and generated binaries finish linking.",
)

def _runfile(ctx, file):
    if file.short_path.startswith("../"):
        return file.short_path.removeprefix("../")
    return ctx.workspace_name + "/" + file.short_path

def _fixture_catalog_impl(ctx):
    count = len(ctx.attr.names)
    if not count or any([len(values) != count for values in [ctx.attr.roots, ctx.attr.original, ctx.attr.tagged]]):
        fail("%s: fixture catalog lists must have the same nonzero length" % ctx.label)
    entries = {}
    files = []
    runfiles = []
    generations = {target.label: target for target in ctx.attr.generations}
    manifests_by_label = {target.label: target for target in ctx.attr.manifests}
    for i, name in enumerate(ctx.attr.names):
        if not name or name in entries:
            fail("%s: empty or repeated fixture name %s" % (ctx.label, name))
        generation_target = generations[Label(ctx.attr.generation_by_name[name])]
        manifest_target = manifests_by_label[Label(ctx.attr.manifest_by_name[name])]
        generation = generation_target[GeneratedSourcesInfo]
        root = ctx.attr.roots[i]
        if root not in generation.maps:
            fail("%s: fixture %s has no generated map for %s" % (ctx.label, name, root))
        original = ctx.attr.original[i][DefaultInfo].files_to_run.executable
        tagged = ctx.attr.tagged[i][DefaultInfo].files_to_run.executable
        if original == None or tagged == None:
            fail("%s: fixture %s has no executable" % (ctx.label, name))
        manifests = manifest_target[DefaultInfo].files.to_list()
        if len(manifests) != 1:
            fail("%s: fixture %s must name exactly one manifest" % (ctx.label, name))
        manifest = manifests[0]
        mapping = generation.maps[root]
        files += [original, tagged, generation.index, mapping, manifest]
        for target in [ctx.attr.original[i], ctx.attr.tagged[i], generation_target, manifest_target]:
            runfiles.append(target[DefaultInfo].default_runfiles)
        entries[name] = {
            "root": root,
            "original": _runfile(ctx, original),
            "generated": _runfile(ctx, tagged),
            "index": _runfile(ctx, generation.index),
            "map": _runfile(ctx, mapping),
            "manifest": _runfile(ctx, manifest),
        }
    output = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(output, json.encode(entries) + "\n")
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = files + [output]).merge_all(runfiles))]

fixture_catalog = rule(
    implementation = _fixture_catalog_impl,
    attrs = {
        "names": attr.string_list(mandatory = True),
        "roots": attr.string_list(mandatory = True),
        "original": attr.label_list(mandatory = True),
        "tagged": attr.label_list(mandatory = True),
        "generations": attr.label_list(mandatory = True, providers = [GeneratedSourcesInfo]),
        "manifests": attr.label_list(mandatory = True, allow_files = [".json"]),
        "generation_by_name": attr.string_dict(mandatory = True),
        "manifest_by_name": attr.string_dict(mandatory = True),
    },
    doc = "A runfile catalog of prebuilt original/generated fixture binaries and their verified attribution artifacts.",
)
