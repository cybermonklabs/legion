"""List the broker test's workspace runfiles and timed launcher without building its binaries."""

_Launcher = provider(fields = ["files"])

def _launcher_impl(_target, ctx):
    return [_Launcher(files = getattr(ctx.rule.files, "deadline_runner", []))]

_launcher = aspect(implementation = _launcher_impl)

def _broker_runfiles_impl(ctx):
    info = ctx.attr.broker[DefaultInfo]
    providers = [info.default_runfiles, info.data_runfiles]
    linked = list(ctx.attr.broker[_Launcher].files)
    for runfiles in providers:
        for links in (runfiles.symlinks, runfiles.root_symlinks):
            linked.extend([link.target_file for link in links.to_list()])
    files = depset(direct = linked, transitive = [runfiles.files for runfiles in providers])
    workspace = [file for file in files.to_list() if not file.short_path.startswith("../")]
    manifest = ctx.actions.declare_file(ctx.label.name + ".json")
    packages = ctx.actions.declare_file(ctx.label.name + ".packages.json")
    ctx.actions.write(manifest, json.encode(sorted([file.short_path for file in workspace])))
    ctx.actions.write(packages, json.encode(sorted({file.owner.package: True for file in workspace})))
    return [DefaultInfo(files = depset([manifest, packages]))]

broker_runfiles = rule(
    implementation = _broker_runfiles_impl,
    attrs = {"broker": attr.label(mandatory = True, aspects = [_launcher])},
)

def _broker_links_fixture_impl(ctx):
    normal, root, data, data_root = ctx.files.srcs
    return [DefaultInfo(
        default_runfiles = ctx.runfiles(
            symlinks = {"normal-link": normal},
            root_symlinks = {"root-link": root},
        ),
        data_runfiles = ctx.runfiles(
            symlinks = {"data-link": data},
            root_symlinks = {"data-root-link": data_root},
        ),
    )]

broker_links_fixture = rule(
    implementation = _broker_links_fixture_impl,
    attrs = {"srcs": attr.label_list(allow_files = True)},
)
