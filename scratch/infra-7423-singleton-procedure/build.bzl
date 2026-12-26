def _singleton_previous_build_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = 'mkdir -p "$2" && "$3" -xf "$1" -C "$2"',
        arguments = [ctx.file.archive.path, output.path, ctx.executable._tar.path],
        inputs = [ctx.file.archive],
        tools = [ctx.attr._tar[DefaultInfo].files_to_run],
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "SingletonPreviousBuild",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

singleton_previous_build = rule(
    implementation = _singleton_previous_build_impl,
    attrs = {
        "archive": attr.label(mandatory = True, allow_single_file = [".tar"]),
        "_tar": attr.label(default = "@tar//:tar", executable = True, cfg = "exec", allow_files = True),
    },
    doc = "Extracts the complete, separately built comparison input into one declared tree artifact.",
)
