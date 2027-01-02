"""The earlier release's own refusals, run in process from its pinned source.

These are refusals the earlier daemon gives and this checkout's daemon does not: plan registrations
it refused, and a sign-off it refused while Dispatch was unreachable. One build compiles the
earlier release's daemon API test package offline, from the release's source archive and module
proxy (bazel/dispatch_release_sources.bzl), with the Go of this checkout's go.work. It keeps the
test binary, the package's plan_test.go and acceptance_status_test.go, and the commit the archive
holds. two-releases-earlier-refusals.sh then runs that binary's refusal tests against the postgres
service, so the test starts no daemon and reaches no network.
"""

load("//bazel:dispatch_release_recipe.bzl", "dispatch_release_recipe")
load("//bazel/sh:defs.bzl", "harness_test")
load("//packages/envoy/scripts:release_builds.bzl", "DispatchReleaseSourceInfo", "UNPACK_RELEASE")

_BUILD = """
set -euo pipefail
archive=$PWD/$1
out=$PWD/$2
bun=$(readlink -f "$3")
git=$PWD/$4
go=$PWD/$5
commit=$6 ref=$7
work=$out.work
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
mkdir -p "$out" "$work/src" "$work/tmp" "$work/home"
""" + UNPACK_RELEASE + """
archived=$("$git" get-tar-commit-id <"$release/source.tar")
[[ $archived == "$commit" ]] || { echo "$ref: source.tar is the archive of $archived, not $commit" >&2; exit 1; }
tar -xf "$release/source.tar" -C "$work/src" go.work go.work.sum packages/daemon packages/envoy tools
export HOME="$work/home" TMPDIR="$work/tmp"
export GOPROXY="file://$release/goproxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local CGO_ENABLED=0
export GOPATH="$work/go" GOCACHE="$work/cache" GOFLAGS='-trimpath -modcacherw'
"$go" -C "$work/src/packages/daemon" test -c -o "$out/api.test" ./internal/api
cp -- "$work/src/packages/daemon/internal/api/plan_test.go" "$work/src/packages/daemon/internal/api/acceptance_status_test.go" "$out/"
printf '%s %s\\n' "$archived" "$ref" >"$out/release"
"""

def _earlier_api_build_impl(ctx):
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
            ctx.attr.commit,
            ctx.attr.ref,
        ],
        inputs = depset(
            [ctx.file._bun, ctx.file._git, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [release.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers, ctx.attr._git[DefaultInfo].default_runfiles.files],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        resource_set = _earlier_api_build_resources,
        mnemonic = "TwoReleasesEarlierApiBuild",
        progress_message = "Compiling the daemon API tests of %s (%s) for %%{label}" % (ctx.attr.ref, ctx.attr.commit),
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

def _earlier_api_build_resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 6000}

_earlier_api_build = rule(
    implementation = _earlier_api_build_impl,
    attrs = {
        "commit": attr.string(mandatory = True),
        "recipe": attr.label(),
        "ref": attr.string(mandatory = True),
        "release": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo]),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The earlier release's internal/api test binary, its plan_test.go and acceptance_status_test.go, and its commit and tag in release.",
)

def two_releases_earlier_refusals(name, repository, commit, ref):
    """Declares <name>_api, the earlier API test build, and <name>_test, which runs its refusals.

    Args:
      name: the prefix of the two targets.
      repository: the dispatch_release_sources repository of the earlier release.
      commit: the full sha the release source must hold.
      ref: the release's tag, printed with the refusals.
    """
    _earlier_api_build(
        name = name + "_api",
        commit = commit,
        recipe = dispatch_release_recipe(repository),
        ref = ref,
        release = "@%s//:release" % repository,
        testonly = True,
    )
    harness_test(
        name = name + "_test",
        size = "small",
        deadline = 60,
        src = "e2e/two-releases-earlier-refusals.sh",
        data = [":%s_api" % name],
        env = {
            "LEGION_HARNESS_READONLY_RUNFILES": "yes",
            "TWO_RELEASES_EARLIER_API": "$(rlocationpath :%s_api)" % name,
        },
        services = ["postgres"],
    )
