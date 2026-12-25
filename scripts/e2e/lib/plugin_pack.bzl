"""pi-envoy.tgz and pi-legion.tgz, packed as the release packs them, in one Bazel action."""

load("//bazel/bun:defs.bzl", "bun_output")

PLUGIN_SOURCES = [
    "//:bun.lock",
    "//:package.json",
    "//packages/cipher-client:tree",
    "//packages/contracts:files_all",
    "//packages/envoy-client:tree",
    "//packages/pi-envoy:tree",
    "//packages/pi-legion:tree",
    "//packages/pi-shared:tree",
    "//patches:tree",
    "//scripts:bundled-dependencies.ts",
    "//scripts:daemon-contract.sh",
    "//scripts/e2e/lib:pack-plugin.sh",
    "//scripts:pi-plugin-prepack.sh",
    "//scripts:third-party-notices.ts",
    "//skills:tree",
]

def plugin_pack(name, srcs = [], then = ""):
    """Declares the directory holding both plugins' tarballs, after which `then` runs, with the directory as $1."""
    bun_output(
        name = name,
        testonly = True,
        srcs = PLUGIN_SOURCES + ["//:bazel_pins"] + srcs,
        command = [
            "bash",
            "-ec",
            """
for package in pi-envoy pi-legion; do
    tarball=$(bash scripts/e2e/lib/pack-plugin.sh "$package" "$1/$package")
    mv "$tarball" "$1/$package.tgz"
    rmdir "$1/$package"
done
""" + then,
            name,
        ],
        tools = ["//bazel/tools:jq"],
    )
