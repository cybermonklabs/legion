"""served_parsers and repository_parsers: the replay tests' builds of the commits production Dispatch
served, and of this checkout, made once by actions Bazel caches rather than at each run of the tests.

Two actions make each. The first plans (served-parsers.ts, served-parsers.sh): it reads the Go
sources, picks the glue each program takes, and writes for each go build the files to add and the
arguments. It reads each source's module metadata with the SDK's go, and where a source's module
path is not the templates', it writes the templates with their imports rewritten, by a helper it
builds; it builds no parser. The second runs those builds (served-parsers-build.sh). It reads the
plan, not the scripts that made it, so an edit of those scripts or of the packages they import
builds no parser unless the plan changes, and a served commit, whose sources never change, is
built once.

The actions reach no network. Each served commit's source is a declared repository (MODULE.bazel's
http_archive of this repository's archive of the commit, held to its digest), and its modules come
from @go_module_proxy_served, the served commits' own GOPROXY=file:// tree, which holds them because
MODULE.bazel names the commit's go.mod and go.sum (bazel/tools/served-modules/<commit>); the action
fails where those checked-in files are not the commit's own. This checkout's builds read Go sources
from the compile dependencies, workspace files from //:go_work, and modules from @go_module_proxy,
and start from a go_module_seed. A served commit's build takes no seed: a seed changes with this
checkout's modules, and would build the old commit again."""

def _listing(ctx, name, files):
    for file in files:
        if not file.is_source:
            fail("%s: %s is built by another target, and the action copies source files by their paths from the root" % (ctx.label, file.short_path))
    listing = ctx.actions.declare_file("%s.%s" % (ctx.label.name, name))
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted({file.path: True for file in files}.keys())]))
    return listing

def _build_resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 2000}

def _parsers_actions(ctx, plans, plan_files, builds, build_files, go_srcs, mnemonic):
    planned = ctx.files.srcs + ctx.files._install_inputs + go_srcs
    listing = _listing(ctx, "files", planned)
    plan = ctx.actions.declare_directory(ctx.label.name + ".plan")
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    sdk_files = [sdk.go, sdk.root_file, sdk.package_list]
    sdk_trees = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]
    ctx.actions.run(
        executable = ctx.executable._plan,
        arguments = [
            ctx.file._bun.path,
            ctx.file._publisher.path,
            ctx.file._install_archive.path,
            sdk.go.path,
            plan.path,
            listing.path,
        ] + plans,
        inputs = depset(
            [listing, ctx.file._bun, ctx.file._publisher] + sdk_files + planned + plan_files,
            transitive = [
                ctx.attr._install_archive[DefaultInfo].default_runfiles.files,
                ctx.attr._install_archive[DefaultInfo].files,
            ] + sdk_trees,
        ),
        outputs = [plan],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        mnemonic = mnemonic + "Plan",
        progress_message = "Picking the glue of %{label}",
    )
    go_listing = _listing(ctx, "go_files", go_srcs)
    seed = [ctx.file.seed] if ctx.file.seed else []
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [
            sdk.go.path,
            ctx.file._proxy.path,
            plan.path,
            output.path,
            go_listing.path,
            ctx.executable._seedcache.path if seed else "",
            seed[0].path if seed else "",
        ] + builds,
        inputs = depset(
            [plan, go_listing, ctx.file._proxy] + sdk_files + go_srcs + build_files + seed,
            transitive = sdk_trees,
        ),
        tools = [ctx.executable._seedcache] if seed else [],
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _build_resources,
        mnemonic = mnemonic,
        progress_message = "Building the parsers of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

def _served_parsers_impl(ctx):
    plans = []
    builds = []
    sources = []
    pinned_files = []
    for target, commit in ctx.attr.served.items():
        files = target[DefaultInfo].files.to_list()
        modules = [file for file in files if file.path.endswith("/packages/envoy/go.mod")]
        if len(modules) != 1:
            fail("%s: %s holds %d packages/envoy/go.mod files, not one" % (ctx.label, target.label, len(modules)))
        root = modules[0].path[:-len("/packages/envoy/go.mod")]
        pinned = [file for file in ctx.files.pinned if file.path.startswith("bazel/tools/served-modules/%s/" % commit)]
        if sorted([file.basename for file in pinned]) != ["go.mod", "go.sum"]:
            fail("%s: no bazel/tools/served-modules/%s/go.mod and go.sum among pinned" % (ctx.label, commit))
        plans.append("%s=%s=%s" % (commit, root, pinned[0].dirname))
        builds.append("%s=%s" % (commit, root))
        sources += files
        pinned_files += pinned
    return _parsers_actions(ctx, plans, sources + pinned_files, builds, sources, [], "ServedParsers")

def _repository_parsers_impl(ctx):
    docs_sources = [
        file
        for file in ctx.files.go_srcs
        if file.dirname == "packages/envoy/internal/dispatch/docs" and file.extension == "go" and not file.basename.endswith("_test.go")
    ]
    return _parsers_actions(
        ctx,
        ["repository"],
        [],
        ["repository="],
        [],
        ctx.files.go_srcs,
        "RepositoryParsers",
    ) + [OutputGroupInfo(docs_sources = depset(docs_sources))]

_COMMON_ATTRS = {
    "seed": attr.label(allow_single_file = True, doc = "The go_module_seed the go builds start from."),
    "srcs": attr.label_list(
        allow_files = True,
        mandatory = True,
        doc = "Every script served-parsers.ts reads, each a source file, copied under its path from the root.",
    ),
    "_build": attr.label(
        default = "//packages/pi-legion:scripts/skill-scenarios/served-parsers-build.sh",
        executable = True,
        cfg = "exec",
        allow_single_file = True,
    ),
    "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    "_install_archive": attr.label(default = "@bun_checkout//:install", allow_single_file = True),
    "_install_inputs": attr.label(default = "//:bun_install_inputs"),
    "_plan": attr.label(
        default = "//packages/pi-legion:scripts/skill-scenarios/served-parsers.sh",
        executable = True,
        cfg = "exec",
        allow_single_file = True,
    ),
    "_publisher": attr.label(default = "//bazel/tools:bun-checkout.sh", allow_single_file = True),
    "_seedcache": attr.label(default = "//bazel/go/internal/seedcache", executable = True, cfg = "exec"),
}

served_parsers = rule(
    implementation = _served_parsers_impl,
    attrs = _COMMON_ATTRS | {
        "pinned": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "bazel/tools/served-modules/<commit>/go.mod and go.sum of each served commit, which @go_module_proxy_served reads.",
        ),
        "served": attr.label_keyed_string_dict(
            allow_files = True,
            mandatory = True,
            doc = "Each served commit's declared source (a filegroup of its packages/envoy), keyed to the commit's full id.",
        ),
        "_proxy": attr.label(default = "@go_module_proxy_served//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The served commits' parsers, ask oracles and glue-read sources, built once and offline (served-parsers.ts).",
)

repository_parsers = rule(
    implementation = _repository_parsers_impl,
    attrs = _COMMON_ATTRS | {
        "go_srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "The Go sources and workspace files the builds read, copied under their paths from the root.",
        ),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "This checkout's parser and the ask oracle in its nodes form, built once and offline (served-parsers.ts).",
)
