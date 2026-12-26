"""Build the hooked race-test executables from declared Go sources."""

_BUILD = """
set -euo pipefail
go=$(readlink -f "$1")
jq=$(readlink -f "$2")
cc="$PWD/$3"
export LEGION_ZIG="$PWD/$4"
tree=$PWD/$5
out=$PWD/$6
proxy=$PWD/$7
module=$8
server=$9
patch=$(readlink -f "${10}")
shift 10

work=$(mktemp -d "$PWD/forced-order.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp"
# Go includes the literal CC command in its build ID. Resolve the declared
# wrapper through PATH so the sandbox directory does not enter that ID.
ln -s -- "$cc" "$work/bin/zig-cc"
ln -s -- "${LEGION_ZIG%/*}/lib" "$work/lib"
cat > "$work/bin/zig-link" <<'LINKER'
#!/bin/sh
set -eu
# Zig's startup objects record the linker's working directory.
cd /
exec zig-cc "$@"
LINKER
chmod 755 "$work/bin/zig-link"
export CC='zig-cc -fdebug-compilation-dir=/_/legion'
cp -RL -- "$tree" "$work/src"
export PATH="$work/bin:${go%/*}:${jq%/*}:${patch%/*}:$PATH" GOROOT="${go%/bin/go}"
# Go and Zig record some build paths even with -trimpath. Keep the files
# private to the action and pass the same names to every compiler process.
exec 9< "$work"
stage=/proc/self/fd/9
export HOME="$stage/home" TMPDIR="$stage/tmp" TEST_TMPDIR="$stage" ZIG_LIB_DIR="$stage/lib"
export GOMODCACHE="$stage/modcache" GOCACHE="$stage/cache" GOPATH="$stage/path"
export GOPROXY="file://$proxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local CGO_ENABLED=1
export GOFLAGS='-modcacherw -ldflags=-extld=zig-link'
cd "$stage/src"
export LEGION_FORCED_ORDER_COMPILE_DIR="$stage/compile"
bash packages/envoy/scripts/forced-order.sh -C "$module" ${server:+-server "$server"} -compile "$out" "$@"
"""

def _build_resources(_os, _inputs):
    return {"cpu": 2, "memory": 3300}

def _binaries(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [
            sdk.go.path,
            ctx.file._jq.path,
            ctx.file._cc.path,
            ctx.file._zig.path,
            ctx.file.tree.path,
            out.path,
            ctx.file._proxy.path,
            ctx.attr.module,
            ctx.attr.server,
            ctx.file._patch.path,
        ] + ctx.attr.packages,
        inputs = depset(
            [sdk.go, sdk.root_file, sdk.package_list, ctx.file.tree, ctx.file._proxy, ctx.file._jq, ctx.file._cc, ctx.file._zig] + ctx.files._patch_runtime + ctx.files._zig_lib,
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _build_resources,
        mnemonic = "ForcedOrderBinaries",
        progress_message = "Building hooked broker race tests for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

forced_order_binaries = rule(
    implementation = _binaries,
    attrs = {
        "tree": attr.label(allow_single_file = True, mandatory = True),
        "module": attr.string(mandatory = True),
        "packages": attr.string_list(mandatory = True),
        "server": attr.string(doc = "The nats-server version to hook, in place of the one the module links."),
        "_cc": attr.label(default = "//bazel/tools:zig-cc.sh", allow_single_file = True, cfg = "exec"),
        "_jq": attr.label(default = "//bazel/tools:jq", allow_single_file = True, cfg = "exec"),
        "_patch": attr.label(default = "@patch//:patch", allow_single_file = True, cfg = "exec"),
        "_patch_runtime": attr.label(default = "@patch//:files", cfg = "exec"),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
        "_zig": attr.label(default = "//bazel/tools:zig", allow_single_file = True, cfg = "exec"),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib", cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
