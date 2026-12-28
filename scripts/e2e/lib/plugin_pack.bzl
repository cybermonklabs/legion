"""pi-envoy.tgz and pi-legion.tgz, packed as the release packs them, in one Bazel action."""

load("//bazel/bun:defs.bzl", "bun_output")

PLUGIN_PACK_SCRIPT = """
for package in pi-envoy pi-legion; do
    tarball=$(bash scripts/e2e/lib/pack-plugin.sh "$package" "$1/$package")
    mv "$tarball" "$1/$package.tgz"
    rmdir "$1/$package"
done
"""

def plugin_sources(contracts):
    """The shared release pack inputs with the caller's contracts source group."""
    return [
        "//:bun.lock",
        "//:package.json",
        "//packages/cipher-client:tree",
        contracts,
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

def plugin_pack(name):
    bun_output(
        name = name,
        testonly = True,
        srcs = plugin_sources("//packages/contracts:all_files") + ["//:bazel_pins"],
        command = [
            "bash",
            "-ec",
            PLUGIN_PACK_SCRIPT,
            name,
        ],
        tools = ["//bazel/tools:jq"],
    )
