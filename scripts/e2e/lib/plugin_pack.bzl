"""pi-envoy.tgz, pi-dispatch.tgz and pi-legion.tgz, packed as the release packs them, in one Bazel action."""

load("//bazel/bun:defs.bzl", "bun_output")

PLUGIN_SOURCES = [
    "//:bun.lock",
    "//:package.json",
    "//packages/cipher-client:tree",
    "//packages/contracts:all_files",
    "//packages/envoy-client:tree",
    "//packages/pi-envoy:tree",
    "//packages/pi-legion:tree",
    "//plugins/pi-dispatch:tree",
    "//packages/pi-shared:tree",
    "//patches:tree",
    "//scripts:bundled-dependencies.ts",
    "//scripts:daemon-contract.sh",
    "//scripts/e2e/lib:pack-plugin.sh",
    "//scripts:pi-plugin-prepack.sh",
    "//scripts:plugin-skills.ts",
    "//scripts:third-party-notices.ts",
    "//skills:tree",
]

def plugin_pack(name):
    """Declares the directory holding the release-shaped plugin tarballs."""
    bun_output(
        name = name,
        srcs = PLUGIN_SOURCES,
        command = [
            "bash",
            "-ec",
            """
for package in pi-envoy pi-dispatch pi-legion; do
    tarball=$(bash scripts/e2e/lib/pack-plugin.sh "$package" "$1/$package")
    mv "$tarball" "$1/$package.tgz"
    rmdir "$1/$package"
done
""",
            name,
        ],
        tools = ["//bazel/tools:jq"],
    )
