"""Build the counter-instrumented probe as a cacheable Bazel action."""

_BUILD = """set -eu
go=$PWD/$1 goroot=$PWD/$2 proxy=$PWD/$3 out=$PWD/$4
shift 4
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/src" "$tmp/home"
# The Go compiler requires regular files for go:embed; the sandbox gives us symlinks.
cp -L --parents -- "$@" "$tmp/src/"
cd "$tmp/src/packages/envoy"
export HOME="$tmp/home" GOROOT="$goroot" GOCACHE="$tmp/cache" GOPATH="$tmp/path" GOMODCACHE="$tmp/modcache" \\
  GOENV=off GOFLAGS=-modcacherw GOWORK='' GOTOOLCHAIN=local GOPROXY=\"file://$proxy\" GOSUMDB=off
"$go" test -c -trimpath -tags=block_path_counted -covermode=atomic \\
  -coverpkg=./internal/dispatch/docs,./internal/dispatch/pmdoc -o "$out" ./internal/dispatch/docs
"""

def _block_path_coverage_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    binary = ctx.actions.declare_file(ctx.label.name)
    args = ctx.actions.args()
    args.add(sdk.go)
    args.add(sdk.root_file.dirname)
    args.add(ctx.file._proxy.path)
    args.add(binary)
    args.add_all(ctx.files.srcs, uniquify = True)
    ctx.actions.run_shell(
        arguments = [args],
        command = _BUILD,
        env = {"CGO_ENABLED": "0", "GOOS": toolchain.default_goos, "GOARCH": toolchain.default_goarch, "PATH": "/usr/bin:/bin"},
        inputs = depset(ctx.files.srcs + [ctx.file._proxy, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        outputs = [binary],
        tools = [sdk.go],
        mnemonic = "BlockPathCoverageBinary",
    )
    return [DefaultInfo(executable = binary, runfiles = ctx.runfiles(files = [binary]))]

block_path_coverage = rule(
    implementation = _block_path_coverage_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True),
    },
    executable = True,
    toolchains = ["@rules_go//go:toolchain"],
)
