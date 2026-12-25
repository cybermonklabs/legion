"""Offline builds of the pinned Dispatch releases, from release source repositories whose Go proxy tree can live in another repository."""

DispatchReleaseSourceInfo = provider(
    doc = "The pinned release inputs for an offline build.",
    fields = {"archive": "The commit's source.tar.", "commit": "The full sha.", "files": "The archive, frozen install and Go proxy files.", "install": "The commit's node_modules.tar.", "proxy": "The GOPROXY=file:// directory of the Go proxy files, relative to the execution root."},
)

def _proxy_directory(ctx):
    first = ctx.files.proxy[0]
    directory = "/".join([part for part in [first.root.path, first.owner.workspace_root, "goproxy"] if part])
    for file in ctx.files.proxy:
        if not file.path.startswith(directory + "/"):
            fail("%s: the Go proxy file %s is not under %s" % (ctx.label, file.path, directory))
    return directory

def _dispatch_release_inputs_impl(ctx):
    files = depset([ctx.file.archive, ctx.file.install] + ctx.files.proxy)
    return [
        DefaultInfo(files = files),
        DispatchReleaseSourceInfo(archive = ctx.file.archive, commit = ctx.attr.commit, files = files, install = ctx.file.install, proxy = _proxy_directory(ctx)),
    ]

dispatch_release_inputs = rule(
    implementation = _dispatch_release_inputs_impl,
    attrs = {
        "archive": attr.label(allow_single_file = True, mandatory = True),
        "commit": attr.string(mandatory = True),
        "install": attr.label(allow_single_file = True, mandatory = True),
        "proxy": attr.label_list(allow_files = True, mandatory = True, doc = "The files of a GOPROXY=file:// tree, all under one goproxy directory at their repository's root."),
    },
    doc = "The files fetched by a Dispatch release source repository.",
)

_RELEASE_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
go=$(readlink -f "$2")
build=$PWD/$3
archive=$PWD/$4
commit=$5
output=$PWD/$6
install=$PWD/$7
proxy=$PWD/$8
# A fixed path, the output's with .work added, never mktemp's: Bun writes each bundled module's path,
# relative to the directory it runs in (this action's), into dispatch.js as a comment, and with a
# random name two builds of one commit differed in those comments alone, so a rebuild changed the
# key of every test that holds the build. The output's path is the target's own, so no two release
# builds share it.
work=$output.work
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
mkdir -p "$work"
# Go's module cache and a package can hold directories without their write bit, which rm needs.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp"
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
ln -s "$go" "$work/bin/go"
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" GOPATH="$work/gopath" GOCACHE="$work/gocache" \\
  GOMODCACHE="$work/modcache" GOFLAGS="-trimpath -modcacherw" CGO_ENABLED=0 GOTOOLCHAIN=local \\
  GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off \\
  DO_NOT_TRACK=1 NO_COLOR=1 \\
  "$build" --commit "$commit" --archive "$archive" --node-modules "$install" --out "$work/out" >&2
mkdir -p "$output"
cp -R "$work/out/." "$output/"
"""

def _release_build_resources(_os, _inputs_size):
    """What one release build claims of the local resources: three CPUs, so a 7-CPU pod runs two at once.

    Each build compiles a whole Dispatch with Go and Bun. Unbounded, four or five ran at once once
    the release sources fetched together, which held a remote-test pod's container at its 12 GiB
    memory limit (run 20261225T080318Z-ba7ec3ab0deb-b978) and ran two others out of memory.
    """
    return {"cpu": 3, "memory": 3072}

def _dispatch_release_build_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    if ctx.attr.commit and source.commit != ctx.attr.commit:
        fail("%s: source pins %s, want %s" % (ctx.label, source.commit, ctx.attr.commit))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _RELEASE_COMMAND,
        arguments = [ctx.file._bun.path, sdk.go.path, ctx.file._build_script.path, source.archive.path, source.commit, output.path, source.install.path, source.proxy],
        inputs = depset(
            [ctx.file._bun, ctx.file._build_script, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [source.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchReleaseBuild",
        resource_set = _release_build_resources,
        progress_message = "Building Dispatch at %s for %%{label}" % source.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_release_build = rule(
    implementation = _dispatch_release_build_impl,
    attrs = {
        "commit": attr.string(doc = "Expected commit for the rolling pins, also visible on this target in the unconfigured graph."),
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The pinned release repository's :release target."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "build-dispatch-build.sh's directory for one commit, built offline: its server, web app, command bundle, test data and COMMIT.",
)

_READERS_COMMAND = """
set -euo pipefail
archive=$PWD/$1
out=$PWD/$2
go=$(readlink -f "$3")
overlay=$PWD/$4
install=$PWD/$5
proxy=$PWD/$6
work=$out.work
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
mkdir -p "$out" "$work/src" "$work/tmp" "$work/home"
cd "$work/src"
tar -xf "$archive"
export GOPROXY="file://$proxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local CGO_ENABLED=0
export GOPATH="$work/go" GOCACHE="$work/cache" TMPDIR="$work/tmp" HOME="$work/home" GOFLAGS='-trimpath -modcacherw'
"$go" -C packages/envoy build -tags testhooks -o "$out/previous-dispatch" ./cmd/dispatch
cp "$overlay" packages/daemon/internal/dispatch/composed_previous_reader_test.go
"$go" -C packages/daemon test -c -tags e2e -o "$out/previous-plan-reader.test" ./internal/dispatch
# Only the previous CLI's code and frozen install are needed at test time.
tar -xf "$install"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$out/cli.tar" \
    package.json node_modules packages/contracts packages/cipher-client packages/envoy-client
"""

def _readers_impl(ctx):
    release = ctx.attr.release[DispatchReleaseSourceInfo]
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _READERS_COMMAND,
        arguments = [release.archive.path, output.path, sdk.go.path, ctx.file.overlay.path, release.install.path, release.proxy],
        inputs = depset(
            [ctx.file.overlay, sdk.go, sdk.root_file, sdk.package_list],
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
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def composed_readers():
    """Declare the pinned archive and the three programs for composed-workflows.sh."""
    _readers(
        name = "composed_previous",
        release = "@dispatch_composed_source//:release",
        overlay = "//packages/daemon/internal/dispatch:composed_previous_reader_test.go.in",
    )
