"""served_parsers and repository_parsers: the replay tests' builds of the commits production Dispatch
served, and of this checkout, made once by an action Bazel caches rather than at each run of the
tests (served-parsers.ts, served-parsers.sh).

The actions reach no network. Each served commit's source is a declared repository (MODULE.bazel's
http_archive of this repository's archive of the commit, held to its digest), and its modules come
from @go_module_proxy_served, the served commits' own GOPROXY=file:// tree, which holds them because
MODULE.bazel names the commit's go.mod and go.sum (bazel/tools/served-modules/<commit>); the action
fails where those checked-in files are not the commit's own. This checkout's builds read Go sources
from the compile dependencies, workspace files from //:go_work, and modules from @go_module_proxy."""

load("@rules_go//go:def.bzl", "GoArchive")

_SEED_GO_CACHE = """set -euo pipefail
go=$(readlink -f "$1")
export GOCACHE="$PWD/$2" GOROOT="${go%/bin/go}"
home=$(mktemp -d)
trap 'rm -rf -- "$home"' EXIT
export HOME="$home"
mkdir -p "$GOCACHE"
"$go" build -trimpath encoding/json net/http
# Go's index stores its access time after the two content digests.
find "$GOCACHE" -type f -name '*-a' -exec sed -i 's/.\\{20\\}$/                   0/' {} +
rm -f -- "$GOCACHE/trim.txt"
"""

def _parser_go_cache_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    cache = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        arguments = [sdk.go.path, cache.path],
        command = _SEED_GO_CACHE,
        inputs = depset([sdk.go, sdk.root_file], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        outputs = [cache],
        env = {
            "CGO_ENABLED": "0",
            "GOENV": "off",
            "GOMAXPROCS": "1",
            "GOPROXY": "off",
            "GOSUMDB": "off",
            "GOTOOLCHAIN": "local",
            "GOWORK": "off",
            "PATH": "/usr/bin:/bin",
        },
        execution_requirements = {"block-network": "1"},
        mnemonic = "ParserGoCache",
        progress_message = "Compiling shared Go imports for the replay parsers",
    )
    return [DefaultInfo(files = depset([cache]))]

parser_go_cache = rule(
    implementation = _parser_go_cache_impl,
    toolchains = ["@rules_go//go:toolchain"],
)


def _parsers_action(ctx, entries, entry_files, mnemonic, progress_message, go_sources = []):
    sources = {}
    for file in ctx.files.srcs + ctx.files._install_inputs + go_sources:
        if not file.is_source:
            fail("%s: %s is built by another target, and the action copies source files by their paths from the root" % (ctx.label, file.short_path))
        sources[file.path] = file
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(sources.keys())]))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [
            ctx.file._bun.path,
            ctx.file._publisher.path,
            ctx.file._install_archive.path,
            sdk.go.path,
            ctx.file._proxy.path,
            output.path,
            listing.path,
            ctx.file._go_cache.path,
        ] + entries,
        inputs = depset(
            [listing, ctx.file._bun, ctx.file._go_cache, ctx.file._publisher, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list] + sources.values() + entry_files,
            transitive = [
                ctx.attr._install_archive[DefaultInfo].default_runfiles.files,
                ctx.attr._install_archive[DefaultInfo].files,
                sdk.tools,
                sdk.srcs,
                sdk.libs,
                sdk.headers,
            ],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        mnemonic = mnemonic,
        progress_message = progress_message,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

def _served_parsers_impl(ctx):
    served = []
    served_files = []
    for target, commit in ctx.attr.served.items():
        files = target[DefaultInfo].files.to_list()
        modules = [file for file in files if file.path.endswith("/packages/envoy/go.mod")]
        if len(modules) != 1:
            fail("%s: %s holds %d packages/envoy/go.mod files, not one" % (ctx.label, target.label, len(modules)))
        root = modules[0].path[:-len("/packages/envoy/go.mod")]
        pinned = [file for file in ctx.files.pinned if file.path.startswith("bazel/tools/served-modules/%s/" % commit)]
        if sorted([file.basename for file in pinned]) != ["go.mod", "go.sum"]:
            fail("%s: no bazel/tools/served-modules/%s/go.mod and go.sum among pinned" % (ctx.label, commit))
        served.append("%s=%s=%s" % (commit, root, pinned[0].dirname))
        served_files += files + pinned
    return _parsers_action(ctx, served, served_files, "ServedParsers", "Building the served parsers of %{label}")

def _repository_parsers_impl(ctx):
    go_sources = []
    for dep in ctx.attr.deps:
        for package in dep[GoArchive].transitive.to_list():
            if not package.label.workspace_name:
                go_sources.extend([file for file in package.srcs + package._embedsrcs if file.is_source])

    docs_sources = [
        file
        for file in go_sources
        if file.dirname == "packages/envoy/internal/dispatch/docs" and file.extension == "go" and not file.basename.endswith("_test.go")
    ]
    return _parsers_action(
        ctx,
        ["repository"],
        [],
        "RepositoryParsers",
        "Building this checkout's parsers of %{label}",
        go_sources = go_sources,
    ) + [OutputGroupInfo(docs_sources = depset(docs_sources))]

_COMMON_ATTRS = {
    "_build": attr.label(
        default = "//packages/pi-legion:scripts/skill-scenarios/served-parsers.sh",
        executable = True,
        cfg = "exec",
        allow_single_file = True,
    ),
    "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    "_go_cache": attr.label(default = "//packages/pi-legion:parser_go_cache", allow_single_file = True),
    "_install_archive": attr.label(default = "@bun_checkout//:install", allow_single_file = True),
    "_install_inputs": attr.label(default = "//:bun_install_inputs"),
    "_publisher": attr.label(default = "//bazel/tools:bun-checkout.sh", allow_single_file = True),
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
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file served-parsers.ts reads, each a source file, copied under its path from the root.",
        ),
        "_proxy": attr.label(default = "@go_module_proxy_served//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The served commits' parsers, ask oracles and glue-read sources, built once and offline (served-parsers.ts).",
)

repository_parsers = rule(
    implementation = _repository_parsers_impl,
    attrs = _COMMON_ATTRS | {
        "deps": attr.label_list(
            mandatory = True,
            providers = [GoArchive],
            doc = "Go targets whose compile dependencies supply the parsers' source and embed files.",
        ),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "The parser build scripts and workspace files copied under their paths from the root.",
        ),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "This checkout's parser and the ask oracle in its nodes form, built once and offline (served-parsers.ts).",
)
