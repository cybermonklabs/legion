"""List the broker test's workspace runfiles without building its binaries."""

def _broker_runfiles_impl(ctx):
    info = ctx.attr.broker[DefaultInfo]
    files = depset(transitive = [info.default_runfiles.files, info.data_runfiles.files])
    paths = [file.short_path for file in files.to_list() if not file.short_path.startswith("../")]
    manifest = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(manifest, json.encode(sorted(paths)))
    return [DefaultInfo(files = depset([manifest]))]

broker_runfiles = rule(
    implementation = _broker_runfiles_impl,
    attrs = {"broker": attr.label(mandatory = True)},
)
