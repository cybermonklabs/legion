"""served_parsers: the replay tests' builds of the commits production Dispatch served, made once by
an action Bazel caches rather than at each run of the tests (served-parsers.ts, served-parsers.sh)."""

def _served_parsers_impl(ctx):
    sources = {}
    for file in ctx.files.srcs + ctx.files._install_inputs:
        if not file.is_source:
            fail("%s: %s is built by another target, and the action copies source files by their paths from the root" % (ctx.label, file.short_path))
        sources[file.path] = file
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(sources.keys())]))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [
            ctx.file._bun.path,
            ctx.file._publisher.path,
            ctx.file._install_archive.path,
            sdk.go.path,
            output.path,
            listing.path,
        ] + ctx.attr.commits,
        inputs = depset(
            [listing, ctx.file._bun, ctx.file._publisher, sdk.go, sdk.root_file, sdk.package_list] + sources.values(),
            transitive = [
                ctx.attr._install_archive[DefaultInfo].default_runfiles.files,
                ctx.attr._install_archive[DefaultInfo].files,
                sdk.tools,
                sdk.srcs,
                sdk.libs,
                sdk.headers,
            ],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"requires-network": "1"},
        mnemonic = "ServedParsers",
        progress_message = "Building the served parsers of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

served_parsers = rule(
    implementation = _served_parsers_impl,
    attrs = {
        "commits": attr.string_list(mandatory = True, doc = "The served commits, each a full id."),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file served-parsers.ts reads, each a source file, copied under its path from the root.",
        ),
        "_build": attr.label(
            default = "//packages/pi-legion:scripts/skill-scenarios/served-parsers.sh",
            executable = True,
            cfg = "exec",
            allow_single_file = True,
        ),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_install_archive": attr.label(default = "@bun_checkout//:install", allow_single_file = True),
        "_install_inputs": attr.label(default = "//:bun_install_inputs"),
        "_publisher": attr.label(default = "//bazel/tools:bun-checkout.sh", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The served commits' parsers, ask oracles and glue-read sources, built once (served-parsers.ts).",
)
