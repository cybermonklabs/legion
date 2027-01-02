"""Build the earlier Dispatch server, CLI and daemon reader from the same release."""

load("//packages/envoy/scripts:release_builds.bzl", "DispatchReleaseSourceInfo", "UNPACK_RELEASE")

_BUILD = """
set -euo pipefail
archive=$PWD/$1
out=$PWD/$2
go=$(readlink -f "$3")
overlay=$PWD/$4
bun=$(readlink -f "$5")
work=$out.work
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
mkdir -p "$out" "$work/src" "$work/tmp" "$work/home"
""" + UNPACK_RELEASE + """
cd "$work/src"
tar -xf "$release/source.tar"
export GOPROXY="file://$release/goproxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local CGO_ENABLED=0
export GOPATH="$work/go" GOCACHE="$work/cache" TMPDIR="$work/tmp" HOME="$work/home" GOFLAGS='-trimpath -modcacherw'
pkg=./cmd/dispatchd
[ -d packages/envoy/cmd/dispatchd ] || pkg=./cmd/dispatch
"$go" -C packages/envoy build -tags testhooks -o "$out/previous-dispatch" "$pkg"
cp "$overlay" packages/daemon/internal/dispatch/composed_previous_reader_test.go
"$go" -C packages/daemon test -c -tags e2e -o "$out/previous-plan-reader.test" ./internal/dispatch
# Only the previous CLI's code and frozen install are needed at test time.
tar -xf "$release/node_modules.tar"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$out/cli.tar" \
    package.json node_modules packages/contracts packages/cipher-client packages/envoy-client
"""

def _readers_impl(ctx):
    release = ctx.attr.release[DispatchReleaseSourceInfo]
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [release.archive.path, output.path, sdk.go.path, ctx.file.overlay.path, ctx.file._bun.path],
        inputs = depset(
            [ctx.file._bun, ctx.file.overlay, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [release.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        progress_message = "Building the earlier composed workflow readers at " + release.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

_readers = rule(
    implementation = _readers_impl,
    attrs = {
        "release": attr.label(providers = [DispatchReleaseSourceInfo]),
        "overlay": attr.label(allow_single_file = True),
        "recipe": attr.label(),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def composed_readers(recipe):
    """Declare the pinned archive and the three programs for composed-workflows.sh."""
    _readers(
        name = "composed_previous",
        release = "@dispatch_composed_source//:release",
        overlay = "//packages/daemon/internal/dispatch:composed_previous_reader_test.go.in",
        recipe = recipe,
    )
