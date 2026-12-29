"""Pass the architecture guides in the workspace source tree to the layout test."""


def _architecture_guide_files_impl(ctx):
    guides = [source for source in ctx.files.srcs if source.basename == "ARCHITECTURE.md"]
    manifest = ctx.actions.declare_file("architecture-guides.json")
    ctx.actions.write(manifest, json.encode(sorted([guide.short_path for guide in guides])))
    return [DefaultInfo(files = depset(guides + [manifest]))]


architecture_guide_files = rule(
    implementation = _architecture_guide_files_impl,
    attrs = {"srcs": attr.label_list(allow_files = True, mandatory = True)},
)
