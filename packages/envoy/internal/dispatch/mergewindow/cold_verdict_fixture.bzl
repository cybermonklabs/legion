"""The executable that builds the cold fixture with the packed merge-window test binary."""

def _cold_verdict_builder_impl(ctx):
    output = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.expand_template(
        template = ctx.file._launcher,
        output = output,
        substitutions = {},
        is_executable = True,
    )
    runfiles = ctx.runfiles(root_symlinks = {
        "cold-verdict-fixture/clock": ctx.executable.clock,
        "cold-verdict-fixture/git": ctx.file._git,
        "cold-verdict-fixture/test": ctx.executable.test_binary,
    })
    return [DefaultInfo(
        executable = output,
        runfiles = runfiles.merge(ctx.attr.test_binary[DefaultInfo].default_runfiles),
    )]

cold_verdict_builder = rule(
    implementation = _cold_verdict_builder_impl,
    attrs = {
        "clock": attr.label(cfg = "target", executable = True, mandatory = True),
        "test_binary": attr.label(cfg = "target", executable = True, mandatory = True),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True),
        "_launcher": attr.label(default = Label("//packages/envoy/internal/dispatch/mergewindow:cold_verdict_fixture.sh"), allow_single_file = True),
    },
    executable = True,
)
