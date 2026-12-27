"""Declared original-source analysis and tagged source generation for the store audit."""

load("@rules_go//go:def.bzl", "GoArchive")

MODULE = "github.com/sjawhar/envoy/"
RECORDER = MODULE + "internal/siterecord"
NATIVE = "github.com/nats-io/nats.go"
NATIVE_ADDED = "storeaudit_native.go"
_PACKAGES = "packages/envoy/"

GeneratedSourcesInfo = provider(fields = {
    "tree": "The generation directory, whose generated/ tree holds tagged module sources.",
    "index": "The original typed index file.",
    "inputs": "The canonical pre-link build inputs file.",
    "maps": "Root import path to its bound generated map file.",
    "prelink": "The common pre-link identity file.",
    "sources": "The declared original workspace source tree.",
    "native": "The bound native observation's declared sources.",
    "roots": "The sorted root import paths.",
})

NativeSourcesInfo = provider(fields = {
    "tree": "The generated pinned NATS root sources and their native-map.json.",
    "original": "The original NATS root package's declared source files.",
})

def archive_closure(roots):
    """Returns each archive once in dependency order, refusing competing import maps or archives."""
    population = {}
    pending = list(roots)
    limit = len(roots) + 1
    for root in roots:
        limit += len(root.transitive.to_list())
    for _ in range(limit):
        following = []
        for archive in pending:
            key = archive.data.file.path
            if key in population:
                continue
            population[key] = archive
            following.extend(archive.direct)
        pending = following
        if not pending:
            break
    if pending:
        fail("the Go archive closure did not terminate")
    stack = [(root, False) for root in roots]
    seen = {}
    imports = {}
    order = []
    edges = 0
    for archive in population.values():
        edges += len(archive.direct)
    for _ in range(2 * len(population) + edges + len(roots) + 1):
        if not stack:
            return order
        archive, expanded = stack.pop()
        info = archive.source
        if expanded:
            order.append(archive)
            continue
        previous = imports.get(info.importpath)
        identity = (info.importmap, archive.data.file.path)
        if previous != None and previous != identity:
            fail("%s has competing archives %s and %s" % (info.importpath, previous, identity))
        imports[info.importpath] = identity
        if info.importmap in seen:
            continue
        seen[info.importmap] = True
        stack.append((archive, True))
        stack.extend([(dep, False) for dep in archive.direct])
    fail("the Go archive closure is inconsistent")

_RUN = """set -eu
execroot=$PWD
go=$(readlink -f "$1")
tree=$PWD/$2
proxy=$PWD/$3
mode=$4
out=$PWD/$5
config=$PWD/$6
work=$(mktemp -d "$PWD/storeaudit.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null || true; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp"
cp -RL -- "$tree" "$work/src"
chmod -R u+w -- "$work/src"
cd "$work/src/packages/envoy"
env -i GOROOT="${go%/bin/go}" GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= \\
  GOINSECURE= GOENV=off GOTOOLCHAIN=local GOFLAGS='-mod=readonly -modcacherw' CGO_ENABLED=0 \\
  HOME="$work/home" TMPDIR="$work/tmp" GOPATH="$work/path" GOMODCACHE="$work/modcache" GOCACHE="$work/cache" \\
  GOWORK="$work/src/go.work" PATH="${go%/go}:/usr/bin:/bin" GOMAXPROCS=2 GOGC=50 \\
  "$go" run -p=2 -tags= ./internal/storeaudit/indexgen "$mode" "$out" "$config" "$execroot"
"""

_COPY = """set -eu
while IFS="$(printf '\\t')" read -r from to; do
  mkdir -p "${to%/*}"
  cp -- "$from" "$to"
done < "$1"
"""

def _resources(_os, _inputs):
    return {"cpu": 2, "memory": 3300}

def sdk_files(sdk):
    """Returns the selected SDK's declared compiler, runtime and library inputs."""
    return depset(
        [sdk.go, sdk.root_file, sdk.package_list],
        transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
    )

def run_indexgen(ctx, sources, arguments, inputs, outputs, mnemonic, progress_message):
    """Runs indexgen in an isolated declared workspace with the stock SDK and offline proxy."""
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    ctx.actions.run_shell(
        command = _RUN,
        arguments = [sdk.go.path, sources.path, ctx.file._proxy.path] + arguments,
        inputs = depset([sources, ctx.file._proxy] + inputs, transitive = [sdk_files(sdk)]),
        outputs = outputs,
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _resources,
        mnemonic = mnemonic,
        progress_message = progress_message,
    )

def module_archives(root):
    """Returns module archives in dependency order, rejecting competing package instances."""
    return [archive for archive in archive_closure([root]) if archive.source.importpath.startswith(MODULE)]

def native_importers(roots):
    """Returns the NATS root archive and each external archive that imports it, by import path, from the first root that reaches it."""
    reaching = {}
    importers = {}
    for root in roots:
        for archive in archive_closure([root]):
            info = archive.source
            if info.importpath != NATIVE and not any([dep.source.importmap in reaching for dep in info.deps]):
                continue
            reaching[info.importmap] = True
            if not info.importpath.startswith(MODULE):
                importers.setdefault(info.importpath, archive)
    return [importers[path] for path in sorted(importers.keys())]

BuildOptionsInfo = provider(fields = {
    "options": "The actual declared binary link options.",
    "archive": "The original GoArchive closure.",
    "compilations": "Canonical original GoInfo compile-input receipts in the module closure.",
    "compile_files": "Declared files referenced by those receipts.",
})

def _compilation(info, selected = None):
    selected = info.mode if selected == None else selected
    mode = {}
    for name in dir(selected):
        if name in ("to_json", "to_proto"):
            continue
        value = getattr(selected, name)
        mode[name] = value.short_path if type(value) == "File" else value
    return {
        "label": str(info.label),
        "importpath": info.importpath,
        "importmap": info.importmap,
        "importpath_aliases": list(info.importpath_aliases),
        "pathtype": info.pathtype,
        "is_main": info.is_main,
        "mode": mode,
        "srcs": [file.short_path for file in info.srcs],
        "embedsrcs": [file.short_path for file in info.embedsrcs],
        "deps": [{"importpath": dep.source.importpath, "importmap": dep.source.importmap} for dep in info.deps],
        "x_defs": dict(info.x_defs),
        "gc_goopts": list(info.gc_goopts),
        "cgo": info.cgo,
        "cdeps": [str(dep.label) for dep in info.cdeps],
        "cppopts": list(info.cppopts),
        "copts": list(info.copts),
        "cxxopts": list(info.cxxopts),
        "clinkopts": list(info.clinkopts),
        "testfilter": info.testfilter,
    }

def native_compile(info, mode, observed = False):
    """Returns the canonical compile receipt of a native importer in mode, with the NATS root's sources by file name."""
    receipt = _compilation(info, mode)
    if info.importpath == NATIVE:
        receipt["srcs"] = [file.basename for file in info.srcs] + ([NATIVE_ADDED] if observed else [])
    return json.encode(receipt)

def _build_options_impl(target, ctx):
    archive = target[GoArchive]
    info = archive.source
    if not info.importpath.startswith(MODULE):
        return []
    mode = info.mode
    inherited = [
        dep[BuildOptionsInfo]
        for dep in getattr(ctx.rule.attr, "deps", []) + getattr(ctx.rule.attr, "embed", [])
        if BuildOptionsInfo in dep
    ]
    files = info.srcs + info.embedsrcs
    for file in [getattr(mode, "pgoprofile", None), getattr(info, "_package_metadata", None)]:
        if file != None:
            files.append(file)
    return [BuildOptionsInfo(
        archive = archive,
        compilations = depset([json.encode(_compilation(info))], transitive = [dep.compilations for dep in inherited]),
        compile_files = depset(files, transitive = [dep.compile_files for dep in inherited]),
        options = {
            "pure": "on" if mode.pure else "off",
            "race": mode.race,
            "goos": mode.goos,
            "goarch": mode.goarch,
            "gotags": list(mode.tags),
            "x_defs": dict(archive.x_defs),
            "gc_linkopts": [ctx.expand_make_variables("gc_linkopts", option, {}) for option in getattr(ctx.rule.attr, "gc_linkopts", [])],
            "toolchain_gc_linkopts": list(mode.gc_linkopts),
        },
    )]

build_options = aspect(implementation = _build_options_impl, attr_aspects = ["deps", "embed"], required_providers = [GoArchive])

def _declared(files, prefix = ""):
    found = {}
    for file in files:
        path = prefix + file.short_path
        previous = found.get(path)
        if previous != None and previous != file.path:
            fail("declared input %s names %s and %s" % (path, previous, file.path))
        found[path] = file.path
    return [{"path": path, "file": found[path]} for path in sorted(found.keys())]

def _native_sources_impl(ctx):
    archive = ctx.attr.library[GoArchive]
    if archive.source.importpath != NATIVE:
        fail("%s: native observation requires %s" % (ctx.label, NATIVE))
    original = archive.source.srcs
    if not original or any([not file.is_source or file.extension != "go" for file in original]):
        fail("%s: native observation requires original Go sources" % ctx.label)
    config = ctx.actions.declare_file(ctx.label.name + ".config.json")
    tree = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.write(config, json.encode({"sources": [{"path": file.basename, "file": file.path} for file in original]}))
    run_indexgen(
        ctx,
        sources = ctx.file.sources,
        arguments = ["native", tree.path, config.path],
        inputs = original + ctx.files.tools + [config],
        outputs = [tree],
        mnemonic = "StoreAuditNative",
        progress_message = "Generating the pinned native observation for %{label}",
    )
    return [
        NativeSourcesInfo(tree = tree, original = original),
        DefaultInfo(files = depset([tree])),
    ]

native_sources = rule(
    implementation = _native_sources_impl,
    attrs = {
        "library": attr.label(default = Label("@com_github_nats_io_nats_go//:nats_go"), providers = [GoArchive]),
        "sources": attr.label(mandatory = True, allow_single_file = True),
        "tools": attr.label_list(allow_files = True),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "Declared observation sources of the pinned NATS root package, under its original import path.",
)

def _generated_sources_impl(ctx):
    if not ctx.attr.roots or len(ctx.attr.original) != len(ctx.attr.roots) or len(ctx.attr.tagged_sources) != len(ctx.attr.roots):
        fail("%s: give one original and original-source tagged binary for each root" % ctx.label)
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    tree = ctx.actions.declare_directory(ctx.label.name)
    config = ctx.actions.declare_file(ctx.label.name + ".config.json")
    roots = {}
    sources = {}
    packages = {}
    archives = []
    compilations = []
    compile_files = []
    validations = []
    recorder = ctx.attr.recorder[GoArchive]
    for i, root in enumerate(ctx.attr.roots):
        if not root.startswith(MODULE) or root in roots:
            fail("%s: invalid or repeated module root %s" % (ctx.label, root))
        original = ctx.attr.original[i][BuildOptionsInfo]
        tagged = ctx.attr.tagged_sources[i][BuildOptionsInfo]
        if original.archive.source.importpath != root or tagged.archive.source.importpath != root:
            fail("%s: binary source import path differs from root %s" % (ctx.label, root))
        if original.options["pure"] != "on" or tagged.options["pure"] != "on" or original.options["race"] or tagged.options["race"]:
            fail("%s: generated source analysis requires pure, non-race binaries" % ctx.label)
        if original.options["gotags"] or tagged.options["gotags"] != ["storeaudit"]:
            fail("%s: original/tagged source selections must have no tags/storeaudit respectively" % ctx.label)
        if tagged.options["x_defs"].get(RECORDER + ".Root") != root:
            fail("%s: tagged source binary must link %s.Root to %s" % (ctx.label, RECORDER, root))
        tagged_importers = native_importers([tagged.archive, recorder])
        roots[root] = {
            "root": root,
            "map_input_sha256": "",
            "original": original.options,
            "tagged": tagged.options,
            "original_importers": [native_compile(archive.source, original.archive.source.mode) for archive in native_importers([original.archive])],
            "tagged_importers": [native_compile(archive.source, tagged.archive.source.mode, observed = True) for archive in tagged_importers],
        }
        closure = archive_closure([original.archive]) + archive_closure([tagged.archive])
        archives += [archive for archive in closure if archive.source.importpath.startswith(MODULE)]
        compilations.append(depset([json.encode(_compilation(archive.source)) for archive in closure]))
        compile_files.append(depset([file for archive in closure + tagged_importers for file in archive.source.srcs + archive.source.embedsrcs]))
        compilations += [original.compilations, tagged.compilations]
        compile_files += [original.compile_files, tagged.compile_files]
        validations += [data._validation_output for data in original.archive.transitive.to_list() + tagged.archive.transitive.to_list() if data._validation_output]
    archives += module_archives(recorder)
    compilations.append(depset([json.encode(_compilation(archive.source)) for archive in archives]))
    compile_files.append(depset([file for archive in archives for file in archive.source.srcs + archive.source.embedsrcs]))
    for archive in archives:
        info = archive.source
        package = info.importpath.removeprefix(MODULE)
        if info.importpath != RECORDER:
            packages[package] = True
        for file in info.srcs:
            if file.extension != "go":
                continue
            if not file.is_source or not file.short_path.startswith(_PACKAGES + package + "/"):
                fail("%s: %s is not an original declared source of %s" % (ctx.label, file.short_path, info.importpath))
            sources[file.short_path.removeprefix(_PACKAGES)] = True
    compile_receipt = ctx.actions.declare_file(ctx.label.name + ".compile-inputs.json")
    ctx.actions.write(compile_receipt, json.encode([json.decode(receipt) for receipt in sorted(depset(transitive = compilations).to_list())]) + "\n")
    tool_files = depset(ctx.files.tools + ctx.files._rules + ctx.files._producer, transitive = compile_files).to_list()
    sdk_inputs = sdk_files(sdk).to_list()
    sdk_root = sdk.root_file.short_path.removesuffix(sdk.root_file.basename)
    sdk_declarations = []
    for file in sdk_inputs:
        if not file.short_path.startswith(sdk_root):
            fail("%s: SDK input %s lies outside %s" % (ctx.label, file.short_path, sdk_root))
        sdk_declarations.append({"path": file.short_path.removeprefix(sdk_root), "file": file.path})
    native = ctx.attr.native[NativeSourcesInfo]
    ctx.actions.write(config, json.encode({
        "roots": [roots[root] for root in sorted(roots.keys())],
        "fixture": ctx.attr.fixture,
        "sources": sorted(sources.keys()),
        "packages": sorted(packages.keys()),
        "sdk": sdk_declarations,
        "tools": _declared(tool_files) + [{"path": "declared-workspace", "file": ctx.file.sources.path}, {"path": "rules-go-compile-inputs.json", "file": compile_receipt.path}],
        "dependencies": [{"path": "module-proxy", "file": ctx.file._proxy.path}],
        "native": [{"path": "observed", "file": native.tree.path}] + [{"path": "original/" + file.basename, "file": file.path} for file in native.original],
        "options": ["storeaudit", "CGO_ENABLED=0", "GOTOOLCHAIN=local", "GOPROXY=declared-offline", "fixture=" + str(ctx.attr.fixture)],
    }))
    run_indexgen(
        ctx,
        sources = ctx.file.sources,
        arguments = ["generate", tree.path, config.path],
        inputs = tool_files + depset(validations).to_list() + [config, compile_receipt, native.tree] + native.original,
        outputs = [tree],
        mnemonic = "StoreAuditGenerate",
        progress_message = "Generating bound store-audit sources for %{label}",
    )
    index = ctx.actions.declare_file(ctx.label.name + ".index.json")
    inputs = ctx.actions.declare_file(ctx.label.name + ".inputs.json")
    prelink = ctx.actions.declare_file(ctx.label.name + ".prelink")
    maps = {root: ctx.actions.declare_file(ctx.label.name + ".maps/" + root.removeprefix(MODULE) + ".json") for root in sorted(roots.keys())}
    copies = [("index.json", index), ("inputs.json", inputs), ("prelink", prelink)] + [("maps/" + root.removeprefix(MODULE) + ".json", maps[root]) for root in sorted(maps.keys())]
    listing = ctx.actions.declare_file(ctx.label.name + ".artifacts")
    ctx.actions.write(listing, "".join(["%s/%s\t%s\n" % (tree.path, path, file.path) for path, file in copies]))
    ctx.actions.run_shell(
        command = _COPY,
        arguments = [listing.path],
        inputs = [tree, listing],
        outputs = [file for _, file in copies],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "StoreAuditArtifacts",
    )
    artifacts = [index, inputs, prelink] + maps.values()
    return [
        GeneratedSourcesInfo(tree = tree, index = index, inputs = inputs, maps = maps, prelink = prelink, sources = ctx.file.sources, roots = sorted(roots.keys()), native = native),
        DefaultInfo(files = depset(artifacts), runfiles = ctx.runfiles(files = artifacts)),
        OutputGroupInfo(index = depset([index]), inputs = depset([inputs]), maps = depset(maps.values()), prelink = depset([prelink]), generated = depset([tree])),
    ]

generated_sources = rule(
    implementation = _generated_sources_impl,
    attrs = {
        "sources": attr.label(mandatory = True, allow_single_file = True),
        "roots": attr.string_list(mandatory = True),
        "original": attr.label_list(mandatory = True, aspects = [build_options], providers = [GoArchive]),
        "tagged_sources": attr.label_list(mandatory = True, aspects = [build_options], providers = [GoArchive]),
        "recorder": attr.label(default = Label("//packages/envoy/internal/siterecord"), providers = [GoArchive]),
        "native": attr.label(default = Label("//packages/envoy/internal/storeaudit:native_observation"), providers = [NativeSourcesInfo]),
        "fixture": attr.bool(default = False),
        "tools": attr.label_list(allow_files = True),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
        "_rules": attr.label_list(default = [Label("@rules_go//go:all_rules"), Label("@rules_go//go/tools/builders:builder_srcs")]),
        "_producer": attr.label_list(default = [Label("//packages/envoy/internal/storeaudit:index.bzl"), Label("//packages/envoy/internal/storeaudit:generated.bzl"), Label("//packages/envoy/internal/storeaudit:native.bzl")], allow_files = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "One original typed index, generated tagged source tree and common pre-link identity for a register population.",
)
