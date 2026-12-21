"""Build the linked forced-order race binaries without touching the test runner's Go caches."""

load("@bazel_tools//tools/cpp:toolchain_utils.bzl", "find_cpp_toolchain", "use_cpp_toolchain")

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
  hooked=$PWD/$1 sources=$PWD/$2
  shift 2
  # Go's embed loader refuses symlinks, including inputs staged by the Bazel sandbox.
  cp -RL -- "$sources" "$work/src"
  cd "$work/src"
  GOWORK="$PWD/go.work" bash "$script" -C packages/envoy -hooked "$hooked" -compile "$out" "$@"
fi
"""

def _compile_resources(_os, _inputs):
    return {"cpu": 2, "memory": 4000}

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
        inputs = depset([hooked, ctx.file.sources], transitive = [common, cc.all_files]),
        arguments = args + [cc.compiler_executable, binaries.path, hooked.path, ctx.file.sources.path] + ctx.attr.packages,
        env = {
            "CGO_ENABLED": "1",
            "GOARCH": go.default_goarch,
            "GOMAXPROCS": "2",
            "GOOS": go.default_goos,
        },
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
        "_workspace": attr.label(default = Label("//:go_work")),
        "_jq": attr.label(default = Label("//bazel/tools:jq"), cfg = "exec", allow_single_file = True),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True),
        "_script": attr.label(default = Label("//packages/envoy/scripts:forced-order.sh"), allow_single_file = True),
    },
    fragments = ["cpp"],
    toolchains = ["@rules_go//go:toolchain"] + use_cpp_toolchain(),
)
