"""The earlier release's own daemon API server, compiled from its pinned source for part roles.

One build compiles the earlier release's internal/api test package offline, from the release's source
archive and module proxy (bazel/dispatch_release_sources.bzl), with the Go of this checkout's
go.work, as two-releases-earlier.bzl does. It adds one file of this checkout to the package:
two-releases-earlier-server.go.txt, whose TestTwoReleasesEarlierServer serves the earlier release's
API handler on a loopback port, with a Dispatch stand-in that holds the plan fixtures it is given,
until its standard input closes. Part roles of TestTwoReleasesLive runs the earlier client's
register_plan against it, so the earlier release's own server judges the plans, and no earlier
daemon starts.
"""

load("//bazel:dispatch_release_recipe.bzl", "dispatch_release_recipe")
load("//packages/envoy/scripts:release_builds.bzl", "DispatchReleaseSourceInfo", "UNPACK_RELEASE")

_BUILD = """
set -euo pipefail
archive=$PWD/$1
out=$PWD/$2
bun=$(readlink -f "$3")
git=$PWD/$4
go=$PWD/$5
harness=$PWD/$6
commit=$7 ref=$8
work=$out.work
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
mkdir -p "$out" "$work/src" "$work/tmp" "$work/home"
""" + UNPACK_RELEASE + """
archived=$("$git" get-tar-commit-id <"$release/source.tar")
[[ $archived == "$commit" ]] || { echo "$ref: source.tar is the archive of $archived, not $commit" >&2; exit 1; }
tar -xf "$release/source.tar" -C "$work/src" go.work go.work.sum packages/daemon packages/envoy tools
cp -- "$harness" "$work/src/packages/daemon/internal/api/two_releases_earlier_server_test.go"
export HOME="$work/home" TMPDIR="$work/tmp"
export GOPROXY="file://$release/goproxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local CGO_ENABLED=0
export GOPATH="$work/go" GOCACHE="$work/cache" GOFLAGS='-trimpath -modcacherw'
"$go" -C "$work/src/packages/daemon" test -c -o "$out/api.test" ./internal/api
printf '%s %s\\n' "$archived" "$ref" >"$out/release"
"""

def _earlier_server_build_impl(ctx):
    release = ctx.attr.release[DispatchReleaseSourceInfo]
    if release.commit != ctx.attr.commit:
        fail("%s: %s is the release source of %s, not %s" % (ctx.label, ctx.attr.release.label, release.commit, ctx.attr.commit))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [
            release.archive.path,
            output.path,
            ctx.file._bun.path,
            ctx.file._git.path,
            sdk.go.path,
            ctx.file.harness.path,
            ctx.attr.commit,
            ctx.attr.ref,
        ],
        inputs = depset(
            [ctx.file._bun, ctx.file._git, ctx.file.harness, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [release.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers, ctx.attr._git[DefaultInfo].default_runfiles.files],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        resource_set = _earlier_server_build_resources,
        mnemonic = "TwoReleasesEarlierServerBuild",
        progress_message = "Compiling the daemon API server of %s (%s) for %%{label}" % (ctx.attr.ref, ctx.attr.commit),
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

def _earlier_server_build_resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 6000}

_earlier_server_build = rule(
    implementation = _earlier_server_build_impl,
    attrs = {
        "commit": attr.string(mandatory = True),
        "harness": attr.label(mandatory = True, allow_single_file = [".go.txt"]),
        "recipe": attr.label(),
        "ref": attr.string(mandatory = True),
        "release": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo]),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The earlier release's internal/api test binary with the server harness, and its commit and tag in release.",
)

def two_releases_earlier_server(name, repository, commit, ref):
    """Declares name, the earlier release's API test binary that serves its API handler.

    Args:
      name: the target's name.
      repository: the dispatch_release_sources repository of the earlier release.
      commit: the full sha the release source must hold.
      ref: the release's tag.
    """
    _earlier_server_build(
        name = name,
        commit = commit,
        harness = "//scripts/e2e/lib:two-releases-earlier-server.go.txt",
        recipe = dispatch_release_recipe(repository),
        ref = ref,
        release = "@%s//:release" % repository,
        testonly = True,
    )
