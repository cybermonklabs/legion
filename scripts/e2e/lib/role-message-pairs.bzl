"""The earlier release's listener and a client bundle from each release, for the role-message pair tests.

One build unpacks the earlier release's source archive, module proxy and Bun install
(bazel/dispatch_release_sources.bzl), checks the commit the archive holds, and compiles the
release's listener offline with that commit stamped into its build record. It then bundles
scripts/e2e/role-message-pairs.ts against the release's own Envoy client sources, so the test
runs the earlier client with one file and no install. The current bundle is the same driver built
from this checkout's sources with the workspace's install.
"""

load("//bazel:dispatch_release_recipe.bzl", "dispatch_release_recipe")
load("//bazel/bun:defs.bzl", "bun_output")
load("//packages/envoy/scripts:release_builds.bzl", "DispatchReleaseSourceInfo", "UNPACK_RELEASE")

_DRIVER = "scripts/e2e/role-message-pairs.ts"

_LINK_WORKSPACE = """
const fs = require("node:fs");
const path = require("node:path");
for (const group of ["packages", "plugins"]) {
  if (!fs.existsSync(group)) continue;
  for (const entry of fs.readdirSync(group)) {
    const manifest = path.join(group, entry, "package.json");
    if (!fs.existsSync(manifest)) continue;
    const name = JSON.parse(fs.readFileSync(manifest, "utf8")).name;
    if (!name) continue;
    const link = path.join("node_modules", name);
    if (fs.existsSync(link)) continue;
    fs.mkdirSync(path.dirname(link), { recursive: true });
    fs.symlinkSync(path.resolve(group, entry), link);
  }
}
"""

_BUILD = """
set -euo pipefail
archive=$PWD/$1
out=$PWD/$2
bun=$(readlink -f "$3")
git=$PWD/$4
go=$PWD/$5
driver=$PWD/$6
commit=$7 ref=$8
work=$out.work
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
mkdir -p "$out" "$work/src" "$work/tmp" "$work/home"
""" + UNPACK_RELEASE + """
archived=$("$git" get-tar-commit-id <"$release/source.tar")
[[ $archived == "$commit" ]] || { echo "$ref: source.tar is the archive of $archived, not $commit" >&2; exit 1; }
tar -xf "$release/source.tar" -C "$work/src"
tar -xf "$release/node_modules.tar" -C "$work/src"
export HOME="$work/home" TMPDIR="$work/tmp"
export GOPROXY="file://$release/goproxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local CGO_ENABLED=0
export GOPATH="$work/go" GOCACHE="$work/cache" GOFLAGS='-modcacherw'
"$go" -C "$work/src/packages/envoy" build \\
  -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=$commit" -o "$out/listener" ./cmd/listener
cd "$work/src"
"$bun" -e '""" + _LINK_WORKSPACE + """'
mkdir -p scripts/e2e
cp -- "$driver" scripts/e2e/role-message-pairs.ts
"$bun" build --target=bun scripts/e2e/role-message-pairs.ts --outfile "$out/client.js"
version=$(PACKAGE="$work/src/packages/pi-envoy/package.json" "$bun" -e 'console.log(require(process.env.PACKAGE).version)')
printf '%s %s %s\\n' "$archived" "$ref" "$version" >"$out/release"
"""

def _earlier_pair_build_impl(ctx):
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
            ctx.file.driver.path,
            ctx.attr.commit,
            ctx.attr.ref,
        ],
        inputs = depset(
            [ctx.file._bun, ctx.file._git, ctx.file.driver, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [release.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers, ctx.attr._git[DefaultInfo].default_runfiles.files],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        resource_set = _earlier_pair_build_resources,
        mnemonic = "TwoReleasesEarlierListenerBuild",
        progress_message = "Building the listener and client bundle of %s (%s) for %%{label}" % (ctx.attr.ref, ctx.attr.commit),
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

def _earlier_pair_build_resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 6000}

_earlier_pair_build = rule(
    implementation = _earlier_pair_build_impl,
    attrs = {
        "commit": attr.string(mandatory = True),
        "driver": attr.label(mandatory = True, allow_single_file = [".ts"]),
        "recipe": attr.label(),
        "ref": attr.string(mandatory = True),
        "release": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo]),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The earlier release's listener, the driver bundled against its client, and its commit, tag and plugin version in release.",
)

def role_message_pairs_builds(name, repository, commit, ref, visibility):
    """Declares <name>_earlier, the earlier listener and client bundle, and <name>_current, the current bundle.

    Args:
      name: the prefix of the two targets.
      repository: the dispatch_release_sources repository of the earlier release.
      commit: the full sha the release source must hold.
      ref: the release's tag.
      visibility: who may depend on the two targets.
    """
    _earlier_pair_build(
        name = name + "_earlier",
        commit = commit,
        driver = _DRIVER.removeprefix("scripts/"),
        recipe = dispatch_release_recipe(repository),
        ref = ref,
        release = "@%s//:release" % repository,
        testonly = True,
        visibility = visibility,
    )
    bun_output(
        name = name + "_current",
        testonly = True,
        srcs = [
            _DRIVER.removeprefix("scripts/"),
            "//packages/cipher-client:tree",
            "//packages/contracts:files_all",
            "//packages/envoy-client:tree",
            "//packages/pi-envoy:tree",
            "//packages/pi-shared:tree",
        ],
        command = [
            "bash",
            "-ec",
            'bun build --target=bun ' + _DRIVER + ' --outfile "$1/client.js" && ' +
            'bun -e "console.log(require(\\"./packages/pi-envoy/package.json\\").version)" >"$1/release"',
            "role-message-pairs",
        ],
        visibility = visibility,
    )
