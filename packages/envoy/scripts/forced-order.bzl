"""Build the hooked race-test executables from declared Go sources."""

load("//bazel/go:module_seed.bzl", "GO_ENVIRONMENT", "ZIG_ENVIRONMENT")

_BUILD = """
set -euo pipefail
go=$(readlink -f "$1")
jq=$(readlink -f "$2")
cc=$PWD/$3
zig=$PWD/$4
files=$5
out=$PWD/$6
proxy=$PWD/$7
module=$8
server=$9
patch=$(readlink -f "${10}")
seedcache=$PWD/${11}
seed=$PWD/${12}
zig_cache=$PWD/${13}
shift 13

work=$(mktemp -d "$PWD/forced-order.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp" "$work/bin" "$work/src"
tar -c -h -T "$files" -f - | tar -x -C "$work/src" -f -
export PATH="${go%/*}:${jq%/*}:${patch%/*}:$PATH"
""" + GO_ENVIRONMENT + ZIG_ENVIRONMENT + """
# The linker's debug information holds the paths of Zig's headers and cache.
export GOFLAGS="-modcacherw -ldflags=-w"
cd "$work/src"
"$seedcache" exec "$seed" bash packages/envoy/scripts/forced-order.sh -C "$module" ${server:+-server "$server"} -compile "$out" "$@"
"""

# One CPU, though go uses every CPU it sees: a step that reserves more starts only while fewer CPUs
# are in use, so small steps overtake it.
def _memory_2000(_os, _inputs):
    return {"cpu": 1, "memory": 2000}

def _memory_3000(_os, _inputs):
    return {"cpu": 1, "memory": 3000}

def _memory_3500(_os, _inputs):
    return {"cpu": 1, "memory": 3500}

_MEMORY = {
    2000: _memory_2000,
    3000: _memory_3000,
    3500: _memory_3500,
}

def _binaries(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    for file in ctx.files.srcs:
        if not file.is_source:
            fail("%s: %s is built by another target, and the action copies source files by their paths from the root" % (ctx.label, file.short_path))
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([file.path + "\n" for file in ctx.files.srcs]))
    out = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [
            sdk.go.path,
            ctx.file._jq.path,
            ctx.file._cc.path,
            ctx.file._zig.path,
            listing.path,
            out.path,
            ctx.file._proxy.path,
            ctx.attr.module,
            ctx.attr.server,
            ctx.file._patch.path,
            ctx.executable._seedcache.path,
            ctx.file.seed.path,
            ctx.file._zig_cache.path,
        ] + ctx.attr.packages,
        inputs = depset(
            [sdk.go, sdk.root_file, sdk.package_list, listing, ctx.file.seed, ctx.file._proxy, ctx.file._jq, ctx.file._cc, ctx.file._zig, ctx.file._zig_cache] + ctx.files.srcs + ctx.files._patch_runtime + ctx.files._zig_lib,
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [ctx.executable._seedcache],
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _MEMORY[ctx.attr.memory],
        mnemonic = "ForcedOrderBinaries",
        progress_message = "Building hooked broker race tests for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

forced_order_binaries = rule(
    implementation = _binaries,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "Every file the build reads, copied under its path from the root."),
        "seed": attr.label(allow_single_file = True, mandatory = True, doc = "The go_module_seed of these race builds."),
        "module": attr.string(mandatory = True),
        "memory": attr.int(
            mandatory = True,
            values = _MEMORY.keys(),
            doc = "The MB the build holds at its peak, measured on 4 CPUs (go compiles as many packages at once as it sees CPUs), reserved from Bazel's local resources.",
        ),
        "packages": attr.string_list(mandatory = True),
        "server": attr.string(doc = "The nats-server version to hook, in place of the one the module links."),
        "_cc": attr.label(default = "//bazel/tools:zig-cc.sh", allow_single_file = True, cfg = "exec"),
        "_jq": attr.label(default = "//bazel/tools:jq", allow_single_file = True, cfg = "exec"),
        "_patch": attr.label(default = "@patch//:patch", allow_single_file = True, cfg = "exec"),
        "_patch_runtime": attr.label(default = "@patch//:files", cfg = "exec"),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
        "_seedcache": attr.label(default = "//bazel/go/internal/seedcache", executable = True, cfg = "exec"),
        "_zig": attr.label(default = "//bazel/tools:zig", allow_single_file = True, cfg = "exec"),
        "_zig_cache": attr.label(default = "//bazel/tools:go_cgo_stdlib_zig_cache", allow_single_file = True),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib", cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
