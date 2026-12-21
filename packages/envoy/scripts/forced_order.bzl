"""Build the linked forced-order race binaries without touching the test runner's Go caches."""

load("@bazel_tools//tools/cpp:toolchain_utils.bzl", "find_cpp_toolchain", "use_cpp_toolchain")
load("//bazel/go:inner_archive.bzl", "go_archive", "inner_archive")

_BUILD = """\
set -eu
go=$PWD/$1 jq=$PWD/$2 proxy=$PWD/$3 script=$PWD/$4 cc=$5 out=$PWD/$6
shift 6
case $cc in /*|'') ;; *) cc=$PWD/$cc ;; esac
work=$(mktemp -d)
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
export PATH="${go%/*}:${jq%/*}:/usr/bin:/bin" GOROOT="${go%/bin/go}" \\
  HOME="$work" TMPDIR="$work" GOPATH="$work/gopath" GOMODCACHE="$work/modules" GOCACHE="$work/cache" \\
  GOENV=off GOTOOLCHAIN=local GOFLAGS=-modcacherw \\
  GOPROXY="file://$proxy" GOSUMDB=off CC="$cc"
if [ "$#" -eq 0 ]; then
  GOWORK="$PWD/go.work" bash "$script" -C packages/envoy -prepare "$out"
else
  hooked=$PWD/$1 sources=$PWD/$2 race_cache=$PWD/$3
  shift 3
  cp -RL -- "$race_cache" "$GOCACHE"
  chmod -R u+w "$GOCACHE"
  # Go's embed loader refuses symlinks, including inputs staged by the Bazel sandbox.
  cp -RL -- "$sources" "$work/src"
  cd "$work/src"
  GOWORK="$PWD/go.work" bash "$script" -C packages/envoy -hooked "$hooked" -compile "$out" "$@"
fi
"""

_RACE_MODULES = """\
set -eu
go=$PWD/$1 cc=$2 cache=$PWD/$3 metadata=$PWD/$4 proxy=$PWD/$5 imports=$PWD/$6
case $cc in /*) ;; *) cc=$PWD/$cc ;; esac
work=$(mktemp -d)
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
cp -RL -- "$metadata" "$work/modules"
cd "$work/modules"
export PATH=/usr/bin:/bin GOROOT="${go%/bin/go}" CC="$cc" GOCACHE="$cache" \\
  HOME="$work" TMPDIR="$work" GOPATH="$work/gopath" GOMODCACHE="$work/modcache" \\
  GOENV=off GOWORK="$PWD/go.work" GOTOOLCHAIN=local GOFLAGS=-modcacherw GOPROXY="file://$proxy" GOSUMDB=off
# The module index embeds extraction paths and cannot be reused from this seed.
export GODEBUG=goindex=0
mapfile -t packages < "$imports"
"$go" build -race -tags odatrace -trimpath std "${packages[@]}"
"""

_NORMALIZE_CACHE = """\
# Go's v1 cache index ends with a fixed-width write timestamp (cmd/go/internal/cache).
# It is not part of the lookup key. Remove timestamps from the declared seed's bytes.
stamp=$(printf '%20d' 0)
find "$cache" -type f -name '*-a' \\
  -exec sed -E -i "s/^(v1 [0-9a-f]{64} [0-9a-f]{64} .{20} ).{20}\\$/\\\\1$stamp/" {} +
rm -f "$cache/trim.txt"
"""

# Keep the Go scheduler and Bazel reservation within a hosted runner's four CPUs.
def _compile_env(go):
    return {
        "CGO_ENABLED": "1",
        "GOARCH": go.default_goarch,
        "GOMAXPROCS": "4",
        "GOOS": go.default_goos,
    }

def _seed_resources(_os, _inputs):
    # Four-CPU pod run: 1,439 MiB sampled peak total process RSS.
    return {"cpu": 4, "memory": 2048}

def _compile_resources(_os, _inputs):
    # Four-CPU pod run: 3,067 MiB sampled peak total process RSS.
    return {"cpu": 4, "memory": 4000}

def _forced_order_race_cache_impl(ctx):
    go = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = go.sdk
    cc = find_cpp_toolchain(ctx)
    cache = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _RACE_MODULES + _NORMALIZE_CACHE,
        arguments = [sdk.go.path, cc.compiler_executable, cache.path, ctx.file.metadata.path, ctx.file._proxy.path, ctx.file.imports.path],
        inputs = depset(
            [sdk.go, sdk.root_file, ctx.file.metadata, ctx.file._proxy, ctx.file.imports],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers, cc.all_files],
        ),
        outputs = [cache],
        env = _compile_env(go),
        mnemonic = "ForcedOrderRaceModuleCache",
        progress_message = "Building the forced-order race dependency cache",
        resource_set = _seed_resources,
    )
    return [DefaultInfo(files = depset([cache]))]

forced_order_race_cache = rule(
    implementation = _forced_order_race_cache_impl,
    attrs = {
        "imports": attr.label(allow_single_file = True, mandatory = True),
        "metadata": attr.label(allow_single_file = True, mandatory = True),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True),
    },
    fragments = ["cpp"],
    toolchains = ["@rules_go//go:toolchain"] + use_cpp_toolchain(),
)

def _forced_order_external_imports_impl(ctx):
    packages = {}
    for dep in ctx.attr.deps:
        for package in go_archive("forced_order_external_imports", dep).transitive.to_list():
            if package.label.workspace_name and package.importpath:
                packages[package.importpath] = True
    if not packages:
        fail("%s: no external Go imports found" % ctx.label)
    output = ctx.actions.declare_file(ctx.label.name + ".txt")

    # Keep the seed key stable when source edits leave the external package set unchanged.
    ctx.actions.write(output, "\n".join(sorted(packages.keys())) + "\n")
    return [DefaultInfo(files = depset([output]))]

forced_order_external_imports = rule(
    implementation = _forced_order_external_imports_impl,
    attrs = {"deps": attr.label_list(aspects = [inner_archive], mandatory = True)},
)

def _forced_order_binaries_impl(ctx):
    go = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = go.sdk
    cc = find_cpp_toolchain(ctx)
    hooked = ctx.actions.declare_directory(ctx.label.name + "_nats")
    binaries = ctx.actions.declare_directory(ctx.label.name)
    common = depset(
        [ctx.file._script, ctx.file._jq, ctx.file._proxy, sdk.go, sdk.root_file],
        transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
    )
    args = [sdk.go.path, ctx.file._jq.path, ctx.file._proxy.path, ctx.file._script.path]
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = args + ["", hooked.path],
        inputs = depset(ctx.files._workspace + ctx.files.hooks, transitive = [common]),
        outputs = [hooked],
        mnemonic = "PrepareHookedNats",
        progress_message = "Applying forced-order hooks to the pinned NATS server",
    )
    ctx.actions.run_shell(
        command = _BUILD,
        inputs = depset([hooked, ctx.file.sources, ctx.file.race_cache], transitive = [common, cc.all_files]),
        arguments = args + [cc.compiler_executable, binaries.path, hooked.path, ctx.file.sources.path, ctx.file.race_cache.path] + ctx.attr.packages,
        env = _compile_env(go),
        mnemonic = "ForcedOrderRaceBinaries",
        progress_message = "Building the hooked forced-order race test binaries",
        resource_set = _compile_resources,
    )
    return [DefaultInfo(files = depset([binaries]), runfiles = ctx.runfiles(files = [binaries]))]

forced_order_binaries = rule(
    implementation = _forced_order_binaries_impl,
    attrs = {
        "hooks": attr.label_list(allow_files = True, mandatory = True),
        "packages": attr.string_list(mandatory = True),
        "sources": attr.label(allow_single_file = True, mandatory = True),
        "race_cache": attr.label(allow_single_file = True, mandatory = True),
        "_workspace": attr.label(default = Label("//:go_work")),
        "_jq": attr.label(default = Label("//bazel/tools:jq"), cfg = "exec", allow_single_file = True),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True),
        "_script": attr.label(default = Label("//packages/envoy/scripts:forced-order.sh"), allow_single_file = True),
    },
    fragments = ["cpp"],
    toolchains = ["@rules_go//go:toolchain"] + use_cpp_toolchain(),
)
