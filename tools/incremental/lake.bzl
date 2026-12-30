"""lake_package: a whole Lake package, built by `lake build` with the pinned Bazel Lean toolchain."""

def _lake_package_impl(ctx):
    toolchain = [f for f in ctx.attr._toolchain[DefaultInfo].files.to_list() if "/src/" not in f.path and "/share/" not in f.path]
    log = ctx.actions.declare_file(ctx.label.name + ".log")
    args = ctx.actions.args()
    args.add("--package", ctx.label.package)
    args.add("--lake", ctx.file._lake)
    args.add("--row", ctx.file._lean_row)
    args.add("--out", log)
    args.add("--")
    args.add_all(ctx.files.srcs)
    ctx.actions.run(
        executable = ctx.executable._script,
        arguments = [args],
        inputs = depset(ctx.files.srcs + [ctx.file._lake, ctx.file._lean_row], transitive = [depset(toolchain)]),
        outputs = [log],
        mnemonic = "LakePackage",
        progress_message = "lake build in %s" % ctx.label.package,
        execution_requirements = {"block-network": ""},
        use_default_shell_env = True,
    )
    return [DefaultInfo(files = depset([log]))]

lake_package = rule(
    implementation = _lake_package_impl,
    doc = "The default targets of a Lake package that requires no other package. The build fails where `lake build` does.",
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "Every file that Lake reads: the Lean files, lakefile.toml, lean-toolchain and what they include."),
        "_lake": attr.label(default = "//bazel/tools:lake", allow_single_file = True),
        "_lean_row": attr.label(default = "//bazel/tools:lean_row", allow_single_file = True, doc = "The release that lean-toolchain must name."),
        "_script": attr.label(default = ":lake-build.sh", executable = True, cfg = "exec", allow_single_file = True),
        "_toolchain": attr.label(default = "//bazel/tools:lean_toolchain", doc = "Every file of the Lean toolchain."),
    },
)
