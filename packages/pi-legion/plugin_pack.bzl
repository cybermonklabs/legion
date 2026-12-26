"""Build both isolated controller plugins through the release's pack path."""

load("//bazel/bun:defs.bzl", "bun_output")

def plugin_pack(name):
    """Declare the exact-source pi-envoy.tgz and pi-legion.tgz build output."""
    bun_output(
        name = name,
        testonly = True,
        srcs = [
            ":tree",
            "//:bun.lock",
            "//:package.json",
            "//packages/cipher-client:tree",
            "//packages/contracts:all_files",
            "//packages/envoy-client:tree",
            "//packages/pi-envoy:tree",
            "//packages/pi-shared:tree",
            "//patches:tree",
            "//scripts:bundled-dependencies.ts",
            "//scripts:daemon-contract.sh",
            "//scripts:pi-plugin-prepack.sh",
            "//scripts:third-party-notices.ts",
            "//scripts/e2e/lib:pack-plugin.sh",
            "//skills:tree",
        ],
        command = [
            "bash",
            "-ec",
            """
for package in pi-envoy pi-legion; do
    tarball=$(bash scripts/e2e/lib/pack-plugin.sh "$package" "$1/$package")
    mv "$tarball" "$1/$package.tgz"
    rmdir "$1/$package"
done
""",
            name,
        ],
        tools = ["//bazel/tools:jq"],
    )
