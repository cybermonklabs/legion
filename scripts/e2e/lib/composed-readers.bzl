"""Build the earlier Dispatch server, CLI and daemon reader from the same release."""

load("@dispatch_build_pins//:pins.bzl", "PINS")
load("//packages/envoy/scripts:defs.bzl", "DispatchReleaseSourceInfo", "dispatch_release_source")

_BUILD = """
set -euo pipefail
source=$PWD/$1
out=$PWD/$2
go=$(readlink -f "$3")
overlay=$PWD/$4
work=$out.work
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
mkdir -p "$out" "$work/src" "$work/tmp" "$work/home"
cd "$work/src"
tar -xf "$source/source.tar"
export GOPROXY="file://$source/goproxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local CGO_ENABLED=0
export GOPATH="$work/go" GOCACHE="$work/cache" TMPDIR="$work/tmp" HOME="$work/home" GOFLAGS='-trimpath -modcacherw'
"$go" -C packages/envoy build -tags testhooks -o "$out/previous-dispatch" ./cmd/dispatch
cp "$overlay" packages/daemon/internal/dispatch/composed_previous_reader_test.go
"$go" -C packages/daemon test -c -tags e2e -o "$out/previous-plan-reader.test" ./internal/dispatch
# Only the previous CLI's code and frozen install are needed at test time.
tar -xf "$source/node_modules.tar"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$out/cli.tar" \
    package.json node_modules packages/contracts packages/cipher-client packages/envoy-client
"""

def _readers_impl(ctx):
    release = ctx.attr.release[DispatchReleaseSourceInfo]
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [release.dir.path, output.path, sdk.go.path, ctx.file.overlay.path],
        inputs = depset(
            [release.dir, ctx.file.overlay, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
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
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def composed_readers():
    """Declare the pinned archive and the three programs for composed-workflows.sh."""
    dispatch_release_source(
        name = "composed_previous_source",
        commit = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65",
        floor = PINS["FLOOR_COMMIT"],
        remote = "https://github.com/cybermonklabs/legion.git",
    )
    _readers(
        name = "composed_previous",
        release = ":composed_previous_source",
        overlay = "//packages/daemon/internal/dispatch:composed_previous_reader_test.go.in",
    )
