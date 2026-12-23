def _export_fixture_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    out = ctx.actions.declare_file(ctx.label.name + ".a")
    ctx.actions.run_shell(
        inputs = depset([ctx.file.src, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = [sdk.go],
        outputs = [out],
        arguments = [sdk.go.path, sdk.root_file.dirname, out.path, ctx.file.src.path],
        command = """set -eu
export GOROOT="$PWD/$2" GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
"$1" tool compile -p example.invalid/shared -pack -o "$3" "$4"
""",
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
            "PATH": "/usr/bin:/bin",
        },
        mnemonic = "GuardInputExportFixture",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

export_fixture = rule(
    implementation = _export_fixture_impl,
    attrs = {"src": attr.label(allow_single_file = [".go"], mandatory = True)},
    toolchains = ["@rules_go//go:toolchain"],
)
