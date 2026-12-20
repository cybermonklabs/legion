"""daemon_pane_programs: daemon-pane.go and its test binary built in this checkout's daemon module
by an action Bazel caches, which daemon-pane.ts runs in place of building them at each run of the
tests (daemon-pane-build.sh), and the program again against the daemon less its key plan_guidance,
beside the table it was built against. The action reaches no network: its modules come from
@go_module_proxy, the declared GOPROXY=file:// tree of every module go.work's modules require."""

def _daemon_pane_programs_impl(ctx):
    sources = {}
    for file in ctx.files.srcs:
        if not file.is_source:
            fail("%s: %s is built by another target, and the action copies source files by their paths from the root" % (ctx.label, file.short_path))
        sources[file.path] = file
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(sources.keys())]))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [sdk.go.path, ctx.file._proxy.path, listing.path, output.path],
        inputs = depset(
            [listing, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list] + sources.values(),
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        # CI's linux-sandbox gives an action with block-network a network namespace of its own.
        execution_requirements = {"block-network": "1"},
        mnemonic = "DaemonPane",
        progress_message = "Building daemon-pane.go in the daemon module for %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

daemon_pane_programs = rule(
    implementation = _daemon_pane_programs_impl,
    attrs = {
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the build reads, each a source file, copied under its path from the root.",
        ),
        "_build": attr.label(
            default = "//packages/pi-legion:scripts/skill-scenarios/daemon-pane-build.sh",
            executable = True,
            cfg = "exec",
            allow_single_file = True,
        ),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "daemon-pane, daemon-pane.test, daemon-pane-unkeyed and keytable-without-plan_guidance.go, built once in the daemon module (daemon-pane-build.sh).",
)
