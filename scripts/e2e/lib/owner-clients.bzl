"""The plugin's daemon client of this checkout and of the pinned earlier release, each bundled from its own tree."""

load("//bazel/bun:defs.bzl", "bun_output")
load("//packages/envoy/scripts:defs.bzl", "DispatchReleaseSourceInfo")

_BUNDLE = "//scripts/e2e/lib:bundle-owner-client.sh"

_EARLIER = """
set -euo pipefail
archive=$PWD/$1 install=$PWD/$2 bun=$(readlink -f "$3") bundle=$PWD/$4 out=$PWD/$5
shift 5
work=$out.work
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
mkdir -p "$work/src/scripts/e2e" "$work/bin" "$work/home" "$work/tmp"
tar -xf "$archive" -C "$work/src" package.json packages scripts/daemon-contract.sh
tar -xf "$install" -C "$work/src"
cp -L -- "$@" "$work/src/scripts/e2e/"
ln -s "$bun" "$work/bin/bun"
export PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" DO_NOT_TRACK=1 NO_COLOR=1
cd "$work/src"
bash "$bundle" owner-steps-client-earlier "$out"
"""

def _earlier_client_impl(ctx):
    release = ctx.attr.release[DispatchReleaseSourceInfo]
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _EARLIER,
        arguments = [
            release.archive.path,
            release.install.path,
            ctx.file._bun.path,
            ctx.file._bundle.path,
            output.path,
        ] + [file.path for file in ctx.files.srcs],
        inputs = [release.archive, release.install, ctx.file._bun, ctx.file._bundle] + ctx.files.srcs,
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "EarlierOwnerClient",
        progress_message = "Bundling the owner's client at " + release.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

_earlier_client = rule(
    implementation = _earlier_client_impl,
    attrs = {
        "release": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo]),
        "srcs": attr.label_list(allow_files = [".ts"], mandatory = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_bundle": attr.label(default = _BUNDLE, allow_single_file = True),
    },
    doc = "The entry owner-steps-client-earlier.ts, bundled inside the release's own source and frozen install.",
)

def owner_clients():
    """Declare owner_steps_client and owner_steps_client_earlier, for owner-steps-client.sh."""
    bun_output(
        name = "owner_steps_client",
        srcs = [
            "daemon-contract.sh",
            "e2e/owner-steps-client.ts",
            "e2e/owner-steps-client-calls.ts",
            _BUNDLE,
            "//packages/claude-envoy:owner_client",
            "//packages/contracts:daemon_api_fixtures",
            "//packages/pi-legion:owner_client",
            "//packages/pi-shared:srcs",
        ],
        command = ["bash", "scripts/e2e/lib/bundle-owner-client.sh", "owner-steps-client"],
    )
    _earlier_client(
        name = "owner_steps_client_earlier",
        srcs = [
            "e2e/owner-steps-client-calls.ts",
            "e2e/owner-steps-client-earlier.ts",
        ],
        release = "@dispatch_owner_source//:release",
    )
